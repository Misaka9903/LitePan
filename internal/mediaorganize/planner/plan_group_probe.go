package planner

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"litepan/internal/mediaorganize/rules"
	"litepan/internal/mediaprobe"
)

// applyMediaProbe 用真实文件头的探测结果补全媒体标签。
// 同一个桶（同季同扩展名、同片同扩展名）只探测一次，其余文件复用结果；
// 文件名已声明的画质会参与分桶，因此混装目录不会被统一成一种画质。
func (p *Planner) applyMediaProbe(parsed rules.ParsedMedia, key groupKey, entry batchEntry, season *int) rules.ParsedMedia {
	if p.prober == nil || p.probeMode == "off" || entry.item.IsDir || skipProbeExt(path.Ext(entry.item.Name)) {
		return parsed
	}
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	seasonNo := 0
	if season != nil {
		seasonNo = *season
	}
	req := mediaprobe.Request{
		AccountID:  p.accountID,
		FileID:     entry.item.ID,
		FileName:   entry.item.Name,
		Size:       entry.item.Size,
		MediaKind:  key.mediaKind,
		DirID:      entry.sourceDirID,
		Title:      key.title,
		Year:       key.year,
		Season:     seasonNo,
		Ext:        strings.ToLower(path.Ext(entry.item.Name)),
		Special:    entry.specialLabel,
		HintScreen: parsed.ScreenSize,
		HintVideo:  parsed.VideoCodec,
	}
	bucket := mediaprobe.BucketKey(req)

	started := time.Now()
	tags, failure := p.probeBucket(ctx, req)
	elapsed := time.Since(started)

	if failure != nil || len(tags) == 0 {
		if failure != nil && failure.Reason == mediaprobe.ReasonProbeUnavailable {
			p.probeUnavailable = true
		}
		// 失败要留痕：fill 模式会静默回退文件名，用户否则完全无感。
		if p.firstProbeLog(bucket) {
			if failure != nil {
				p.probeLog("[探测] 未取到媒体信息（%s），回退文件名: %s", failure.Label(), entry.item.Name)
			} else {
				p.probeLog("[探测] 未取到媒体信息，回退文件名: %s", entry.item.Name)
			}
		}
		return parsed
	}
	if p.firstProbeLog(bucket) {
		p.probeLog("[探测] %s → %s（%.1fs）", entry.item.Name, joinProbedTags(tags, p.mediaTagOrder), elapsed.Seconds())
	}
	return rules.MergeProbedTags(parsed, tags)
}

// firstProbeLog 让同一个桶在一次计划里只记一条日志，避免整季刷屏。
func (p *Planner) firstProbeLog(bucket string) bool {
	if p.probeSeen == nil {
		p.probeSeen = make(map[string]struct{})
	}
	if _, ok := p.probeSeen[bucket]; ok {
		return false
	}
	p.probeSeen[bucket] = struct{}{}
	return true
}

func (p *Planner) probeLog(format string, args ...any) {
	if p.log == nil {
		return
	}
	p.log(fmt.Sprintf(format, args...))
}

// joinProbedTags 按用户配置的标签顺序拼出可读串，顺序与最终文件名一致。
func joinProbedTags(tags map[string]string, order []string) string {
	parts := make([]string, 0, len(order))
	for _, key := range order {
		if value := strings.TrimSpace(tags[key]); value != "" {
			parts = append(parts, value)
		}
	}
	if len(parts) == 0 {
		return "(空)"
	}
	return strings.Join(parts, " ")
}

// mediaTagsComplete 判断文件名解析结果是否已覆盖 media_tag_order 里的全部标签。
// 用户把某个标签从顺序里删掉，就等于不要求它，这里也随之放宽。
func (p *Planner) mediaTagsComplete(parsed rules.ParsedMedia) bool {
	if len(p.mediaTagOrder) == 0 {
		// 没有配置标签顺序就等于没有要求，不应因此把所有文件都判成「不完整」。
		return true
	}
	tags := parsed.ToMap()
	for _, key := range p.mediaTagOrder {
		value, ok := tags[key]
		if !ok || value == nil {
			return false
		}
		if strings.TrimSpace(fmt.Sprint(value)) == "" {
			return false
		}
	}
	return true
}

