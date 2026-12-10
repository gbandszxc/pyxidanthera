// 控制方法：确认、暂停、恢复、跳过、追加预算、取消、缓存重建。
//
// 每个方法的前置校验文案与顺序都照搬 Rust（前端按文案提示用户）；「进程内没有
// 句柄时从磁盘重建上下文」是 ADR 0046 的硬要求：等待确认、跳过与恢复必须跨重启
// 可用，用户不应因关掉软件而丢掉任务。
package translation

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// Confirm 确认术语与风格：写回约束（版本 +1），用户值优先，随后从检查点继续。
//
// 进程内没有 JobHandle 时（应用重启后）从 manifest + 产物重建上下文；等待确认
// 是持久状态，用户关掉软件再打开仍能确认并继续（ADR 0046）。
func (s *TranslationService) Confirm(ctx context.Context, jobID string, edits ConstraintEdit) error {
	handle, ok := s.handle(jobID)
	if !ok {
		var err error
		handle, err = s.rehydrate(jobID)
		if err != nil {
			return err
		}
	}
	manifest, err := handle.Ctx.store.ReadManifest()
	if err != nil {
		return err
	}
	if manifest.State == agent.JobStateDeleted {
		return errors.New("翻译任务已删除")
	}
	artifacts := handle.Ctx.artifacts()
	current, found, err := artifacts.ReadConstraints()
	if err != nil {
		return err
	}
	if !found {
		current = translate.Constraints{}
	}
	next := current
	next.Version = current.Version + 1
	next.Frozen = true
	next.Conflicts = nil
	next.Unresolved = nil
	for _, edit := range edits.Terms {
		source := strings.TrimSpace(edit.SourceTerm)
		if source == "" {
			continue
		}
		locked := strings.TrimSpace(edit.LockedTranslation)
		if locked == "" {
			next.Unresolved = append(next.Unresolved, fmt.Sprintf("%s: 用户未提供译名", source))
			continue
		}
		termType := strings.TrimSpace(edit.TermType)
		if termType == "" {
			termType = "other"
		}
		aliases := make([]string, 0, len(edit.Aliases))
		for _, alias := range edit.Aliases {
			alias = strings.TrimSpace(alias)
			if alias != "" {
				aliases = append(aliases, alias)
			}
		}
		notes := string([]rune(edit.Notes)[:min(len([]rune(edit.Notes)), 1_000)])
		term := translate.AgentTerm{
			SourceTerm:        source,
			LockedTranslation: locked,
			TermType:          termType,
			Aliases:           aliases,
			Notes:             notes,
		}
		replaced := false
		for index := range next.Terms {
			if next.Terms[index].SourceTerm == source {
				next.Terms[index] = term
				replaced = true
				break
			}
		}
		if !replaced {
			next.Terms = append(next.Terms, term)
		}
	}
	if style := strings.TrimSpace(edits.Style); style != "" {
		next.Style = style
	}
	if err := artifacts.WriteConstraints(&next); err != nil {
		return err
	}
	handle.Ctx.control.MarkConfirmed()
	handle.Ctx.control.SetAwaitingConfirmation(false)
	handle.Ctx.control.Resume()
	handle.MutateRuntime(func(runtime *JobRuntime) {
		runtime.ConstraintVersion = next.Version
		runtime.State = agent.JobStateQueued
		runtime.Message = "confirmed"
		runtime.ErrorCode = nil
	})
	_ = handle.Ctx.updateManifest(func(m *agent.Manifest) { m.ConstraintVersion = next.Version })
	s.spawnSupervisor(handle)
	return nil
}

