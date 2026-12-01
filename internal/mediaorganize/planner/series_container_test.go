package planner_test

import (
	"context"
	"strings"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/classification"
	"litepan/internal/mediaorganize/moplan"
	"litepan/internal/mediaorganize/planner"
)

type seriesClassificationStub struct{}

func (seriesClassificationStub) Available() bool { return true }

func (seriesClassificationStub) Classify(context.Context, classification.Request) (classification.Decision, error) {
	return classification.Decision{
		Applied:          true,
		Matched:          true,
		Template:         "genre",
		Category:         "科幻",
		RelativeSegments: []string{"电影", "科幻"},
	}, nil
}

func seriesTestTMDB() *mockTMDB {
	return &mockTMDB{searchFn: func(query string, _ *int) []map[string]any {
		switch {
		case strings.Contains(query, "水之道"):
			return []map[string]any{{"id": 76600, "title": "阿凡达：水之道", "release_date": "2022-12-14"}}
		case strings.Contains(query, "阿凡达"):
			return []map[string]any{{"id": 19995, "title": "阿凡达", "release_date": "2009-12-10"}}
		}
		return nil
	}}
}

func buildSeriesPlan(t *testing.T, fs *mockFS, enhancer classification.Enhancer) *moplan.Plan {
	t.Helper()
	p := planner.New(context.Background(), fs, 1, planner.TaskConfig{
		TargetDirectoryID: "src",
		TargetRootID:      "trg",
		ActionType:        "move",
		MediaType:         "movie",
		UseTMDB:           true,
		Recursive:         true,
	}, planner.Settings{"mo_tmdb_api_key": "test-key"}, "task-series", seriesTestTMDB(), nil, nil, nil)
	if enhancer != nil {
		p.SetClassificationEnhancer(enhancer)
	}
	plan, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// parentName 解析动作的目标父目录：ref 指向 ensure_dir / move_and_rename_dir 时取该目录名。
func parentName(actions []moplan.PlanAction, action moplan.PlanAction) string {
	ref := strings.TrimPrefix(action.TargetParentID, "ref:")
	for i := range actions {
		if actions[i].ID == ref {
			return actions[i].TargetName
		}
	}
	return action.TargetParentID
}

func findDirAction(actions []moplan.PlanAction, name string) *moplan.PlanAction {
	for i := range actions {
		if actions[i].TargetName == name && actions[i].Kind != moplan.ActionKindRelocate {
			return &actions[i]
		}
	}
	return nil
}

func TestMoveKeepsSeriesContainerForWorkDir(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root":     {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":      {{ID: "d_series", Name: "阿凡达（系列）", IsDir: true}},
		"d_series": {{ID: "d_m1", Name: "阿凡达 (2009)", IsDir: true}},
		"d_m1":     {{ID: "f1", Name: "阿凡达.2009.1080p.BluRay.x264.DTS.mkv"}},
	}}
	plan := buildSeriesPlan(t, fs, nil)

	series := findDirAction(plan.Actions, "阿凡达（系列）")
	if series == nil {
		t.Fatalf("缺少合集容器目录动作: %+v", plan.Actions)
	}
	if series.TargetParentID != "trg" {
		t.Fatalf("合集容器应建在目标根下，实际父目录 = %q", series.TargetParentID)
	}
	work := findDirAction(plan.Actions, "阿凡达 (2009) {tmdb-19995}")
	if work == nil {
		t.Fatalf("缺少作品目录动作: %+v", plan.Actions)
	}
	if work.TargetParentID != "ref:"+series.ID {
		t.Fatalf("作品目录未挂到合集容器下: %q", work.TargetParentID)
	}
}

