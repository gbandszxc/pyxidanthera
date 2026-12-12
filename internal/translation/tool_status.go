// 阶段重置与任务状态：重置按依赖使下游失效，状态读出待办分类与计数。
package translation

import (
	"context"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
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
			versions, err := resetPhaseVersions(ctx, phase)
			if err != nil {
				return "", storageError(err)
			}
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

// PendingState 是磁盘产物推导出的待办清单。
//
// `job_status` 与续跑提示共用同一套判定，避免模型在续跑时凭历史回忆猜测剩余
// 工作。
type PendingState struct {
	// 续跑指令和进度与待办取自同一次扫描，内部字段不进入工具响应。
	progress          uint64
	phase             agent.Phase
	constraintVersion uint64
	ChunkIDs          []string `json:"chunk_ids"`
	PendingScan       []string `json:"pending_scan"`
	PendingTranslate  []string `json:"pending_translate"`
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

// artifactNames 是单次扫描的候选集，只用于跳过缺失文件；已有产物仍校验内容和版本戳。
// 目录读取失败时返回 nil，回退到逐项读取，不把 I/O 错误当作空目录。
func artifactNames(io translate.ArtifactIO, dir string) map[string]bool {
	names, err := io.List(dir)
	if err != nil {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[dir+"/"+name] = true
	}
	return set
}

// scanPendingAndCounts 一轮逐块扫描同时产出待办分类与计数。
//
// `pendingState` 与 `computeCounts` 的唯一实现：块集合取自计划缓存（不再逐块
// 读盘反序列化原文），循环内每块一次 gate 判定 + 一次扫描检查，同步累加两侧
// 所需结果。两个口径的判定与各自单独调用时完全一致（同一份 chunkGate）。
func scanPendingAndCounts(ctx *JobContext) (PendingState, agent.JobCounts) {
	versions := phaseVersions(ctx)
	chunkIDs, err := ctx.planIDs()
	if err != nil {
		chunkIDs = nil
	}
	state := PendingState{ChunkIDs: chunkIDs, phase: agent.PhasePrepareSource}
	manifest, manifestErr := ctx.readManifest()
	skipped := make(map[string]struct{})
	if manifestErr == nil && manifest != nil {
		state.phase = manifest.Phase
		for _, id := range manifest.SkippedChunks {
			skipped[id] = struct{}{}
		}
	}
	// 只在本次扫描内复用冻结约束，下一次刷新重新读取，避免跨阶段的过期缓存。
	constraints, found, _ := ctx.artifacts.ReadConstraints()
	state.ConstraintsFrozen = found && frozenInPhase(ctx, constraints, versions.PrepareConstraints)
	state.Published = ctx.store != nil && ctx.store.Exists(translate.ResultPath) && stamped(ctx, "result", "result", versions.GlobalReview)
	var exempt []string
	if state.ConstraintsFrozen {
		exempt = lockedKanaTerms(constraints)
		state.progress += 8
		state.constraintVersion = constraints.Version
	}
	if state.Published {
		state.progress += 16
	}
	counts := agent.JobCounts{Chunks: uint32(len(chunkIDs)), Terms: uint32(len(constraints.Terms))}
	if manifest != nil {
		counts.Pages = manifest.Counts.Pages
		if len(chunkIDs) == 0 {
			counts.Chunks = manifest.Counts.Chunks
		}
	}
	var scans, drafts map[string]bool
	if len(chunkIDs) > 1 {
		scans = artifactNames(ctx.artifacts.IO(), "preparation")
		drafts = artifactNames(ctx.artifacts.IO(), "chunks")
	}
	for _, chunkID := range chunkIDs {
		if _, isSkipped := skipped[chunkID]; isSkipped {
			counts.Skipped++
			continue
		}
		if (scans != nil && !scans[translate.ScanPath(chunkID)]) || !readScanForProgressWith(ctx, chunkID, &versions) {
			state.PendingScan = append(state.PendingScan, chunkID)
		} else {
			state.progress++
		}
		var gate translate.ChunkGate
		if drafts == nil || drafts[translate.DraftPath(chunkID)] {
			gate = chunkGate(ctx, chunkID, &versions, exempt)
		}
		switch {
		case !gate.DraftValid:
			state.PendingTranslate = append(state.PendingTranslate, chunkID)
		case gate.NeedsRework:
			state.PendingRework = append(state.PendingRework, chunkID)
		case !gate.ReviewPass:
			state.PendingReview = append(state.PendingReview, chunkID)
		}
		if gate.DraftValid {
			counts.Translated++
			state.progress += 4
		}
		if gate.ReviewCurrent {
			state.progress += 2
		}
		if gate.ReviewPass {
			counts.Reviewed++
		}
		if gate.NeedsRework {
			counts.NeedsRepair++
		}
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
			scope := ctx.scope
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
				"constraint_version":    manifest.ConstraintVersion,
				"budget":                budget,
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
