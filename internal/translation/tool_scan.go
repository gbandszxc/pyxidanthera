// 扫描提交工具：协调者直接修正与扫描子 Agent 的按块提交（ADR 0051）。
package translation

import (
	"context"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// scanTermArg 是 `submit_scan` 的单条术语参数。
//
// `source_term` 是必填字段（Rust serde 无 default）：缺失时按结构错误拒绝，
// 而不是静默当成空术语跳过。
type scanTermArg struct {
	SourceTerm        *string  `json:"source_term"`
	LockedTranslation string   `json:"locked_translation"`
	TermType          string   `json:"term_type"`
	Aliases           []string `json:"aliases"`
	Notes             string   `json:"notes"`
}

// scanToolParameters 是 `submit_scan` 的 JSON Schema；两个入口共用同一形状。
func scanToolParameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"chunk_id": map[string]any{"type": "string"},
			"terms": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"source_term":        map[string]any{"type": "string"},
						"locked_translation": map[string]any{"type": "string"},
						"term_type":          map[string]any{"type": "string"},
						"aliases":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"notes":              map[string]any{"type": "string"},
					},
					"required": []string{"source_term", "locked_translation"},
				},
			},
			"style":      map[string]any{},
			"notes":      map[string]any{"type": "string"},
			"confidence": map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}},
		},
		"required": []string{"chunk_id", "terms", "style", "notes", "confidence"},
	}
}

// submitScanDescription 是 `submit_scan` 的描述；两个入口共用。
const submitScanDescription = "提交单块扫描结果（术语、风格、说明与置信度）；同块重复提交为幂等替换。" +
	"扫描结果必须通过本工具写入，写在普通回复里不算完成。" +
	"日译任务的锁定译名不得为假名原文；风格不得要求保留拟声词/假名。"

// submitScanTool 构造协调者的 `submit_scan`：`chunk_id` 由参数决定。
func submitScanTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "submit_scan",
		Description: submitScanDescription,
		Parameters:  scanToolParameters(),
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			chunkID, err := argStr(args, "chunk_id")
			if err != nil {
				return "", err
			}
			return submitScanImpl(ctx, chunkID, args)
		},
	}
}

// submitScanToolLocked 构造扫描子 Agent 的 `submit_scan`：`chunk_id` 锁定为本次
// 派发的块，越界提交在产生副作用之前拒绝。
func submitScanToolLocked(ctx *JobContext, chunkID string) agent.Tool {
	bound := chunkID
	return agent.Tool{
		Name: "submit_scan",
		Description: "提交本块扫描结果（术语、风格、说明与置信度）；同块重复提交为幂等替换。" +
			"扫描结果必须通过本工具写入，写在普通回复里不算完成。" +
			"日译任务的锁定译名不得为假名原文；风格不得要求保留拟声词/假名。",
		Parameters: scanToolParameters(),
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			requested, err := argStr(args, "chunk_id")
			if err != nil {
				return "", err
			}
			if requested != bound {
				return "", toolErrorWith("out_of_scope", "只能提交本次派发的分块",
					map[string]any{"expected": bound, "actual": requested})
			}
			return submitScanImpl(ctx, requested, args)
		},
	}
}

// submitScanImpl 是扫描提交的共享实现：校验、策略审计、落盘、打版。
func submitScanImpl(ctx *JobContext, chunkID string, args map[string]any) (string, error) {
	chunk, found, err := readChunk(ctx, chunkID)
	if err != nil {
		return "", toolError("invalid_chunk", err.Error())
	}
	if !found {
		return "", chunkIDError(chunkID)
	}
	rawTerms, ok := args["terms"]
	if !ok {
		return "", toolError("invalid_args", "缺少参数 terms")
	}
	terms, err := decodeScanTerms(rawTerms)
	if err != nil {
		return "", err
	}
	style, err := scanStyle(args)
	if err != nil {
		return "", err
	}
	// 注释策略与标记保持校验冲突时归一为规范值（冻结前不拦截，避免扫描产物
	// 永远缺一角）；note 只含策略描述，不含原文。
	if normalized, note, changed := translate.NormalizeAnnotationPolicy(style); changed {
		logToolWarn(ctx, agent.RoleMain, agent.PhasePrepareConstraints, chunkID,
			"annotation_policy_normalized", map[string]string{"note": note})
		style = normalized
	}
	notes := ""
	if value, ok := args["notes"].(string); ok {
		notes = value
	}
	confidence, err := scanConfidence(args)
	if err != nil {
		return "", err
	}
	prepared, err := prepareScanTerms(terms)
	if err != nil {
		return "", err
	}
	conflicts := translate.AuditConstraintPolicy(prepared, style, ctx.targetLanguage)
	if len(conflicts) > 0 {
		return "", toolErrorWith("constraint_policy_conflict",
			"扫描结果违反语言策略，未写入：拟声词必须翻译，锁定译名不得使用假名原文",
			map[string]any{"conflicts": conflicts})
	}
	note := translate.ScanNote{
		ChunkID:    chunk.ID,
		Terms:      prepared,
		Style:      style,
		Notes:      truncateRunes(notes, 4_000),
		Confidence: confidence,
	}
	if err := writeScan(ctx, &note); err != nil {
		return "", storageError(err)
	}
	versions := phaseVersions(ctx)
	stamp(ctx, "scan", chunkID, versions.PrepareConstraints)
	_ = ctx.touchCheckpoint(agent.PhasePrepareConstraints)
	_ = ctx.refreshCounts()
	return toolResult(map[string]any{
		"chunk_id":  chunkID,
		"terms":     len(note.Terms),
		"committed": true,
	})
}

