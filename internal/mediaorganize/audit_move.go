package mediaorganize

import (
	"context"
	"fmt"
	"strings"
	"time"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/rules"
)

// AuditMoveItem 是一部剧的移动结果。
type AuditMoveItem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Skipped bool   `json:"skipped,omitempty"`
}

// AuditMoveResult 是一次归集移动的结果（dry_run 时只给数量）。
type AuditMoveResult struct {
	DryRun      bool            `json:"dry_run"`
	TargetID    string          `json:"target_id"`
	TargetName  string          `json:"target_name"`
	WouldCreate bool            `json:"would_create"`
	Total       int             `json:"total"`
	Moved       int             `json:"moved"`
	Failed      int             `json:"failed"`
	Skipped     int             `json:"skipped"`
	Files       int             `json:"files"`
	Bytes       int64           `json:"bytes"`
	Items       []AuditMoveItem `json:"items,omitempty"`
	// CleanedDirs 是搬完后被清掉的空父目录名（「阿凡达（系列）」这类容器）。
	CleanedDirs []string `json:"cleaned_dirs,omitempty"`
	// CleanErrors 是清理空父目录时的失败记录，不影响归集结果的成败。
	CleanErrors []string `json:"clean_errors,omitempty"`
}

// AuditMoveRequest 是归集移动的入参。
type AuditMoveRequest struct {
	// TargetID 直接用已存在的目标目录；为空时用 TargetParentID + TargetName 查找，找不到就建。
	TargetID       string `json:"target_id"`
	TargetParentID string `json:"target_parent_id"`
	TargetName     string `json:"target_name"`
	DryRun         bool   `json:"dry_run"`
	// GroupIDs 为空时搬「标签不合格」的全部作品；指定后只搬选中的（显式选择不再看是否合格）。
	GroupIDs []string `json:"group_ids,omitempty"`
}

// auditMover 是归集移动需要的文件操作能力，*file.Service 直接满足；抽成接口便于单测。
type auditMover interface {
	MoveFiles(ctx context.Context, accountID int64, fileIDs []string, targetParentID, sourceParentID string) error
	CreateFolder(ctx context.Context, accountID int64, parentID, name string) (*domain.FileItem, error)
	List(ctx context.Context, accountID int64, parentID string, forceRefresh bool) ([]domain.FileItem, error)
	DeleteFiles(ctx context.Context, accountID int64, fileIDs []string, parentID string) error
}

// MoveAuditGroups 把体检报告里不合格的剧整部移动到目标目录。
// 只处理 Unit=show 的报告：报告里的 Group.ID 是作品目录，整理后可能嵌在合集容器里，
// 父目录按 Group.Path 现解析（见 resolveAuditParentID）。
func (s *Service) MoveAuditGroups(ctx context.Context, id string, req AuditMoveRequest) (*AuditMoveResult, error) {
	rep, ok := s.GetAudit(id)
	if !ok {
		return nil, domain.Errorf(domain.CodeNotFound, "体检报告不存在或已过期")
	}
	return s.moveAuditGroups(ctx, rep, req)
}

// moveAuditGroups 是 MoveAuditGroups 的可测实现。
func (s *Service) moveAuditGroups(ctx context.Context, rep *AuditReport, req AuditMoveRequest) (*AuditMoveResult, error) {
	if s == nil || s.files == nil {
		return nil, domain.Errorf(domain.CodeInternal, "文件服务不可用")
	}
	out, err := moveAuditGroups(ctx, rep, s.files, req)
	if err == nil && out != nil && !out.DryRun {
		if s.log != nil {
			s.log.Info("归集移动完成",
				"audit_id", rep.ID, "target_id", out.TargetID,
				"moved", out.Moved, "failed", out.Failed, "skipped", out.Skipped,
				"files", out.Files, "bytes", out.Bytes)
		}
	}
	return out, err
}

