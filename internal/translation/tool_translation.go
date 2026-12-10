// 译文提交、读取与定点修订：翻译子 Agent 与协调者共用。
package translation

import (
	"context"
	json "encoding/json/v2"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
	"github.com/gbandszxc/Pyxidanthera/internal/translate"
)

// submitTranslationTool 构造翻译子 Agent 的 `submit_translation`。
//
// `chunk_id` 锁定为本次派发的块：每个输入片段恰好一次且顺序一致，结构错误在
// 产生副作用之前返回。
func submitTranslationTool(ctx *JobContext, chunkID string) agent.Tool {
	bound := chunkID
	return agent.Tool{
		Name: "submit_translation",
		Description: "提交本块译文；每个输入片段恰好一次且顺序一致。" +
			"拟声词必须译成目标语言，片假名专名用目标语言或英语，颜文字原样保留。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chunk_id": map[string]any{"type": "string"},
				"segments": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":   map[string]any{"type": "string"},
							"text": map[string]any{"type": "string"},
						},
						"required": []string{"id", "text"},
					},
				},
			},
			"required": []string{"chunk_id", "segments"},
		},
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
			chunk, found, err := readChunk(ctx, requested)
			if err != nil {
				return "", toolError("invalid_chunk", err.Error())
			}
			if !found {
				return "", chunkIDError(requested)
			}
			rawSegments, ok := args["segments"]
			if !ok {
				return "", toolError("invalid_args", "缺少参数 segments")
			}
			segments, err := decodeTranslatedSegments(rawSegments)
			if err != nil {
				return "", err
			}
			existing, hasExisting, err := readDraft(ctx, requested)
			if err != nil {
				return "", storageError(err)
			}
			version := uint64(1)
			if hasExisting {
				version = existing.Version + 1
			}
			draft := translate.Draft{
				ChunkID:     requested,
				Version:     version,
				Segments:    segments,
				Reviewed:    false,
				NeedsRepair: false,
			}
			// 先校验再写：结构错误不产生任何副作用。
			if issues := translate.ValidateDraftWithPolicy(&chunk, &draft, &ctx.targetLanguage, kanaExemptTerms(ctx)); len(issues) > 0 {
				return "", draftInvalidError("译文未通过结构校验，未写入草稿", issues)
			}
			if err := writeDraft(ctx, &draft); err != nil {
				return "", storageError(err)
			}
			versions := phaseVersions(ctx)
			stamp(ctx, "draft", requested, versions.Translate)
			_ = ctx.touchCheckpoint(agent.PhaseTranslate)
			_ = ctx.refreshCounts()
			return toolResult(map[string]any{"chunk_id": requested, "version": version, "committed": true})
		},
	}
}

// translatedSegmentArg 是 `submit_translation` 的单条片段参数。
//
// Rust serde 的 TranslatedSegment 两个字段都必填：缺 `id` 或 `text` 属于结构
// 错误，不能按空串放过（空串会被后续结构校验当成缺片段，错误码漂移）。
type translatedSegmentArg struct {
	ID   *string `json:"id"`
	Text *string `json:"text"`
}

// decodeTranslatedSegments 把原始 `segments` 值解码为片段译文。
func decodeTranslatedSegments(raw any) ([]translate.TranslatedSegment, error) {
	parsed, err := decodeJSONValue[[]translatedSegmentArg](raw)
	if err != nil {
		return nil, toolError("invalid_args", "segments 结构无效："+err.Error())
	}
	segments := make([]translate.TranslatedSegment, 0, len(parsed))
	for _, segment := range parsed {
		if segment.ID == nil {
			return nil, toolError("invalid_args", "segments 结构无效：missing field `id`")
		}
		if segment.Text == nil {
			return nil, toolError("invalid_args", "segments 结构无效：missing field `text`")
		}
		segments = append(segments, translate.TranslatedSegment{ID: *segment.ID, Text: *segment.Text})
	}
	return segments, nil
}

// readTranslationTool 构造审查子 Agent 的 `read_translation`：读取本块译文、
// 草稿版本、约束版本、相关术语与风格。
func readTranslationTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "read_translation",
		Description: "读取本块译文、草稿版本、约束版本、相关术语与风格。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chunk_id": map[string]any{"type": "string"},
			},
			"required": []string{"chunk_id"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			chunkID, err := argStr(args, "chunk_id")
			if err != nil {
				return "", err
			}
			chunk, found, err := readChunk(ctx, chunkID)
			if err != nil {
				return "", toolError("invalid_chunk", err.Error())
			}
			if !found {
				return "", chunkIDError(chunkID)
			}
			draft, hasDraft, err := readDraft(ctx, chunkID)
			if err != nil {
				return "", storageError(err)
			}
			if !hasDraft {
				return "", toolError("draft_missing", "本块还没有译文草稿")
			}
			constraints, hasConstraints, err := readConstraints(ctx)
			if err != nil {
				return "", storageError(err)
			}
			if !hasConstraints {
				constraints = translate.Constraints{}
			}
			return toolResult(map[string]any{
				"chunk_id":            chunkID,
				"draft_version":       draft.Version,
				"segments":            draft.Segments,
				"constraints_version": constraints.Version,
				"terms":               relevantTerms(&chunk, &constraints),
				"style":               agent.TruncateToTokens(constraints.Style, 1_200),
			})
		},
	}
}

