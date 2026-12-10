// 读类工具与结果估算（对应 Rust `translation/tools.rs` 的 `load_resource` /
// `prepare_source` / `read_chunk_summary` / `read_chunk` 与 `ChunkResultEstimator`）。
//
// 读类工具是子 Agent 唯一能看到原文的入口：`read_chunk` 的载荷同时携带与本块
// 相关的术语与风格，让可变约束以工具结果进入会话，而不是前置在派发消息里
// （降低内容过滤触发概率）。块大到连全文都读不下时返回结构化 `chunk_too_large`，
// 由派发层的 `split_chunk` 自动细分兜底。
package translation

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// loadResourceTool 构造 `load_resource`：按 ID 加载内置资源，不接受路径。
func loadResourceTool() agent.Tool {
	return agent.Tool{
		Name:        "load_resource",
		Description: "按 ID 加载应用内置资源（skill / role / reference 词库）。不接受路径。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"resource_id": map[string]any{
					"type":        "string",
					"description": "如 skill:smart-translator、role:coordinator、reference:domain-literature",
				},
			},
			"required": []string{"resource_id"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			id, err := argStr(args, "resource_id")
			if err != nil {
				return "", err
			}
			content, err := agent.LoadResource(id)
			if err != nil {
				return "", toolError("unknown_resource", err.Error())
			}
			return toolResult(map[string]any{
				"resource_id": id,
				"content":     agent.TruncateToTokens(content, toolResultTokenLimit),
				"truncated":   agent.EstimateTokens(content) > toolResultTokenLimit,
			})
		},
	}
}

// prepareSourceTool 构造 `prepare_source`：解析整篇原文、切块并建立分块计划。
func prepareSourceTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "prepare_source",
		Description: "解析整篇原文、建立页/行/片段 ID、语义切块与邻接窗口，返回页数与块数。",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
			"required":   []string{},
		},
		Run: func(_ context.Context, _ string) (string, error) {
			return prepareSourceImpl(ctx)
		},
	}
}

// prepareSourceImpl 是 `prepare_source` 的实现：切块、落盘、按需重建计划。
func prepareSourceImpl(ctx *JobContext) (string, error) {
	content, found, err := ReadJobInputContent(ctx.store)
	if err != nil || !found {
		return "", toolError("missing_input", "任务内没有可用的原文记录")
	}
	source, err := translate.ParseSource(content, ctx.targetLanguage)
	if err != nil {
		return "", toolError("invalid_source", err.Error())
	}
	chunks, warnings := translate.ChunkSourceWithWarnings(&source, ctx.chunkConfig())
	artifacts := ctx.artifacts()
	for index := range chunks {
		if err := artifacts.WriteChunk(&chunks[index]); err != nil {
			return "", toolError("storage", err.Error())
		}
	}
	versions := phaseVersions(ctx)
	// 计划决策段持锁（与拆分派生块同一把）：「读旧计划 → 判断是否重建 →
	// 写新计划」与并发缩块的写路径互斥，避免相互覆盖。同步临界区。
	lock := &ctx.planLock
	lock.Lock()
	existing, hasExisting := readPlan(ctx)
	// 计划是否仍然有效：阶段版本一致，且**顶层块**与最新切块一一对应。
	// 顶层块一致时保留已细分的派生块（重复调用 prepare_source 不应丢弃有效的
	// 缩块结果，否则已完成的分块会被要求重做）。
	planIsCurrent := hasExisting &&
		existing.Version == versions.PrepareSource &&
		sameTopLevelChunks(existing, chunks)
	if !planIsCurrent {
		plan := ChunkPlan{Version: versions.PrepareSource, Entries: make([]PlanEntry, 0, len(chunks))}
		for _, chunk := range chunks {
			plan.Entries = append(plan.Entries, PlanEntry{
				ID:     chunk.ID,
				Order:  chunk.Order,
				Parent: nil,
				Depth:  0,
			})
		}
		if err := writePlan(ctx, plan); err != nil {
			lock.Unlock()
			return "", toolError("storage", err.Error())
		}
	}
	lock.Unlock()

	budget := ctx.budget.Snapshot()
	segments := 0
	for _, chunk := range chunks {
		segments += len(chunk.Segments)
	}
	_ = ctx.updateManifest(func(manifest *agent.Manifest) {
		manifest.Counts.Pages = source.PageCount()
		manifest.Counts.Chunks = uint32(len(chunks))
		manifest.InputHash = source.InputHash
	})
	_ = ctx.touchCheckpoint(agent.PhasePrepareSource)
	_ = ctx.refreshCounts()
	config := ctx.budgetConfig.Normalized()
	chunkIDs := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		chunkIDs = append(chunkIDs, chunk.ID)
	}
	return toolResult(map[string]any{
		"pages":    source.PageCount(),
		"chunks":   len(chunks),
		"segments": segments,
		"warnings": len(warnings),
		"budget": map[string]any{
			"call_limit":     budget.Limit,
			"call_used":      budget.Used,
			"call_remaining": budget.Remaining,
			"context_window": config.ContextWindow,
			"output_limit":   config.OutputLimit,
		},
		"chunk_ids": chunkIDs,
	})
}

