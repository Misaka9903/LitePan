package automation

import (
	"context"

	"litepan/internal/domain"
	"litepan/internal/eventbus"
)

func (s *Service) onOrganizeCompleted(ctx context.Context, event eventbus.MediaOrganizeCompleted) {
	if s.rules == nil {
		return
	}
	rows, err := s.rules.List(ctx, false)
	if err != nil {
		s.log.Warn("读取整理完成触发列表失败", "err", err)
		return
	}
	for _, row := range rows {
		if matchesOrganizeCompleted(row, event) {
			s.enqueueRun(queuedRun{ruleID: row.ID, triggerSource: domain.AutomationTriggerOrganizeCompleted, organize: &event}, true)
		}
	}
}

func matchesOrganizeCompleted(rule *domain.AutomationRule, event eventbus.MediaOrganizeCompleted) bool {
	if event.TaskID == "" || rule == nil || rule.Status != domain.AutomationStatusRunning ||
		rule.TriggerType != domain.AutomationTriggerOrganizeCompleted {
		return false
	}
	params := parseOrganizeActionParams(decodeMap(rule.TriggerConfig))
	if params.taskID != event.TaskID {
		return false
	}
	// 「整理完成」触发允许部分失败：成功部分仍要驱动联动，
	// 失败/异常比例由规则里的 maxRiskPercent 约束（risk 公式本身已含 failed）。
	outcome := evaluateOrganizeAction(event.Summary, params.maxRiskPercent, true)
	stopped, _ := event.Summary["stopped"].(bool)
	return !stopped && outcome.riskPercent <= float64(outcome.maxRiskPercent)
}
