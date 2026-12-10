// 任务驱动：一轮运行 + 后续跑循环 + 完成校验。
//
// `drive` 是任务级收敛点（ADR 0036）：单次运行的轮次上限只约束一轮，任务推进
// 由本循环承担。三类续跑分开计数——无进展（idle）、零工具调用（empty）、
// 命中单轮轮次上限（turn）；可重试的服务端失败按设置退避重试整轮，不消耗上面
// 三类的额度。任何产物增长都重置 idle / empty 计数。
package translation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// 续跑上限（与 Rust 同名常量同值）。
const (
	// maxIdleContinuations 是「产物无增长」续跑上限：每轮都带整段上下文，
	// 两轮仍未推进就交给用户判断，避免模型拒绝或反复空转时持续耗额度。
	maxIdleContinuations = 2
	// maxEmptyRuns 是「完全没有工具调用」的续跑上限：这类空转最烧 token 也最
	// 无望，连续两轮就收敛。
	maxEmptyRuns = 2
)

// drive 驱动一个 Job 直到终态（completed / cancelled / paused /
// awaiting_confirmation / needs_attention）。
func (s *TranslationService) drive(handle *JobHandle) error {
	ctx := handle.Ctx
	if ctx.control.Cancelled() {
		code := "cancelled"
		s.transition(handle, agent.JobStateCancelled, "cancelled", &code)
		return nil
	}
	s.transition(handle, agent.JobStateRunning, "running", nil)
	phase := agent.PhasePrepareSource
	if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
		phase = manifest.Phase
	}
	limits := ctx.coordinatorRunLimits()
	maxTokens, params, err := ctx.model.RequestParams(int(maxInt64(ctx.settings.TranslationAgentChunkMaxChars, 1)))
	if err != nil {
		return err
	}
	system := fmt.Sprintf("%s\n\n%s\n\n%s", agent.SystemPrompt(), agent.RolePrompt(agent.RoleMain), CoordinatorToolContract)
	prompt := mainPrompt(ctx)

	stop := ctx.control.StopSignal()
	var carried []llm.Message
	lastProgress := s.progressSnapshot(ctx)
	var idleRuns, emptyRuns, turnContinuations, runIndex, providerRetries uint32
	var turnLimitGaveUp *uint32
	var lastStopText string
	retryPolicy := retryPolicy(ctx)

	var outcome error
	var outcomeOK bool
	for {
		runIndex++
		request := agent.RunRequest{
			Role:             agent.RoleMain,
			System:           system,
			Prompt:           prompt,
			Model:            ctx.model.Model,
			Tools:            coordinatorTools(ctx),
			Limits:           limits,
			Sink:             ctx.runSink(),
			Scope:            ctx.scope,
			Budget:           ctx.budget,
			BudgetConfig:     ctx.budgetConfig,
			Scheduler:        ctx.scheduler,
			Phase:            phase,
			MaxTokens:        maxTokens,
			AdditionalParams: params,
			History:          carried,
			ResultEstimator:  NewChunkResultEstimator(ctx),
			Cancel:           ctx.control.CancelToken().Child(),
		}
		client, clientErr := ctx.model.NewClient()
		if clientErr != nil {
			outcome = clientErr
			outcomeOK = false
			break
		}
		request.Client = client
		request.Compaction = compactionFor(ctx)

		type runResult struct {
			outcome agent.RunOutcome
			err     error
		}
		// 运行用 context 绑定任务取消令牌：暂停 / 取消 / 缓存清理都会让在途请求
		// 立刻中止，而不是等在超时后自然结束。停止令牌（checkpoint 停）由下面的
		// select 负责——它只结束本轮的等待，不取消在途请求，产物按检查点落盘。
		runCtx, cancelRun := ctx.control.CancelToken().Bind(context.Background())
		finished := make(chan runResult, 1)
		go func() {
			outcome, runErr := agent.Run(runCtx, request)
			finished <- runResult{outcome: outcome, err: runErr}
		}()
		var result runResult
		stopFired := false
		select {
		case result = <-finished:
		case <-stop.Done():
			stopFired = true
			// 停下在途请求并等待它收尾（有上限），避免离开本轮后仍有 goroutine
			// 继续消耗预算、写产物与发事件。
			cancelRun()
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
			}
		}
		cancelRun()
		if ctx.control.Cancelled() {
			code := "cancelled"
			s.transition(handle, agent.JobStateCancelled, "cancelled", &code)
			return nil
		}
		if ctx.control.AwaitingConfirmation() {
			s.transition(handle, agent.JobStateAwaitingConfirmation, "awaiting_confirmation", nil)
			s.notifyAwaitingConfirmation(ctx)
			return nil
		}
		if ctx.control.PauseRequested() {
			s.transition(handle, agent.JobStatePaused, "paused", nil)
			return nil
		}
		if stopFired {
			// 停止令牌在检查点边界生效：停在最近检查点，等待用户恢复。
			s.transition(handle, agent.JobStatePaused, "paused", nil)
			return nil
		}
		if result.err == nil {
			run := result.outcome
			ctx.appendSession(map[string]any{
				"kind":       "main_run",
				"run":        runIndex,
				"phase":      phase.String(),
				"elapsed_ms": elapsedMillisOf(handle),
				"tool_calls": run.ToolCalls,
				"usage": map[string]any{
					"input":  run.Usage.Input,
					"output": run.Usage.Output,
					"total":  run.Usage.Total,
				},
				"budget_used": ctx.budget.Snapshot().Used,
			})
			s.recordUsage(handle, run.Usage)
			if trimmed := trimSpace(run.Text); trimmed != "" {
				lastStopText = run.Text
			}
			if s.verifyComplete(ctx) {
				outcomeOK = true
				outcome = nil
				break
			}
			progress := s.progressSnapshot(ctx)
			if progress > lastProgress {
				lastProgress = progress
				idleRuns = 0
			} else {
				idleRuns++
			}
			if run.ToolCalls == 0 {
				emptyRuns++
			} else {
				emptyRuns = 0
			}
			if idleRuns >= maxIdleContinuations || emptyRuns >= maxEmptyRuns {
				logJob(ctx, "main", phase, "", "continuation_stopped", map[string]string{
					"runs":  fmt.Sprint(runIndex),
					"empty": fmt.Sprint(emptyRuns),
				})
				outcomeOK = true
				outcome = nil
				break
			}
			logJob(ctx, "main", phase, "", "run_continue", map[string]string{
				"runs":  fmt.Sprint(runIndex),
				"idle":  fmt.Sprint(idleRuns),
				"empty": fmt.Sprint(emptyRuns),
			})
			// 续跑提示直接给出磁盘产物推导出的下一步动作；单纯重放主提示会让
			// 模型重复「只读状态、不写产物」的空转模式。
			carried = append([]llm.Message(nil), run.History...)
			carried = append(carried, llm.Message{
				Role: llm.RoleUser,
				Text: continuationNudge(ctx, "上一轮回复没有产生任何新的磁盘产物", run.ToolCalls == 0),
			})
			continue
		}

		runErr := result.err
		if runErr == nil {
			runErr = &agent.RunError{Kind: agent.RunErrorKindCancelled}
		}
		var runError *agent.RunError
		if !errors.As(runErr, &runError) {
			outcome = runErr
			outcomeOK = false
			break
		}
		if runError.Kind == agent.RunErrorKindMaxTurns {
			// 命中上限前产物可能已经全部就绪（例如最后一步刚发布成功），先按
			// 磁盘校验，避免为已完成的 Job 再烧一轮。
			if s.verifyComplete(ctx) {
				outcomeOK = true
				outcome = nil
				break
			}
			if CanContinueAfterMaxTurns(turnContinuations) {
				turnContinuations++
				logJob(ctx, "main", phase, "", "run_turn_limit", map[string]string{
					"runs":         fmt.Sprint(runIndex),
					"continuation": fmt.Sprint(turnContinuations),
					"max_turns":    fmt.Sprint(runError.Limit),
					"phase":        phase.String(),
				})
				// MaxTurns 不携带本轮历史；沿用上一轮的 carried 投影，补一条明确
				// 下一步的指令，避免模型从头重新扫描或重译。
				carried = append(carried, llm.Message{
					Role: llm.RoleUser,
					Text: continuationNudge(ctx,
						"上一轮达到单轮轮次上限，已完成产物均已落盘；先调用 job_status / read_review_summary 定位下一步，不要重新扫描或重译已完成块",
						false),
				})
				continue
			}
			limit := runError.Limit
			turnLimitGaveUp = &limit
			outcome = runErr
			outcomeOK = false
			break
		}
		retryable := runError.Kind == agent.RunErrorKindProvider && runError.Class.Retryable()
		if !retryable || !retryPolicy.Allows(providerRetries) {
			outcome = runErr
			outcomeOK = false
			break
		}
		attempt := providerRetries
		providerRetries++
		logJob(ctx, "main", phase, "", "run_retry", map[string]string{
			"attempt": fmt.Sprint(attempt + 1),
			"code":    runError.Code(),
		})
		if !backoffWithStop(retryPolicy, attempt, &stop) {
			if ctx.control.Cancelled() {
				code := "cancelled"
				s.transition(handle, agent.JobStateCancelled, "cancelled", &code)
			} else {
				s.transition(handle, agent.JobStatePaused, "paused", nil)
			}
			return nil
		}
		// 失败轮没有可带回的历史；保留上一轮 carried，补一条带动作的提示。
		carried = append(carried, llm.Message{
			Role: llm.RoleUser,
			Text: continuationNudge(ctx, "上一轮模型请求被服务端暂时拒绝，已按退避重试", false),
		})
	}

	if outcomeOK || outcome == nil {
		if s.verifyComplete(ctx) {
			s.transition(handle, agent.JobStateCompleted, "completed", nil)
			return nil
		}
		// 模型最后一轮的说明（常见于内容审核拒绝）直接附到用户可见原因：
		// 比笼统的 incomplete 更能解释「为什么不动」。
		excerpt := agent.SafeText(lastStopText, 200)
		stageCode, stagePhase, base := incompleteStage(ctx)
		code := stageCode
		message := base
		stepPhase := stagePhase
		if emptyRuns >= maxEmptyRuns && excerpt != "" {
			code = "model_declined"
			message = fmt.Sprintf("模型未调用工具即结束：%s", excerpt)
			stepPhase = phase
		} else if excerpt != "" {
			message = fmt.Sprintf("%s；模型说明：%s", base, excerpt)
		}
		_ = ctx.updateManifest(func(manifest *agent.Manifest) {
			manifest.Phase = stepPhase
			manifest.LastError = &agent.SafeError{Code: code, Message: message, Step: stepPhase.String()}
		})
		s.transition(handle, agent.JobStateNeedsAttention, message, &code)
		return nil
	}

	// 运行失败：续跑用尽后错误码仍是 max_turns，但用户可见原因说明续跑次数。
	var runError *agent.RunError
	code := "internal"
	message := agent.SafeText(outcome.Error(), 200)
	if errors.As(outcome, &runError) {
		code = runError.Code()
		if turnLimitGaveUp != nil {
			message = agent.SafeText(turnLimitExhaustedMessage(*turnLimitGaveUp, MaxTurnContinuations), 200)
		}
	}
	step := "run"
	if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
		step = manifest.Phase.String()
	}
	_ = ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.LastError = &agent.SafeError{Code: code, Message: message, Step: step}
	})
	s.transition(handle, agent.JobStateNeedsAttention, message, &code)
	return nil
}

