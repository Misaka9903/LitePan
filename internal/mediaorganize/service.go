package mediaorganize

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"litepan/internal/domain"
	"litepan/internal/driver"
	"litepan/internal/eventbus"
	"litepan/internal/file"
	"litepan/internal/mediaorganize/classification"
	"litepan/internal/mediaorganize/moplan"
	"litepan/internal/mediaorganize/planner"
	"litepan/internal/mediaorganize/rules"
	"litepan/internal/mediaorganize/tmdb"
	"litepan/internal/mediaprobe"
	"litepan/internal/settings"
)

const logLimit = 800

var ErrTaskAborted = errors.New("media organize task aborted")

type LogEntry struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}

type Service struct {
	repo     domain.MediaOrganizeTaskRepository
	files    *file.Service
	settings *settings.Service
	dataDir  string
	log      *slog.Logger
	bus      *eventbus.Bus

	planner        PlannerBuilder
	executor       ExecutorApplier
	classification classification.RootDirectoryProvider
	prober         planner.MediaProber

	mu              sync.Mutex
	quickTasks      map[string]*quickTask
	taskLogs        map[string][]LogEntry
	taskProgress    map[string]map[string]any
	running         map[string]struct{}
	stopRequests    map[string]struct{}
	runningAccounts map[string]int64
	// pendingDelete 记录运行期间被请求删除的任务。
	pendingDelete map[string]struct{}
	// auditReports / auditOrder 保存进程内的信息体检报告（有 TTL 与条数上限）。
	auditReports map[string]*AuditReport
	auditOrder   []string

	// auditJobs 保存异步体检的进度与日志（进程内）；auditRunning 记录每个账号正在跑的体检。
	auditJobs    map[string]*AuditJob
	auditRunning map[string]string

	// tmdbCache 缓存完整性比对用到的 TMDB 结果（剧/季/合集），避免重复体检重复请求。
	tmdbMu    sync.Mutex
	tmdbCache map[string]tmdbCacheEntry
}

type ServiceOptions struct {
	Repo           domain.MediaOrganizeTaskRepository
	Files          *file.Service
	Settings       *settings.Service
	DataDir        string
	Log            *slog.Logger
	Bus            *eventbus.Bus
	Planner        PlannerBuilder
	Executor       ExecutorApplier
	Classification classification.RootDirectoryProvider
	Prober         planner.MediaProber
}

func NewService(opts ServiceOptions) *Service {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	p := opts.Planner
	if p == nil {
		p = StubPlanner{}
	}
	e := opts.Executor
	if e == nil {
		e = StubExecutor{}
	}
	return &Service{
		repo:            opts.Repo,
		files:           opts.Files,
		settings:        opts.Settings,
		dataDir:         opts.DataDir,
		log:             log,
		bus:             opts.Bus,
		planner:         p,
		executor:        e,
		classification:  opts.Classification,
		prober:          opts.Prober,
		quickTasks:      make(map[string]*quickTask),
		taskLogs:        make(map[string][]LogEntry),
		taskProgress:    make(map[string]map[string]any),
		running:         make(map[string]struct{}),
		stopRequests:    make(map[string]struct{}),
		runningAccounts: make(map[string]int64),
		pendingDelete:   make(map[string]struct{}),
	}
}

func (s *Service) ListTasks(ctx context.Context) ([]*domain.MediaOrganizeTask, error) {
	if s.repo == nil {
		return nil, domain.Errorf(domain.CodeInternal, "媒体整理仓储未就绪")
	}
	return s.repo.List(ctx)
}

func (s *Service) GetTask(ctx context.Context, id string) (*domain.MediaOrganizeTask, error) {
	if isQuickTaskID(id) {
		return s.getQuickTask(id)
	}
	return s.GetSavedTask(ctx, id)
}

func (s *Service) GetSavedTask(ctx context.Context, id string) (*domain.MediaOrganizeTask, error) {
	if s.repo == nil {
		return nil, domain.Errorf(domain.CodeInternal, "媒体整理仓储未就绪")
	}
	return s.repo.Get(ctx, id)
}

func (s *Service) CreateTask(ctx context.Context, task *domain.MediaOrganizeTask) (*domain.MediaOrganizeTask, error) {
	if s.repo == nil {
		return nil, domain.Errorf(domain.CodeInternal, "媒体整理仓储未就绪")
	}
	if err := s.validateTaskForSave(task); err != nil {
		return nil, err
	}
	if task.Status == "" {
		task.Status = domain.MediaOrganizeStatusIdle
	}
	if err := s.repo.Create(ctx, task); err != nil {
		return nil, err
	}
	return s.repo.Get(ctx, task.ID)
}

func (s *Service) UpdateTask(ctx context.Context, task *domain.MediaOrganizeTask) error {
	if task != nil && isQuickTaskID(task.ID) {
		return domain.Errorf(domain.CodeValidation, "一次性整理的配置不能修改")
	}
	if s.repo == nil {
		return domain.Errorf(domain.CodeInternal, "媒体整理仓储未就绪")
	}
	if err := s.validateTaskForSave(task); err != nil {
		return err
	}
	if err := s.repo.Update(ctx, task); err != nil {
		return err
	}
	return s.deletePlanFile(task.ID)
}

