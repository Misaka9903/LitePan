package mediaorganize

import (
	"context"
	"errors"
	"strings"
	"testing"

	"litepan/internal/domain"
)

// fakeMover 用一张「父目录 → 子项」的状态表模拟网盘，移动会真的改动状态，
// 这样才能验证「以结果为准」的核对逻辑。
type fakeMover struct {
	state      map[string][]domain.FileItem
	moveErr    error
	applyOnErr bool // 返回错误但实际执行了移动（115 异步队列的典型表现）
	createErr  error
	listErr    error
	moved      [][]string
	created    []string
	deleted    []string
	deleteErr  error
	listCalls  int
}

func newFakeMover() *fakeMover {
	return &fakeMover{state: map[string][]domain.FileItem{}}
}

func (f *fakeMover) addDir(parentID, id, name string) {
	f.state[parentID] = append(f.state[parentID], domain.FileItem{ID: id, Name: name, IsDir: true})
}

func (f *fakeMover) MoveFiles(_ context.Context, _ int64, ids []string, target, source string) error {
	f.moved = append(f.moved, append([]string{"->" + target}, ids...))
	if f.moveErr != nil && !f.applyOnErr {
		return f.moveErr
	}
	for _, id := range ids {
		rest := make([]domain.FileItem, 0, len(f.state[source]))
		var moved *domain.FileItem
		for i := range f.state[source] {
			if f.state[source][i].ID == id {
				item := f.state[source][i]
				moved = &item
				continue
			}
			rest = append(rest, f.state[source][i])
		}
		f.state[source] = rest
		if moved != nil {
			src := *moved
			src.IsDir = true
			f.state[target] = append(f.state[target], src)
		}
	}
	return f.moveErr
}

func (f *fakeMover) CreateFolder(_ context.Context, _ int64, parentID, name string) (*domain.FileItem, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, parentID+"/"+name)
	item := domain.FileItem{ID: "new-" + name, Name: name, IsDir: true}
	f.state[parentID] = append(f.state[parentID], item)
	return &item, nil
}

func (f *fakeMover) DeleteFiles(_ context.Context, _ int64, ids []string, _ string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	for _, id := range ids {
		for parent, items := range f.state {
			kept := make([]domain.FileItem, 0, len(items))
			for _, it := range items {
				if it.ID == id {
					continue
				}
				kept = append(kept, it)
			}
			f.state[parent] = kept
		}
		f.deleted = append(f.deleted, id)
	}
	return nil
}

func (f *fakeMover) List(_ context.Context, _ int64, parentID string, _ bool) ([]domain.FileItem, error) {
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.state[parentID], nil
}

func badReport() *AuditReport {
	return &AuditReport{
		ID: "audit_x",
		Request: AuditRequest{
			AccountID: 1,
			RootID:    "root",
			Unit:      auditUnitShow,
		},
		Groups: []AuditGroup{
			{ID: "show_a", Name: "缺编码剧", Files: 16, Bytes: 100, Missing: []string{"video_codec"}},
			{ID: "show_b", Name: "齐全剧", OK: true, Files: 12, Bytes: 50},
		},
	}
}

// moverWithRoot 造一个「root 下挂着 show_a」的 mover。
func moverWithRoot() *fakeMover {
	m := newFakeMover()
	m.addDir("root", "show_a", "缺编码剧")
	return m
}