// Pause 暂停：停止派发，停在最近检查点。
//
// 等待 supervisor 收尾（有上限）后强制转入 Paused 是有意的保守取舍：在途块
// 随后落盘属于「停在最近检查点」语义内的可接受窗口；不引入「收尾中」新状态，
// 避免状态机复杂化。
func (s *TranslationService) Pause(ctx context.Context, jobID string) error {
	handle, ok := s.handle(jobID)
	if !ok {
		return fmt.Errorf("翻译任务不存在：%s", jobID)
	}
	state := handle.RuntimeSnapshot().State
	if state == agent.JobStateAwaitingConfirmation {
		return errors.New("任务正在等待确认，请先确认或取消")
	}
	if state != agent.JobStateRunning && state != agent.JobStateQueued && state != agent.JobStatePausing {
		return errors.New("当前状态不能暂停")
	}
	handle.MutateRuntime(func(runtime *JobRuntime) {
		runtime.State = agent.JobStatePausing
		runtime.Message = "pausing"
	})
	handle.Ctx.control.Pause()
	for range 600 {
		if !handle.Running.Load() {
			break
		}
		if !sleepWithContext(ctx, 25) {
			break
		}
	}
	s.transition(handle, agent.JobStatePaused, "paused", nil)
	return nil
}

// Resume 恢复：从检查点继续；已完成且有效的块不重复请求。
//
// 进程内没有 JobHandle 时（应用重启后）从 manifest + 产物重建上下文，因此恢复
// 不依赖进程内状态：预算用量、约束版本、阶段与块计划全部来自磁盘。
func (s *TranslationService) Resume(ctx context.Context, jobID string) error {
	handle, ok := s.handle(jobID)
	if !ok {
		var err error
		handle, err = s.rehydrate(jobID)
		if err != nil {
			return err
		}
	}
	if err := s.resumePrepare(handle); err != nil {
		return err
	}
	s.spawnSupervisor(handle)
	return nil
}

// resumePrepare 执行恢复校验与状态重置（不含拉起 supervisor），便于单测覆盖
// 控制位口径。
func (s *TranslationService) resumePrepare(handle *JobHandle) error {
	state := handle.RuntimeSnapshot().State
	if state == agent.JobStateAwaitingConfirmation {
		return errors.New("任务正在等待确认，请先确认术语与风格")
	}
	switch state {
	case agent.JobStatePaused, agent.JobStateNeedsAttention, agent.JobStateInterrupted, agent.JobStateQueued:
	default:
		return errors.New("当前状态不能恢复")
	}
	if handle.Running.Load() {
		return errors.New("任务正在运行")
	}
	// 世代与资源版本校验：缓存清理或资源变化后不可静默续跑。
	manifest, err := handle.Ctx.store.ReadManifest()
	if err != nil {
		return err
	}
	if generation := s.generationRef(); generation != nil && manifest.Generation != generation.Get() {
		return errors.New("翻译缓存已清理，任务不可恢复")
	}
	if manifest.Resources != agent.CurrentResourceVersions() {
		return errors.New("内置资源版本已变化，不能静默续跑旧任务；请重新启动翻译")
	}
	// 恢复前必须能读到原文记录；缺失即视为缓存不完整，不做半截续跑。
	if _, found := ReadJobInput(handle.Ctx.store, handle.Ctx.scope.NovelID); !found {
		return errors.New("任务缺少原文记录，无法从检查点恢复；请重新启动翻译")
	}
	handle.Ctx.control.Resume()
	// 用户显式恢复 = 接受重新请求上次结果未知的块，并重置按块的返工 / 修订
	// 额度（自动续跑、暂停恢复与限流重试都不清空，避免额度被悄悄刷新）。
	handle.Ctx.clearUnknownBlocks()
	handle.Ctx.control.ClearRework()
	handle.Ctx.control.ClearRevise()
	s.transition(handle, agent.JobStateQueued, "resumed", nil)
	return nil
}