func (s *Service) validateTaskForSave(task *domain.MediaOrganizeTask) error {
	if task == nil {
		return domain.Errorf(domain.CodeValidation, "无效媒体整理任务")
	}
	if strings.TrimSpace(task.TaskName) == "" {
		return domain.Errorf(domain.CodeValidation, "任务名称不能为空")
	}
	cfg, err := s.loadTaskConfig(task)
	if err != nil {
		return err
	}
	accountID, err := s.resolveAccountID(task, cfg)
	if err != nil || accountID <= 0 {
		return domain.Errorf(domain.CodeValidation, "请选择网盘账号")
	}
	return validateTaskActionConfig(cfg)
}

func validateTaskActionConfig(cfg map[string]any) error {
	actionType := strings.ToLower(strings.TrimSpace(stringFromAny(cfg["action_type"])))
	if actionType == "" {
		actionType = "move"
	}
	if actionType == "move" && strings.TrimSpace(stringFromAny(cfg["target_root"])) == "" {
		return domain.Errorf(domain.CodeValidation, "move 模式下目标根目录不能为空")
	}
	if actionType == "rename" && strings.TrimSpace(stringFromAny(cfg["rename_marker"])) == "" {
		return domain.Errorf(domain.CodeValidation, "原地重命名必须设置标识：tmdb / 自定义 / off（不写入文件名，靠规范结构判断跳过）")
	}
	return nil
}

func (s *Service) DeleteTask(ctx context.Context, id string) (stopping bool, err error) {
	if isQuickTaskID(id) {
		return false, s.deleteQuickTask(id)
	}
	task, err := s.GetTask(ctx, id)
	if err != nil {
		return false, err
	}
	if s.IsRunning(id) {
		// 先请求停止、再在同一把锁内登记待删除；顺序反了协程收不到停止请求，登记不原子会丢删除请求。
		s.RequestStop(id)
		if s.deferDeleteIfRunning(id) {
			task.Status = domain.MediaOrganizeStatusStopping
			if uerr := s.repo.Update(ctx, task); uerr != nil {
				s.log.Warn("标记整理任务停止中失败", "task_id", id, "err", uerr)
			}
			return true, nil
		}
	}
	// 无执行协程（含状态残留）：直接删除。
	s.discardStop(id)
	if err := s.repo.Delete(ctx, id); err != nil {
		return false, err
	}
	_ = s.deletePlanFile(id)
	s.clearLogs(id)
	return false, nil
}

// deferDeleteIfRunning 在同一把锁内判断存活并登记待删除，避免竞态丢失删除请求。
func (s *Service) deferDeleteIfRunning(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[taskID]; !ok {
		return false
	}
	if s.pendingDelete == nil {
		s.pendingDelete = make(map[string]struct{})
	}
	s.pendingDelete[taskID] = struct{}{}
	return true
}

// finalizePendingDelete 在协程退出后清理待删除的任务数据；重复调用是安全的空操作。
func (s *Service) finalizePendingDelete(taskID string) bool {
	s.mu.Lock()
	_, ok := s.pendingDelete[taskID]
	delete(s.pendingDelete, taskID)
	s.mu.Unlock()
	if !ok {
		return false
	}
	s.discardStop(taskID)
	_ = s.deletePlanFile(taskID)
	s.clearLogs(taskID)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.repo.Delete(ctx, taskID); err != nil {
		s.log.Warn("整理任务停止后删除失败", "task_id", taskID, "err", err)
		return true
	}
	s.log.Info("整理任务已停止并删除", "task_id", taskID)
	return true
}

func (s *Service) PlanTask(ctx context.Context, taskID string) (map[string]any, error) {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !s.beginRun(taskID, 0) {
		return nil, domain.Errorf(domain.CodeValidation, "任务正在执行中")
	}
	defer s.finishRun(taskID)

	s.discardStop(taskID)
	s.clearLogs(taskID)
	s.resetProgress(taskID)
	s.appendLog(taskID, "[MediaOrganize] 生成计划开始")

	settingsDict := SettingsDict(s.settings)
	ctx = s.withAPIDelay(ctx)

	task.Status = domain.MediaOrganizeStatusPlanning
	_ = s.updateRunTask(ctx, task)

	var plan *Plan
	defer func() {
		task.Status = domain.MediaOrganizeStatusIdle
		_ = s.updateRunTask(context.Background(), task)
	}()

	plan, err = s.buildPlan(ctx, taskID, task, settingsDict)
	if err != nil {
		return nil, err
	}
	if err := s.savePlan(taskID, plan); err != nil {
		return nil, err
	}
	s.appendLog(taskID, fmt.Sprintf("[MediaOrganize] 计划生成完成: %d 个动作, 跳过 %d 个", len(plan.Actions), len(plan.Skipped)))
	s.updateProgress(taskID, map[string]any{
		"stage":      "done",
		"actions":    len(plan.Actions),
		"skipped":    len(plan.Skipped),
		"updated_at": time.Now().Format("15:04:05"),
	})
	return map[string]any{
		"plan": plan,
		"summary": map[string]any{
			"actions": len(plan.Actions),
			"skipped": len(plan.Skipped),
		},
	}, nil
}