// moveAuditGroups 把报告里不合格的剧整体移动到目标目录；mover 抽象出来便于单测。
func moveAuditGroups(ctx context.Context, rep *AuditReport, mover auditMover, req AuditMoveRequest) (*AuditMoveResult, error) {
	if rep.Request.Unit != auditUnitShow {
		return nil, domain.Errorf(domain.CodeValidation, "只有「整部剧」粒度的体检报告支持归集移动")
	}
	rootID := rep.Request.RootID
	if strings.TrimSpace(rootID) == "" {
		return nil, domain.Errorf(domain.CodeValidation, "报告缺少根目录 ID")
	}

	selected := make(map[string]struct{}, len(req.GroupIDs))
	for _, id := range req.GroupIDs {
		if strings.TrimSpace(id) != "" {
			selected[id] = struct{}{}
		}
	}
	bad := make([]AuditGroup, 0, len(rep.Groups))
	for _, g := range rep.Groups {
		if len(selected) > 0 {
			// 前端勾选后按选择搬：勾中了就搬，不再看它是否标签不合格。
			if _, ok := selected[g.ID]; ok {
				bad = append(bad, g)
			}
			continue
		}
		if !g.OK {
			bad = append(bad, g)
		}
	}

	out := &AuditMoveResult{DryRun: req.DryRun, Total: len(bad)}
	targetID, targetName, wouldCreate, err := resolveAuditTarget(ctx, mover, rep.Request.AccountID, rootID, req)
	if err != nil {
		return nil, err
	}
	out.TargetID = targetID
	out.TargetName = targetName
	out.WouldCreate = wouldCreate

	if len(bad) == 0 {
		return out, nil
	}

	if req.DryRun {
		for _, g := range bad {
			out.Files += g.Files
			out.Bytes += g.Bytes
		}
		return out, nil
	}
	if targetID == "" {
		// 真移动必须先有目标目录
		created, cerr := mover.CreateFolder(ctx, rep.Request.AccountID, req.TargetParentID, req.TargetName)
		if cerr != nil {
			return nil, cerr
		}
		targetID = created.ID
		out.TargetID = targetID
	}

	// 归集的是作品目录，整理后它可能在合集容器里（「阿凡达（系列）/阿凡达 (2009) {…}」）。
	// 先按报告里的相对路径解析出每部的父目录：移动时用它做源父目录，
	// 核对成败时也按它列原目录——否则只列根目录下一层，容器里的失败会被误判成功。
	parentByID := make(map[string]string, len(bad))
	parentNameByID := make(map[string]string, len(bad))
	pathCache := map[string]string{}
	for _, g := range bad {
		// 空 ID、根目录本身、以及就是目标目录的那条都会在移动时跳过，不必解析。
		if g.ID == "" || g.ID == rootID || g.ID == targetID {
			continue
		}
		if parentID, parentName, ok := resolveAuditParentID(ctx, mover, rep.Request.AccountID, rootID, g.Path, pathCache); ok {
			parentByID[g.ID] = parentID
			if parentName != "" {
				parentNameByID[parentID] = parentName
			}
		}
	}

	targetContainerCache := make(map[string]string, 4)
	for _, g := range bad {
		item := AuditMoveItem{ID: g.ID, Name: g.Name, Files: g.Files, Bytes: g.Bytes}
		if g.ID == "" {
			item.Error = "缺少目录 ID"
			out.Failed++
			out.Items = append(out.Items, item)
			continue
		}
		if g.ID == rootID {
			item.Skipped = true
			item.OK = true
			item.Error = "分组就是体检根目录本身，跳过"
			out.Skipped++
			out.Items = append(out.Items, item)
		} else if g.ID == targetID {
			item.Skipped = true
			item.OK = true
			out.Skipped++
			out.Items = append(out.Items, item)
		} else {
			sourceID := parentByID[g.ID]
			if sourceID == "" {
				sourceID = rootID
			}
			// 作品原本在合集容器里时，在目标目录下重建同名容器再搬进去：
			// 否则它变成扁平结构，下次整理会把「XXX（系列）」这一层丢掉。
			destID := targetID
			if parentID := parentByID[g.ID]; parentID != "" {
				if name := parentNameByID[parentID]; rules.IsCollectionContainerDir(name) {
					if id := ensureAuditTargetContainer(ctx, mover, rep.Request.AccountID, targetID, name, targetContainerCache); id != "" {
						destID = id
					}
				}
			}
			if err := moveWithRetry(ctx, mover, rep.Request.AccountID, g.ID, destID, sourceID); err != nil {
				item.Error = err.Error()
				out.Failed++
				out.Items = append(out.Items, item)
			} else {
				item.OK = true
				out.Moved++
				out.Files += g.Files
				out.Bytes += g.Bytes
				out.Items = append(out.Items, item)
			}
		}
	}
	reconcileMoves(ctx, mover, rep.Request.AccountID, rootID, parentByID, out)
	cleanupEmptyParentDirs(ctx, mover, rep.Request.AccountID, rootID, targetID, parentByID, parentNameByID, out)
	return out, nil
}

