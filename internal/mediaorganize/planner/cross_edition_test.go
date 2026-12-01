package planner_test

import (
	"context"
	"strings"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/planner"
)

// 交叉场景：合集容器里的同一部电影两个版本，容器层要保留、两份目标名要不同、不应报同名冲突。
func TestSeriesContainerWithTwoEditions(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root":  {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":   {{ID: "d_box", Name: "教父（系列）", IsDir: true}},
		"d_box": {{ID: "d_m3", Name: "教父3 (1990)", IsDir: true}},
		"d_m3": {
			{ID: "f1", Name: "教父3 (1990) [2160p H.265 TrueHD 5.1]（导演剪辑版）.mkv"},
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

	// 容器层要在
	foundBox := false
	for _, a := range plan.Actions {
		if a.Kind == "ensure_dir" && a.TargetName == "教父（系列）" {
			foundBox = true
		}
	}
	if !foundBox {
		t.Fatalf("缺少合集容器目录动作: %+v", plan.Actions)
	}

	// 两份目标名不同，且有一个带版本标注
	names := map[string]bool{}
	for _, a := range plan.Actions {
		if a.Kind == "relocate" {
			names[a.TargetName] = true
		}
	}
	if len(names) != 2 {
		t.Fatalf("两个版本应生成不同目标名: %v", names)
	}
	labeled := false
	for n := range names {
		if strings.Contains(n, "（导演剪辑版）") {
			labeled = true
		}
	}
	if !labeled {
		t.Fatalf("目标名缺少版本标注: %v", names)
	}

	// 不应报同名冲突
	if raw, ok := plan.Diagnostics["target_name_conflicts"]; ok {
		if list, _ := raw.([]map[string]any); len(list) > 0 {
			t.Fatalf("不应有同名冲突: %#v", list)
		}
	}
}