func (s *Service) ApplyTask(ctx context.Context, taskID string) (map[string]any, error) {
	task, cfg, accountID, err := s.prepareRun(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !s.beginRun(taskID, accountID) {
		return nil, domain.Errorf(domain.CodeValidation, "任务正在执行中或已过期")
	}
	plan, err := s.loadPlan(taskID)
	if err != nil || plan == nil {
		s.finishRun(taskID)
		if err != nil {
			return nil, err
		}
		return nil, domain.Errorf(domain.CodeValidation, "当前没有可执行的计划，请先生成计划")
	}

	s.discardStop(taskID)
	s.appendLog(taskID, "[MediaOrganize] 开始执行计划")
	s.launchRunner(taskID, !isQuickTaskID(taskID), func(runCtx context.Context) map[string]any {
		return s.applyPlanRunner(runCtx, taskID, plan, task, cfg, accountID)
	})
	return map[string]any{"task_id": taskID, "submitted": true}, nil
}

// withAPIDelay 按全局 API 间隔设置给上下文叠加请求延迟。
func (s *Service) withAPIDelay(ctx context.Context) context.Context {
	settingsDict := SettingsDict(s.settings)
	delayMS := intFromAny(settingsDict["api_request_interval_ms"], 300)
	return driver.WithExtraAPIDelay(ctx, delayMS)
}

func (s *Service) RunTask(ctx context.Context, taskID string) (map[string]any, error) {
	return s.runTask(ctx, taskID, true)
}

func (s *Service) RunTaskForAutomation(ctx context.Context, taskID string) (map[string]any, error) {
	return s.runTask(ctx, taskID, false)
}

func (s *Service) runTask(ctx context.Context, taskID string, notifyOnComplete bool) (map[string]any, error) {
	if isQuickTaskID(taskID) {
		return nil, domain.Errorf(domain.CodeValidation, "请先预览一次性整理的计划")
	}
	task, cfg, accountID, err := s.prepareRun(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !s.beginRun(taskID, accountID) {
		return nil, domain.Errorf(domain.CodeValidation, "任务正在执行中")
	}

	s.discardStop(taskID)
	s.clearLogs(taskID)
	s.appendLog(taskID, "[MediaOrganize] 任务已提交，开始生成计划")
	s.log.Info("整理任务开始执行", "task_id", taskID, "task_name", task.TaskName, "account_id", accountID)
	s.launchRunner(taskID, notifyOnComplete, func(runCtx context.Context) map[string]any {
		settingsDict := SettingsDict(s.settings)
		runCtx = s.withAPIDelay(runCtx)

		task.Status = domain.MediaOrganizeStatusPlanning
		_ = s.repo.Update(runCtx, task)
		plan, buildErr := s.buildPlan(runCtx, taskID, task, settingsDict)
		if buildErr != nil {
			if errors.Is(buildErr, ErrTaskAborted) {
				s.appendLog(taskID, "[MediaOrganize] 任务已停止")
			} else {
				s.appendLog(taskID, fmt.Sprintf("[MediaOrganize] 任务异常: %v", buildErr))
			}
			task.Status = domain.MediaOrganizeStatusIdle
			task.LastRunAt = time.Now()
			_ = s.repo.Update(runCtx, task)
			return nil
		}
		if err := s.savePlan(taskID, plan); err != nil {
			s.appendLog(taskID, fmt.Sprintf("[MediaOrganize] 任务异常: %v", err))
			task.Status = domain.MediaOrganizeStatusIdle
			task.LastRunAt = time.Now()
			_ = s.repo.Update(runCtx, task)
			return nil
		}
		s.appendLog(taskID, fmt.Sprintf("[MediaOrganize] 计划已生成: %d 个动作, 跳过 %d 个", len(plan.Actions), len(plan.Skipped)))
		return s.applyPlanRunner(runCtx, taskID, plan, task, cfg, accountID)
	})
	return map[string]any{"task_id": taskID, "submitted": true}, nil
}

func (s *Service) prepareRun(ctx context.Context, taskID string) (*domain.MediaOrganizeTask, map[string]any, int64, error) {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, 0, err
	}
	if s.IsRunning(taskID) {
		return nil, nil, 0, domain.Errorf(domain.CodeValidation, "任务正在执行中")
	}
	cfg, err := s.loadTaskConfig(task)
	if err != nil {
		return nil, nil, 0, err
	}
	accountID, err := s.resolveAccountID(task, cfg)
	if err != nil {
		return nil, nil, 0, err
	}
	return task, cfg, accountID, nil
}

func (s *Service) GetPlan(taskID string) (*Plan, error) {
	return s.loadPlan(taskID)
}

func (s *Service) DeletePlan(taskID string) error {
	release, err := s.claimQuickPlanEdit(taskID)
	if err != nil {
		return err
	}
	defer release()
	return s.deletePlanFile(taskID)
}

func (s *Service) UpdatePlanAction(taskID, actionID, targetName string) (map[string]any, error) {
	release, err := s.claimQuickPlanEdit(taskID)
	if err != nil {
		return nil, err
	}
	defer release()
	plan, err := s.loadPlan(taskID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, domain.Errorf(domain.CodeValidation, "当前没有可编辑的计划")
	}
	targetName = strings.TrimSpace(targetName)
	if targetName == "" {
		return nil, domain.Errorf(domain.CodeValidation, "目标名不能为空")
	}
	if rules.SanitizeFilename(targetName) != targetName {
		return nil, domain.Errorf(domain.CodeValidation, "目标名包含非法字符")
	}
	var target *PlanAction
	for i := range plan.Actions {
		if plan.Actions[i].ID == actionID {
			target = &plan.Actions[i]
			break
		}
	}
	if target == nil {
		return nil, domain.Errorf(domain.CodeValidation, "找不到对应的动作")
	}
	if target.Kind != ActionKindRelocate {
		return nil, domain.Errorf(domain.CodeValidation, "仅支持编辑整理动作")
	}
	if target.Status == "done" || target.Status == "failed" {
		return nil, domain.Errorf(domain.CodeValidation, "此动作已执行，无法编辑")
	}
	if targetName == target.TargetName {
		return map[string]any{"action": target, "changed": false}, nil
	}
	target.TargetName = targetName
	target.Reason = target.Reason + " | 手动调整"
	if target.Metadata == nil {
		target.Metadata = map[string]any{}
	}
	target.Metadata["edited"] = true
	// 手动改名后重新参与执行：清掉计划阶段给出的跳过状态
	// （目标同名冲突、目标已存在同名等），否则改了名字也照样被跳过。
	target.Status = ""
	target.Error = ""
	delete(target.Metadata, "target_name_conflict")
	delete(target.Metadata, "conflict_with")
	if len(plan.Skipped) > 0 && target.SourceID != "" {
		kept := plan.Skipped[:0]
		for _, item := range plan.Skipped {
			if stringFromAny(item["file_id"]) == target.SourceID {
				continue
			}
			kept = append(kept, item)
		}
		plan.Skipped = kept
	}
	if err := s.savePlan(taskID, plan); err != nil {
		return nil, err
	}
	return map[string]any{"action": target, "changed": true}, nil
}

func (s *Service) DeletePlanAction(taskID, actionID string) (map[string]any, error) {
	release, err := s.claimQuickPlanEdit(taskID)
	if err != nil {
		return nil, err
	}
	defer release()
	plan, err := s.loadPlan(taskID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, domain.Errorf(domain.CodeValidation, "当前没有可编辑的计划")
	}
	var target *PlanAction
	for i := range plan.Actions {
		if plan.Actions[i].ID == actionID {
			target = &plan.Actions[i]
			break
		}
	}
	if target == nil {
		return nil, domain.Errorf(domain.CodeValidation, "找不到对应的动作")
	}
	if target.Kind != ActionKindRelocate {
		return nil, domain.Errorf(domain.CodeValidation, "仅支持删除整理动作（保留依赖结构）")
	}
	if target.Status == "done" {
		return nil, domain.Errorf(domain.CodeValidation, "此动作已执行，无法删除")
	}
	filtered := make([]PlanAction, 0, len(plan.Actions))
	for _, action := range plan.Actions {
		if action.ID != actionID {
			filtered = append(filtered, action)
		}
	}
	plan.Actions = filtered
	// 动作删了，它对应的「已跳过」记录也不该再留着。
	if target.SourceID != "" {
		plan.Skipped = dropSkippedBySourceIDs(plan.Skipped, map[string]struct{}{target.SourceID: {}})
	}
	if err := s.savePlan(taskID, plan); err != nil {
		return nil, err
	}
	return map[string]any{"removed": actionID}, nil
}

func (s *Service) DeletePlanActions(taskID string, actionIDs []string) (map[string]any, error) {
	release, err := s.claimQuickPlanEdit(taskID)
	if err != nil {
		return nil, err
	}
	defer release()
	plan, err := s.loadPlan(taskID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, domain.Errorf(domain.CodeValidation, "当前没有可编辑的计划")
	}
	wanted := make(map[string]struct{}, len(actionIDs))
	for _, id := range actionIDs {
		if id != "" {
			wanted[id] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return map[string]any{"removed": []string{}, "skipped": []string{}}, nil
	}
	removed := make([]string, 0, len(wanted))
	removedSet := make(map[string]struct{}, len(wanted))
	removedSources := make(map[string]struct{}, len(wanted))
	filtered := make([]PlanAction, 0, len(plan.Actions))
	for _, action := range plan.Actions {
		_, selected := wanted[action.ID]
		if selected && action.Kind == ActionKindRelocate && action.Status != "done" {
			removed = append(removed, action.ID)
			removedSet[action.ID] = struct{}{}
			if action.SourceID != "" {
				removedSources[action.SourceID] = struct{}{}
			}
			continue
		}
		filtered = append(filtered, action)
	}
	skipped := make([]string, 0, len(wanted))
	for id := range wanted {
		if _, ok := removedSet[id]; !ok {
			skipped = append(skipped, id)
		}
	}
	if len(removed) > 0 {
		plan.Actions = filtered
		plan.Skipped = dropSkippedBySourceIDs(plan.Skipped, removedSources)
		if err := s.savePlan(taskID, plan); err != nil {
			return nil, err
		}
	}
	return map[string]any{"removed": removed, "skipped": skipped}, nil
}

// dropSkippedBySourceIDs 从计划的「已跳过」列表里移除这些源文件。
// 动作用户删掉或改名后，对应的跳过记录不该继续显示。
func dropSkippedBySourceIDs(items []map[string]any, ids map[string]struct{}) []map[string]any {
	if len(items) == 0 || len(ids) == 0 {
		return items
	}
	kept := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if _, drop := ids[stringFromAny(item["file_id"])]; drop {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func (s *Service) GetLogs(taskID string) []LogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]LogEntry(nil), s.taskLogs[taskID]...)
}

func (s *Service) GetProgress(taskID string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.taskProgress[taskID]
	if len(current) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(current))
	for k, v := range current {
		out[k] = v
	}
	return out
}

