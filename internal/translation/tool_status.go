// 阶段重置与任务状态：重置按依赖使下游失效，状态读出待办分类与计数。
package translation

import (
	"context"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
	"github.com/gbandszxc/Pyxidanthera/internal/translate"
)

// resetPhaseTool 构造 `reset_phase`：按依赖使目标阶段及下游产物失效。
func resetPhaseTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "reset_phase",
		Description: "按依赖使目标阶段及下游产物失效；保留上游产物，不清预算与重试记录。若有结果未知的块，继续处理其他块并等待用户恢复任务。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"phase": map[string]any{
					"type": "string",
					"enum": []string{"prepare_source", "prepare_constraints", "translate", "review", "global_review"},
				},
				"reason": map[string]any{"type": "string"},
			},
			"required": []string{"phase"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			phase, err := resetPhaseArg(args)
			if err != nil {
				return "", err
			}
			if ctx.hasUnknownBlocks() {
				return "", toolError("unknown_outcome", "部分块的请求结果未知，保留现有产物，继续处理未阻塞的块；阻塞块等待用户继续任务")
			}
			reason, _ := args["reason"].(string)
			versions := resetPhaseVersions(ctx, phase)
			ctx.control.NoteReset(phase, reason)
			if phase == agent.PhasePrepareSource {
				// 原文或切分策略变化：重新解析并按新阶段版本重建计划。
				if _, err := prepareSourceImpl(ctx); err != nil {
					return "", err
				}
			}
			recordResetNote(ctx, phase, reason)
			_ = ctx.refreshCounts()
			return toolResult(map[string]any{
				"reset": phase.String(),
				"versions": map[string]any{
					"prepare_source":      versions.PrepareSource,
					"prepare_constraints": versions.PrepareConstraints,
					"translate":           versions.Translate,
					"review":              versions.Review,
					"global_review":       versions.GlobalReview,
				},
				"budget_preserved": true,
			})
		},
	}
}

// resetPhaseArg 解析阶段参数；`repair` 归入翻译组，`publish` 归入复核组。
func resetPhaseArg(args map[string]any) (agent.Phase, error) {
	raw, ok := args["phase"].(string)
	if !ok {
		return "", toolError("invalid_args", "phase 无效：None")
	}
	switch raw {
	case "prepare_source":
		return agent.PhasePrepareSource, nil
	case "prepare_constraints":
		return agent.PhasePrepareConstraints, nil
	case "translate", "repair":
		return agent.PhaseTranslate, nil
	case "review":
		return agent.PhaseReview, nil
	case "global_review", "publish":
		return agent.PhaseGlobalReview, nil
	default:
		return "", toolError("invalid_args", "phase 无效："+quoteOptional(raw))
	}
}

// recordResetNote 把本次重置追加进 `checkpoints/reset-notes.json`（最近 50 条）。
func recordResetNote(ctx *JobContext, phase agent.Phase, reason string) {
	notes, _ := readJSONAt[[]map[string]any](ctx.store, resetNotesPath)
	notes = append(notes, map[string]any{
		"phase":  phase.String(),
		"reason": agent.SafeText(reason, 200),
		"at":     nowStamp(),
	})
	if len(notes) > 50 {
		notes = notes[len(notes)-50:]
	}
	_ = writeJSONAt(ctx.store, resetNotesPath, notes)
}

// pendingState 是磁盘产物推导出的待办清单。
//
// `job_status` 与续跑提示共用同一套判定，避免模型在续跑时凭历史回忆猜测剩余
// 工作。
type PendingState struct {
	ChunkIDs         []string `json:"chunk_ids"`
	PendingScan      []string `json:"pending_scan"`
	PendingTranslate []string `json:"pending_translate"`
	// PendingRework 是草稿有效但需要返工（审查 needs_fix，或草稿标了 needs_repair）。
	PendingRework     []string `json:"pending_rework"`
	PendingReview     []string `json:"pending_review"`
	ConstraintsFrozen bool     `json:"constraints_frozen"`
	Published         bool     `json:"published"`
}

// pendingState 返回当前待办分类。
func pendingState(ctx *JobContext) PendingState {
	state, _ := scanPendingAndCounts(ctx)
	return state
}