// ensureAuditTargetContainer 返回目标目录下名为 name 的子目录，不存在就建。
// 同一批里同名容器只查一次建一次；失败时返回空串，调用方退回直接用目标目录。
func ensureAuditTargetContainer(ctx context.Context, mover auditMover, accountID int64, targetID, name string, cache map[string]string) string {
	if id, ok := cache[name]; ok {
		return id
	}
	if items, err := mover.List(ctx, accountID, targetID, true); err == nil {
		for _, it := range items {
			if it.IsDir && it.Name == name {
				cache[name] = it.ID
				return it.ID
			}
		}
	}
	created, err := mover.CreateFolder(ctx, accountID, targetID, name)
	if err != nil || created == nil || created.ID == "" {
		return ""
	}
	cache[name] = created.ID
	return created.ID
}

// emptyDirVerifyDelay 两次确认为空之间的等待：网盘列表有最终一致性延迟，
// 刚搬完可能还显示旧项，也可能短暂显示为空，等一会儿再看一眼。
const emptyDirVerifyDelay = 1200 * time.Millisecond

// cleanupEmptyParentDirs 归集完清理被搬空的父目录（整理后的「阿凡达（系列）」容器）。
//
// 护栏：
//   - 只处理本次成功搬走的作品的直接父目录，同一父目录只查一次；
//   - 体检根目录、归集目标目录、通用媒体目录（电影/剧集/动漫…）永远不动；
//   - 先全部初查，统一等一次延迟后再复确认，两次都为空才删；
//   - 删除失败只记录，不影响归集结果。
func cleanupEmptyParentDirs(ctx context.Context, mover auditMover, accountID int64, rootID, targetID string, parentByID, parentNameByID map[string]string, out *AuditMoveResult) {
	if out == nil || len(parentByID) == 0 {
		return
	}
	seen := make(map[string]bool, len(parentByID))
	candidates := make([]string, 0, len(parentByID))
	for _, item := range out.Items {
		if item.Skipped || !item.OK {
			continue
		}
		parentID := parentByID[item.ID]
		if parentID == "" || parentID == rootID || parentID == targetID || seen[parentID] {
			continue
		}
		if rules.IsGenericMediaDir(parentNameByID[parentID]) {
			continue
		}
		seen[parentID] = true
		candidates = append(candidates, parentID)
	}
	if len(candidates) == 0 {
		return
	}

	empties := make([]string, 0, len(candidates))
	for _, id := range candidates {
		if auditDirEmpty(ctx, mover, accountID, id) {
			empties = append(empties, id)
		}
	}
	if len(empties) == 0 {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(emptyDirVerifyDelay):
	}
	for _, id := range empties {
		if ctx.Err() != nil {
			return
		}
		if !auditDirEmpty(ctx, mover, accountID, id) {
			continue
		}
		label := parentNameByID[id]
		if label == "" {
			label = id
		}
		if err := mover.DeleteFiles(ctx, accountID, []string{id}, rootID); err != nil {
			out.CleanErrors = append(out.CleanErrors, fmt.Sprintf("清理空目录「%s」失败: %v", label, err))
			continue
		}
		out.CleanedDirs = append(out.CleanedDirs, label)
	}
}

func auditDirEmpty(ctx context.Context, mover auditMover, accountID int64, dirID string) bool {
	items, err := mover.List(ctx, accountID, dirID, true)
	if err != nil {
		return false
	}
	return len(items) == 0
}

// resolveAuditParentID 把报告里的相对路径（不含体检根名）解析成父目录 ID。
// 路径只有一层时父目录就是体检根目录本身；解析失败返回 false，调用方回退旧行为。
func resolveAuditParentID(ctx context.Context, mover auditMover, accountID int64, rootID, relPath string, cache map[string]string) (string, string, bool) {
	segs := strings.Split(strings.Trim(relPath, "/"), "/")
	if len(segs) <= 1 || strings.TrimSpace(segs[0]) == "" {
		return rootID, "", true
	}
	cur := rootID
	acc := ""
	parentName := ""
	for _, seg := range segs[:len(segs)-1] {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		parentName = seg
		if acc == "" {
			acc = seg
		} else {
			acc += "/" + seg
		}
		if id, ok := cache[acc]; ok {
			cur = id
			continue
		}
		items, err := mover.List(ctx, accountID, cur, true)
		if err != nil {
			return "", "", false
		}
		found := ""
		for _, it := range items {
			if it.IsDir && it.Name == seg {
				found = it.ID
				break
			}
		}
		if found == "" {
			return "", "", false
		}
		cache[acc] = found
		cur = found
	}
	return cur, parentName, true
}

