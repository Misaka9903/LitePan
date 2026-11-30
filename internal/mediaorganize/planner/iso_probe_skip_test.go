package planner

import (
	"context"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/rules"
)

// ISO 组不探测、照常生成动作，并在诊断里统计「ISO 跳过探测」的文件/作品数。
func TestPlanGroupCountsISOProbeSkip(t *testing.T) {
	p := New(context.Background(), nil, 1, TaskConfig{
		TargetDirectoryID: "root", TargetRootID: "target", ActionType: "rename",
	}, Settings{"mo_probe_enabled": "true"}, "task", nil, nil, nil, nil)
	prober := &flakyProber{tags: map[string]string{"screen_size": "1080p"}}
	p.prober = prober

	key := groupKey{mediaKind: "movie", dirID: "work", dirName: "八面埋伏", title: "八面埋伏"}
	items := []batchEntry{
		{
			item:        domain.FileItem{ID: "f1", Name: "八面埋伏 - Mindhunters (2004) [1080p H.264 DTS-HD MA 5.1].iso"},
			sourceDirID: "work",
			fileParsed:  rules.ParsedMedia{Title: "八面埋伏", Year: intPtr(2004)},
		},
		{
			item:        domain.FileItem{ID: "f2", Name: "八面埋伏 - Mindhunters (2004) [720p H.264].iso"},
			sourceDirID: "work",
			fileParsed:  rules.ParsedMedia{Title: "八面埋伏", Year: intPtr(2004)},
		},
	}
	match := tmdbMatchResult{tmdbID: "100", title: "八面埋伏", tmdbTitle: "八面埋伏", year: intPtr(2004)}
	if err := p.planGroupWithMatch(key, items, nil, &match, false); err != nil {
		t.Fatal(err)
	}
	if prober.calls != 0 {
		t.Fatalf("ISO 不应触发探测，实际 %d 次", prober.calls)
	}
	if p.isoProbeSkipFiles != 2 {
		t.Fatalf("应统计 2 个 ISO 文件，实际 %d", p.isoProbeSkipFiles)
	}
	plan := p.finalize()
	diag, ok := plan.Diagnostics["iso_not_probed"].(map[string]any)
	if !ok {
		t.Fatalf("诊断里缺少 iso_not_probed: %+v", plan.Diagnostics["iso_not_probed"])
	}
	if diag["files"] != 2 || diag["works"] != 1 {
		t.Fatalf("ISO 统计不符: %+v", diag)
	}
}

// 普通容器仍照常探测，不进 ISO 统计。
func TestPlanGroupDoesNotCountMKVAsISO(t *testing.T) {
	p := New(context.Background(), nil, 1, TaskConfig{
		TargetDirectoryID: "root", TargetRootID: "target", ActionType: "rename",
	}, Settings{"mo_probe_enabled": "true"}, "task", nil, nil, nil, nil)
	prober := &flakyProber{tags: map[string]string{"screen_size": "1080p"}}
	p.prober = prober

	key := groupKey{mediaKind: "movie", dirID: "work", dirName: "八面埋伏", title: "八面埋伏"}
	items := []batchEntry{
		{
			item:        domain.FileItem{ID: "f1", Name: "八面埋伏 - Mindhunters (2004) [1080p H.264].mkv"},
			sourceDirID: "work",
			fileParsed:  rules.ParsedMedia{Title: "八面埋伏", Year: intPtr(2004)},
		},
	}
	match := tmdbMatchResult{tmdbID: "100", title: "八面埋伏", tmdbTitle: "八面埋伏", year: intPtr(2004)}
	if err := p.planGroupWithMatch(key, items, nil, &match, false); err != nil {
		t.Fatal(err)
	}
	if prober.calls == 0 {
		t.Fatal("mkv 应照常探测")
	}
	if p.isoProbeSkipFiles != 0 {
		t.Fatalf("mkv 不应计入 ISO 统计，实际 %d", p.isoProbeSkipFiles)
	}
}