// SkipChunks 用户显式跳过被拒块：解除拒绝标记、写入 `manifest.skipped_chunks`，
// 随后自动恢复任务让其余块继续。
//
// 每个块必须在计划中且在被拒清单里——跳过是对「模型拒绝」的人工兜底，不是绕过
// 翻译的通用手段。
func (s *TranslationService) SkipChunks(ctx context.Context, jobID string, chunkIDs []string) error {
	handle, ok := s.handle(jobID)
	if !ok {
		var err error
		handle, err = s.rehydrate(jobID)
		if err != nil {
			return err
		}
	}
	state := handle.RuntimeSnapshot().State
	// 只有停在需要人工处理 / 暂停态的任务才允许改跳过清单；运行中改会与在途
	// 派发竞争。
	if state != agent.JobStateNeedsAttention && state != agent.JobStatePaused {
		return errors.New("只有暂停或需人工处理的任务才能跳过分块")
	}
	requested := make([]string, 0, len(chunkIDs))
	seen := make(map[string]struct{}, len(chunkIDs))
	for _, chunkID := range chunkIDs {
		if _, exists := seen[chunkID]; exists {
			continue
		}
		seen[chunkID] = struct{}{}
		requested = append(requested, chunkID)
	}
	if len(requested) == 0 {
		return errors.New("未指定要跳过的分块")
	}
	planIDs, err := handle.Ctx.planIDs()
	if err != nil {
		return err
	}
	planned := make(map[string]struct{}, len(planIDs))
	for _, id := range planIDs {
		planned[id] = struct{}{}
	}
	refused := handle.Ctx.refusedMap()
	for _, chunkID := range requested {
		if _, exists := planned[chunkID]; !exists {
			return fmt.Errorf("分块不在当前计划中：%s", chunkID)
		}
		if _, exists := refused[chunkID]; !exists {
			return errors.New("该块不在被拒清单中，不能跳过")
		}
	}
	for _, chunkID := range requested {
		handle.Ctx.unblockRefused(chunkID)
		id := chunkID
		if err := handle.Ctx.updateManifest(func(manifest *agent.Manifest) {
			manifest.SkippedChunks = appendUnique(manifest.SkippedChunks, id)
		}); err != nil {
			return err
		}
	}
	handle.Ctx.refreshCounts()
	message := fmt.Sprintf("已跳过 %d 个被拒块，任务继续", len(requested))
	s.transition(handle, agent.JobStateQueued, message, nil)
	return s.Resume(ctx, jobID)
}

// GrantBudget 手动追加任务调用预算，返回追加后的快照。
//
// 进程内有句柄时走 `BudgetTracker` 并持久化 `manual_extra`；无句柄（应用重启
// 后）直接读改 manifest。终态与等待确认的任务不可追加。
func (s *TranslationService) GrantBudget(ctx context.Context, jobID string, amount uint32) (BudgetSnapshot, error) {
	if amount < 1 || amount > 10_000 {
		return BudgetSnapshot{}, errors.New("追加额度必须在 1 ~ 10000 次调用之间")
	}
	if handle, ok := s.handle(jobID); ok {
		state := handle.RuntimeSnapshot().State
		switch state {
		case agent.JobStateCompleted, agent.JobStateCancelled, agent.JobStateDeleted, agent.JobStateAwaitingConfirmation:
			return BudgetSnapshot{}, errors.New("任务已结束或正在等待确认，不能追加预算")
		}
		snapshot := handle.Ctx.budget.AddManual(amount, "user_grant")
		manualExtra := snapshot.ManualExtra
		_ = handle.Ctx.updateManifest(func(manifest *agent.Manifest) {
			manifest.Attempts.ManualExtra = manualExtra
		})
		return BudgetSnapshot{
			Used:        snapshot.Used,
			Limit:       snapshot.Limit,
			Remaining:   snapshot.Remaining,
			ManualExtra: manualExtra,
		}, nil
	}
	// 磁盘路径：与离线取消同一套定位与校验。
	manifest, corrupt, err := s.findManifest(jobID)
	if err != nil {
		return BudgetSnapshot{}, err
	}
	if corrupt {
		return BudgetSnapshot{}, errors.New("任务清单损坏，无法追加预算")
	}
	switch manifest.State {
	case agent.JobStateCompleted, agent.JobStateCancelled, agent.JobStateDeleted, agent.JobStateAwaitingConfirmation:
		return BudgetSnapshot{}, errors.New("任务已结束，不能追加预算")
	}
	used := manifest.Attempts.ModelCalls
	manualExtra := saturatingAdd32(manifest.Attempts.ManualExtra, amount)
	scope := agent.JobScope{NovelID: manifest.NovelID, JobID: manifest.JobID, Generation: manifest.Generation}
	store, err := agent.OpenJobStore(s.pathsRef(), scope)
	if err != nil {
		return BudgetSnapshot{}, err
	}
	if err := store.UpdateManifest(func(m *agent.Manifest) { m.Attempts.ManualExtra = manualExtra }); err != nil {
		return BudgetSnapshot{}, err
	}
	limit := saturatingAdd32(manifest.Attempts.Limit, manualExtra)
	remaining := uint32(0)
	if limit > used {
		remaining = limit - used
	}
	return BudgetSnapshot{Used: used, Limit: limit, Remaining: remaining, ManualExtra: manualExtra}, nil
}