// noteIncompleteTags 统计「探测拿到了信息、但 media_tag_order 里的标签仍不全」的文件。
// 这类缺失不会让整理失败（标签缺席不等于探测失败），但用户需要知道，
// 否则只能事后自己翻文件名才发现少了编码之类的标签。
// uid 用 groupUIDOf(key)：同名不同年的剧、分散在多个目录的剧都各算一部，
// 与计划器内部的分组口径一致；title 只用于日志展示。
func (p *Planner) noteIncompleteTags(uid, title string, parsed rules.ParsedMedia) {
	if p.prober == nil || p.probeMode == "off" || p.probeUnavailable || len(p.mediaTagOrder) == 0 {
		return
	}
	missing := incompleteTagKeys(parsed, p.mediaTagOrder)
	if len(missing) == 0 {
		return
	}
	if p.incompleteTagWorks == nil {
		p.incompleteTagWorks = make(map[string]struct{})
		p.incompleteTagFields = make(map[string]int, len(missing))
	}
	p.incompleteTagFiles++
	for _, key := range missing {
		p.incompleteTagFields[key]++
	}
	if uid = strings.TrimSpace(uid); uid == "" {
		uid = strings.TrimSpace(title)
	}
	display := strings.TrimSpace(title)
	if display == "" {
		display = "(未命名)"
	}
	if _, seen := p.incompleteTagWorks[uid]; !seen {
		p.incompleteTagWorks[uid] = struct{}{}
		p.probeLog("[探测] %s 标签不全（缺 %s），按现有标签整理", display, strings.Join(missing, "、"))
	}
}

// incompleteTagKeys 按用户配置的顺序列出缺失的标签键。
func incompleteTagKeys(parsed rules.ParsedMedia, order []string) []string {
	m := parsed.ToMap()
	out := make([]string, 0, len(order))
	for _, key := range order {
		value, ok := m[key]
		if !ok || value == nil || strings.TrimSpace(fmt.Sprint(value)) == "" {
			out = append(out, key)
		}
	}
	return out
}

// probeRetryLimit 每个桶最多尝试的文件数：首次 + 换一个文件重试一次。
const probeRetryLimit = 2

