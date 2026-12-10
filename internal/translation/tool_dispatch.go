// 子 Agent 派发：工具、规划、逐块运行与结果聚合（对应 Rust
// `translation/tools.rs` 的派发段与状态辅助）。
//
// 派发是**唯一**让子 Agent 消耗模型调用的入口：协调者只能经由
// `dispatch_scan` / `dispatch_translation` / `dispatch_review` 推进阶段。
// 三个派发共用同一套规划（复用短路、跳过 / 被拒短路、按块返工额度）、同一套
// 重试与终态分类，避免不同阶段对「块是否完成」「额度算谁的」出现口径漂移
// （ADR 0036 / 0038 / 0043 / 0051）。
package translation

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
	"github.com/gbandszxc/Pyxidanthera/internal/llm"
	"github.com/gbandszxc/Pyxidanthera/internal/translate"
)

// DispatchKind 是派发阶段：扫描 / 翻译 / 审查。
type DispatchKind int

const (
	// DispatchScan 是 Pass 1 扫描（ADR 0051）。
	DispatchScan DispatchKind = iota
	// DispatchTranslate 是 Pass 2 翻译。
	DispatchTranslate
	// DispatchReview 是 Pass 3 审查。
	DispatchReview
)

// role 返回该派发对应的子 Agent 角色。
func (k DispatchKind) role() agent.Role {
	switch k {
	case DispatchScan:
		return agent.RoleScanner
	case DispatchReview:
		return agent.RoleReviewer
	default:
		return agent.RoleTranslator
	}
}

// phase 返回该派发对应的业务阶段。
func (k DispatchKind) phase() agent.Phase {
	switch k {
	case DispatchScan:
		return agent.PhasePrepareConstraints
	case DispatchReview:
		return agent.PhaseReview
	default:
		return agent.PhaseTranslate
	}
}

// toolName 返回该派发的工具名（与资源契约逐字一致）。
func (k DispatchKind) toolName() string {
	switch k {
	case DispatchScan:
		return "dispatch_scan"
	case DispatchReview:
		return "dispatch_review"
	default:
		return "dispatch_translation"
	}
}

// description 返回该派发工具的描述。
func (k DispatchKind) description() string {
	switch k {
	case DispatchScan:
		return "派发扫描子 Agent 扫描指定块，返回每块状态、用量与问题数。"
	case DispatchReview:
		return "派发独立审查子 Agent 审查指定块，返回每块结论摘要。"
	default:
		return "派发翻译子 Agent 处理指定块，返回每块状态、用量与问题数。"
	}
}

// ChunkOutcome 是单块派发结果；字段名与 Rust serde 输出一致。
type ChunkOutcome struct {
	// ChunkID 是块 ID。
	ChunkID string `json:"chunk_id"`
	// Status 是块级终态（ok / skipped / content_refused / rework_limit /
	// unknown_outcome / permanent / too_large / content_filtered / failed /
	// paused / cancelled / budget_exhausted）。
	Status string `json:"status"`
	// Usage 是本块消耗的 token 用量。
	Usage agent.TokenUsage `json:"usage"`
	// IssueCount 是本块审查发现的问题数。
	IssueCount uint32 `json:"issue_count"`
	// Reused 表示产物已有效、本次没有请求模型。
	Reused bool `json:"reused,omitempty"`
	// Message 是安全摘要（不含原文 / 译文）。
	Message *string `json:"message,omitempty"`
	// Derived 是本块细分后派生的块 ID（仅缩块成功且全部通过时出现）。
	Derived []string `json:"derived,omitempty"`
}

// okOutcome 构造成功结果。
func okOutcome(chunkID string, usage agent.TokenUsage, issueCount uint32, reused bool) ChunkOutcome {
	return ChunkOutcome{ChunkID: chunkID, Status: "ok", Usage: usage, IssueCount: issueCount, Reused: reused}
}

// failedOutcome 构造块级失败结果；消息经安全截断（最多 200 字符）。
func failedOutcome(chunkID, status, message string) ChunkOutcome {
	safe := agent.SafeText(message, 200)
	return ChunkOutcome{ChunkID: chunkID, Status: status, Message: &safe}
}