// compactionFor 组装上下文压缩能力：压缩事件只写计数、耗时、保留范围与结果码。
func compactionFor(ctx *JobContext) agent.ContextCompactor {
	config := agent.NewCompactionConfig(ctx.budgetConfig, ctx.scope).
		WithScheduler(ctx.scheduler).
		WithTracker(ctx.budget).
		WithJournal(func(record agent.CompactionRecord) {
			phase := agent.PhaseTranslate
			if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
				phase = manifest.Phase
			}
			ctx.appendSession(map[string]any{
				"kind":       string(record.Event),
				"agent":      "main",
				"phase":      phase.String(),
				"before_est": record.BeforeTokens,
				"after_est":  record.AfterTokens,
				"keep_from":  record.KeepFrom,
				"retained":   record.Retained,
				"elapsed_ms": record.ElapsedMS,
				"code":       record.Code,
			})
		})
	client, err := ctx.model.NewClient()
	if err != nil {
		return nil
	}
	return agent.NewCompactor(client, config)
}

// incompleteStage 按磁盘产物定位卡住的阶段与用户可读原因；`None`（返回
// incomplete）表示定位失败。块级判定与派发、续跑提示共用同一套 gate。
func incompleteStage(ctx *JobContext) (code string, phase agent.Phase, message string) {
	chunkIDs, err := planIDsCached(ctx)
	if err != nil || len(chunkIDs) == 0 {
		return "incomplete_prepare", agent.PhasePrepareSource, "原文尚未完成分块"
	}
	skipped := map[string]struct{}{}
	if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
		for _, id := range manifest.SkippedChunks {
			skipped[id] = struct{}{}
		}
	}
	active := make([]string, 0, len(chunkIDs))
	for _, chunkID := range chunkIDs {
		if _, isSkipped := skipped[chunkID]; isSkipped {
			continue
		}
		active = append(active, chunkID)
	}
	versions := phaseVersions(ctx)
	scanned := 0
	for _, chunkID := range active {
		if readScanForProgressWith(ctx, chunkID, &versions) {
			scanned++
		}
	}
	if scanned < len(active) {
		return "incomplete_scan", agent.PhasePrepareSource,
			fmt.Sprintf("还有 %d 个分块未完成扫描", len(active)-scanned)
	}
	constraints, hasConstraints, _ := ctx.artifacts().ReadConstraints()
	if !hasConstraints || !constraints.Frozen {
		return "incomplete_constraints", agent.PhasePrepareConstraints, "术语与风格尚未冻结"
	}
	var pendingTranslate, pendingRework, pendingReview []string
	for _, chunkID := range active {
		gate := chunkGate(ctx, chunkID, &versions)
		switch {
		case !gate.DraftValid:
			pendingTranslate = append(pendingTranslate, chunkID)
		case gate.NeedsRework:
			pendingRework = append(pendingRework, chunkID)
		case !gate.ReviewPass:
			pendingReview = append(pendingReview, chunkID)
		}
	}
	if len(pendingTranslate) > 0 {
		// 全部未译块都在被拒清单：继续自动派发只会重复同样的拒绝，需要用户
		// 显式跳过后任务才能推进。
		refused := ctx.refusedMap()
		allRefused := true
		for _, chunkID := range pendingTranslate {
			if _, isRefused := refused[chunkID]; !isRefused {
				allRefused = false
				break
			}
		}
		if allRefused {
			return "content_refused", agent.PhaseTranslate, fmt.Sprintf(
				"%d 个分块当前模型无法处理（%s）：已重试仍被拒绝，可跳过这些分块后继续其余部分",
				len(pendingTranslate), joinIDs(pendingTranslate),
			)
		}
		return "incomplete_translate", agent.PhaseTranslate,
			fmt.Sprintf("还有 %d 个分块未翻译", len(pendingTranslate))
	}
	if len(pendingRework) > 0 || len(pendingReview) > 0 {
		limit := reworkLimit(ctx)
		rounds := ctx.control.ReworkMap()
		allExhausted := len(pendingRework) > 0
		for _, chunkID := range pendingRework {
			if rounds[chunkID] < limit {
				allExhausted = false
				break
			}
		}
		if allExhausted {
			return "rework_exhausted", agent.PhaseReview, fmt.Sprintf(
				"仍有 %d 块存在 major/critical 且返工额度已用尽，可手动继续后重试",
				len(pendingRework),
			)
		}
		return "incomplete_review", agent.PhaseReview,
			fmt.Sprintf("还有 %d 个分块未通过审查", len(pendingRework)+len(pendingReview))
	}
	global, hasGlobal, _ := ctx.artifacts().ReadGlobalReview()
	if !hasGlobal || !global.Passed {
		return "incomplete_global_review", agent.PhaseGlobalReview, "整体复核未完成或未通过"
	}
	return "incomplete_publish", agent.PhasePublish, "合并或发布未完成"
}