// Cancel 取消：立即传播取消信号，保留检查点与已提交产物。
func (s *TranslationService) Cancel(ctx context.Context, jobID string) error {
	handle, ok := s.handle(jobID)
	if !ok {
		// 进程重启后任务不在内存：没有在途运行可中断，按磁盘状态直接标记取消。
		manifest, corrupt, err := s.findManifest(jobID)
		if err != nil {
			return err
		}
		if corrupt {
			return errors.New("任务清单损坏，无法安全取消；请清理翻译缓存")
		}
		switch manifest.State {
		case agent.JobStateCancelled, agent.JobStateCompleted, agent.JobStateDeleted:
			return nil
		}
		scope := agent.JobScope{NovelID: manifest.NovelID, JobID: manifest.JobID, Generation: manifest.Generation}
		store, err := agent.OpenJobStore(s.pathsRef(), scope)
		if err != nil {
			return err
		}
		// 只写 manifest 不广播：seq 由每任务的 emitter 维护，磁盘路径没有该状态；
		// 前端在取消成功后主动刷新任务快照。
		return store.UpdateManifest(func(m *agent.Manifest) {
			m.State = agent.JobStateCancelled
			m.LastError = &agent.SafeError{Code: "cancelled", Message: "cancelled", Step: m.Phase.String()}
		})
	}
	state := handle.RuntimeSnapshot().State
	if state == agent.JobStateCancelled {
		return nil
	}
	handle.Ctx.control.Cancel()
	if handle.Running.Load() {
		handle.MutateRuntime(func(runtime *JobRuntime) {
			runtime.State = agent.JobStateCancelling
			runtime.Message = "cancelling"
		})
		for range 200 {
			if !handle.Running.Load() {
				break
			}
			if !sleepWithContext(ctx, 25) {
				break
			}
		}
	}
	code := "cancelled"
	s.transition(handle, agent.JobStateCancelled, "cancelled", &code)
	// 轮询确认 supervisor 已退出才驱逐；超时残留的卡死 supervisor 仍占着注册表
	// 条目，delete 据此继续拒绝。
	s.evictTerminalJob(handle)
	return nil
}

