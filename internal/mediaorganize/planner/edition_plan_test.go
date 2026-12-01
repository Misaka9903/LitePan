package planner_test

import (
	"context"
	"strings"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/planner"
)

// 同一部电影的两个版本（一个带版本标注）不能生成同名目标文件。
func TestEditionLabelKeepsVersionsApart(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root": {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":  {{ID: "d_m1", Name: "教父3 (1990)", IsDir: true}},
		"d_m1": {
			{ID: "f1", Name: "教父3 (1990) [2160p H.265 TrueHD 5.1]（柯达剪辑版）.mkv"},
			{ID: "f2", Name: "教父3 (1990) [2160p H.265 TrueHD 5.1].mkv"},
		},
	}}
	tmdb := &mockTMDB{searchFn: func(q string, _ *int) []map[string]any {
		return []map[string]any{{"id": 242, "title": "教父3", "release_date": "1990-12-25"}}
	}}
	p := planner.New(context.Background(), fs, 1, planner.TaskConfig{
		TargetDirectoryID: "src",
		TargetRootID:      "trg",
		ActionType:        "move",
		MediaType:         "movie",
		UseTMDB:           true,
		Recursive:         true,
	}, planner.Settings{"mo_tmdb_api_key": "k"}, "t", tmdb, nil, nil, nil)
	plan, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, a := range plan.Actions {
		if a.Kind != "relocate" || a.SourceID == "" {
			continue
		}
		names[a.TargetName] = true
	}
	if len(names) != 2 {
		t.Fatalf("两个版本应生成不同目标名, 实际 %v", names)
	}
	found := false
	for n := range names {
		if strings.Contains(n, "（柯达剪辑版）") {
			found = true
			if !strings.HasSuffix(n, ".mkv") {
				t.Fatalf("扩展名不完整: %q", n)
			}
		}
	}
	if !found {
		t.Fatalf("目标名里没有保留版本标注: %v", names)
	}
}

// 没有版本标注的普通电影，目标名不应多出括号。
func TestNoEditionLabelForPlainMovie(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root": {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":  {{ID: "d_m1", Name: "阿凡达 (2009)", IsDir: true}},
		"d_m1": {{ID: "f1", Name: "阿凡达 (2009) [2160p H.265 TrueHD 5.1].mkv"}},
	}}
	tmdb := &mockTMDB{searchFn: func(q string, _ *int) []map[string]any {
		return []map[string]any{{"id": 19995, "title": "阿凡达", "release_date": "2009-12-10"}}
	}}
	p := planner.New(context.Background(), fs, 1, planner.TaskConfig{
		TargetDirectoryID: "src", TargetRootID: "trg", ActionType: "move",
		MediaType: "movie", UseTMDB: true, Recursive: true,
	}, planner.Settings{"mo_tmdb_api_key": "k"}, "t", tmdb, nil, nil, nil)
	plan, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range plan.Actions {
		if a.Kind != "relocate" {
			continue
		}
		if strings.Contains(a.TargetName, "（") {
			t.Fatalf("普通电影不应带版本括号: %s", a.TargetName)
		}
	}
}

// 两个文件目标名相同时，计划阶段就要检出并给出建议（目标目录是本次新建的也要检出）。
func TestTargetNameConflictReportedInPlan(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root": {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":  {{ID: "d_m1", Name: "教父3 (1990)", IsDir: true}},
		"d_m1": {
			{ID: "f1", Name: "教父3 (1990) [2160p H.265 TrueHD 5.1].mkv"},
			{ID: "f2", Name: "教父3 (1990) [2160p H.265 TrueHD 5.1].mkv"},
		},
	}}
	tmdb := &mockTMDB{searchFn: func(q string, _ *int) []map[string]any {
		return []map[string]any{{"id": 242, "title": "教父3", "release_date": "1990-12-25"}}
	}}
	p := planner.New(context.Background(), fs, 1, planner.TaskConfig{
		TargetDirectoryID: "src", TargetRootID: "trg", ActionType: "move",
		MediaType: "movie", UseTMDB: true, Recursive: true,
	}, planner.Settings{"mo_tmdb_api_key": "k"}, "t", tmdb, nil, nil, nil)
	plan, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := plan.Diagnostics["target_name_conflicts"]
	if !ok {
		t.Fatalf("计划诊断里没有 target_name_conflicts: %#v", plan.Diagnostics)
	}
	list, _ := raw.([]map[string]any)
	if len(list) != 1 {
		t.Fatalf("冲突组数 = %d, 期望 1: %#v", len(list), raw)
	}
	if list[0]["target_name"] == "" || list[0]["kept"] == "" || list[0]["skipped"] == "" {
		t.Fatalf("冲突记录不完整: %#v", list[0])
	}
	var skippedAction *struct{ err string }
	skipped := 0
	for i := range plan.Actions {
		a := &plan.Actions[i]
		if a.Kind == "relocate" && a.Status == "skipped" {
			skipped++
			skippedAction = &struct{ err string }{a.Error}
		}
	}
	if skipped != 1 {
		t.Fatalf("应跳过 1 个文件, 实际 %d", skipped)
	}
	if !strings.Contains(skippedAction.err, "建议给其中一个加版本标注") {
		t.Fatalf("跳过原因缺少建议: %q", skippedAction.err)
	}
	// 前端靠这个标记在分组标题上显示「同名」角标。
	flagged := false
	for i := range plan.Actions {
		a := &plan.Actions[i]
		if v, _ := a.Metadata["target_name_conflict"].(bool); v {
			flagged = true
			if a.Metadata["conflict_with"] == nil {
				t.Fatalf("缺少 conflict_with: %#v", a.Metadata)
			}
		}
	}
	if !flagged {
		t.Fatalf("冲突动作没有 target_name_conflict 标记")
	}
}

// 超长文件名裁剪时，版本标注不能被丢掉（丢了两份版本会再次同名）。
func TestEditionLabelSurvivesFilenameTrim(t *testing.T) {
	longTitle := strings.Repeat("很长", 40) // 80 个汉字 = 240 字节
	fileName := longTitle + ".2009.2160p.H.265.10-bit.24fps.TrueHD 5.1（导演剪辑版）.mkv"
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root": {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":  {{ID: "d_m1", Name: longTitle + " (2009)", IsDir: true}},
		"d_m1": {{ID: "f1", Name: fileName}},
	}}
	tmdb := &mockTMDB{searchFn: func(q string, _ *int) []map[string]any {
		return []map[string]any{{"id": 999, "title": longTitle, "release_date": "2009-01-01"}}
	}}
	p := planner.New(context.Background(), fs, 1, planner.TaskConfig{
		TargetDirectoryID: "src", TargetRootID: "trg", ActionType: "move",
		MediaType: "movie", UseTMDB: true, Recursive: true,
	}, planner.Settings{"mo_tmdb_api_key": "k"}, "t", tmdb, nil, nil, nil)
	plan, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range plan.Actions {
		if a.Kind != "relocate" {
			continue
		}
		if !strings.Contains(a.TargetName, "（导演剪辑版）") {
			t.Fatalf("裁剪后版本标注被丢了: %s", a.TargetName)
		}
		return
	}
	t.Fatalf("没有生成文件移动动作")
}