func (s *Service) RequestStop(taskID string) {
	s.mu.Lock()
	s.stopRequests[taskID] = struct{}{}
	// 一次性整理不落库，状态只能在这里同步；否则停止后刷新页面仍显示「运行中」。
	if quick := s.quickTasks[taskID]; quick != nil {
		quick.task.Status = domain.MediaOrganizeStatusStopping
	}
	s.mu.Unlock()
	s.appendLog(taskID, "[MediaOrganize] 已请求停止，当前操作完成后退出")
}

func (s *Service) IsRunning(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.running[taskID]
	return ok
}

func (s *Service) GetRunningAccountIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[int64]struct{}, len(s.runningAccounts))
	out := make([]int64, 0, len(s.runningAccounts))
	for _, accountID := range s.runningAccounts {
		if accountID <= 0 {
			continue
		}
		if _, ok := seen[accountID]; ok {
			continue
		}
		seen[accountID] = struct{}{}
		out = append(out, accountID)
	}
	return out
}

func (s *Service) GuessFilename(name string) map[string]any {
	parsed := rules.NormalizeParsedMedia(rules.ParseFilenameStrict(name))
	return parsed.ToMap()
}

func (s *Service) ValidateTMDB(ctx context.Context, overrides map[string]any) (map[string]any, error) {
	merged := SettingsDict(s.settings)
	for k, v := range overrides {
		merged[k] = v
	}
	apiKey := strings.TrimSpace(stringFromAny(merged["tmdb_api_key"]))
	if apiKey == "" {
		return nil, domain.Errorf(domain.CodeValidation, "请先填写 TMDB API Key 再测试")
	}
	language := stringFromAny(merged["tmdb_language"])
	if language == "" {
		language = "zh-CN"
	}
	client := tmdb.NewClient(tmdb.Options{
		APIKey:        apiKey,
		Language:      language,
		ProxyURL:      buildProxyURL(merged),
		APIBaseHost:   stringFromAny(merged["tmdb_api_host"]),
		ImageBaseHost: stringFromAny(merged["tmdb_image_host"]),
	})
	apiOK := client.ValidateConnection(ctx)
	image := client.ValidateImageConnection(ctx)
	return map[string]any{
		"ok":           apiOK && image.OK,
		"api_ok":       apiOK,
		"image_ok":     image.OK,
		"image_status": image.StatusCode,
		"language":     language,
		"proxy_used":   buildProxyURL(merged) != "",
	}, nil
}