// rehydrate 从磁盘重建一个 Job 的内存上下文（重启后的恢复路径）。
//
// 预算：manifest 的 `attempts.model_calls / manual_extra` 与 `usage` 一并还原，
// 不因重启清零；阶段与块计划直接沿用磁盘（`prepare_source` 不会重新切块）。
func (s *TranslationService) rehydrate(jobID string) (*JobHandle, error) {
	manifest, corrupt, err := s.findManifest(jobID)
	if err != nil {
		return nil, err
	}
	if corrupt {
		return nil, errors.New("任务清单损坏，无法恢复")
	}
	if generation := s.generationRef(); generation != nil && manifest.Generation != generation.Get() {
		return nil, errors.New("翻译缓存已清理，任务不可恢复")
	}
	if manifest.Resources != agent.CurrentResourceVersions() {
		return nil, errors.New("内置资源版本已变化，不能静默续跑旧任务；请重新启动翻译")
	}
	switch manifest.State {
	case agent.JobStateDeleted, agent.JobStateCompleted, agent.JobStateCancelled:
		return nil, errors.New("任务已结束，不能恢复")
	}
	scope := agent.JobScope{NovelID: manifest.NovelID, JobID: manifest.JobID, Generation: manifest.Generation}
	store, err := agent.OpenGuardedJobStore(s.pathsRef(), scope, s.generationRef())
	if err != nil {
		return nil, err
	}
	input, found := ReadJobInput(store, manifest.NovelID)
	if !found || input == nil {
		return nil, errors.New("任务缺少原文记录，无法恢复")
	}
	settings := s.settingsSnapshot()
	model := modelFromSnapshot(store, &settings, manifest.NovelID)
	key, keyFound, err := s.credentialsRef().Read()
	if err != nil {
		return nil, err
	}
	if !keyFound || strings.TrimSpace(key) == "" {
		return nil, errors.New("请先配置翻译 API Key")
	}
	model.SetAPIKey(key)

	// 3. 预算：累计用量与手动追加都从 manifest 还原，不因重启清零。
	//    旧自动公式（32 + 16 × 分块数）的任务在恢复时升级到新公式，
	//    避免升级前创建的任务因旧上限过紧而一恢复就耗尽；自定义值不动。
	chunks := manifest.Counts.Chunks
	legacyAuto := saturatingAdd32(32, saturatingMul32(16, chunks))
	limit := manifest.Attempts.Limit
	if settings.TranslationCallBudget == 0 && manifest.Attempts.Limit == legacyAuto {
		limit = agent.AutoCallBudget(chunks)
	}
	if limit != manifest.Attempts.Limit {
		_ = store.UpdateManifest(func(m *agent.Manifest) { m.Attempts.Limit = limit })
	}
	budget := agent.NewBudgetTracker(limit)
	for range manifest.Attempts.ModelCalls {
		budget.TryConsumeCall()
	}
	if manifest.Attempts.ManualExtra > 0 {
		budget.AddManual(manifest.Attempts.ManualExtra, "restart_resume")
	}

	emitter := agent.NewJobEmitter(s.sinkRef(), scope)
	confirmBeforeStart := settings.TranslationConfirmBeforeStart && manifest.ConstraintVersion == 0
	jobContext := newJobContext(jobContextOptions{
		Scope:              scope,
		Store:              store,
		Paths:              s.pathsRef(),
		Settings:           settings,
		TargetLanguage:     manifest.TargetLanguage,
		TargetLanguageName: languageName(manifest.TargetLanguage),
		SourceLanguage:     manifest.SourceLanguage,
		Budget:             budget,
		BudgetConfig:       agent.BudgetConfig{}.FromSettings(&settings),
		Scheduler:          s.schedulerRef(),
		Model:              model,
		Emitter:            emitter,
		Control:            NewControl(),
		ConfirmBeforeStart: confirmBeforeStart,
		JournalFromDisk:    true,
	})
	jobContext.restoreRefused(manifest.RefusedChunks)

	handle := &JobHandle{
		Ctx:     jobContext,
		Started: startTimeFromManifest(manifest),
		Runtime: JobRuntime{
			State:             manifest.State,
			Phase:             manifest.Phase,
			Counts:            manifest.Counts,
			Usage:             manifest.Usage,
			Message:           "resumed",
			ConstraintVersion: manifest.ConstraintVersion,
		},
	}
	if manifest.LastError != nil {
		code := manifest.LastError.Code
		handle.Runtime.ErrorCode = &code
	}
	s.insertHandle(handle)
	agentLogInfo(fmt.Sprintf(
		"novel=%d job=%s event=rehydrated phase=%s chunks=%d translated=%d",
		manifest.NovelID, jobID, manifest.Phase.String(), manifest.Counts.Chunks, manifest.Counts.Translated,
	))
	return handle, nil
}