// reconcileMoves 以「结果」为准修正每部剧的成败。
//
// 115 的移动是异步队列，返回的 990019 之类的错误经常和你请求的那一条对不上：
// 真机上见过「报失败但已移动」和「报成功但没动」。所以移动完重新列一次源目录，
// 按目录是否还在原处来判定，接口说了什么只当参考。
func reconcileMoves(ctx context.Context, mover auditMover, accountID int64, rootID string, parentByID map[string]string, out *AuditMoveResult) {
	if out == nil || len(out.Items) == 0 {
		return
	}
	still := make(map[string]struct{}, len(out.Items))
	listed := make(map[string]bool, len(parentByID)+1)
	for i := range out.Items {
		it := &out.Items[i]
		if it.Skipped {
			continue
		}
		parentID := parentByID[it.ID]
		if parentID == "" {
			parentID = rootID
		}
		if listed[parentID] {
			continue
		}
		listed[parentID] = true
		items, err := mover.List(ctx, accountID, parentID, true)
		if err != nil {
			// 列原目录失败时不改判，保留接口结果。
			return
		}
		for _, cur := range items {
			if cur.IsDir {
				still[cur.ID] = struct{}{}
			}
		}
	}

	moved, failed := 0, 0
	files, bytes := 0, int64(0)
	for i := range out.Items {
		it := &out.Items[i]
		if it.Skipped {
			continue
		}
		_, remains := still[it.ID]
		switch {
		case remains && it.OK:
			// 接口说成功，实际还在原目录
			it.OK = false
			it.Error = "移动后仍留在原目录（网盘异步执行，可能稍后才生效）"
			failed++
		case !remains && !it.OK:
			// 接口说失败，实际已经搬走
			it.OK = true
			it.Error = ""
			moved++
			files += it.Files
			bytes += it.Bytes
		case it.OK:
			moved++
			files += it.Files
			bytes += it.Bytes
		default:
			failed++
		}
	}
	out.Moved, out.Failed = moved, failed
	out.Files, out.Bytes = files, bytes
}

// movePendingHints 是 115 的「上一条操作还没跑完」类错误。这类失败往往稍后自己就成功了，
// 所以先等一会儿重试，重试完仍失败才记成失败。
var movePendingHints = []string{"990019", "尚未执行完成", "操作尚未完成"}

func isMovePending(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, hint := range movePendingHints {
		if strings.Contains(msg, hint) {
			return true
		}
	}
	return false
}

// moveWithRetry 对「网盘还在处理上一条操作」做有限重试（3 次，间隔 2s/4s）。
func moveWithRetry(ctx context.Context, mover auditMover, accountID int64, fileID, targetID, sourceID string) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			wait := time.Duration(attempt) * 2 * time.Second
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		err = mover.MoveFiles(ctx, accountID, []string{fileID}, targetID, sourceID)
		if err == nil || !isMovePending(err) {
			return err
		}
	}
	return err
}

// resolveAuditTarget 确定目标目录：直传 ID 优先；否则在 TargetParentID 下按名字找，找不到标记为需创建。
func resolveAuditTarget(ctx context.Context, mover auditMover, accountID int64, rootID string, req AuditMoveRequest) (string, string, bool, error) {
	if id := strings.TrimSpace(req.TargetID); id != "" {
		if id == rootID {
			return "", "", false, domain.Errorf(domain.CodeValidation, "目标目录不能是体检根目录本身")
		}
		return id, "", false, nil
	}
	parent := strings.TrimSpace(req.TargetParentID)
	name := strings.TrimSpace(req.TargetName)
	if parent == "" || name == "" {
		return "", "", false, domain.Errorf(domain.CodeValidation, "需要 target_id，或 target_parent_id + target_name")
	}
	if parent == rootID {
		return "", "", false, domain.Errorf(domain.CodeValidation, "目标父目录不能是体检根目录本身")
	}
	items, err := mover.List(ctx, accountID, parent, false)
	if err != nil {
		return "", "", false, err
	}
	for _, it := range items {
		if it.IsDir && it.Name == name {
			return it.ID, name, false, nil
		}
	}
	return "", name, true, nil
}
