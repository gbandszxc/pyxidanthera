// 约束冻结工具：汇总全部块的扫描结果，生成新的约束版本。
package translation

import (
	"context"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// 旧任务的初始冻结文件没有阶段戳。重置扫描后旧值只用于合并译名，
// 重新冻结才能解锁派发，避免旧 Frozen 标记同时阻止重扫和允许翻译。
func frozenInPhase(ctx *JobContext, constraints translate.Constraints, version uint64) bool {
	return constraints.Frozen && (version == 1 || stamped(ctx, "constraints", "frozen", version))
}

// activeConstraints 供模型读取和工具预算估算共用，旧术语只在重新冻结时参与冲突合并。
func activeConstraints(ctx *JobContext) *translate.Constraints {
	c, found, err := ctx.artifacts.ReadConstraints()
	if err != nil || !found || !frozenInPhase(ctx, c, phaseVersions(ctx).PrepareConstraints) {
		return nil
	}
	return &c
}

func writeFrozen(ctx *JobContext, constraints *translate.Constraints, version uint64) error {
	if version == 1 {
		return ctx.artifacts.WriteConstraints(constraints)
	}
	return writeStamped(ctx, "constraints", "frozen", version, ctx.artifacts.WriteConstraints, constraints)
}

// freezeConstraintsTool 构造 `freeze_constraints`：汇总全部块的扫描结果并冻结
// 术语与风格，生成新的约束版本。
func freezeConstraintsTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "freeze_constraints",
		Description: "汇总全部块的扫描结果并冻结术语与风格，生成新的约束版本。",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}},
		Run: func(_ context.Context, _ string) (string, error) {
			return freezeConstraintsImpl(ctx)
		},
	}
}

// freezeConstraintsImpl 汇总扫描、解冲突、审计语言策略、落盘并打版。
//
// 既有冻结值（含用户确认结果）优先：先整体放入，再按块顺序补充新术语；同一
// 源词译名不同只记录冲突、不覆盖既有锁定译名。
func freezeConstraintsImpl(ctx *JobContext) (string, error) {
	versions := phaseVersions(ctx)
	chunks, err := planChunks(ctx)
	if err != nil {
		return "", toolError("not_prepared", err.Error())
	}
	if len(chunks) == 0 {
		return "", toolError("not_prepared", "没有可冻结的分块")
	}
	scans := make([]translate.ScanNote, 0, len(chunks))
	missing := make([]string, 0)
	for _, chunk := range chunks {
		scan, found, err := ctx.artifacts.ReadScan(chunk.ID)
		if err != nil {
			return "", storageError(err)
		}
		if found && stamped(ctx, "scan", chunk.ID, versions.PrepareConstraints) {
			scans = append(scans, scan)
			continue
		}
		missing = append(missing, chunk.ID)
	}
	if len(missing) > 0 {
		return "", toolErrorWith("scans_incomplete", "还有分块没有有效扫描记录，不能冻结约束",
			map[string]any{"missing": missing})
	}

	previous, hasPrevious, err := ctx.artifacts.ReadConstraints()
	if err != nil {
		return "", storageError(err)
	}
	terms := make([]translate.AgentTerm, 0)
	style := ""
	if hasPrevious {
		style = previous.Style
		if previous.Frozen {
			terms = append(terms, previous.Terms...)
		}
	}
	conflicts := make([]translate.Conflict, 0)
	index := make(map[string]int, len(terms))
	for position, term := range terms {
		index[term.SourceTerm] = position
	}
	for _, scan := range scans {
		if strings.TrimSpace(style) == "" && strings.TrimSpace(scan.Style) != "" {
			style = scan.Style
		}
		for _, term := range scan.Terms {
			position, exists := index[term.SourceTerm]
			if !exists {
				index[term.SourceTerm] = len(terms)
				terms = append(terms, term)
				continue
			}
			existing := terms[position]
			if existing.LockedTranslation == term.LockedTranslation {
				continue
			}
			conflicts = append(conflicts, translate.Conflict{
				SourceTerm:           term.SourceTerm,
				ExistingTranslation:  existing.LockedTranslation,
				CandidateTranslation: term.LockedTranslation,
				ChunkID:              scan.ChunkID,
				Notes:                "保留既有锁定译名",
			})
		}
	}

	// 冻结前兜底：旧任务 / 旧缓存恢复的扫描值可能未经归一，这里对合并后的
	// 风格再做一次注释策略归一；note 只含策略描述，不含原文。
	if normalized, note, changed := translate.NormalizeAnnotationPolicy(style); changed {
		logToolWarn(ctx, agent.RoleMain, agent.PhasePrepareConstraints, "",
			"annotation_policy_normalized", map[string]string{"note": note})
		style = normalized
	}
	if policyConflicts := translate.AuditConstraintPolicy(terms, style, ctx.targetLanguage); len(policyConflicts) > 0 {
		return "", toolErrorWith("constraint_policy_conflict",
			"冻结约束违反语言策略：锁定译名不得使用假名原文，风格不得要求保留拟声词/假名；请修正扫描后重新冻结",
			map[string]any{"conflicts": policyConflicts})
	}

	version, err := nextArtifactVersion(previous.Version)
	if err != nil {
		return "", storageError(err)
	}
	constraints := translate.Constraints{
		Version:   version,
		Terms:     terms,
		Style:     style,
		Conflicts: conflicts,
		Frozen:    true,
	}
	if err := writeFrozen(ctx, &constraints, versions.PrepareConstraints); err != nil {
		return "", storageError(err)
	}
	_ = ctx.touchCheckpoint(agent.PhasePrepareConstraints)
	_ = ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.ConstraintVersion = version
	})
	_ = ctx.refreshCounts()
	// 确认模式：冻结后停止派发，等待用户确认。
	if ctx.confirmBeforeStart && !ctx.control.Confirmed() {
		ctx.control.SetAwaitingConfirmation(true)
	}
	termPayload := make([]map[string]any, 0, len(constraints.Terms))
	for _, term := range constraints.Terms {
		termPayload = append(termPayload, map[string]any{
			"source_term":        term.SourceTerm,
			"locked_translation": term.LockedTranslation,
			"term_type":          term.TermType,
		})
	}
	return toolResult(map[string]any{
		"version":               constraints.Version,
		"terms":                 termPayload,
		"style":                 agent.TruncateToTokens(constraints.Style, 1_500),
		"conflicts":             len(constraints.Conflicts),
		"unresolved":            constraints.Unresolved,
		"awaiting_confirmation": ctx.control.AwaitingConfirmation(),
	})
}