// DispatchPlan 是一次派发的规划结果（副作用已在规划中落到 Control 的按块
// 返工计数上）。
type DispatchPlan struct {
	// Planned 是真正需要请求模型的块。
	Planned []string
	// Outcomes 是无需请求即可直接返回的块（复用 / 缺失 / 返工额度用尽）。
	Outcomes []ChunkOutcome
	// ReworkUsed 是本批消耗了返工额度的块。
	ReworkUsed []string
	// ReworkExhausted 是本批因额度用尽被拒的块。
	ReworkExhausted []string
	// ReworkCap 是当前每块额度（用于日志与返回）。
	ReworkCap uint32
}

// dispatchTool 构造派发工具。
func dispatchTool(ctx *JobContext, kind DispatchKind) agent.Tool {
	return agent.Tool{
		Name:        kind.toolName(),
		Description: kind.description(),
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"chunk_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
			"required":   []any{"chunk_ids"},
		},
		Run: func(runCtx context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			ids, err := argStrList(args, "chunk_ids")
			if err != nil {
				return "", err
			}
			return dispatchImpl(runCtx, ctx, kind, ids)
		},
	}
}

// dispatchImpl 执行一次派发：规划 → 并发请求模型 → 聚合块结果。
func dispatchImpl(_ context.Context, ctx *JobContext, kind DispatchKind, ids []string) (string, error) {
	// 暂停 / 等待确认：不派发，也不产生副作用。
	if ctx.control.Cancelled() {
		return toolResult(map[string]any{"status": "cancelled", "chunks": []ChunkOutcome{}})
	}
	if ctx.control.AwaitingConfirmation() {
		return toolResult(map[string]any{"status": "awaiting_confirmation", "chunks": []ChunkOutcome{}})
	}
	plan, ok := readPlan(ctx)
	if !ok {
		return "", toolError("not_prepared", "尚未准备原文")
	}
	known := make(map[string]struct{}, len(plan.Entries))
	for _, entry := range plan.Entries {
		known[entry.ID] = struct{}{}
	}
	unknown := make([]string, 0)
	for _, id := range ids {
		if _, exists := known[id]; !exists {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return "", toolErrorWith("unknown_chunk", "分块不在当前计划中，未执行任何派发",
			map[string]any{"unknown": unknown})
	}
	constraints, hasConstraints, err := readConstraints(ctx)
	if err != nil {
		return "", toolError("storage", err.Error())
	}
	if kind == DispatchTranslate && (!hasConstraints || !constraints.Frozen) {
		return "", toolError("constraints_not_frozen", "必须先调用 freeze_constraints 冻结术语与风格")
	}
	if kind == DispatchScan && hasConstraints && constraints.Frozen {
		// 约束已冻结后再派发扫描只会覆盖冻结依据：重扫必须走 reset_phase
		// （prepare_constraints 版本递增使旧 stamp 失效），而不是直接覆盖。
		return "", toolError("constraints_already_frozen",
			"术语与风格已冻结；需要重扫时先调用 reset_phase(prepare_constraints)")
	}
	versions := phaseVersions(ctx)
	planned, outcomes, reworkUsed, reworkCap, reworkExhausted, err := planDispatch(ctx, kind, ids, &versions)
	if err != nil {
		return "", err
	}
	if len(planned) > 0 {
		// 子任务并发由调度器统一约束（novel 闸 + 全局自适应闸，ADR 0050）：
		// 这里直接并发派发全部规划块，模型请求粒度在模型许可上排队。
		var (
			group   errgroup.Group
			mu      sync.Mutex
			results = make([]ChunkOutcome, 0, len(planned))
		)
		for _, id := range planned {
			group.Go(func() error {
				var chunkOutcomes []ChunkOutcome
				// 结果未知且不自动重放的块：直接返回，避免续跑时反复重发同一请求。
				if ctx.isUnknownBlocked(id) {
					chunkOutcomes = []ChunkOutcome{failedOutcome(id, "unknown_outcome",
						"上次请求结果未知，未自动重放；手动恢复任务后可重试")}
				} else {
					chunkOutcomes = dispatchOne(ctx, kind, id)
				}
				mu.Lock()
				results = append(results, chunkOutcomes...)
				mu.Unlock()
				// 块级失败从不作为 errgroup 错误返回：整批结果由 outcomes 汇总，
				// 只有全局性错误（permanent / budget_exhausted）才让整批 fatal。
				return nil
			})
		}
		_ = group.Wait()
		outcomes = append(outcomes, results...)
	}
	sort.SliceStable(outcomes, func(i, j int) bool { return outcomes[i].ChunkID < outcomes[j].ChunkID })
	// 只记录块 ID / 计数 / 预算，不含原文、译文。
	affected := make([]string, 0, len(outcomes))
	for _, outcome := range outcomes {
		if !outcome.Reused {
			affected = append(affected, outcome.ChunkID)
		}
	}
	budget := ctx.budget.Snapshot()
	reworkDetail := make([]string, 0, len(reworkUsed))
	for _, id := range reworkUsed {
		reworkDetail = append(reworkDetail, fmt.Sprintf("%s=%d/%d", id, ctx.control.ReworkRounds(id), reworkCap))
	}
	logToolInfo(ctx, agent.Role("coordinator"), kind.phase(), "", kind.toolName(), map[string]string{
		"affected":         strings.Join(affected, ","),
		"budget_used":      fmt.Sprintf("%d", budget.Used),
		"budget_limit":     fmt.Sprintf("%d", budget.Limit),
		"rework":           strings.Join(reworkDetail, ","),
		"rework_limit":     fmt.Sprintf("%d", reworkCap),
		"rework_exhausted": strings.Join(reworkExhausted, ","),
	})
	// 只有全局性错误才让整批 fatal。单块结果未知（unknown_outcome）只标记该块，
	// 其余块照常返回——否则一次网络抖动就会让协调者重派整批，反复烧调用预算。
	fatal := false
	paused := false
	for _, outcome := range outcomes {
		if outcome.Status == "permanent" || outcome.Status == "budget_exhausted" {
			fatal = true
		}
		if outcome.Status == "paused" {
			paused = true
		}
	}
	_ = ctx.refreshCounts()
	status := "ok"
	if fatal {
		status = "fatal"
	} else if paused {
		status = "paused"
	}
	return toolResult(map[string]any{"status": status, "fatal": fatal, "chunks": outcomes})
}

// planDispatch 逐块规划「是否派发 / 是否消耗返工额度」。
//
// 返工轮次按块计费：只有「本身就需要返工」的块消耗额度，首次翻译与
// `revise_draft` 都不消耗。单块额度用尽只让该块返回 rework_limit，不影响同批
// 其他块；也不会升级为 fatal（fatal 只由 permanent / budget_exhausted 触发）。
func planDispatch(ctx *JobContext, kind DispatchKind, ids []string, versions *PhaseVersions) (
	planned []string, outcomes []ChunkOutcome, reworkUsed []string, reworkCap uint32, reworkExhausted []string, err error,
) {
	// 防线纵深：工具入口已去重，这里再兜一次底——同一批里同一块只规划一次，
	// 否则两个并发 dispatchOne 会对同一块重复请求模型（双倍 token、草稿版本
	// 的读改写竞争）。
	ids = dedupStrings(ids)
	// 用户跳过的块来自 manifest（同步读取）：派发规划在请求模型之前短路，
	// manifest 读取失败按「无跳过清单」处理，让块走正常派发判定。
	skipped := map[string]struct{}{}
	if manifest, readErr := ctx.readManifest(); readErr == nil {
		for _, id := range manifest.SkippedChunks {
			skipped[id] = struct{}{}
		}
	}
	reworkCap = reworkLimit(ctx)
	exempt := kanaExemptTerms(ctx)
	reworkSet := map[string]struct{}{}
	if kind == DispatchTranslate {
		targets, targetsErr := reworkTargets(ctx, versions, ids)
		if targetsErr != nil {
			return nil, nil, nil, 0, nil, targetsErr
		}
		for _, id := range targets {
			reworkSet[id] = struct{}{}
		}
	}
	for _, id := range ids {
		// 派发短路（Translate / Review 两种派发都适用）：用户跳过 / 模型拒绝
		// 的块不再请求模型——不消耗预算、不计 fatal / failed，同批其他块照常。
		if _, isSkipped := skipped[id]; isSkipped {
			outcomes = append(outcomes, failedOutcome(id, "skipped", "已跳过（用户跳过被拒块）"))
			continue
		}
		if ctx.isRefused(id) {
			outcomes = append(outcomes, failedOutcome(id, "content_refused",
				"该块此前被模型拒绝（content_refused），不再自动重派"))
			continue
		}
		chunk, found, readErr := readChunk(ctx, id)
		if readErr != nil {
			return nil, nil, nil, 0, nil, toolError("storage", readErr.Error())
		}
		if !found {
			outcomes = append(outcomes, failedOutcome(id, "failed", "分块缺失"))
			continue
		}
		draft, hasDraft, draftErr := readDraft(ctx, id)
		if draftErr != nil {
			return nil, nil, nil, 0, nil, toolError("storage", draftErr.Error())
		}
		review, hasReview, reviewErr := readReview(ctx, id)
		if reviewErr != nil {
			return nil, nil, nil, 0, nil, toolError("storage", reviewErr.Error())
		}
		draftPtr := draftOrNil(draft, hasDraft)
		draftValid := hasDraft && stamped(ctx, "draft", id, versions.Translate) &&
			len(translate.ValidateDraftWithPolicy(&chunk, draftPtr, &ctx.targetLanguage, exempt)) == 0
		reviewValid := hasReview && stamped(ctx, "review", id, versions.Review) &&
			draftPtr != nil && review.DraftVersion == draft.Version
		switch kind {
		case DispatchTranslate:
			needs := !draftValid ||
				(draftPtr != nil && draft.NeedsRepair) ||
				(reviewValid && review.Verdict == translate.ReviewVerdictNeedsFix)
			if !needs {
				var usage agent.TokenUsage
				if draftPtr != nil {
					usage = agentUsage(draft.Usage)
				}
				outcomes = append(outcomes, okOutcome(id, usage, 0, true))
				continue
			}
			_, isRework := reworkSet[id]
			if isRework && !ctx.control.TryReserveRework(id, reworkCap) {
				reworkExhausted = append(reworkExhausted, id)
				outcomes = append(outcomes, failedOutcome(id, "rework_limit",
					"该块返工轮次已用尽，可手动继续任务后重试"))
				continue
			}
			if isRework {
				reworkUsed = append(reworkUsed, id)
			}
			planned = append(planned, id)
		case DispatchReview:
			if reviewValid {
				outcomes = append(outcomes, okOutcome(id, agent.TokenUsage{}, 0, true))
				continue
			}
			planned = append(planned, id)
		case DispatchScan:
			// 复用 freeze 的同款口径：scan 产物存在且带当前
			// prepare_constraints 版本戳才算有效（reset_phase 递增版本即
			// 全量失效，re-scan 由此接管）。
			_, scanFound, scanErr := readScan(ctx, id)
			if scanErr != nil {
				return nil, nil, nil, 0, nil, toolError("storage", scanErr.Error())
			}
			if scanFound && stamped(ctx, "scan", id, versions.PrepareConstraints) {
				outcomes = append(outcomes, okOutcome(id, agent.TokenUsage{}, 0, true))
				continue
			}
			planned = append(planned, id)
		}
	}
	return planned, outcomes, reworkUsed, reworkCap, reworkExhausted, nil
}

// draftOrNil 把「存在标记」转换为指针；不存在返回 nil（Rust `Option<&Draft>`）。
func draftOrNil(draft translate.Draft, found bool) *translate.Draft {
	if !found {
		return nil
	}
	return &draft
}

// reviewOrNil 把「存在标记」转换为指针；不存在返回 nil。
func reviewOrNil(review translate.Review, found bool) *translate.Review {
	if !found {
		return nil
	}
	return &review
}

// ChunkGate 是单块完成度判定（与 `translate.GateFrom` 同型，供本包其它单元
// 与测试直接引用）。
type ChunkGate = translate.ChunkGate

// chunkGate 读取磁盘产物并计算单块完成度判定。
func chunkGate(ctx *JobContext, chunkID string, versions *PhaseVersions) ChunkGate {
	chunk, hasChunk, _ := readChunk(ctx, chunkID)
	draft, hasDraft, _ := readDraft(ctx, chunkID)
	review, hasReview, _ := readReview(ctx, chunkID)
	exempt := kanaExemptTerms(ctx)
	var chunkPtr *translate.Chunk
	if hasChunk {
		chunkPtr = &chunk
	}
	return translate.GateFrom(
		chunkPtr,
		draftOrNil(draft, hasDraft),
		hasDraft && stamped(ctx, "draft", chunkID, versions.Translate),
		reviewOrNil(review, hasReview),
		hasReview && stamped(ctx, "review", chunkID, versions.Review),
		&ctx.targetLanguage,
		exempt,
	)
}

// reworkTargets 返回需要返工的块（与 `chunkGate.needs_rework` 同一口径）。
func reworkTargets(ctx *JobContext, versions *PhaseVersions, ids []string) ([]string, error) {
	targets := make([]string, 0, len(ids))
	for _, id := range ids {
		if chunkGate(ctx, id, versions).NeedsRework {
			targets = append(targets, id)
		}
	}
	return targets, nil
}

// reworkLimit 返回每块允许的返工轮次（设置值，钳制到 0~5）。
//
// 派发检查、`job_status` 与收尾判据共用同一口径，避免三处对「额度是多少」
// 不一致。
func reworkLimit(ctx *JobContext) uint32 {
	return uint32(clampInt64(ctx.settings.TranslationAgentReworkRounds, 0, 5))
}

// dispatchOne 处理单个块：重试、缩块、取消与暂停。
func dispatchOne(ctx *JobContext, kind DispatchKind, chunkID string) []ChunkOutcome {
	policy := retryPolicy(ctx)
	var attempt uint32
	splitDone := false
	for {
		if ctx.control.Cancelled() {
			return []ChunkOutcome{failedOutcome(chunkID, "cancelled", "任务已取消")}
		}
		if ctx.control.PauseRequested() || ctx.control.AwaitingConfirmation() {
			return []ChunkOutcome{failedOutcome(chunkID, "paused", "已暂停派发")}
		}
		started := time.Now()
		chunkChars := uint32(0)
		if chunk, found, err := readChunk(ctx, chunkID); err == nil && found {
			chunkChars = chunk.Chars
		}
		var result agent.TokenUsage
		var runErr error
		switch kind {
		case DispatchScan:
			result, runErr = runScanner(ctx, chunkID)
		case DispatchTranslate:
			result, runErr = runTranslator(ctx, chunkID)
		case DispatchReview:
			result, runErr = runReviewer(ctx, chunkID)
		}
		if runErr == nil {
			ctx.appendSession(map[string]any{
				"kind":       "subtask_" + subtaskKind(kind) + "_done",
				"chunk":      chunkID,
				"chars":      chunkChars,
				"elapsed_ms": time.Since(started).Milliseconds(),
				"usage": map[string]any{
					"input":  result.Input,
					"output": result.Output,
					"total":  result.Total,
				},
				"attempt": attempt,
			})
			_ = ctx.touchCheckpoint(kind.phase())
			issueCount := uint32(0)
			if review, found, err := readReview(ctx, chunkID); err == nil && found {
				issueCount = uint32(len(review.Issues))
			}
			return []ChunkOutcome{okOutcome(chunkID, result, issueCount, false)}
		}
		var runError *agent.RunError
		if !asRunError(runErr, &runError) {
			runError = &agent.RunError{Kind: agent.RunErrorKindInternal, Message: runErr.Error()}
		}
		class := classifyRunError(runError)
		code := runError.Code()
		elapsed := time.Since(started).Milliseconds()
		logToolWarn(ctx, kind.role(), kind.phase(), chunkID, "subtask_failed", map[string]string{
			"code":       code,
			"class":      string(class),
			"attempt":    fmt.Sprintf("%d", attempt),
			"elapsed_ms": fmt.Sprintf("%d", elapsed),
		})
		message := agent.SafeText(runError.Error(), 200)
		ctx.appendSession(map[string]any{
			"kind":       "subtask_failed",
			"chunk":      chunkID,
			"chars":      chunkChars,
			"elapsed_ms": elapsed,
			"attempt":    attempt,
			"code":       code,
			"class":      string(class),
		})
		_ = ctx.updateManifest(func(manifest *agent.Manifest) {
			manifest.LastError = &agent.SafeError{
				Code:    code,
				Message: message,
				Step:    kind.phase().String(),
			}
		})
		switch class {
		case llm.FailurePermanent:
			return []ChunkOutcome{failedOutcome(chunkID, "permanent", code+"：需要修正设置后重试")}
		case llm.FailureUnknownOutcome:
			if !ctx.settings.TranslationAgentReplayUnknown {
				ctx.blockUnknown(chunkID)
				return []ChunkOutcome{failedOutcome(chunkID, "unknown_outcome",
					"请求结果未知，按设置不自动重放")}
			}
			if !policy.Allows(attempt) {
				return []ChunkOutcome{failedOutcome(chunkID, "unknown_outcome",
					"请求结果未知且重试次数用尽")}
			}
			attempt++
			if !waitBackoff(ctx, policy, attempt-1) {
				return []ChunkOutcome{failedOutcome(chunkID, terminalStatus(ctx), "重试等待已中止")}
			}
			continue
		case llm.FailureInputTooLarge, llm.FailureOutputTruncated:
			if !splitDone {
				splitDone = true
				derived, splitStatus := splitChunk(ctx, chunkID)
				if splitStatus == "" {
					outcomes := make([]ChunkOutcome, 0, len(derived))
					for _, id := range derived {
						outcomes = append(outcomes, dispatchOne(ctx, kind, id)...)
					}
					allOK := true
					for _, outcome := range outcomes {
						if outcome.Status != "ok" {
							allOK = false
							break
						}
					}
					if allOK && len(outcomes) > 0 {
						outcomes[0].Derived = derived
					}
					return outcomes
				}
				return []ChunkOutcome{failedOutcome(chunkID, splitStatus, "输入或输出超限且无法继续细分")}
			}
			return []ChunkOutcome{failedOutcome(chunkID, "too_large", "输入或输出超限且无法继续细分")}
		case llm.FailureContentFiltered:
			// 内容过滤存在采样随机性：原样退避重发有机会通过；重试耗尽后以
			// 明确错误码转人工（更换模型 / 网关）。
			if !policy.Allows(attempt) {
				return []ChunkOutcome{failedOutcome(chunkID, "content_filtered",
					"内容被模型服务过滤，重试次数已用尽；请更换模型或网关")}
			}
			attempt++
			if !waitBackoff(ctx, policy, attempt-1) {
				return []ChunkOutcome{failedOutcome(chunkID, terminalStatus(ctx), "重试等待已中止")}
			}
			continue
		case llm.FailureContentRefused:
			// 子 Agent 按内容政策显式拒绝：采样有随机性，第一次被拒可能是偶发，
			// 立即原样重试一次（不做退避——内容拒绝与负载无关）；仍被拒视为
			// 确定性拒绝，阻塞本块并快速失败。不升级整批 fatal（同批其他块
			// 照常），等用户决定跳过（ADR 0043）。
			if attempt == 0 {
				attempt++
				continue
			}
			reason, _, _ := runError.Refusal()
			if reason == "" {
				reason = "content_policy"
			}
			ctx.blockRefused(chunkID, reason)
			return []ChunkOutcome{failedOutcome(chunkID, "content_refused",
				"当前模型无法处理该块内容（已重试 1 次）。可选择跳过该块继续翻译其余部分")}
		case llm.FailureRetryable, llm.FailureNotSent:
			if !policy.Allows(attempt) {
				return []ChunkOutcome{failedOutcome(chunkID, "failed", code+"：重试次数用尽")}
			}
			attempt++
			if !waitBackoff(ctx, policy, attempt-1) {
				return []ChunkOutcome{failedOutcome(chunkID, terminalStatus(ctx), "重试等待已中止")}
			}
			continue
		default: // FailureInvalidToolArgs / FailureReviewIssues
			return []ChunkOutcome{failedOutcome(chunkID, "failed", code+"：子任务未能提交有效产物")}
		}
	}
}

// subtaskKind 返回会话记录的块类型后缀（scan / translate / review）。
func subtaskKind(kind DispatchKind) string {
	switch kind {
	case DispatchScan:
		return "scan"
	case DispatchReview:
		return "review"
	default:
		return "translate"
	}
}

// asRunError 是 errors.As 的轻量包装（避免为单处断言引入额外 import 别名）。
func asRunError(err error, target **agent.RunError) bool {
	if typed, ok := err.(*agent.RunError); ok {
		*target = typed
		return true
	}
	return false
}

// waitBackoff 等待一次退避；等待可被任务取消中断。返回 false 表示不应再重试。
func waitBackoff(ctx *JobContext, policy agent.RetryPolicy, attempt uint32) bool {
	waitCtx, cancel := ctx.control.CancelToken().Bind(context.Background())
	defer cancel()
	_, ok := agent.Backoff(waitCtx, policy, attempt, nil)
	return ok
}

// terminalStatus 返回「等待被中止」时的块终态：取消优先于暂停。
func terminalStatus(ctx *JobContext) string {
	if ctx.control.Cancelled() {
		return "cancelled"
	}
	return "paused"
}

// retryPolicy 是运行层重试策略：子任务重试与主 Agent 的可重试失败共用同一组
// 设置。
func retryPolicy(ctx *JobContext) agent.RetryPolicy {
	return agent.NewRetryPolicy(
		uint32(clampInt64(ctx.settings.TranslationAgentRetryLimit, 0, 5)),
		uint64(max(ctx.settings.TranslationAgentBackoffBaseMS, 1)),
		uint64(clampInt64(ctx.settings.TranslationAgentBackoffMaxSeconds, 10, 600))*1_000,
	)
}

// classifyRunError 把运行错误映射为失败分类（决定派发层的重试 / 缩块 / 阻塞）。
func classifyRunError(runErr *agent.RunError) llm.FailureClass {
	if runErr == nil {
		return llm.FailurePermanent
	}
	switch runErr.Kind {
	case agent.RunErrorKindCancelled, agent.RunErrorKindBudgetExceeded, agent.RunErrorKindInternal:
		return llm.FailurePermanent
	case agent.RunErrorKindNoProgress, agent.RunErrorKindMaxTurns, agent.RunErrorKindInvalidToolArgs:
		return llm.FailureInvalidToolArgs
	case agent.RunErrorKindInputTooLarge:
		return llm.FailureInputTooLarge
	case agent.RunErrorKindCompactionFailed:
		return llm.FailureRetryable
	case agent.RunErrorKindProvider:
		return runErr.Class
	case agent.RunErrorKindRefused:
		return llm.FailureContentRefused
	default:
		return llm.FailurePermanent
	}
}

// summaryValue 从一行失败摘要中提取 `key=` 的值：值到行尾或下一个「空白 + 键
// + =」token 为止；键前必须是行首或空白，避免 `sub_reason=` 误匹配 `reason=`。
func summaryValue(line, key string) (string, bool) {
	needle := key + "="
	from := 0
	for {
		offset := strings.Index(line[from:], needle)
		if offset < 0 {
			return "", false
		}
		at := from + offset
		atBoundary := at == 0
		if !atBoundary {
			if previous, _ := utf8.DecodeLastRuneInString(line[:at]); unicode.IsSpace(previous) {
				atBoundary = true
			}
		}
		start := at + len(needle)
		if atBoundary {
			rest := line[start:]
			end := len(rest)
			for index, ch := range rest {
				if unicode.IsSpace(ch) && looksLikeSummaryKey(rest[index+utf8.RuneLen(ch):]) {
					end = index
					break
				}
			}
			return strings.TrimRightFunc(rest[:end], unicode.IsSpace), true
		}
		from = start
	}
}

// looksLikeSummaryKey 判断空白之后是否紧跟「键 =」形式的 token（键为字母 /
// 数字 / 下划线 / 连字符）。
func looksLikeSummaryKey(text string) bool {
	seenKeyChar := false
	for _, ch := range text {
		if unicode.IsSpace(ch) {
			return false
		}
		if ch == '=' {
			return seenKeyChar
		}
		if unicode.IsLetter(ch) || unicode.IsNumber(ch) || ch == '_' || ch == '-' {
			seenKeyChar = true
			continue
		}
		return false
	}
	return false
}

// parseFailureSummary 解析子 Agent 最终文本中的失败摘要（translator.md /
// reviewer.md 的失败上报格式）：`chunk_id=<ID> status=failed reason=<原因码>
// detail=<说明>`。
//
// 逐行查找含 `status=failed` 的行；`reason` / `detail` 的值到行尾或下一个键
// token 为止，`detail` 经安全截断（最多 200 字符）。缺少 `reason=` 键的行不
// 视为失败摘要。返回（原因码, 说明）。
func parseFailureSummary(text string) (reason, detail string, ok bool) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if !strings.Contains(line, "status=failed") {
			continue
		}
		parsed, found := summaryValue(line, "reason")
		if !found {
			continue
		}
		detailText := ""
		if value, hasDetail := summaryValue(line, "detail"); hasDetail {
			detailText = value
		}
		return strings.TrimSpace(parsed), agent.SafeText(detailText, 200), true
	}
	return "", "", false
}

