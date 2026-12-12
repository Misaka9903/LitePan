package automation

import (
	"encoding/json"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/eventbus"
)

func TestMatchesOrganizeCompletedPartialFailure(t *testing.T) {
	rule := &domain.AutomationRule{
		ID:            1,
		Status:        domain.AutomationStatusRunning,
		TriggerType:   domain.AutomationTriggerOrganizeCompleted,
		TriggerConfig: json.RawMessage(`{"task_id":"t1","max_risk_percent":30}`),
	}
	// 10 个动作 1 个失败 = 10% 风险，低于 30%：应放行（以前 failed==0 会直接拒绝）。
	if !matchesOrganizeCompleted(rule, eventbus.MediaOrganizeCompleted{TaskID: "t1", Summary: map[string]any{
		"total": 10, "failed": 1, "skipped": 0, "normal_skipped": 0, "stopped": false,
	}}) {
		t.Fatal("部分失败但风险 10% 应该放行")
	}
	// 1 个动作 1 个失败 = 100% 风险：超阈值。
	if matchesOrganizeCompleted(rule, eventbus.MediaOrganizeCompleted{TaskID: "t1", Summary: map[string]any{
		"total": 1, "failed": 1, "skipped": 0, "normal_skipped": 0, "stopped": false,
	}}) {
		t.Fatal("风险 100% 超阈值不应放行")
	}
	// 已停止：不触发。
	if matchesOrganizeCompleted(rule, eventbus.MediaOrganizeCompleted{TaskID: "t1", Summary: map[string]any{
		"total": 10, "failed": 0, "skipped": 0, "normal_skipped": 0, "stopped": true,
	}}) {
		t.Fatal("已停止不应放行")
	}
}
