package planner_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/classification"
	"litepan/internal/mediaorganize/planner"
)

// 综合场景：分类 + 合集容器 + 同片两版本 + ISO，一次验证今天的整理侧改动。
func TestFinalCombinedScenario(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root": {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":  {{ID: "d_box", Name: "阿凡达（系列）", IsDir: true}},
		"d_box": {
			{ID: "d_m1", Name: "阿凡达 (2009)", IsDir: true},
			{ID: "d_m2", Name: "阿凡达：水之道 (2022)", IsDir: true},
		},
		"d_m1": {
			{ID: "f1", Name: "阿凡达 (2009) [2160p H.265 TrueHD 7.1].mkv"},
			{ID: "f2", Name: "阿凡达 (2009) [2160p H.265 TrueHD 7.1]（导演剪辑版）.mkv"},
			{ID: "f3", Name: "阿凡达 (2009) [1080p H.264 DTS 5.1].iso"},
		},
		"d_m2": {{ID: "f4", Name: "阿凡达：水之道 (2022) [2160p H.265 TrueHD 7.1].mkv"}},
	}}
	tmdb := &mockTMDB{searchFn: func(q string, _ *int) []map[string]any {
		if strings.Contains(q, "水之道") {
			return []map[string]any{{"id": 76600, "title": "阿凡达：水之道", "release_date": "2022-12-14"}}
		}
		return []map[string]any{{"id": 19995, "title": "阿凡达", "release_date": "2009-12-10"}}
	}}
	p := planner.New(context.Background(), fs, 1, planner.TaskConfig{
		TargetDirectoryID: "src", TargetRootID: "trg", ActionType: "move",
		MediaType: "movie", UseTMDB: true, Recursive: true,
	}, planner.Settings{"mo_tmdb_api_key": "k"}, "t", tmdb, nil, nil, nil)
	p.SetClassificationEnhancer(finalClassificationStub{})
	plan, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}

	byID := map[string]string{}
	for _, a := range plan.Actions {
		if a.Kind == "ensure_dir" || strings.HasSuffix(a.Kind, "_dir") {
			byID[a.ID] = a.TargetName
		}
	}
	rel := 0
	names := map[string]bool{}
	for _, a := range plan.Actions {
		if a.Kind != "relocate" {
			continue
		}
		rel++
		names[a.TargetName] = true
		fmt.Printf("  %s → %s/%s\n", a.SourceName, a.TargetParentID, a.TargetName)
	}
	if rel != 4 {
		t.Fatalf("应有 4 个文件动作, 实际 %d", rel)
	}
	if len(names) != 4 {
		t.Fatalf("4 个文件目标名应互不相同: %v", names)
	}
	hasEdition, hasISO := false, false
	for n := range names {
		if strings.Contains(n, "（导演剪辑版）") {
			hasEdition = true
		}
		if strings.HasSuffix(n, ".iso") {
			hasISO = true
		}
	}
	if !hasEdition || !hasISO {
		t.Fatalf("版本标注/ISO 异常: %v", names)
	}
	// 扩展名必须完整（版本标注拼接时容易把点吃掉）
	for n := range names {
		if !strings.HasSuffix(n, ".mkv") && !strings.HasSuffix(n, ".iso") {
			t.Fatalf("扩展名不完整: %q", n)
		}
		if strings.Contains(n, "（导演剪辑版）mkv") {
			t.Fatalf("版本标注吃掉了扩展名的点: %q", n)
		}
	}
	if raw, ok := plan.Diagnostics["target_name_conflicts"]; ok {
		if list, _ := raw.([]map[string]any); len(list) > 0 {
			t.Fatalf("不应有同名冲突: %#v", list)
		}
	}
	// 容器层 + 分类层都要在
	for _, want := range []string{"电影", "科幻", "阿凡达（系列）", "阿凡达 (2009) {tmdb-19995}", "阿凡达：水之道 (2022) {tmdb-76600}"} {
		found := false
		for _, n := range byID {
			if n == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("缺少目录动作: %s", want)
		}
	}
}

type finalClassificationStub struct{}

func (finalClassificationStub) Available() bool { return true }
func (finalClassificationStub) Classify(context.Context, classification.Request) (classification.Decision, error) {
	return classification.Decision{Applied: true, Matched: true, Template: "genre", Category: "科幻",
		RelativeSegments: []string{"电影", "科幻"}}, nil
}