func (s *Service) loadTaskConfig(task *domain.MediaOrganizeTask) (map[string]any, error) {
	if task == nil {
		return nil, domain.Errorf(domain.CodeValidation, "无效媒体整理任务")
	}
	cfg := map[string]any{}
	if len(task.Config) > 0 {
		if err := json.Unmarshal(task.Config, &cfg); err != nil {
			return nil, domain.Errorf(domain.CodeValidation, "任务配置解析失败")
		}
	}
	cfg = NormalizeTaskConfig(cfg)
	if task.AccountID > 0 {
		cfg["account_id"] = strconv.FormatInt(task.AccountID, 10)
	}
	return cfg, nil
}

func (s *Service) buildPlan(ctx context.Context, taskID string, task *domain.MediaOrganizeTask, settingsDict map[string]any) (*Plan, error) {
	cfg, err := s.loadTaskConfig(task)
	if err != nil {
		return nil, err
	}
	accountID, err := s.resolveAccountID(task, cfg)
	if err != nil {
		return nil, err
	}
	if err := validateTaskActionConfig(cfg); err != nil {
		return nil, err
	}
	_ = accountID
	plan, err := s.planner.Build(ctx, taskID, task, cfg, settingsDict, PlannerHooks{
		Log:       func(msg string) { s.appendLog(taskID, msg) },
		CheckStop: func() error { return s.checkStop(taskID) },
		Progress:  func(info map[string]any) { s.updateProgress(taskID, info) },
	})
	if err != nil {
		if errors.Is(err, ErrTaskAborted) {
			return nil, err
		}
		return nil, domain.Errorf(domain.CodeInternal, "计划生成失败: %v", err)
	}
	if plan.Diagnostics == nil {
		plan.Diagnostics = map[string]any{}
	}
	plan.Diagnostics["account_id"] = strconv.FormatInt(accountID, 10)
	return plan, nil
}

func (s *Service) applyPlanRunner(ctx context.Context, taskID string, plan *Plan, task *domain.MediaOrganizeTask, cfg map[string]any, accountID int64) map[string]any {
	settingsDict := SettingsDict(s.settings)
	ctx = s.withAPIDelay(ctx)

	aborted := false
	task.Status = domain.MediaOrganizeStatusRunning
	_ = s.updateRunTask(ctx, task)

	err := s.executor.Apply(ctx, plan, taskID, accountID, cfg, settingsDict, ExecutorHooks{
		Log:       func(msg string) { s.appendLog(taskID, msg) },
		CheckStop: func() error { return s.checkStop(taskID) },
	})
	if errors.Is(err, ErrTaskAborted) {
		aborted = true
		s.appendLog(taskID, "[MediaOrganize] 收到停止请求，已停止执行")
	} else if err != nil {
		s.appendLog(taskID, fmt.Sprintf("[MediaOrganize] 任务异常: %v", err))
	}

	s.discardStop(taskID)
	// 运行期间被请求删除：不写统计与完成日志，直接清掉任务数据。
	if s.finalizePendingDelete(taskID) {
		return nil
	}
	summary := summarizePlan(plan, aborted)
	summaryBytes, _ := json.Marshal(summary)
	task.Status = domain.MediaOrganizeStatusIdle
	task.LastRunAt = time.Now()
	task.LastRunResult = summaryBytes
	saveErr := s.updateRunTask(context.Background(), task)
	_ = s.deletePlanFile(taskID)
	s.appendLog(taskID, "[MediaOrganize] 任务完成："+formatSummaryZh(summary))
	s.log.Info("整理任务执行完成",
		"task_id", taskID,
		"task_name", task.TaskName,
		"account_id", accountID,
		"result", formatSummaryZh(summary),
	)
	if err == nil && saveErr == nil && hasCompletedOrganizeChanges(plan) {
		return summary
	}
	return nil
}

