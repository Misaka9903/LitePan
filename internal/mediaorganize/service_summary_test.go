package mediaorganize

import (
	"strings"
	"testing"
)

func TestSummaryCountsPendingAndUnidentifiedDiagnostics(t *testing.T) {
	plan := &Plan{Actions: []PlanAction{
		{Kind: ActionKindRelocate, SourceID: "pending", Status: "pending"},
		{Kind: ActionKindRelocate, SourceID: "rename", Status: "done", SourceParentID: "a", TargetParentID: "a"},
		{Kind: ActionKindRelocate, SourceID: "move", Status: "done", SourceParentID: "a", TargetParentID: "b"},
		{Kind: "mkdir", SourceID: "directory", Status: "done"},
	}, Skipped: []map[string]any{
		{"file_id": "pending", "reason": "未识别"},
		{"reason": "已整理"},
		{"reason": "未识别"},
	}}
	got := summarizePlan(plan, true)
	for key, want := range map[string]int{"total": 5, "renamed": 1, "moved": 1, "skipped": 2, "normal_skipped": 1, "abnormal_skipped": 1, "failed": 0, "pending": 1} {
		if got[key] != want {
			t.Fatalf("%s=%v，期望%d", key, got[key], want)
		}
	}
	// 口径自洽：总数 == 各分桶之和。
	sum := 0
	for _, key := range []string{"renamed", "moved", "skipped", "failed", "pending"} {
		sum += got[key].(int)
	}
	if got["total"] != sum {
		t.Fatalf("total=%v 与分桶之和 %d 不一致", got["total"], sum)
	}
	if got["stopped"] != true {
		t.Fatal("中止标记丢失")
	}
}

func TestSummaryDeduplicatesConflictDiagnostics(t *testing.T) {
	p := &Plan{Actions: []PlanAction{
		{Kind: ActionKindRelocate, SourceID: "1", Status: "skipped", Error: "目标已存在同名（未开启覆盖）"},
		{Kind: ActionKindRelocate, SourceID: "2", Status: "done"},
	}, Skipped: []map[string]any{
		{"file_id": "1", "reason": "目标已存在同名（未开启覆盖）"},
		{"file_id": "3", "reason": "已整理"},
		{"file_id": "3", "reason": "已整理"},
	}}
	got := summarizePlan(p, false)
	for k, want := range map[string]int{"total": 3, "skipped": 2, "normal_skipped": 2, "abnormal_skipped": 0, "failed": 0} {
		if got[k] != want {
			t.Fatalf("%s=%v，期望%d", k, got[k], want)
		}
	}
}

func TestSkipClassification(t *testing.T) {
	for _, tc := range []struct {
		reason string
		normal bool
	}{
		{"已整理", true}, {"已是目标名", true}, {"已并入「作品」", true},
		{"已合并到「作品」；源目录内文件将自动搬入该目录", true},
		{"已合并到「作品」（同一部作品，文件已自动并入，空目录将清理）", true},
		{"作品已在「作品」整理，文件已自动并入", true},
		{"无法识别", false}, {"未匹配 TMDB", false}, {"无法识别集数", false},
		{"目标已存在同名（未开启覆盖）", true}, {"执行期间目标已存在同名", true},
		{"目录非空（2 项）", true},
		{"另一项也将生成同名「已整理.mkv」", false},
		{"与「A（导演剪辑版）.mkv」的目标名相同（A.2009.导演剪辑版.mkv），执行时只保留一个；建议给其中一个加版本标注后重新生成计划", false},
	} {
		if got := isNormalSkip(tc.reason, ""); got != tc.normal {
			t.Errorf("%s=%v", tc.reason, got)
		}
	}
}

func TestSummaryPolicySkipsKeepRealConflictsAndFailures(t *testing.T) {
	plan := &Plan{Actions: []PlanAction{
		{Kind: ActionKindRelocate, SourceID: "1", Status: "skipped", Error: "目标已存在同名（未开启覆盖）"},
		{Kind: ActionKindRelocate, SourceID: "2", Status: "skipped", Error: "执行期间目标已存在同名"},
		{Kind: ActionKindRelocate, SourceID: "3", Status: "skipped", Error: "另一项也将生成同名「剧集.S01E01.mkv」"},
		{Kind: ActionKindRelocate, SourceID: "4", Status: "failed", Error: "覆盖冲突文件失败: 权限不足"},
	}}
	got := summarizePlan(plan, false)
	for key, want := range map[string]int{"total": 4, "skipped": 3, "normal_skipped": 2, "abnormal_skipped": 1, "failed": 1} {
		if got[key] != want {
			t.Fatalf("%s=%v，期望%d", key, got[key], want)
		}
	}
}

