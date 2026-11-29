package planner

import (
	"context"
	"strings"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/rules"
	"litepan/internal/mediaprobe"
)

type countingProber struct {
	calls int
	tags  map[string]string
}

func (c *countingProber) ProbeBucketed(_ context.Context, _ mediaprobe.Request) (map[string]string, bool) {
	c.calls++
	if c.tags == nil {
		return nil, false
	}
	return c.tags, true
}

func fullTagOrder() []string {
	return []string{"screen_size", "video_codec", "audio_codec", "audio_channels"}
}

func completeParsed() rules.ParsedMedia {
	return rules.ParsedMedia{
		Title:         "Some Show",
		ScreenSize:    "1080p",
		VideoCodec:    "H.264",
		AudioCodec:    "AAC",
		AudioChannels: "2.0",
	}
}

func TestNoteIncompleteTags(t *testing.T) {
	// 探测开启：缺 video_codec 要计数，但同一部作品只记一次作品数。
	p := &Planner{prober: &countingProber{}, probeMode: "prefer", mediaTagOrder: fullTagOrder(), log: func(string) {}}
	partial := completeParsed()
	partial.VideoCodec = ""
	p.noteIncompleteTags("tv|1|Show|Some Show", "Some Show", partial)
	p.noteIncompleteTags("tv|1|Show|Some Show", "Some Show", partial)
	// 同名但不同目录算另一部作品。
	p.noteIncompleteTags("tv|2|Show2|Some Show", "Some Show", partial)
	if p.incompleteTagFiles != 3 || len(p.incompleteTagWorks) != 2 {
		t.Fatalf("统计错误: files=%d works=%d（期望 3 / 2）", p.incompleteTagFiles, len(p.incompleteTagWorks))
	}
	if p.incompleteTagFields["video_codec"] != 3 {
		t.Fatalf("缺字段计数错误: %v", p.incompleteTagFields)
	}

	// 标签齐全时不应计数。
	p.noteIncompleteTags("tv|1|Show|Some Show", "Some Show", completeParsed())
	if p.incompleteTagFiles != 3 {
		t.Fatalf("标签齐全时不应再计数: %d", p.incompleteTagFiles)
	}

	// 诊断要带上汇总，供任务结果展示。
	p.diagnostics = map[string]any{}
	plan := p.finalize()
	diag, ok := plan.Diagnostics["incomplete_tags"].(map[string]any)
	if !ok || diag == nil {
		t.Fatalf("诊断缺少 incomplete_tags: %#v", plan.Diagnostics["incomplete_tags"])
	}
	if files, _ := diag["files"].(int); files != 3 {
		t.Fatalf("诊断 files 错误: %#v", diag["files"])
	}

	// 本机没有 ffprobe 时只是回退文件名，不应把整库标成标签不全。
	p.probeUnavailable = true
	p.noteIncompleteTags("tv|1|Show|Some Show", "Some Show", partial)
	if p.incompleteTagFiles != 3 {
		t.Fatalf("探测不可用时应停止统计: %d", p.incompleteTagFiles)
	}
	p.probeUnavailable = false

	// 探测关闭时不提示，否则整库都会刷「标签不全」。
	off := &Planner{probeMode: "off", mediaTagOrder: fullTagOrder()}
	off.noteIncompleteTags("tv|1|Show|Some Show", "Some Show", rules.ParsedMedia{Title: "x"})
	if off.incompleteTagFiles != 0 {
		t.Fatal("探测关闭时不应统计")
	}
}

func TestMediaTagsComplete(t *testing.T) {
	p := &Planner{mediaTagOrder: fullTagOrder()}
	if !p.mediaTagsComplete(completeParsed()) {
		t.Fatal("四个标签齐全时应判定为完整")
	}

	partial := completeParsed()
	partial.AudioChannels = ""
	if p.mediaTagsComplete(partial) {
		t.Fatal("缺声道数时不应判定为完整")
	}

	// 用户把帧率从顺序里删掉，就不要求帧率。
	p = &Planner{mediaTagOrder: append(fullTagOrder(), "frame_rate")}
	if p.mediaTagsComplete(completeParsed()) {
		t.Fatal("要求帧率但文件名没有时应判定为不完整")
	}

	p = &Planner{mediaTagOrder: fullTagOrder()}
	if p.mediaTagsComplete(rules.ParsedMedia{Title: "only title"}) {
		t.Fatal("没有任何标签时不应判定为完整")
	}

	// 没有配置标签顺序就等于没有要求，不应把文件判成「不完整」而反复重排。
	empty := &Planner{}
	if !empty.mediaTagsComplete(completeParsed()) {
		t.Fatal("未配置标签顺序时应视为完整")
	}
}

