package executor_test

import (
	"context"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/mediaorganize/executor"
	"litepan/internal/mediaorganize/moplan"
)

// 预览里改名后（status 被清空）执行器必须真的把文件搬走并按新名字落地。
func TestEditedActionExecutesWithNewName(t *testing.T) {
	fs := &mockExecFS{dirs: map[string][]domain.FileItem{
		"src": {{ID: "f1", Name: "教父3 (1990) [2160p].mkv"}},
		"trg": {},
	}}
	plan := &moplan.Plan{TaskID: "t", Actions: []moplan.PlanAction{{
		ID:             "a1",
		Kind:           moplan.ActionKindRelocate,
		SourceID:       "f1",
		SourceName:     "教父3 (1990) [2160p].mkv",
		SourceParentID: "src",
		TargetParentID: "trg",
		TargetName:     "教父3 - The Godfather Part III.1990.2160p（普通版）.mkv",
		Status:         "",
		Metadata:       map[string]any{"edited": true},
	}}}
	ex := executor.New(context.Background(), fs, plan, 1, false, func(string) {}, nil)
	if _, err := ex.Apply(); err != nil {
		t.Fatal(err)
	}
	if len(fs.dirs["src"]) != 0 {
		t.Fatalf("源目录应空了: %+v", fs.dirs["src"])
	}
	if len(fs.dirs["trg"]) != 1 || fs.dirs["trg"][0].Name != "教父3 - The Godfather Part III.1990.2160p（普通版）.mkv" {
		t.Fatalf("目标目录内容异常: %+v", fs.dirs["trg"])
	}
}

// 没改名的同名冲突动作（status=skipped）执行器不应动它。
func TestSkippedConflictActionNotExecuted(t *testing.T) {
	fs := &mockExecFS{dirs: map[string][]domain.FileItem{
		"src": {{ID: "f1", Name: "a.mkv"}},
		"trg": {},
	}}
	plan := &moplan.Plan{TaskID: "t", Actions: []moplan.PlanAction{{
		ID:             "a1",
		Kind:           moplan.ActionKindRelocate,
		SourceID:       "f1",
		SourceName:     "a.mkv",
		SourceParentID: "src",
		TargetParentID: "trg",
		TargetName:     "a.2009.mkv",
		Status:         "skipped",
		Error:          "与「b」的目标名相同",
		Metadata:       map[string]any{"target_name_conflict": true},
	}}}
	ex := executor.New(context.Background(), fs, plan, 1, false, func(string) {}, nil)
	if _, err := ex.Apply(); err != nil {
		t.Fatal(err)
	}
	if len(fs.dirs["src"]) != 1 || len(fs.dirs["trg"]) != 0 {
		t.Fatalf("跳过的动作不应执行: src=%+v trg=%+v", fs.dirs["src"], fs.dirs["trg"])
	}
}