func TestMoveKeepsSeriesContainerForScatterFiles(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root":     {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":      {{ID: "d_series", Name: "阿凡达（系列）", IsDir: true}},
		"d_series": {{ID: "f1", Name: "阿凡达.2009.1080p.BluRay.mkv"}},
	}}
	plan := buildSeriesPlan(t, fs, nil)

	series := findDirAction(plan.Actions, "阿凡达（系列）")
	if series == nil || series.TargetParentID != "trg" {
		t.Fatalf("散落文件也应保留合集容器: %+v", plan.Actions)
	}
	work := findDirAction(plan.Actions, "阿凡达 (2009) {tmdb-19995}")
	if work == nil || work.TargetParentID != "ref:"+series.ID {
		t.Fatalf("散落文件的作品目录未挂到合集容器下: %+v", plan.Actions)
	}
	var relocated int
	for _, a := range plan.Actions {
		if a.Kind == moplan.ActionKindRelocate {
			if whole, _ := a.Metadata["whole_dir_optimization"].(bool); whole {
				continue
			}
			relocated++
			if parentName(plan.Actions, a) != "阿凡达 (2009) {tmdb-19995}" {
				t.Fatalf("文件目标父目录异常: %q", parentName(plan.Actions, a))
			}
		}
	}
	if relocated == 0 {
		t.Fatalf("没有生成文件移动动作")
	}
}

func TestMoveKeepsSeriesContainerUnderClassification(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root":     {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":      {{ID: "d_series", Name: "阿凡达（系列）", IsDir: true}},
		"d_series": {{ID: "d_m1", Name: "阿凡达 (2009)", IsDir: true}},
		"d_m1":     {{ID: "f1", Name: "阿凡达.2009.1080p.BluRay.x264.DTS.mkv"}},
	}}
	plan := buildSeriesPlan(t, fs, seriesClassificationStub{})

	movieDir := findDirAction(plan.Actions, "电影")
	genreDir := findDirAction(plan.Actions, "科幻")
	series := findDirAction(plan.Actions, "阿凡达（系列）")
	work := findDirAction(plan.Actions, "阿凡达 (2009) {tmdb-19995}")
	if movieDir == nil || genreDir == nil || series == nil || work == nil {
		t.Fatalf("分类链不完整: %+v", plan.Actions)
	}
	if genreDir.TargetParentID != "ref:"+movieDir.ID {
		t.Fatalf("分类段顺序异常")
	}
	if series.TargetParentID != "ref:"+genreDir.ID {
		t.Fatalf("合集容器应挂在分类目录下，实际 = %q", series.TargetParentID)
	}
	if work.TargetParentID != "ref:"+series.ID {
		t.Fatalf("作品目录未挂到合集容器下: %q", work.TargetParentID)
	}
}

// 容器里直接放文件（没有单部作品子目录）且开启分类时，落点应完整：
// 分类目录 → 容器 → 作品目录。
func TestMoveKeepsSeriesContainerForScatterUnderClassification(t *testing.T) {
	fs := &mockFS{dirs: map[string][]domain.FileItem{
		"root":     {{ID: "src", Name: "电影整理", IsDir: true}, {ID: "trg", Name: "整理完成电影", IsDir: true}},
		"src":      {{ID: "d_series", Name: "阿凡达（系列）", IsDir: true}},
		"d_series": {{ID: "f1", Name: "阿凡达.2009.1080p.BluRay.mkv"}},
	}}
	plan := buildSeriesPlan(t, fs, seriesClassificationStub{})

	genreDir := findDirAction(plan.Actions, "科幻")
	series := findDirAction(plan.Actions, "阿凡达（系列）")
	work := findDirAction(plan.Actions, "阿凡达 (2009) {tmdb-19995}")
	if genreDir == nil || series == nil || work == nil {
		t.Fatalf("分类链不完整: %+v", plan.Actions)
	}
	if series.TargetParentID != "ref:"+genreDir.ID {
		t.Fatalf("合集容器应挂在分类目录下，实际 = %q", series.TargetParentID)
	}
	if work.TargetParentID != "ref:"+series.ID {
		t.Fatalf("作品目录未挂到合集容器下: %q", work.TargetParentID)
	}
}