// scanPendingAndCounts 一轮逐块扫描同时产出待办分类与计数。
//
// `pendingState` 与 `computeCounts` 的唯一实现：块集合取自计划缓存（不再逐块
// 读盘反序列化原文），循环内每块一次 gate 判定 + 一次扫描检查，同步累加两侧
// 所需结果。两个口径的判定与各自单独调用时完全一致（同一份 chunkGate）。
func scanPendingAndCounts(ctx *JobContext) (PendingState, agent.JobCounts) {
	versions := phaseVersions(ctx)
	chunkIDs, err := planIDsCached(ctx)
	if err != nil {
		chunkIDs = nil
	}
	state := PendingState{ChunkIDs: chunkIDs}
	manifest, manifestErr := ctx.readManifest()
	skipped := make(map[string]struct{})
	if manifestErr == nil && manifest != nil {
		for _, id := range manifest.SkippedChunks {
			skipped[id] = struct{}{}
		}
	}
	var translated, reviewed, needsRepair uint32
	for _, chunkID := range state.ChunkIDs {
		if _, isSkipped := skipped[chunkID]; isSkipped {
			continue
		}
		if !readScanForProgressWith(ctx, chunkID, &versions) {
			state.PendingScan = append(state.PendingScan, chunkID)
		}
		gate := chunkGate(ctx, chunkID, &versions)
		switch {
		case !gate.DraftValid:
			state.PendingTranslate = append(state.PendingTranslate, chunkID)
		case gate.NeedsRework:
			state.PendingRework = append(state.PendingRework, chunkID)
		case !gate.ReviewPass:
			state.PendingReview = append(state.PendingReview, chunkID)
		}
		if gate.DraftValid {
			translated++
		}
		if gate.ReviewPass {
			reviewed++
		}
		if gate.NeedsRework {
			needsRepair++
		}
	}
	// 约束文件只解析一次，同时供「已冻结」判定与术语计数。
	constraints, hasConstraints, constraintsErr := readConstraints(ctx)
	_ = constraintsErr
	state.ConstraintsFrozen = hasConstraints && constraints.Frozen
	// 发布产物只做存在性检查：result.json 含全部页译文，全量反序列化只为了
	// 存在性在计数热路径上过于昂贵；文件损坏的分辨留给完成判据的读路径。
	state.Published = ctx.store != nil && ctx.store.Exists(translate.ResultPath)
	terms := uint32(0)
	if hasConstraints {
		terms = uint32(len(constraints.Terms))
	}
	// 计划尚未落盘时保留启动时的估算块数，避免状态切换把计数清成 0。
	plannedChunks := uint32(len(chunkIDs))
	if plannedChunks == 0 && manifest != nil {
		plannedChunks = manifest.Counts.Chunks
	}
	pages := uint32(0)
	if manifest != nil {
		pages = manifest.Counts.Pages
	}
	skippedCount := uint32(0)
	for _, chunkID := range chunkIDs {
		if _, isSkipped := skipped[chunkID]; isSkipped {
			skippedCount++
		}
	}
	counts := agent.JobCounts{
		Pages:       pages,
		Chunks:      plannedChunks,
		Translated:  translated,
		Reviewed:    reviewed,
		NeedsRepair: needsRepair,
		Terms:       terms,
		Skipped:     skippedCount,
	}
	return state, counts
}

// jobStatusTool 构造 `job_status`：读取任务状态、阶段、计数、预算与待办块。
func jobStatusTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "job_status",
		Description: "读取任务状态、阶段、计数、预算与待办块。",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}},
		Run: func(_ context.Context, _ string) (string, error) {
			manifest, err := ctx.readManifest()
			if err != nil {
				return "", storageError(err)
			}
			if manifest == nil {
				return "", toolError("storage", "manifest 缺失")
			}
			state, counts := scanPendingAndCounts(ctx)
			budget := agent.BudgetSnapshot{}
			if ctx.budget != nil {
				budget = ctx.budget.Snapshot()
			}
			scope := ctx.scopeRef()
			return toolResult(map[string]any{
				"job_id":          scope.JobID,
				"state":           manifest.State.String(),
				"phase":           manifest.Phase.String(),
				"target_language": ctx.targetLanguage,
				"counts": map[string]any{
					"pages":        counts.Pages,
					"chunks":       counts.Chunks,
					"translated":   counts.Translated,
					"reviewed":     counts.Reviewed,
					"needs_repair": counts.NeedsRepair,
					"terms":        counts.Terms,
				},
				"constraint_version": manifest.ConstraintVersion,
				"budget": map[string]any{
					"used":         budget.Used,
					"limit":        budget.Limit,
					"remaining":    budget.Remaining,
					"manual_extra": budget.ManualExtra,
				},
				"chunk_ids":             state.ChunkIDs,
				"pending_scan":          state.PendingScan,
				"pending_translate":     state.PendingTranslate,
				"pending_rework":        state.PendingRework,
				"pending_review":        state.PendingReview,
				"awaiting_confirmation": ctx.control.AwaitingConfirmation(),
				"rework_by_chunk":       ctx.control.ReworkMap(),
				"rework_limit":          reworkLimit(ctx),
				// 兼容旧前端：所有块已用轮次的最大值。
				"rework_rounds": ctx.control.MaxReworkRounds(),
				"split_depth":   ctx.settings.TranslationAgentSplitDepth,
			})
		},
	}
}

// readDraftForVerify 读取单块草稿（完成判据用）。
func readDraftForVerify(ctx *JobContext, chunkID string) (translate.Draft, bool, error) {
	return readDraft(ctx, chunkID)
}

// readReviewForVerify 读取单块审查结论（完成判据用）。
func readReviewForVerify(ctx *JobContext, chunkID string) (translate.Review, bool, error) {
	return readReview(ctx, chunkID)
}