func TestSummaryTreatsNewExecutorSkipsAsNormal(t *testing.T) {
	plan := &Plan{Actions: []PlanAction{
		{Kind: ActionKindRelocate, SourceID: "1", Status: "skipped", Error: "目标已存在同名目录"},
		{Kind: ActionKindRelocate, SourceID: "2", Status: "skipped", Error: "执行期间覆盖目标已变化"},
		{Kind: ActionKindRelocate, SourceID: "3", Status: "skipped", Error: "目标同名项是本次整理的源文件"},
	}}
	got := summarizePlan(plan, false)
	if got["normal_skipped"] != 3 || got["abnormal_skipped"] != 0 {
		t.Fatalf("normal=%v abnormal=%v", got["normal_skipped"], got["abnormal_skipped"])
	}
}

func TestSummaryNormalMergeAndFailedAction(t *testing.T) {
	p := &Plan{Actions: []PlanAction{{Kind: ActionKindRelocate, SourceID: "1", Status: "failed", Error: "移动失败"}}, Skipped: []map[string]any{
		{"file_id": "1", "reason": "已整理"},
		{"file_id": "2", "reason": "已合并到「作品」；源目录内文件将自动搬入该目录"},
	}}
	got := summarizePlan(p, false)
	if got["total"] != 2 || got["failed"] != 1 || got["normal_skipped"] != 1 || got["abnormal_skipped"] != 0 {
		t.Fatal(got)
	}
}

func TestSummaryCarriesISONotProbed(t *testing.T) {
	plan := &Plan{Actions: []PlanAction{
		{Kind: ActionKindRelocate, SourceID: "1", SourceName: "八面埋伏 (2004) 1080p.iso", Status: "done", Metadata: map[string]any{"group_uid": "g1"}},
		{Kind: ActionKindRelocate, SourceID: "2", SourceName: "滑铁卢战役 (1970) 1080p.ISO", Status: "done", Metadata: map[string]any{"group_uid": "g2"}},
		{Kind: ActionKindRelocate, SourceID: "3", SourceName: "低俗小说 (1994) 2160p.mkv", Status: "done", Metadata: map[string]any{"group_uid": "g3"}},
	}}
	got := summarizePlan(plan, false)
	if got["iso_not_probed_files"] != 2 || got["iso_not_probed_works"] != 2 {
		t.Fatalf("ISO 统计错误: %v/%v", got["iso_not_probed_files"], got["iso_not_probed_works"])
	}
	if line := formatSummaryZh(got); !strings.Contains(line, "ISO 跳过探测 2 个文件 / 2 部作品") {
		t.Fatalf("日志缺 ISO 提示: %s", line)
	}

	// 同一部作品的多个 ISO 只算一部作品。
	plan.Actions = []PlanAction{
		{Kind: ActionKindRelocate, SourceID: "1", SourceName: "八面埋伏 (2004) 1080p.iso", Status: "done", Metadata: map[string]any{"group_uid": "g1"}},
		{Kind: ActionKindRelocate, SourceID: "4", SourceName: "八面埋伏 (2004) 720p.iso", Status: "done", Metadata: map[string]any{"group_uid": "g1"}},
	}
	got = summarizePlan(plan, false)
	if got["iso_not_probed_files"] != 2 || got["iso_not_probed_works"] != 1 {
		t.Fatalf("同作品合并错误: %v/%v", got["iso_not_probed_files"], got["iso_not_probed_works"])
	}

	// 用户在预览里删掉动作后，数字应跟着实际动作走，不再受诊断快照影响。
	plan.Actions = plan.Actions[:1]
	plan.Diagnostics = map[string]any{"iso_not_probed": map[string]any{"files": 9, "works": 9}}
	got = summarizePlan(plan, false)
	if got["iso_not_probed_files"] != 1 || got["iso_not_probed_works"] != 1 {
		t.Fatalf("应按实际动作统计: %v/%v", got["iso_not_probed_files"], got["iso_not_probed_works"])
	}
}