// decodeScanTerms 把原始 `terms` 值解码为术语参数；结构错误归一为 `invalid_args`。
func decodeScanTerms(raw any) ([]scanTermArg, error) {
	terms, err := decodeJSONValue[[]scanTermArg](raw)
	if err != nil {
		return nil, toolError("invalid_args", "terms 结构无效："+err.Error())
	}
	return terms, nil
}

// prepareScanTerms 清洗术语参数：跳过空源词、拒绝空锁定译名与超长字段。
func prepareScanTerms(terms []scanTermArg) ([]translate.AgentTerm, error) {
	prepared := make([]translate.AgentTerm, 0, len(terms))
	for _, term := range terms {
		if term.SourceTerm == nil {
			return nil, toolError("invalid_args", "terms 结构无效：missing field `source_term`")
		}
		source := strings.TrimSpace(*term.SourceTerm)
		if source == "" {
			continue
		}
		locked := strings.TrimSpace(term.LockedTranslation)
		if locked == "" {
			return nil, toolErrorWith("empty_translation", "术语缺少锁定译名",
				map[string]any{"source_term": source})
		}
		if len([]rune(term.TermType)) > 64 || len([]rune(term.Notes)) > 1_000 {
			return nil, toolError("invalid_args", "术语字段超长")
		}
		termType := strings.TrimSpace(term.TermType)
		if termType == "" {
			termType = "other"
		}
		aliases := make([]string, 0, len(term.Aliases))
		for _, alias := range term.Aliases {
			trimmed := strings.TrimSpace(alias)
			if trimmed == "" {
				continue
			}
			aliases = append(aliases, trimmed)
			if len(aliases) >= 16 {
				break
			}
		}
		prepared = append(prepared, translate.AgentTerm{
			SourceTerm:        source,
			LockedTranslation: locked,
			TermType:          termType,
			Aliases:           aliases,
			Notes:             strings.TrimSpace(term.Notes),
		})
	}
	return prepared, nil
}

// scanStyle 读取并校验 `style`：字符串去空白后非空，对象序列化为 JSON 文本。
func scanStyle(args map[string]any) (string, error) {
	value, ok := args["style"]
	if !ok {
		return "", toolError("invalid_args", "缺少参数 style")
	}
	var style string
	switch typed := value.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return "", toolError("invalid_args", "style 不能为空")
		}
		style = trimmed
	case map[string]any:
		encoded, err := marshalToolJSON(typed)
		if err != nil {
			return "", toolError("invalid_args", "style 结构无效："+err.Error())
		}
		style = encoded
	default:
		return "", toolError("invalid_args", "缺少参数 style")
	}
	if len([]rune(style)) > 4_000 {
		return "", toolError("invalid_args", "style 超过 4000 字符")
	}
	return style, nil
}

// scanConfidence 解析并校验置信度取值。
func scanConfidence(args map[string]any) (translate.Confidence, error) {
	raw, _ := args["confidence"].(string)
	lowered := strings.ToLower(raw)
	switch lowered {
	case "high":
		return translate.ConfidenceHigh, nil
	case "medium":
		return translate.ConfidenceMedium, nil
	case "low":
		return translate.ConfidenceLow, nil
	default:
		return "", toolError("invalid_args", "confidence 必须是 high/medium/low，收到 "+lowered)
	}
}