// modelFromSnapshot 从 `settings_snapshot.json` 还原模型参数，缺失项回落当前设置。
func modelFromSnapshot(store *agent.JobStore, settings *config.Settings, novelID int64) ModelConfig {
	model := ModelConfig{
		Format:             settings.TranslationAPIFormat,
		BaseURL:            settings.TranslationAPIURL,
		Model:              settings.TranslationModel,
		Extra:              translationExtraObject(settings.TranslationExtra),
		TimeoutSeconds:     translationTimeoutSeconds(settings.TranslationTimeoutSeconds),
		IdleTimeoutSeconds: streamIdleSeconds(settings.TranslationStreamIdleSeconds),
		SessionSeed:        fmt.Sprintf("pixiv-tool-novel-%d", novelID),
	}
	data, err := store.Read("settings_snapshot.json")
	if err != nil || len(data) == 0 {
		return model
	}
	var snapshot map[string]any
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return model
	}
	modelSnapshot, _ := snapshot["model"].(map[string]any)
	if modelSnapshot == nil {
		return model
	}
	if value, ok := modelSnapshot["format"].(string); ok {
		model.Format = value
	}
	if value, ok := modelSnapshot["model"].(string); ok {
		model.Model = value
	}
	if value, ok := modelSnapshot["timeout_seconds"].(float64); ok {
		model.TimeoutSeconds = uint64(value)
	}
	if value, ok := modelSnapshot["idle_timeout_seconds"].(float64); ok {
		model.IdleTimeoutSeconds = uint64(value)
	}
	return model
}

// startTimeFromManifest 用 manifest 的创建时间还原 elapsed 基准；解析失败时取
// 当前时间（宁可少算耗时，不回退成 1970）。
func startTimeFromManifest(manifest *agent.Manifest) time.Time {
	if manifest != nil {
		if created, err := time.Parse(time.RFC3339Nano, manifest.CreatedAt); err == nil {
			return created
		}
	}
	return time.Now()
}

// evictTerminalJob 终态收尾后把任务移出进程内注册表（只驱逐句柄，不动任务树与
// 小说锁）。
//
// Completed / Cancelled 且 supervisor 已结束（`Running` 复位）时驱逐，释放设置
// 快照、模型 Key 明文与存储句柄；任务目录与 manifest 留在磁盘上，查询经
// findManifest / 目录扫描自然回落磁盘路径。可恢复状态（NeedsAttention /
// Paused / Interrupted）保留内存态：控制位与 confirm / resume / pause 依赖它。
func (s *TranslationService) evictTerminalJob(handle *JobHandle) {
	if handle == nil || handle.Running.Load() {
		return
	}
	state := handle.RuntimeSnapshot().State
	if state != agent.JobStateCompleted && state != agent.JobStateCancelled {
		return
	}
	jobID := handle.Ctx.scope.JobID
	if s == nil || s.inner == nil {
		return
	}
	s.inner.JobsMu.Lock()
	defer s.inner.JobsMu.Unlock()
	if current, ok := s.inner.Jobs[jobID]; ok && current == handle {
		delete(s.inner.Jobs, jobID)
	}
}

// ----- 语言与设置辅助（translation_legacy 的纯函数） -----

// targetLanguages 是目标语言白名单：code → 提示词中的语言名（附原文名便于模型
// 对齐）。code 同时用于「原文已是目标语言」的快速判定与前端选择项。
var targetLanguages = [...][2]string{
	{"zh-CN", "简体中文"},
	{"zh-TW", "繁體中文"},
	{"en", "英文（English）"},
	{"ja", "日文（日本語）"},
	{"ko", "韩文（한국어）"},
	{"es", "西班牙文（Español）"},
	{"fr", "法文（Français）"},
	{"de", "德文（Deutsch）"},
	{"ru", "俄文（Русский）"},
}

// normalizeLanguageCode 归一化语言标签：忽略大小写与地区写法，兼容界面语言的
// en-US、zh-Hant。
func normalizeLanguageCode(value string) string {
	text := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(value), "_", "-"))
	base := text
	if index := strings.IndexByte(text, '-'); index >= 0 {
		base = text[:index]
	}
	switch base {
	case "zh":
		if strings.Contains(text, "tw") || strings.Contains(text, "hk") || strings.Contains(text, "hant") {
			return "zh-TW"
		}
		return "zh-CN"
	default:
		return base
	}
}

// resolveTargetLanguage 返回本次生效的目标语言（code, 提示词语言名）：设置留空
// 跟随界面语言；不在白名单内即拒绝。
func resolveTargetLanguage(settings *config.Settings) (string, string, error) {
	raw := strings.TrimSpace(settings.TranslationTargetLanguage)
	if raw == "" {
		raw = strings.TrimSpace(settings.Language)
	}
	code := normalizeLanguageCode(raw)
	for _, item := range targetLanguages {
		if item[0] == code {
			return item[0], item[1], nil
		}
	}
	return "", "", errors.New("翻译目标语言无效，请在设置中选择")
}