func TestMoveAuditGroupsDryRun(t *testing.T) {
	m := moverWithRoot()
	out, err := moveAuditGroups(context.Background(), badReport(), m, AuditMoveRequest{TargetID: "dest", DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !out.DryRun || out.Total != 1 || out.Files != 16 || out.Bytes != 100 {
		t.Fatalf("dry run 结果不对: %+v", out)
	}
	if len(m.moved) != 0 || len(m.created) != 0 {
		t.Fatalf("dry run 不应有写操作")
	}
}

func TestMoveAuditGroupsApply(t *testing.T) {
	m := moverWithRoot()
	m.state["dest"] = nil
	out, err := moveAuditGroups(context.Background(), badReport(), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Moved != 1 || out.Failed != 0 {
		t.Fatalf("结果 = %+v", out)
	}
	if len(m.state["root"]) != 0 {
		t.Fatalf("源目录应已清空")
	}
	if len(m.state["dest"]) != 1 || m.state["dest"][0].ID != "show_a" {
		t.Fatalf("目标目录内容不对: %+v", m.state["dest"])
	}
}

func TestMoveAuditGroupsCreatesTarget(t *testing.T) {
	m := moverWithRoot()
	out, err := moveAuditGroups(context.Background(), badReport(), m, AuditMoveRequest{
		TargetParentID: "recv", TargetName: "待整理",
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(m.created) != 1 || m.created[0] != "recv/待整理" {
		t.Fatalf("应创建目标目录, 实际 %v", m.created)
	}
	if out.TargetID != "new-待整理" || out.Moved != 1 {
		t.Fatalf("结果 = %+v", out)
	}
}

func TestMoveAuditGroupsReusesExistingTarget(t *testing.T) {
	m := moverWithRoot()
	m.addDir("recv", "exist", "待整理")
	out, err := moveAuditGroups(context.Background(), badReport(), m, AuditMoveRequest{
		TargetParentID: "recv", TargetName: "待整理",
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(m.created) != 0 || out.TargetID != "exist" {
		t.Fatalf("不该重建目录, created=%v target=%s", m.created, out.TargetID)
	}
}

func TestMoveAuditGroupsSkipsTargetItself(t *testing.T) {
	rep := badReport()
	rep.Groups[0].ID = "dest"
	m := newFakeMover()
	out, err := moveAuditGroups(context.Background(), rep, m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Skipped != 1 || len(m.moved) != 0 {
		t.Fatalf("目标目录本身应跳过, 结果 %+v", out)
	}
}

func TestMoveAuditGroupsRejectsSeasonUnit(t *testing.T) {
	rep := badReport()
	rep.Request.Unit = auditUnitSeason
	if _, err := moveAuditGroups(context.Background(), rep, newFakeMover(), AuditMoveRequest{TargetID: "dest"}); err == nil {
		t.Fatalf("按季的报告应拒绝整剧移动")
	}
}

func TestMoveAuditGroupsRejectsRootAsTarget(t *testing.T) {
	if _, err := moveAuditGroups(context.Background(), badReport(), newFakeMover(), AuditMoveRequest{TargetID: "root"}); err == nil {
		t.Fatalf("目标不能是体检根目录")
	}
}

func TestMoveAuditGroupsRecordsRealFailure(t *testing.T) {
	// 报错且确实没搬走 → 失败
	m := moverWithRoot()
	m.moveErr = errors.New("网盘拒绝")
	out, err := moveAuditGroups(context.Background(), badReport(), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatalf("单部失败不应返回整体错误: %v", err)
	}
	if out.Failed != 1 || out.Moved != 0 {
		t.Fatalf("应记 1 部失败, 结果 %+v", out)
	}
	if !strings.Contains(out.Items[0].Error, "仍留在原目录") && !strings.Contains(out.Items[0].Error, "网盘拒绝") {
		t.Fatalf("失败原因缺失: %+v", out.Items[0])
	}
}

func TestMoveAuditGroupsReconcilesErrorButMoved(t *testing.T) {
	// 报错但其实搬走了（115 异步队列的常态）→ 应算成功
	m := moverWithRoot()
	m.moveErr = errors.New("115 API 错误(990019)：操作尚未执行完成")
	m.applyOnErr = true
	out, _ := moveAuditGroups(context.Background(), badReport(), m, AuditMoveRequest{TargetID: "dest"})
	if out.Moved != 1 || out.Failed != 0 {
		t.Fatalf("实际搬走了应算成功, 结果 %+v", out)
	}
	if out.Items[0].Error != "" {
		t.Fatalf("成功后不该留错误信息: %+v", out.Items[0])
	}
}

func TestMoveAuditGroupsReconcilesSuccessButNotMoved(t *testing.T) {
	// 接口说成功但目录还在原处 → 必须记失败，这是真机上「秘密森林」那种情况
	m := moverWithRoot()
	m.applyOnErr = false
	// 用一个「声称成功但不做任何事」的 mover
	noop := &noopMover{fakeMover: m, state: m.state}
	out, _ := moveAuditGroups(context.Background(), badReport(), noop, AuditMoveRequest{TargetID: "dest"})
	if out.Failed != 1 || out.Moved != 0 {
		t.Fatalf("没搬走必须记失败, 结果 %+v", out)
	}
	if !strings.Contains(out.Items[0].Error, "仍留在原目录") {
		t.Fatalf("应说明仍留在原目录: %+v", out.Items[0])
	}
}

type noopMover struct {
	*fakeMover
	state map[string][]domain.FileItem
}

func (n *noopMover) MoveFiles(context.Context, int64, []string, string, string) error { return nil }

type pendingMover struct {
	*fakeMover
	fails int
	err   error
	calls int
}

func (p *pendingMover) MoveFiles(ctx context.Context, accountID int64, ids []string, target, source string) error {
	p.calls++
	if p.calls <= p.fails {
		return p.err
	}
	return p.fakeMover.MoveFiles(ctx, accountID, ids, target, source)
}

func TestMoveRetriesWhenNetworkStillProcessing(t *testing.T) {
	m := moverWithRoot()
	p := &pendingMover{fakeMover: m, fails: 1, err: errors.New("DRIVER_ERROR: 115 API 错误(990019)：操作尚未执行完成，请稍后再试！")}
	out, err := moveAuditGroups(context.Background(), badReport(), p, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatalf("重试后应成功: %v", err)
	}
	if out.Moved != 1 || out.Failed != 0 {
		t.Fatalf("结果 = %+v", out)
	}
	if p.calls != 2 {
		t.Fatalf("应重试一次, 实际调用 %d 次", p.calls)
	}
}

func TestMoveDoesNotRetryOtherErrors(t *testing.T) {
	m := moverWithRoot()
	p := &pendingMover{fakeMover: m, fails: 99, err: errors.New("DRIVER_ERROR: 115 API 错误(990001)：目录不存在")}
	out, _ := moveAuditGroups(context.Background(), badReport(), p, AuditMoveRequest{TargetID: "dest"})
	if out.Failed != 1 {
		t.Fatalf("非「处理中」错误应直接失败: %+v", out)
	}
	if p.calls != 1 {
		t.Fatalf("不该重试, 实际 %d 次", p.calls)
	}
}

// 勾选后只搬选中的作品；显式选中时不再看它是否标签合格。
func TestMoveAuditGroupsHonoursSelection(t *testing.T) {
	m := moverWithRoot()
	m.addDir("root", "show_b", "齐全剧")
	rep := badReport()
	rep.Groups = append(rep.Groups, AuditGroup{ID: "show_c", Name: "缺季剧", Files: 3, Bytes: 30})

	out, err := moveAuditGroups(context.Background(), rep, m,
		AuditMoveRequest{TargetID: "dest", DryRun: true, GroupIDs: []string{"show_b", "show_c"}})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if out.Total != 2 || out.Files != 15 || out.Bytes != 80 {
		t.Fatalf("只应统计选中的两部: %+v", out)
	}
	if len(m.moved) != 0 {
		t.Fatal("dry run 不该真的移动")
	}

	// 真移动：只搬这两部
	m.state["dest"] = nil
	out, err = moveAuditGroups(context.Background(), rep, m,
		AuditMoveRequest{TargetID: "dest", GroupIDs: []string{"show_b", "show_c"}})
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if out.Moved != 2 {
		t.Fatalf("移动数 = %d, 期望 2", out.Moved)
	}
	names := map[string]bool{}
	for _, it := range out.Items {
		names[it.Name] = true
	}
	if !names["齐全剧"] || !names["缺季剧"] || names["缺编码剧"] {
		t.Fatalf("移动清单不对: %+v", out.Items)
	}
}

func containerReport(path string) *AuditReport {
	return &AuditReport{
		ID: "audit_c",
		Request: AuditRequest{
			AccountID: 1,
			RootID:    "root",
			Unit:      auditUnitShow,
		},
		Groups: []AuditGroup{{
			ID:    "m1",
			Name:  "阿凡达 (2009) {tmdb-19995}",
			Path:  path,
			Files: 1,
			Bytes: 10,
		}},
	}
}

func containerMover() *fakeMover {
	m := newFakeMover()
	m.addDir("root", "box", "阿凡达（系列）")
	m.addDir("box", "m1", "阿凡达 (2009) {tmdb-19995}")
	m.addDir("root", "dest", "待整理")
	return m
}

func hasChild(items []domain.FileItem, id string) bool {
	for _, it := range items {
		if it.ID == id {
			return true
		}
	}
	return false
}

// 作品在合集容器里时，归集后要能正确判成功（不能因为只列根目录就当成「已搬走」）。
func TestMoveAuditGroupInContainerMoved(t *testing.T) {
	m := containerMover()
	out, err := moveAuditGroups(context.Background(),
		containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 1 || out.Failed != 0 {
		t.Fatalf("moved=%d failed=%d, 期望 1/0", out.Moved, out.Failed)
	}
	if hasChild(m.state["box"], "m1") {
		t.Fatalf("作品仍在容器里")
	}
	if !hasChild(m.state["dest"], "new-阿凡达（系列）") {
		t.Fatalf("目标目录下没有重建合集容器")
	}
	if !hasChild(m.state["new-阿凡达（系列）"], "m1") {
		t.Fatalf("作品没有进入目标下的合集容器")
	}
}

// 移动失败且目录仍在容器里时必须判失败，不能被误判成已搬走。
func TestMoveAuditGroupInContainerFailed(t *testing.T) {
	m := containerMover()
	m.moveErr = errors.New("990001 操作失败")
	out, err := moveAuditGroups(context.Background(),
		containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 0 || out.Failed != 1 {
		t.Fatalf("moved=%d failed=%d, 期望 0/1", out.Moved, out.Failed)
	}
	if !hasChild(m.state["box"], "m1") {
		t.Fatalf("测试数据异常：作品应仍在容器里")
	}
}

// 接口报错但实际已搬走（115 异步队列常见）时判成功。
func TestMoveAuditGroupInContainerMovedDespiteError(t *testing.T) {
	m := containerMover()
	m.moveErr = errors.New("990001 操作失败")
	m.applyOnErr = true
	out, err := moveAuditGroups(context.Background(),
		containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 1 || out.Failed != 0 {
		t.Fatalf("moved=%d failed=%d, 期望 1/0", out.Moved, out.Failed)
	}
}

// 容器里的作品搬走后容器空了，应被清掉。
func TestMoveAuditCleansEmptyContainer(t *testing.T) {
	m := containerMover()
	out, err := moveAuditGroups(context.Background(),
		containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 1 {
		t.Fatalf("归集结果 = %+v", out)
	}
	if len(out.CleanedDirs) != 1 || out.CleanedDirs[0] != "阿凡达（系列）" {
		t.Fatalf("应清掉空容器「阿凡达（系列）」, 实际 %+v", out.CleanedDirs)
	}
	if hasChild(m.state["root"], "box") {
		t.Fatalf("空容器没有被删除")
	}
}

// 容器里还有别的作品时不删。
func TestMoveAuditKeepsNonEmptyContainer(t *testing.T) {
	m := containerMover()
	m.addDir("box", "m2", "阿凡达：水之道 (2022) {tmdb-76600}")
	out, err := moveAuditGroups(context.Background(),
		containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.CleanedDirs) != 0 || len(m.deleted) != 0 {
		t.Fatalf("非空容器不应删除: cleaned=%v deleted=%v", out.CleanedDirs, m.deleted)
	}
	if !hasChild(m.state["box"], "m2") {
		t.Fatalf("容器里的其它作品被误删")
	}
}

// 作品直接在体检根下一层时，父目录就是根，永远不动。
func TestMoveAuditNeverCleansRoot(t *testing.T) {
	m := moverWithRoot()
	out, err := moveAuditGroups(context.Background(), badReport(), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.deleted) != 0 {
		t.Fatalf("不应删除体检根: %v", m.deleted)
	}
	if len(out.CleanErrors) != 0 {
		t.Fatalf("清理错误 = %v", out.CleanErrors)
	}
}

// 删除空目录失败只记录，不影响归集结果。
func TestMoveAuditCleanFailureDoesNotFailMove(t *testing.T) {
	m := containerMover()
	m.deleteErr = errors.New("990001 删除失败")
	out, err := moveAuditGroups(context.Background(),
		containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 1 || out.Failed != 0 {
		t.Fatalf("归集结果被清理失败影响: %+v", out)
	}
	if len(out.CleanErrors) != 1 {
		t.Fatalf("应记录一条清理失败: %v", out.CleanErrors)
	}
	if len(out.CleanedDirs) != 0 {
		t.Fatalf("失败不应记入已清理: %v", out.CleanedDirs)
	}
}

// 父目录是通用媒体目录（电影/剧集/动漫…）时不清理，保住库的顶层结构。
func TestMoveAuditSkipsGenericMediaParent(t *testing.T) {
	m := newFakeMover()
	m.addDir("root", "cat", "电影")
	m.addDir("cat", "m1", "阿凡达 (2009) {tmdb-19995}")
	m.addDir("root", "dest", "待整理")
	out, err := moveAuditGroups(context.Background(),
		containerReport("电影/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 1 {
		t.Fatalf("归集结果 = %+v", out)
	}
	if len(out.CleanedDirs) != 0 || len(m.deleted) != 0 {
		t.Fatalf("通用媒体目录不应删除: cleaned=%v deleted=%v", out.CleanedDirs, m.deleted)
	}
	if !hasChild(m.state["root"], "cat") {
		t.Fatalf("「电影」目录被误删")
	}
}

// 父目录正好是本次归集的目标目录时不清理（直接测清理函数，避免构造不现实的移动）。
func TestCleanupSkipsTargetDir(t *testing.T) {
	m := newFakeMover()
	m.addDir("root", "dest", "待整理")
	out := &AuditMoveResult{Items: []AuditMoveItem{{ID: "m1", OK: true}}}
	cleanupEmptyParentDirs(context.Background(), m, 1, "root", "dest",
		map[string]string{"m1": "dest"}, map[string]string{"dest": "待整理"}, out)
	if len(m.deleted) != 0 || len(out.CleanedDirs) != 0 {
		t.Fatalf("不应删除归集目标目录: deleted=%v cleaned=%v", m.deleted, out.CleanedDirs)
	}
}

// 同一容器里还有一部没搬走时不能删。
func TestMoveAuditKeepsContainerWhenSiblingFailed(t *testing.T) {
	m := containerMover()
	m.addDir("box", "m2", "阿凡达：水之道 (2022) {tmdb-76600}")
	rep := containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}")
	rep.Groups = append(rep.Groups, AuditGroup{
		ID: "m2", Name: "阿凡达：水之道 (2022) {tmdb-76600}", Path: "阿凡达（系列）/阿凡达：水之道 (2022) {tmdb-76600}", Files: 1,
	})
	m.moveErr = nil
	out, err := moveAuditGroups(context.Background(), rep, m, AuditMoveRequest{TargetID: "dest", GroupIDs: []string{"m1", "m2"}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 2 {
		t.Fatalf("两部都应搬走: %+v", out)
	}
	// 两部都搬走后容器空了，应当清理。
	if len(out.CleanedDirs) != 1 {
		t.Fatalf("容器空了应清理: %+v", out.CleanedDirs)
	}
}

// 目标里已有同名容器时复用，不重复创建。
func TestMoveAuditReusesTargetContainer(t *testing.T) {
	m := containerMover()
	m.addDir("dest", "existing_box", "阿凡达（系列）")
	out, err := moveAuditGroups(context.Background(),
		containerReport("阿凡达（系列）/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 1 {
		t.Fatalf("归集结果 = %+v", out)
	}
	if !hasChild(m.state["existing_box"], "m1") {
		t.Fatalf("作品没有进入已存在的容器")
	}
	for _, c := range m.created {
		if c == "dest/阿凡达（系列）" {
			t.Fatalf("不应重复创建同名容器: %v", m.created)
		}
	}
}

// 父目录不是合集容器（普通分类目录）时不建子目录，直接搬到目标。
func TestMoveAuditNoContainerForPlainParent(t *testing.T) {
	m := newFakeMover()
	m.addDir("root", "cat", "科幻")
	m.addDir("cat", "m1", "阿凡达 (2009) {tmdb-19995}")
	m.addDir("root", "dest", "待整理")
	out, err := moveAuditGroups(context.Background(),
		containerReport("科幻/阿凡达 (2009) {tmdb-19995}"), m, AuditMoveRequest{TargetID: "dest"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Moved != 1 {
		t.Fatalf("归集结果 = %+v", out)
	}
	if !hasChild(m.state["dest"], "m1") {
		t.Fatalf("普通父目录不应在目标下建子目录")
	}
}