// reasonIndicatesRefusal 判断原因码是否指向内容政策拒绝：子 Agent 不上报内容，
// 只能按原因码识别。
func reasonIndicatesRefusal(reason string) bool {
	markers := [...]string{"polic", "prohibited", "refus", "safety", "违规", "政策"}
	lower := strings.ToLower(reason)
	for _, marker := range markers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// chunkCurrentWork 返回子任务的预览归属：页码取本块首个片段（块不跨页），块
// ID 直接使用。
func chunkCurrentWork(chunk *translate.Chunk, role agent.Role) agent.CurrentWork {
	var page *uint32
	if chunk != nil && len(chunk.Segments) > 0 {
		if pageValue, _, _, ok := translate.ParseSegmentID(chunk.Segments[0].ID); ok {
			page = new(pageValue)
		}
	}
	var chunkID *string
	if chunk != nil {
		chunkID = &chunk.ID
	}
	return agent.CurrentWorkFor(role, page, chunkID)
}

// accumulateUsage 把一次子运行的用量累加到任务预算与 manifest 快照。
func accumulateUsage(ctx *JobContext, usage agent.TokenUsage) {
	ctx.addUsage(usage)
	snapshot := ctx.budget.Snapshot()
	_ = ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.Usage.Add(usage)
		manifest.Attempts.ModelCalls = snapshot.Used
		manifest.Attempts.ManualExtra = snapshot.ManualExtra
	})
}

// childCancel 返回子运行使用的统一取消令牌（父任务取消即传播）。
func childCancel(ctx *JobContext) agent.CancelToken {
	return ctx.control.CancelToken().Child()
}

// plannedChunkCount 返回计划中的块数（包括细分后的派生块）。
func plannedChunkCount(ctx *JobContext) int {
	chunks, err := planChunks(ctx)
	if err != nil {
		return 0
	}
	return len(chunks)
}

// mergeReport 读取合并报告（测试 / 诊断用）。
func mergeReport(ctx *JobContext) (translate.MergeReport, bool) {
	report, found, err := ctx.artifacts().ReadMergeReport()
	if err != nil {
		return translate.MergeReport{}, false
	}
	return report, found
}

// computeCounts 重算任务计数：待办分类与计数共享同一轮逐块判定。
func computeCounts(ctx *JobContext) agent.JobCounts {
	_, counts := scanPendingAndCounts(ctx)
	return counts
}

// allChunkIDs 返回已落盘的全部块 ID。
func allChunkIDs(ctx *JobContext) []string {
	ids, err := listChunks(ctx)
	if err != nil {
		return nil
	}
	return ids
}