// sameTopLevelChunks 判断计划的顶层块 ID 序列是否与最新切块完全一致。
func sameTopLevelChunks(plan ChunkPlan, chunks []translate.Chunk) bool {
	top := make([]string, 0, len(plan.Entries))
	for _, entry := range plan.Entries {
		if entry.Parent == nil {
			top = append(top, entry.ID)
		}
	}
	if len(top) != len(chunks) {
		return false
	}
	for index, chunk := range chunks {
		if top[index] != chunk.ID {
			return false
		}
	}
	return true
}

// chunkSummary 构造单块摘要（不含全文）。
func chunkSummary(ctx *JobContext, chunk *translate.Chunk) map[string]any {
	artifacts := ctx.artifacts()
	scan, hasScan, _ := artifacts.ReadScan(chunk.ID)
	draft, hasDraft, _ := artifacts.ReadDraft(chunk.ID)
	review, hasReview, _ := artifacts.ReadReview(chunk.ID)

	pages := make([]uint32, 0, len(chunk.Segments))
	seenPage := map[uint32]struct{}{}
	translatable := 0
	for _, segment := range chunk.Segments {
		if page, _, _, ok := translate.ParseSegmentID(segment.ID); ok {
			if _, exists := seenPage[page]; !exists {
				seenPage[page] = struct{}{}
				pages = append(pages, page)
			}
		}
		if segment.Kind != translate.SegmentKindMarkup {
			translatable++
		}
	}
	slices.Sort(pages)

	terms := make([]map[string]any, 0)
	style := ""
	confidence := ""
	if hasScan {
		for _, term := range scan.Terms {
			terms = append(terms, map[string]any{
				"source_term":        term.SourceTerm,
				"locked_translation": term.LockedTranslation,
				"term_type":          term.TermType,
			})
		}
		style = agent.SafeText(scan.Style, 240)
		confidence = confidenceStr(scan.Confidence)
	}
	draftVersion := uint64(0)
	reviewed := false
	needsRepair := false
	if hasDraft {
		draftVersion = draft.Version
		reviewed = draft.Reviewed
		needsRepair = draft.NeedsRepair
	}
	verdict := ""
	issueCount := 0
	if hasReview {
		verdict = verdictStr(review.Verdict)
		issueCount = len(review.Issues)
	}
	return map[string]any{
		"chunk_id":       chunk.ID,
		"order":          chunk.Order,
		"pages":          pages,
		"segments":       len(chunk.Segments),
		"translatable":   translatable,
		"chars":          chunk.Chars,
		"scanned":        hasScan,
		"terms":          terms,
		"style":          style,
		"confidence":     confidence,
		"draft_version":  draftVersion,
		"reviewed":       reviewed,
		"needs_repair":   needsRepair,
		"review_verdict": verdict,
		"issues":         issueCount,
	}
}

// readChunkSummaryTool 构造 `read_chunk_summary`。
func readChunkSummaryTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "read_chunk_summary",
		Description: "读取一个或多个块的摘要：页、片段数、术语、风格与问题计数，不含全文。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chunk_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"required": []string{"chunk_ids"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			ids, err := argStrList(args, "chunk_ids")
			if err != nil {
				return "", err
			}
			summaries := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				chunk, found, err := ctx.artifacts().ReadChunk(id)
				if err != nil {
					return "", toolError("invalid_chunk", err.Error())
				}
				if !found {
					return "", toolErrorWith("unknown_chunk", "分块不存在", map[string]any{"chunk_id": id})
				}
				summaries = append(summaries, chunkSummary(ctx, &chunk))
			}
			return toolResult(map[string]any{"chunks": summaries})
		},
	}
}

