package mediaorganize

import "testing"

func TestHasCompletedOrganizeChanges(t *testing.T) {
	cases := []struct {
		name    string
		actions []PlanAction
		want    bool
	}{
		{"失败但有成功改动", []PlanAction{
			{Kind: ActionKindRelocate, Status: "done", SourceName: "a.mkv", TargetName: "b.mkv"},
			{Kind: ActionKindRelocate, Status: "failed"},
		}, true},
		{"全部失败", []PlanAction{{Kind: ActionKindRelocate, Status: "failed"}}, false},
		{"全部跳过", []PlanAction{{Kind: ActionKindRelocate, Status: "skipped"}}, false},
		{"有未完成动作", []PlanAction{
			{Kind: ActionKindRelocate, Status: "done", SourceName: "a", TargetName: "b"},
			{Kind: ActionKindRelocate, Status: "pending"},
		}, false},
		{"改名无变化", []PlanAction{{Kind: ActionKindRelocate, Status: "done", SourceName: "a", TargetName: "a"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasCompletedOrganizeChanges(&Plan{Actions: tc.actions}); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