// precheckProbeGroup 在规划前按「季 + 扩展名」各探一次，失败时换同季另一个文件重试一次。
// 任一桶两次都失败则返回该次失败的原因，调用方应整组跳过，不做任何重命名或移动。
// 返回 nil 表示通过（或本机不具备探测能力，按未启用处理）。
func (p *Planner) precheckProbeGroup(key groupKey, items []batchEntry) *mediaprobe.Failure {
	if p.prober == nil || p.probeMode == "off" {
		return nil
	}
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	type bucket struct {
		season int
		ext    string
		fileID string
	}
	order := make([]bucket, 0, 2)
	byBucket := make(map[bucket][]batchEntry, 2)
	for _, entry := range items {
		if entry.item.IsDir || mediaprobe.IsSampleName(entry.item.Name) {
			continue
		}
		// ISO 是光盘镜像，ffprobe 没有解包层，探了必然失败并拖住整部作品。
		if skipProbeExt(path.Ext(entry.item.Name)) {
			if p.firstProbeLog("iso-not-probed:" + groupUIDOf(key)) {
				p.probeLog("[探测] ISO 镜像不探测，按文件名整理: %s", entry.item.Name)
			}
			continue
		}
		bk := bucket{ext: strings.ToLower(path.Ext(entry.item.Name))}
		if entry.fileParsed.Season != nil {
			bk.season = *entry.fileParsed.Season
		}
		// 电影没有「同季同规格」的前提：每个文件各探一次，失败即整部不动，
		// 不做跨文件重试（多版本之间规格本来就不同）。
		if strings.EqualFold(strings.TrimSpace(key.mediaKind), "movie") {
			bk.fileID = entry.item.ID
		}
		if _, ok := byBucket[bk]; !ok {
			order = append(order, bk)
		}
		byBucket[bk] = append(byBucket[bk], entry)
	}

	for _, bk := range order {
		candidates := byBucket[bk]
		var last *mediaprobe.Failure
		ok := false
		for i, cand := range candidates {
			if i >= probeRetryLimit {
				break
			}
			req := mediaprobe.Request{
				AccountID:  p.accountID,
				FileID:     cand.item.ID,
				FileName:   cand.item.Name,
				Size:       cand.item.Size,
				MediaKind:  key.mediaKind,
				DirID:      cand.sourceDirID,
				Title:      key.title,
				Year:       key.year,
				Season:     bk.season,
				Ext:        bk.ext,
				Special:    cand.specialLabel,
				HintScreen: cand.fileParsed.ScreenSize,
				HintVideo:  cand.fileParsed.VideoCodec,
			}
			tags, failure := p.probeBucket(ctx, req)
			if failure != nil && failure.Reason == mediaprobe.ReasonProbeUnavailable {
				// 本机没有 ffprobe 属于环境问题，不该把整部剧判成「文件有问题」。
				p.probeUnavailable = true
				p.probeLog("[探测] 本机不可探测（%s），按未启用处理: %s", failure.Label(), cand.item.Name)
				return nil
			}
			if len(tags) > 0 {
				ok = true
				break
			}
			last = failure
			if failure != nil {
				p.probeLog("[探测] 第 %d 次失败（%s），换文件重试: %s", i+1, failure.Label(), cand.item.Name)
			} else {
				p.probeLog("[探测] 第 %d 次失败，换文件重试: %s", i+1, cand.item.Name)
			}
		}
		if !ok {
			failure := last
			if failure == nil {
				// 缓存命中「成功但无标签」时没有分类原因，仍要告知调用方整组跳过。
				failure = &mediaprobe.Failure{Reason: mediaprobe.ReasonProbeFailed, Detail: "未返回媒体信息"}
			}
			p.probeLog("[探测] 第 %d 季两次探测均失败（%s），整部剧保持原样: %s", bk.season, failure.Label(), key.title)
			return failure
		}
	}
	return nil
}

// probeBucket 优先走带原因的扩展接口；测试替身只实现基础接口时自动回退。
func (p *Planner) probeBucket(ctx context.Context, req mediaprobe.Request) (map[string]string, *mediaprobe.Failure) {
	if detailed, ok := p.prober.(DetailedProber); ok {
		return detailed.ProbeBucketedWithReason(ctx, req)
	}
	tags, _ := p.prober.ProbeBucketed(ctx, req)
	if len(tags) == 0 {
		// 旧实现只报告「失败」，无法分类，但仍要让调用方知道该整组跳过。
		return nil, &mediaprobe.Failure{Reason: mediaprobe.ReasonProbeFailed, Detail: "探测实现未提供失败原因"}
	}
	return tags, nil
}

// noteISOProbeSkip 统计本次计划里因 ISO 镜像而跳过探测的文件，用于计划日志与诊断；
// 执行结果的「需关注」由 summarizePlan 按实际动作另行统计。
// 只在会真正生成动作的位置调用（跳过/无法识别的文件不算），计数与整理结果一致。
func (p *Planner) noteISOProbeSkip(uid, name string) {
	if p.prober == nil || p.probeMode == "off" || p.probeUnavailable {
		return
	}
	if !skipProbeExt(path.Ext(name)) {
		return
	}
	if p.isoProbeSkipWorks == nil {
		p.isoProbeSkipWorks = make(map[string]struct{})
	}
	p.isoProbeSkipFiles++
	if uid = strings.TrimSpace(uid); uid != "" {
		p.isoProbeSkipWorks[uid] = struct{}{}
	}
}

// skipProbeExt 报告该扩展名的文件是否不参与媒体探测。
// ISO 是光盘镜像（ISO9660/UDF），ffprobe 无法解包内部流，只会报
// 「Invalid data found when processing input」，按文件本身损坏处理会把整部作品卡住，
// 因此这类文件直接跳过探测、按文件名整理。
func skipProbeExt(ext string) bool {
	// 调用方可能传 path.Ext 的 ".iso"，也可能传 rules.FileExtension 的 "iso"。
	ext = strings.ToLower(strings.TrimSpace(ext))
	return ext == ".iso" || ext == "iso"
}