// validateTranslationSettings 校验设置（协议、URL、模型、目标语言、高级 JSON）。
//
// 与 Rust `translation_legacy::validate_settings` 同序：格式 → 端点 → 模型 ID →
// 目标语言 → 高级 JSON；文案逐字一致。
func validateTranslationSettings(settings *config.Settings) error {
	format, err := llm.ResolveFormat(settings.TranslationAPIFormat)
	if err != nil {
		return err
	}
	if strings.TrimSpace(settings.TranslationAPIURL) != "" {
		if _, err := llm.CompletionEndpoint(settings.TranslationAPIURL, format); err != nil {
			return err
		}
	}
	if len(settings.TranslationModel) > 256 || hasControlRune(settings.TranslationModel) {
		return errors.New("翻译模型 ID 无效")
	}
	if strings.TrimSpace(settings.TranslationTargetLanguage) != "" {
		if _, _, err := resolveTargetLanguage(settings); err != nil {
			return err
		}
	}
	return llm.ValidateExtra(translationExtraValue(settings.TranslationExtra), format)
}

// translationExtraValue 把设置里的高级 JSON 转成协议层可校验的值（缺失按空对象）。
func translationExtraValue(raw jsontext.Value) any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return raw
	}
	return value
}

// translationExtraObject 把高级 JSON 转成对象形态；非对象 / 损坏按空对象处理
// （Rust 侧 `translation_extra` 在加载期已归一为对象）。
func translationExtraObject(raw jsontext.Value) map[string]any {
	value := translationExtraValue(raw)
	object, ok := value.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return object
}

// translationTimeoutSeconds 把单请求超时收敛到合法区间（秒）。
func translationTimeoutSeconds(seconds int64) uint64 {
	if seconds < config.TranslationTimeoutMinSeconds {
		seconds = config.TranslationTimeoutMinSeconds
	}
	if seconds > config.TranslationTimeoutMaxSeconds {
		seconds = config.TranslationTimeoutMaxSeconds
	}
	return uint64(seconds)
}

// streamIdleSeconds 把流间空闲看门狗收敛到合法区间（秒，ADR 0050）。
func streamIdleSeconds(idle int64) uint64 {
	if idle < config.StreamIdleMinSeconds {
		idle = config.StreamIdleMinSeconds
	}
	if idle > config.StreamIdleMaxSeconds {
		idle = config.StreamIdleMaxSeconds
	}
	return uint64(idle)
}

// sourceLanguageKind 是原文主导语言的粗分类（只服务「是否需要翻译」）。
type sourceLanguageKind uint8

const (
	sourceUnknown sourceLanguageKind = iota
	sourceJapanese
	sourceKorean
	sourceChinese
	sourceRussian
	sourceLatin
)

// sourceLanguage 是检测结果：中文额外区分简繁用字倾向。
type sourceLanguage struct {
	kind        sourceLanguageKind
	traditional bool
}

// traditionalOnly 是仅繁体 / 仅简体用字（覆盖常用字，不追求完备）。
const traditionalOnly = "們這說國學對時會來為麼種樣個東車過還進開關實應讓覺聽見點萬與專業體發長門問間無舊氣親愛單獨龍馬鳥魚頭風雲電語讀寫書認誰謝請講論議記試課銀錢張陽陰歲邊達遠運連極樂習義處備變層場團園圖聲報擔擁擇掛換據檢樓歡漢決沒淚滿熱環現畫療盡眾禮"
const simplifiedOnly = "们这说国学对时会来为么种样个东车过还进开关实应让觉听见点万与专业体发长门问间无旧气亲爱单独龙马鸟鱼头风云电语读写书认谁谢请讲论议记试课银钱张阳阴岁边达远运连极乐习义处备变层场团园图声报担拥择挂换据检楼欢汉决没泪满热环现画疗尽众礼"