// joinIDs 用中文顿号连接块 ID（用户可见原因里的列举格式）。
func joinIDs(ids []string) string {
	result := ""
	for index, id := range ids {
		if index > 0 {
			result += "、"
		}
		result += id
	}
	return result
}

// progressSnapshot 是任务推进度的粗粒度快照：直接数磁盘产物（草稿、审查、冻结、
// 发布），只用于判断「续跑是否带来进展」，不是精确度量。
func (s *TranslationService) progressSnapshot(ctx *JobContext) uint64 {
	chunkIDs, err := planIDsCached(ctx)
	if err != nil {
		return 0
	}
	skipped := map[string]struct{}{}
	if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
		for _, id := range manifest.SkippedChunks {
			skipped[id] = struct{}{}
		}
	}
	versions := phaseVersions(ctx)
	var progress uint64
	for _, chunkID := range chunkIDs {
		if _, isSkipped := skipped[chunkID]; isSkipped {
			continue
		}
		// 扫描是 Pass 1 的主要工作量，计入进展避免扫描中途的续跑被误判无进展。
		if readScanForProgressWith(ctx, chunkID, &versions) {
			progress++
		}
		if _, found, err := readDraftForVerify(ctx, chunkID); err == nil && found {
			progress += 4
		}
		if _, found, err := readReviewForVerify(ctx, chunkID); err == nil && found {
			progress += 2
		}
	}
	artifacts := ctx.artifacts()
	if _, found, err := artifacts.ReadConstraints(); err == nil && found {
		progress += 8
	}
	if _, found, err := artifacts.ReadResult(); err == nil && found {
		progress += 16
	}
	return progress
}