// reviseDraftTool 构造 `revise_draft`：定点修订指定块的译文。
func reviseDraftTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name: "revise_draft",
		Description: "定点修订指定块的译文：只替换 patches 点名的片段，其余片段原样保留，不新增 / 删除 / 重排。" +
			"用于修复审查点名的小范围问题（术语、错译、语气、残留）；修完旧审查结论失效，" +
			"必须 dispatch_review([chunk_id]) 复检。问题定位不清或整块方向错误时改用 dispatch_translation。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chunk_id": map[string]any{"type": "string"},
				"patches": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"segment_id": map[string]any{"type": "string"},
							"text":       map[string]any{"type": "string"},
						},
						"required": []string{"segment_id", "text"},
					},
				},
			},
			"required": []string{"chunk_id", "patches"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			chunkID, err := argStr(args, "chunk_id")
			if err != nil {
				return "", err
			}
			constraints, hasConstraints, err := readConstraints(ctx)
			if err != nil {
				return "", storageError(err)
			}
			if !hasConstraints || !constraints.Frozen {
				return "", toolError("constraints_not_frozen", "必须先调用 freeze_constraints 冻结术语与风格")
			}
			plan, ok := readPlan(ctx)
			if !ok {
				return "", toolError("not_prepared", "尚未准备原文（缺少分块计划）")
			}
			inPlan := false
			for _, entry := range plan.Entries {
				if entry.ID == chunkID {
					inPlan = true
					break
				}
			}
			if !inPlan {
				return "", toolErrorWith("unknown_chunk", "分块不在当前分块计划中",
					map[string]any{"chunk_id": chunkID})
			}
			chunk, found, err := readChunk(ctx, chunkID)
			if err != nil {
				return "", toolError("invalid_chunk", err.Error())
			}
			if !found {
				return "", chunkIDError(chunkID)
			}
			existing, hasDraft, err := readDraft(ctx, chunkID)
			if err != nil {
				return "", storageError(err)
			}
			if !hasDraft {
				return "", toolErrorWith("draft_missing", "本块还没有译文草稿，请先 dispatch_translation",
					map[string]any{"chunk_id": chunkID})
			}
			rawPatches, ok := args["patches"]
			if !ok {
				return "", toolError("invalid_args", "缺少参数 patches")
			}
			patches, err := decodeDraftPatches(rawPatches)
			if err != nil {
				return "", err
			}
			// 修订不消耗返工额度，但同一块连续修订仍要有界：超过说明问题不在
			// 译文，继续修订只是烧预算（现实案例：注音策略与结构校验冲突导致
			// 无限修订循环）。
			const reviseLimit uint32 = 4
			if !ctx.control.TryReserveRevise(chunkID, reviseLimit) {
				return "", toolError("revise_limit",
					"该块定点修订已达 4 轮上限：请改用 dispatch_translation 整块返工；"+
						"若同类问题反复出现，说明是约束本身冲突，应 reset_phase 重做准备或上报人工")
			}
			draft, err := applyDraftPatches(existing, patches)
			if err != nil {
				return "", err
			}
			// 先校验再写：补丁把结构弄坏时不产生任何副作用。
			if issues := translate.ValidateDraftWithPolicy(&chunk, &draft, &ctx.targetLanguage, kanaExemptTerms(ctx)); len(issues) > 0 {
				return "", draftInvalidError("修订后的译文未通过结构校验，未写入草稿", issues)
			}
			if err := writeDraft(ctx, &draft); err != nil {
				return "", storageError(err)
			}
			versions := phaseVersions(ctx)
			stamp(ctx, "draft", chunkID, versions.Translate)
			// 旧审查结论无需删除：草稿版本已推进，chunkGate.ReviewPass 要求
			// review.DraftVersion == draft.Version，旧结论自然失效。
			_ = ctx.touchCheckpoint(agent.PhaseTranslate)
			_ = ctx.refreshCounts()
			return toolResult(map[string]any{
				"chunk_id":       chunkID,
				"version":        draft.Version,
				"patched":        len(patches),
				"pending_review": true,
			})
		},
	}
}

// draftPatchArgInput 是 `revise_draft` 的原始补丁参数：两个字段都必填。
type draftPatchArgInput struct {
	SegmentID *string `json:"segment_id"`
	Text      *string `json:"text"`
}

// decodeDraftPatches 解码并校验补丁的必填字段。
func decodeDraftPatches(raw any) ([]draftPatchArg, error) {
	parsed, err := decodeJSONValue[[]draftPatchArgInput](raw)
	if err != nil {
		return nil, toolError("invalid_args", "patches 结构无效："+err.Error())
	}
	patches := make([]draftPatchArg, 0, len(parsed))
	for _, patch := range parsed {
		if patch.SegmentID == nil {
			return nil, toolError("invalid_args", "patches 结构无效：missing field `segment_id`")
		}
		if patch.Text == nil {
			return nil, toolError("invalid_args", "patches 结构无效：missing field `text`")
		}
		patches = append(patches, draftPatchArg{SegmentID: *patch.SegmentID, Text: *patch.Text})
	}
	return patches, nil
}

// decodeJSONValue 把已解码的 JSON 值重新编码后解码到目标类型。
//
// 工具入口拿到的参数是 `map[string]any`；需要 serde 同形的嵌套结构（缺省字段、
// 类型不符）时统一经这一条路径归一错误文案。
func decodeJSONValue[T any](raw any) (T, error) {
	var zero T
	encoded, err := marshalToolJSON(raw)
	if err != nil {
		return zero, err
	}
	if err := unmarshalJSON(encoded, &zero); err != nil {
		return zero, err
	}
	return zero, nil
}

// unmarshalJSON 是嵌套参数再解码的本地出口（错误文案交给调用方归一）。
func unmarshalJSON(text string, target any) error {
	return json.Unmarshal([]byte(text), target)
}