// readChunkTool 构造 `read_chunk`。
func readChunkTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name: "read_chunk",
		Description: "读取一个块的原文片段、可选邻接上下文与相关约束（术语、风格）；" +
			"ID 由工具生成，不得自造。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chunk_id":        map[string]any{"type": "string"},
				"include_context": map[string]any{"type": "boolean"},
			},
			"required": []string{"chunk_id"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			id, err := argStr(args, "chunk_id")
			if err != nil {
				return "", err
			}
			includeContext := argBool(args, "include_context", false)
			return readChunkPayload(ctx, id, includeContext)
		},
	}
}

// readChunkPayload 是 `read_chunk` 的核心：构造载荷前先做全文超限预检。
//
// 本工具只接受单个块、无法像多块工具那样缩小范围；超限时若静默截断，子
// Agent 会拿着缺片段的「全文」去提交，在校验失败之间烧轮次。因此返回结构
// 化错误 `chunk_too_large`：仅带上下文读不下时提示去掉上下文；连全文都读
// 不下时由派发层的 `split_chunk` 自动细分兜底（预检见 ensureChunkReadable）。
func readChunkPayload(ctx *JobContext, id string, includeContext bool) (string, error) {
	chunk, found, err := ctx.artifacts().ReadChunk(id)
	if err != nil {
		return "", toolError("invalid_chunk", err.Error())
	}
	if !found {
		return "", toolErrorWith("unknown_chunk", "分块不存在", map[string]any{"chunk_id": id})
	}
	constraints, hasConstraints, _ := ctx.artifacts().ReadConstraints()
	var constraintsPtr *translate.Constraints
	if hasConstraints {
		constraintsPtr = &constraints
	}
	tokenEstimate := estimateChunkReadTokens(&chunk, includeContext, constraintsPtr)
	if tokenEstimate > toolResultTokenLimit {
		message := "单块全文已超过单次工具结果上限，无法完整读取；请等待派发层细分本块后重试"
		if estimateChunkReadTokens(&chunk, false, constraintsPtr) <= toolResultTokenLimit {
			message = "块全文加邻接上下文超过单次读取上限；用 include_context=false 去掉上下文即可完整读取"
		}
		return "", toolErrorWith("chunk_too_large", message, map[string]any{
			"chunk_id":       id,
			"token_estimate": tokenEstimate,
			"limit":          toolResultTokenLimit,
		})
	}

	segments := make([]map[string]any, 0, len(chunk.Segments))
	for _, segment := range chunk.Segments {
		page, line, _, _ := translate.ParseSegmentID(segment.ID)
		segments = append(segments, map[string]any{
			"id":   segment.ID,
			"page": page,
			"line": line,
			"text": segment.Text,
			"kind": segmentKindStr(segment.Kind),
		})
	}
	contextPayload := map[string]any{"prev": "", "next": ""}
	if includeContext {
		contextPayload = map[string]any{"prev": chunk.PrevContext, "next": chunk.NextContext}
	}
	terms := []map[string]any{}
	style := ""
	if constraintsPtr != nil {
		terms = relevantTerms(&chunk, constraintsPtr)
		style = agent.SafeText(constraintsPtr.Style, 600)
	}
	return toolResult(map[string]any{
		"chunk_id": chunk.ID,
		"order":    chunk.Order,
		"segments": segments,
		"context":  contextPayload,
		"terms":    terms,
		"style":    style,
	})
}