// recordUsage 把一次运行的用量累计到 runtime 与 manifest（跨重启保留）。
func (s *TranslationService) recordUsage(handle *JobHandle, usage agent.TokenUsage) {
	handle.MutateRuntime(func(runtime *JobRuntime) { runtime.Usage.Add(usage) })
	_ = handle.Ctx.updateManifest(func(manifest *agent.Manifest) { manifest.Usage.Add(usage) })
}

// verifyComplete 是完成判据：全部块草稿结构校验通过 + 审查通过（版本匹配）+
// 整体复核通过 + 合并五项通过 + 正式结果 Complete。
func (s *TranslationService) verifyComplete(ctx *JobContext) bool {
	chunks, err := planChunks(ctx)
	if err != nil || len(chunks) == 0 {
		return false
	}
	// 用户跳过的块直接视为满足：不要求草稿 / 审查，也不参与合并校验（产物页
	// 行中已回退原文，与 computeMerge 同一口径）。
	skipped := map[string]struct{}{}
	if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
		for _, id := range manifest.SkippedChunks {
			skipped[id] = struct{}{}
		}
	}
	active := make([]translate.Chunk, 0, len(chunks))
	for _, chunk := range chunks {
		if _, isSkipped := skipped[chunk.ID]; isSkipped {
			continue
		}
		active = append(active, chunk)
	}
	if len(active) == 0 {
		return false
	}
	drafts := make([]translate.Draft, 0, len(active))
	reviews := make([]translate.Review, 0, len(active))
	for _, chunk := range active {
		draft, found, err := readDraftForVerify(ctx, chunk.ID)
		if err != nil || !found {
			return false
		}
		review, found, err := readReviewForVerify(ctx, chunk.ID)
		if err != nil || !found {
			return false
		}
		if review.DraftVersion != draft.Version || review.Verdict != translate.ReviewVerdictPass {
			return false
		}
		drafts = append(drafts, draft)
		reviews = append(reviews, review)
	}
	artifacts := ctx.artifacts()
	global, found, err := artifacts.ReadGlobalReview()
	if err != nil || !found || !global.Passed {
		return false
	}
	pages := translate.MergePages(active, drafts)
	exempt := kanaExemptTerms(ctx)
	target := ctx.targetLanguage
	report := translate.ValidateMergeWithPolicy(active, drafts, pages, &target, exempt)
	if !MergeReportOK(report) {
		return false
	}
	if translate.PublishStatusWithPolicy(active, drafts, reviews, &global, &target, exempt) != translate.PublishStatusComplete {
		return false
	}
	result, found, err := artifacts.ReadResult()
	return err == nil && found && result.Status == translate.PublishStatusComplete
}

// backoffWithStop 按重试策略退避；停止令牌取消时返回 false。
func backoffWithStop(policy agent.RetryPolicy, attempt uint32, stop *agent.CancelToken) bool {
	ctx, cancel := stop.Bind(context.Background())
	defer cancel()
	_, ok := agent.Backoff(ctx, policy, attempt, nil)
	return ok
}

// elapsedMillisOf 返回句柄创建至今的毫秒数。
func elapsedMillisOf(handle *JobHandle) uint64 {
	if handle == nil {
		return 0
	}
	return uint64(time.Since(handle.Started).Milliseconds())
}

// trimSpace 是 strings.TrimSpace 的薄包装（避免在热循环里反复取包名）。
func trimSpace(value string) string { return strings.TrimSpace(value) }