func probeEntry() batchEntry {
	return batchEntry{item: domain.FileItem{ID: "f1", Name: "Some.Show.S01E01.mkv", Size: 1024}}
}

func TestApplyMediaProbeProbesWhenIncomplete(t *testing.T) {
	prober := &countingProber{tags: map[string]string{"screen_size": "2160p"}}
	p := &Planner{prober: prober, probeMode: "prefer", mediaTagOrder: fullTagOrder()}

	incomplete := completeParsed()
	incomplete.ScreenSize = ""

	got := p.applyMediaProbe(incomplete, groupKey{mediaKind: "tv"}, probeEntry(), nil)
	if prober.calls != 1 {
		t.Fatalf("缺标签时应探测一次，实际调用 %d 次", prober.calls)
	}
	if got.ScreenSize != "2160p" {
		t.Fatalf("探测值应补上空缺，得到 %q", got.ScreenSize)
	}
}

func TestApplyMediaProbeAlwaysProbesInPrefer(t *testing.T) {
	prober := &countingProber{tags: map[string]string{"screen_size": "2160p"}}
	p := &Planner{prober: prober, probeMode: "prefer", mediaTagOrder: fullTagOrder()}

	got := p.applyMediaProbe(completeParsed(), groupKey{mediaKind: "tv"}, probeEntry(), nil)
	if prober.calls != 1 {
		t.Fatalf("prefer 模式应探测以纠正文件名，实际调用 %d 次", prober.calls)
	}
	if got.ScreenSize != "2160p" {
		t.Fatalf("prefer 模式应以探测值为准，得到 %q", got.ScreenSize)
	}
}

func TestApplyMediaProbeDisabled(t *testing.T) {
	prober := &countingProber{tags: map[string]string{"screen_size": "2160p"}}
	p := &Planner{prober: prober, probeMode: "off", mediaTagOrder: fullTagOrder()}
	if got := p.applyMediaProbe(rules.ParsedMedia{ScreenSize: "1080p"}, groupKey{}, probeEntry(), nil); got.ScreenSize != "1080p" {
		t.Fatalf("关闭时不应改动标签，得到 %q", got.ScreenSize)
	}
	if prober.calls != 0 {
		t.Fatalf("关闭时不应探测，实际调用 %d 次", prober.calls)
	}
}

func TestJoinProbedTagsFollowsOrder(t *testing.T) {
	tags := map[string]string{
		"screen_size": "1080p", "video_codec": "H.264",
		"audio_codec": "FLAC", "audio_channels": "2.0",
	}
	order := []string{"audio_codec", "screen_size", "video_codec", "audio_channels"}
	if got := joinProbedTags(tags, order); got != "FLAC 1080p H.264 2.0" {
		t.Fatalf("应按配置顺序拼接，得到 %q", got)
	}
	if got := joinProbedTags(map[string]string{}, order); got != "(空)" {
		t.Fatalf("无标签时应返回占位，得到 %q", got)
	}
	// 顺序里没有的标签不出现
	tags["frame_rate"] = "23.976"
	if got := joinProbedTags(tags, order); strings.Contains(got, "23.976") {
		t.Fatalf("未配置的标签不应出现，得到 %q", got)
	}
}

func TestProbeLogOnlyOncePerBucket(t *testing.T) {
	var lines []string
	prober := &countingProber{tags: map[string]string{"screen_size": "2160p"}}
	p := &Planner{
		prober: prober, probeMode: "prefer", mediaTagOrder: fullTagOrder(),
		log: func(msg string) { lines = append(lines, msg) },
	}
	incomplete := completeParsed()
	incomplete.ScreenSize = ""

	p.applyMediaProbe(incomplete, groupKey{mediaKind: "tv"}, probeEntry(), nil)
	p.applyMediaProbe(incomplete, groupKey{mediaKind: "tv"}, probeEntry(), nil)

	// 缓存命中由 mediaprobe.Service 负责，这里的假探测器不自带缓存；
	// 本用例验证的是「同一个桶只记一条日志」。
	if len(lines) != 1 {
		t.Fatalf("同桶只应记一条日志，实际 %d 条: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "2160p") || !strings.Contains(lines[0], "S01E01") {
		t.Fatalf("日志应包含探测结果与文件名，得到 %q", lines[0])
	}
}