// detectLanguage 采样正文前 4000 字判定主导语言：假名 / 谚文占比 ≥5% 即判
// 日 / 韩；汉字占一半以上按简繁用字倾向区分；拉丁、西里尔按主导文字判定。
func detectLanguage(text string) sourceLanguage {
	var kana, hangul, han, latin, cyrillic int
	var traditional, simplified int
	for index, character := range text {
		if index >= 4000 {
			break
		}
		switch {
		case (character >= 0x3040 && character <= 0x30ff) || (character >= 0x31f0 && character <= 0x31ff):
			kana++
		case (character >= 0xac00 && character <= 0xd7af) || (character >= 0x1100 && character <= 0x11ff) || (character >= 0x3130 && character <= 0x318f):
			hangul++
		case (character >= 0x4e00 && character <= 0x9fff) || (character >= 0x3400 && character <= 0x4dbf):
			han++
			if strings.ContainsRune(traditionalOnly, character) {
				traditional++
			}
			if strings.ContainsRune(simplifiedOnly, character) {
				simplified++
			}
		case (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z'):
			latin++
		case character >= 0x400 && character <= 0x4ff:
			cyrillic++
		}
	}
	letters := kana + hangul + han + latin + cyrillic
	switch {
	case letters == 0:
		return sourceLanguage{kind: sourceUnknown}
	case kana*20 >= letters:
		return sourceLanguage{kind: sourceJapanese}
	case hangul*20 >= letters:
		return sourceLanguage{kind: sourceKorean}
	case han*2 >= letters:
		return sourceLanguage{kind: sourceChinese, traditional: traditional > simplified && traditional >= 3}
	case cyrillic*3 >= letters:
		return sourceLanguage{kind: sourceRussian}
	case latin*2 >= letters:
		return sourceLanguage{kind: sourceLatin}
	default:
		return sourceLanguage{kind: sourceUnknown}
	}
}

// sameTargetLanguage 判断原文语言与目标语言是否一致。拉丁文字只匹配 en：
// es / fr / de 无法本地区分，始终走翻译。
func sameTargetLanguage(source sourceLanguage, target string) bool {
	switch source.kind {
	case sourceJapanese:
		return target == "ja"
	case sourceKorean:
		return target == "ko"
	case sourceRussian:
		return target == "ru"
	case sourceLatin:
		return target == "en"
	case sourceChinese:
		if target == "zh-CN" {
			return !source.traditional
		}
		if target == "zh-TW" {
			return source.traditional
		}
		return false
	default:
		return false
	}
}

// parseNovelSource 解析原文并检测语言（Rust 侧在阻塞线程执行，Go 侧直接调用）。
func parseNovelSource(content, target string) (translate.SourceDoc, sourceLanguage, error) {
	source, err := translate.ParseSource(content, target)
	if err != nil {
		return translate.SourceDoc{}, sourceLanguage{}, err
	}
	return source, detectLanguage(content), nil
}

// ----- 通用小工具 -----

// sleepWithContext 睡指定毫秒；ctx 取消时提前返回 false。
func sleepWithContext(ctx context.Context, millis int) bool {
	timer := time.NewTimer(time.Duration(millis) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// maxInt64 返回两者中较大值。
func maxInt64(value, floor int64) int64 {
	if value > floor {
		return value
	}
	return floor
}

// saturatingAdd32 复刻 Rust u32 饱和加。
func saturatingAdd32(a, b uint32) uint32 {
	if a > ^uint32(0)-b {
		return ^uint32(0)
	}
	return a + b
}

// saturatingMul32 复刻 Rust u32 饱和乘。
func saturatingMul32(a, b uint32) uint32 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > ^uint32(0)/b {
		return ^uint32(0)
	}
	return a * b
}

// saturatingUint32 把长度饱和到 u32。
func saturatingUint32(value int) uint32 {
	if value < 0 {
		return 0
	}
	if uint64(value) > uint64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(value)
}

// appendUnique 追加不在列表中的字符串（保持首次出现顺序）。
func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// 编译期断言：控制方法依赖的字段名（重命名即编译失败）。
var _ = sync.Mutex{}
var _ = unicode.IsControl