func hasCompletedOrganizeChanges(plan *Plan) bool {
	changed := false
	for _, action := range plan.Actions {
		switch action.Kind {
		case ActionKindRelocate:
			switch action.Status {
			case "done":
				changed = changed || action.SourceName != action.TargetName || action.SourceParentID != action.TargetParentID
			case "skipped", "failed":
				// 失败不再阻止完成事件：summary 会带 failed 计数，
				// 由 automation 按规则里的风险阈值决定是否继续。
			default:
				return false
			}
		case moplan.ActionKindMoveAndRenameDir:
			changed = changed || action.Status == "done"
		}
	}
	return changed
}

func (s *Service) launchRunner(taskID string, notifyOnComplete bool, fn func(context.Context) map[string]any) {
	go func() {
		ctx := context.Background()
		var summary map[string]any
		defer func() {
			s.finishRun(taskID)
			if notifyOnComplete && summary != nil && s.bus != nil {
				s.bus.Publish(ctx, eventbus.MediaOrganizeCompleted{TaskID: taskID, Summary: summary})
			}
		}()
		summary = fn(ctx)
	}()
}

func (s *Service) beginRun(taskID string, accountID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[taskID]; ok {
		return false
	}
	if isQuickTaskID(taskID) {
		s.pruneQuickTasksLocked()
		if s.quickTasks[taskID] == nil {
			return false
		}
	}
	s.running[taskID] = struct{}{}
	if accountID > 0 {
		s.runningAccounts[taskID] = accountID
	}
	return true
}

func (s *Service) finishRun(taskID string) {
	s.mu.Lock()
	delete(s.running, taskID)
	delete(s.runningAccounts, taskID)
	if quick := s.quickTasks[taskID]; quick != nil {
		quick.expiresAt = time.Now().Add(quickTaskTTL)
	}
	s.mu.Unlock()
	// 提前退出时仍要兑现运行期间的删除请求。
	s.finalizePendingDelete(taskID)
}

func (s *Service) resolveAccountID(task *domain.MediaOrganizeTask, cfg map[string]any) (int64, error) {
	if task != nil && task.AccountID > 0 {
		return task.AccountID, nil
	}
	if id := CfgAccountID(cfg); id > 0 {
		return id, nil
	}
	return 0, domain.Errorf(domain.CodeValidation, "任务未配置账号")
}

func (s *Service) planDir() string {
	return filepath.Join(s.dataDir, "media_organize_plans")
}

func (s *Service) planPath(taskID string) string {
	return filepath.Join(s.planDir(), taskID+".json")
}