// relevantTerms 返回与本块相关的术语：原文中出现的术语及其别名（最多 80 条）。
//
// 只回传源词、锁定译名与类型：别名与备注属于扫描期信息，进载荷会放大体积。
func relevantTerms(chunk *translate.Chunk, constraints *translate.Constraints) []map[string]any {
	var text strings.Builder
	for _, segment := range chunk.Segments {
		text.WriteString(segment.Text)
	}
	joined := text.String()
	terms := make([]map[string]any, 0)
	for _, term := range constraints.Terms {
		matched := strings.Contains(joined, term.SourceTerm)
		if !matched {
			for _, alias := range term.Aliases {
				if alias != "" && strings.Contains(joined, alias) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		terms = append(terms, map[string]any{
			"source_term":        term.SourceTerm,
			"locked_translation": term.LockedTranslation,
			"term_type":          term.TermType,
		})
		if len(terms) >= 80 {
			break
		}
	}
	return terms
}

// ensureChunkReadable 是子任务派发前的可读性预检。
//
// 块全文（不含可选上下文，含随 `read_chunk` 返回的约束载荷）预估就超过单次
// 工具结果上限时，子 Agent 无法通过 `read_chunk` 拿到全文，必然在缺片段的校验
// 失败之间烧轮次。直接按输入超限返回 `RunErrorKindInputTooLarge`——派发层据此
// 走 `split_chunk` 自动细分，不浪费任何模型调用。
func ensureChunkReadable(ctx *JobContext, chunk *translate.Chunk) error {
	constraints, hasConstraints, _ := ctx.artifacts().ReadConstraints()
	var constraintsPtr *translate.Constraints
	if hasConstraints {
		constraintsPtr = &constraints
	}
	if estimateChunkReadTokens(chunk, false, constraintsPtr) > toolResultTokenLimit {
		return &agent.RunError{Kind: agent.RunErrorKindInputTooLarge}
	}
	return nil
}

// readScanForProgressWith 读取有效扫描记录（存在且带当前约束阶段版本戳）。
//
// 阶段版本由调用方传入：逐块循环扫描时避免每块重复读一遍阶段版本文件。
func readScanForProgressWith(ctx *JobContext, chunkID string, versions *PhaseVersions) bool {
	if _, found, err := ctx.artifacts().ReadScan(chunkID); err != nil || !found {
		return false
	}
	return stamped(ctx, "scan", chunkID, versions.PrepareConstraints)
}

// estimateChunkReadTokens 是 `read_chunk` 结果的保守 token 估算。
//
// CJK 按 1 token/字符 + 10% 余量 + JSON 结构外壳；与协调者单轮预算预估器、
// `read_chunk` 工具的超限预检同口径。约束载荷（术语表序列化字符数 + 风格截断
// 文本）按实际返回形态计入；无约束时增量为 0。
func estimateChunkReadTokens(chunk *translate.Chunk, includeContext bool, constraints *translate.Constraints) uint32 {
	contextChars := 0
	if includeContext {
		contextChars = len([]rune(chunk.PrevContext)) + len([]rune(chunk.NextContext))
	}
	constraintChars := 0
	if constraints != nil {
		terms := relevantTerms(chunk, constraints)
		encoded, err := json.Marshal(terms, json.Deterministic(true))
		serialized := "[]"
		if err == nil {
			serialized = string(encoded)
		}
		constraintChars = len([]rune(serialized)) + len([]rune(agent.SafeText(constraints.Style, 600)))
	}
	total := int(chunk.Chars) + contextChars + constraintChars
	return uint32(total*11/10) + 128
}

// ChunkResultEstimator 是协调者工具结果大小预估器：`read_chunk` 按块字符数
// （含邻接窗口）估算结果 token；其余工具结果都很小，返回 0 不参与单轮预算。
type ChunkResultEstimator struct {
	ctx *JobContext
}

// NewChunkResultEstimator 构造预估器。
func NewChunkResultEstimator(ctx *JobContext) *ChunkResultEstimator {
	return &ChunkResultEstimator{ctx: ctx}
}

// Estimate 实现 agent.ToolResultEstimator。
func (e *ChunkResultEstimator) Estimate(tool, args string) uint32 {
	if tool != "read_chunk" || e == nil || e.ctx == nil {
		return 0
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		return 0
	}
	chunkID, ok := parsed["chunk_id"].(string)
	if !ok {
		return 0
	}
	includeContext, _ := parsed["include_context"].(bool)
	chunk, found, err := e.ctx.artifacts().ReadChunk(chunkID)
	if err != nil || !found {
		// 无效参数走工具本身的错误返回（小结果），不参与预算。
		return 0
	}
	constraints, hasConstraints, _ := e.ctx.artifacts().ReadConstraints()
	var constraintsPtr *translate.Constraints
	if hasConstraints {
		constraintsPtr = &constraints
	}
	return estimateChunkReadTokens(&chunk, includeContext, constraintsPtr)
}