func (s *Service) savePlan(taskID string, plan *Plan) error {
	if isQuickTaskID(taskID) {
		data, err := json.Marshal(plan)
		if err != nil {
			return err
		}
		return s.storeQuickPlan(taskID, data)
	}
	if err := os.MkdirAll(s.planDir(), 0o755); err != nil {
		return fmt.Errorf("create plan dir: %w", err)
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.planDir(), taskID+"-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, s.planPath(taskID))
}

func (s *Service) loadPlan(taskID string) (*Plan, error) {
	if isQuickTaskID(taskID) {
		return s.loadQuickPlan(taskID)
	}
	data, err := os.ReadFile(s.planPath(taskID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return ParsePlan(data)
}

func (s *Service) deletePlanFile(taskID string) error {
	if isQuickTaskID(taskID) {
		return s.storeQuickPlan(taskID, nil)
	}
	err := os.Remove(s.planPath(taskID))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *Service) appendLog(taskID, message string) {
	if taskID == "" {
		return
	}
	entry := LogEntry{Time: time.Now().Format("15:04:05"), Message: message}
	s.mu.Lock()
	defer s.mu.Unlock()
	buf := append(s.taskLogs[taskID], entry)
	if len(buf) > logLimit {
		buf = buf[len(buf)-logLimit:]
	}
	s.taskLogs[taskID] = buf
}

func (s *Service) clearLogs(taskID string) {
	s.mu.Lock()
	s.taskLogs[taskID] = nil
	s.mu.Unlock()
}

func (s *Service) updateProgress(taskID string, info map[string]any) {
	if taskID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.taskProgress[taskID]
	if current == nil {
		current = map[string]any{}
	}
	for k, v := range info {
		current[k] = v
	}
	current["updated_at"] = time.Now().Format("15:04:05")
	s.taskProgress[taskID] = current
}

func (s *Service) resetProgress(taskID string) {
	s.mu.Lock()
	delete(s.taskProgress, taskID)
	s.mu.Unlock()
}

func (s *Service) checkStop(taskID string) error {
	s.mu.Lock()
	_, ok := s.stopRequests[taskID]
	s.mu.Unlock()
	if ok {
		return ErrTaskAborted
	}
	return nil
}

func (s *Service) discardStop(taskID string) {
	s.mu.Lock()
	delete(s.stopRequests, taskID)
	s.mu.Unlock()
}

// IsActiveStatus 判断任务是否处于运行中/规划中/停止中等活跃状态。
func IsActiveStatus(status string) bool {
	switch status {
	case domain.MediaOrganizeStatusRunning, domain.MediaOrganizeStatusPlanning, domain.MediaOrganizeStatusStopping:
		return true
	default:
		return false
	}
}

func summarizePlan(plan *Plan, aborted bool) map[string]any {
	if plan == nil {
		return map[string]any{"stopped": aborted}
	}
	// 规划冲突同时保留动作和诊断记录，统计以动作结果为准。
	seen := make(map[string]bool)
	total, renamed, moved, failed := 0, 0, 0, 0
	skipped, normalSkipped, pending := 0, 0, 0
	for _, action := range plan.Actions {
		if action.Kind != ActionKindRelocate {
			continue
		}
		total++
		if action.SourceID != "" {
			seen[action.SourceID] = true
		}
		switch action.Status {
		case "done":
			if action.SourceParentID == action.TargetParentID {
				renamed++
			} else {
				moved++
			}
		case "skipped":
			skipped++
			if isNormalSkip(action.Error, action.Reason) {
				normalSkipped++
			}
		case "failed":
			failed++
		default:
			// 未执行的动作单独计数，保证 total 等于各分桶之和。
			pending++
		}
	}
	probeSkipped := 0
	probeWorks := map[string]struct{}{}
	probeReasonFiles := map[string]int{}
	probeReasonWorks := map[string]map[string]struct{}{}
	for _, item := range plan.Skipped {
		id := stringFromAny(item["file_id"])
		if id != "" && seen[id] {
			continue
		}
		if id != "" {
			seen[id] = true
		}
		total++
		skipped++
		reason := stringFromAny(item["reason"])
		if isNormalSkip("", reason) {
			normalSkipped++
		}
		if strings.HasPrefix(reason, "媒体信息探测失败") {
			probeSkipped++
			code := stringFromAny(item["reason_code"])
			if code == "" {
				code = "unknown"
			}
			probeReasonFiles[code]++
			group := stringFromAny(item["group"])
			if group != "" {
				probeWorks[group] = struct{}{}
				if probeReasonWorks[code] == nil {
					probeReasonWorks[code] = map[string]struct{}{}
				}
				probeReasonWorks[code][group] = struct{}{}
			}
		}
	}
	probeReasonCounts := map[string]any{}
	for code, files := range probeReasonFiles {
		probeReasonCounts[code] = map[string]any{
			"files": files,
			"works": len(probeReasonWorks[code]),
		}
	}
	incompleteTagFiles, incompleteTagWorks := 0, 0
	incompleteTagByField := map[string]any{}
	if diag, ok := plan.Diagnostics["incomplete_tags"].(map[string]any); ok {
		incompleteTagFiles = intFromAny(diag["files"], 0)
		incompleteTagWorks = intFromAny(diag["works"], 0)
		switch m := diag["by_field"].(type) {
		case map[string]int:
			for key, count := range m {
				incompleteTagByField[key] = count
			}
		case map[string]any:
			for key, count := range m {
				incompleteTagByField[key] = intFromAny(count, 0)
			}
		}
	}
	// ISO 计数按计划里实际存在的动作统计，而不是计划生成时的诊断快照：
	// 用户可能在预览里删掉某些动作，快照会多算。
	isoNotProbedFiles := 0
	isoNotProbedWorks := make(map[string]struct{}, 2)
	for _, action := range plan.Actions {
		if action.Kind != ActionKindRelocate || !isISOSourceName(action.SourceName) {
			continue
		}
		isoNotProbedFiles++
		uid := ""
		if action.Metadata != nil {
			if raw, ok := action.Metadata["group_uid"]; ok && raw != nil {
				uid = strings.TrimSpace(fmt.Sprint(raw))
			}
		}
		if uid == "" {
			uid = "unknown"
		}
		isoNotProbedWorks[uid] = struct{}{}
	}
	return map[string]any{
		"total":                    total,
		"renamed":                  renamed,
		"moved":                    moved,
		"skipped":                  skipped,
		"normal_skipped":           normalSkipped,
		"abnormal_skipped":         skipped - normalSkipped,
		"probe_skipped":            probeSkipped,
		"probe_skipped_works":      len(probeWorks),
		"probe_skipped_by_reason":  probeReasonCounts,
		"incomplete_tags_files":    incompleteTagFiles,
		"incomplete_tags_works":    incompleteTagWorks,
		"incomplete_tags_by_field": incompleteTagByField,
		"iso_not_probed_files":     isoNotProbedFiles,
		"iso_not_probed_works":     len(isoNotProbedWorks),
		"failed":                   failed,
		"pending":                  pending,
		"stopped":                  aborted,
	}
}

// isISOSourceName 判断动作的源文件是不是 ISO 镜像（这类文件不参与媒体探测）。
func isISOSourceName(name string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(name)), ".iso")
}

// formatSummaryZh 把整理统计 map 渲染成中文可读的一行日志（不影响 summary 底层字段）。
func formatSummaryZh(summary map[string]any) string {
	n := func(key string) int {
		if v, ok := summary[key].(int); ok {
			return v
		}
		return 0
	}
	probeNote := ""
	if probe := n("probe_skipped"); probe > 0 {
		if works := n("probe_skipped_works"); works > 0 {
			probeNote = fmt.Sprintf("，其中探测失败 %d 个文件 / %d 部作品", probe, works)
		} else {
			probeNote = fmt.Sprintf("，其中探测失败 %d 个文件", probe)
		}
		if detail := probeReasonDetail(summary["probe_skipped_by_reason"]); detail != "" {
			probeNote += "：" + detail
		}
	}
	line := fmt.Sprintf(
		"共 %d 项，成功 %d（重命名 %d / 移动 %d），跳过 %d（无需处理 %d / 其中异常 %d%s），失败 %d，未执行 %d",
		n("total"), n("renamed")+n("moved"), n("renamed"), n("moved"),
		n("skipped"), n("normal_skipped"), n("abnormal_skipped"), probeNote, n("failed"), n("pending"),
	)
	// 「需关注」与前端口径一致：跳过的异常项 + 标签不全 + ISO 未探测。
	attention := n("abnormal_skipped") + n("incomplete_tags_files") + n("iso_not_probed_files")
	details := make([]string, 0, 2)
	if files := n("incomplete_tags_files"); files > 0 {
		detail := fmt.Sprintf("标签不全 %d 个文件", files)
		if works := n("incomplete_tags_works"); works > 0 {
			detail += fmt.Sprintf(" / %d 部作品", works)
		}
		if fields := incompleteTagDetail(summary["incomplete_tags_by_field"]); fields != "" {
			detail += "：" + fields
		}
		details = append(details, detail)
	}
	if files := n("iso_not_probed_files"); files > 0 {
		detail := fmt.Sprintf("ISO 跳过探测 %d 个文件", files)
		if works := n("iso_not_probed_works"); works > 0 {
			detail += fmt.Sprintf(" / %d 部作品", works)
		}
		detail += "（按文件名整理）"
		details = append(details, detail)
	}
	if attention > 0 {
		line += fmt.Sprintf("；需关注 %d", attention)
		if len(details) > 0 {
			line += "：" + strings.Join(details, "；")
		}
	}
	if stopped, _ := summary["stopped"].(bool); stopped {
		line += "（已中止）"
	}
	return line
}

// mediaTagFieldLabels 是摘要里用的中文标签名，与 media_tag_order 的键一一对应。
var mediaTagFieldLabels = map[string]string{
	"screen_size":    "分辨率",
	"hdr":            "动态范围",
	"bit_depth":      "色深",
	"frame_rate":     "帧率",
	"video_codec":    "视频编码",
	"audio_codec":    "音轨编码",
	"audio_channels": "声道",
}

// incompleteTagDetail 把 {video_codec: 22} 渲染成「缺视频编码 22」。
func incompleteTagDetail(raw any) string {
	counts, ok := raw.(map[string]any)
	if !ok || len(counts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		label := mediaTagFieldLabels[key]
		if label == "" {
			label = key
		}
		parts = append(parts, fmt.Sprintf("缺%s %d", label, intFromAny(counts[key], 0)))
	}
	return strings.Join(parts, "、")
}

// probeReasonDetail 把按原因分桶的探测失败渲染成「文件结构异常 16 个文件 / 1 部作品」。
func probeReasonDetail(raw any) string {
	counts, ok := raw.(map[string]any)
	if !ok || len(counts) == 0 {
		return ""
	}
	type part struct {
		label string
		files int
		works int
	}
	parts := make([]part, 0, len(counts))
	for code, v := range counts {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		files, _ := m["files"].(int)
		works, _ := m["works"].(int)
		label := mediaprobe.ReasonLabel(code)
		if label == "" {
			label = "原因未知"
		}
		parts = append(parts, part{label: label, files: files, works: works})
	}
	if len(parts) == 0 {
		return ""
	}
	// 文件数多的排前面，数量相同按标签排序，保证日志稳定可比对。
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].files != parts[j].files {
			return parts[i].files > parts[j].files
		}
		return parts[i].label < parts[j].label
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.works > 0 {
			out = append(out, fmt.Sprintf("%s %d 个文件 / %d 部作品", p.label, p.files, p.works))
			continue
		}
		out = append(out, fmt.Sprintf("%s %d 个文件", p.label, p.files))
	}
	return strings.Join(out, "、")
}

func isNormalSkip(errText, reason string) bool {
	text := errText
	if text == "" {
		text = reason
	}
	text = strings.TrimSpace(text)
	// 限定原因格式，避免冲突文件名含“已整理”等字样时被误判。
	return text == "已整理" || text == "已是目标名" ||
		text == "目标已存在同名（未开启覆盖）" || text == "执行期间目标已存在同名" ||
		// 上游 0.5.8 新增：同名目录、覆盖目标在执行期间变化、同名项本身就是本次源文件。
		text == "目标已存在同名目录" || text == "执行期间覆盖目标已变化" ||
		text == "目标同名项是本次整理的源文件" ||
		strings.HasPrefix(text, "已并入「") ||
		(strings.HasPrefix(text, "已合并到「") &&
			(strings.HasSuffix(text, "（同一部作品，文件已自动并入，空目录将清理）") ||
				strings.HasSuffix(text, "；源目录内文件将自动搬入该目录"))) ||
		(strings.HasPrefix(text, "作品已在「") && strings.HasSuffix(text, "整理，文件已自动并入")) ||
		strings.HasPrefix(text, "目录非空（")
}

func buildProxyURL(settingsDict map[string]any) string {
	return tmdb.BuildProxyURL(proxyConfigFrom(settingsDict, ""))
}

func stringFromAny(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	default:
		return fmt.Sprint(t)
	}
}

func intFromAny(v any, fallback int) int {
	switch t := v.(type) {
	case int:
		return t
	case float64:
		return int(t)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err == nil {
			return n
		}
	}
	return fallback
}
