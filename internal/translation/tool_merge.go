// 合并与发布工具：合并校验、阅读器投影、正式结果写入与阶段重置。
package translation

import (
	"context"

	"github.com/gbandszxc/Pyxidanthera/internal/agent"
	"github.com/gbandszxc/Pyxidanthera/internal/translate"
)

// headChars 返回文本开头 count 个字符（Unicode 标量）。
func headChars(text string, count int) string {
	if count <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[:count])
}

// tailChars 返回文本末尾 count 个字符（Unicode 标量）。
func tailChars(text string, count int) string {
	if count <= 0 {
		return ""
	}
	runes := []rune(text)
	total := len(runes)
	if total <= count {
		return text
	}
	return string(runes[total-count:])
}

// mergeOutcome 是一次合并校验的产物：报告、发布状态、未解决计数与页行投影。
type mergeOutcome struct {
	report     translate.MergeReport
	status     translate.PublishStatus
	unresolved uint32
	pages      map[uint32][]translate.TranslatedLine
}

// computeMerge 计算合并校验与发布状态（纯读，不落盘）。
//
// 用户跳过的块（如内容政策被拒）不参与校验与完成状态判定；产物页行中回退
// 原文（片段 ID 不变的直通草稿），保证阅读器输出行完整。
func computeMerge(ctx *JobContext) (mergeOutcome, error) {
	versions := phaseVersions(ctx)
	chunks, err := planChunks(ctx)
	if err != nil {
		return mergeOutcome{}, err
	}
	if len(chunks) == 0 {
		return mergeOutcome{}, errNoMergeChunks
	}
	skipped := skippedChunkSet(ctx)
	activeChunks := make([]translate.Chunk, 0, len(chunks))
	for _, chunk := range chunks {
		if _, isSkipped := skipped[chunk.ID]; isSkipped {
			continue
		}
		activeChunks = append(activeChunks, chunk)
	}
	if len(activeChunks) == 0 {
		return mergeOutcome{}, errAllChunksSkipped
	}

	drafts := make([]translate.Draft, 0, len(activeChunks))
	for _, chunk := range activeChunks {
		draft, found, err := readDraft(ctx, chunk.ID)
		if err != nil {
			return mergeOutcome{}, err
		}
		if found && stamped(ctx, "draft", chunk.ID, versions.Translate) {
			drafts = append(drafts, draft)
		}
	}
	reviews := make([]translate.Review, 0, len(activeChunks))
	for _, chunk := range activeChunks {
		review, found, err := readReview(ctx, chunk.ID)
		if err != nil {
			return mergeOutcome{}, err
		}
		if found && stamped(ctx, "review", chunk.ID, versions.Review) {
			reviews = append(reviews, review)
		}
	}
	globalReview, hasGlobalReview, err := readGlobalReview(ctx)
	if err != nil {
		return mergeOutcome{}, err
	}
	var global *translate.GlobalReview
	if hasGlobalReview && stamped(ctx, "global_review", "global", versions.GlobalReview) {
		global = &globalReview
	}

	pages := translate.MergePages(activeChunks, drafts)
	exempt := kanaExemptTerms(ctx)
	report := translate.ValidateMergeWithPolicy(activeChunks, drafts, pages, &ctx.targetLanguage, exempt)
	status := translate.PublishStatusWithPolicy(activeChunks, drafts, reviews, global, &ctx.targetLanguage, exempt)

	// 被跳过块的行回退原文：直通草稿只进产物页行，不进校验与状态判定。
	if len(skipped) > 0 {
		allDrafts := make([]translate.Draft, 0, len(drafts)+len(skipped))
		allDrafts = append(allDrafts, drafts...)
		for _, chunk := range chunks {
			if _, isSkipped := skipped[chunk.ID]; !isSkipped {
				continue
			}
			segments := make([]translate.TranslatedSegment, 0, len(chunk.Segments))
			for _, segment := range chunk.Segments {
				segments = append(segments, translate.TranslatedSegment{ID: segment.ID, Text: segment.Text})
			}
			allDrafts = append(allDrafts, translate.Draft{
				ChunkID:     chunk.ID,
				Version:     0,
				Segments:    segments,
				Reviewed:    true,
				NeedsRepair: false,
			})
		}
		pages = translate.MergePages(chunks, allDrafts)
	}

	var unresolved uint32
	for _, review := range reviews {
		for _, issue := range review.Issues {
			if translate.IsBlocking(issue) {
				unresolved++
			}
		}
	}
	unresolved += uint32(len(report.MissingIDs) + len(report.DuplicateIDs) + len(report.MarkupIssues))
	return mergeOutcome{report: report, status: status, unresolved: unresolved, pages: pages}, nil
}

// errNoMergeChunks 是「没有可合并的分块」的统一文案。
var errNoMergeChunks = errorString("没有可合并的分块")

// errAllChunksSkipped 是「全部分块都被跳过」的统一文案。
var errAllChunksSkipped = errorString("全部分块都被跳过，没有可合并的内容")

// errorString 是零依赖的静态错误（避免为单条文案引入额外包级类型）。
type errorString string

// Error 实现 error。
func (e errorString) Error() string { return string(e) }

// skippedChunkSet 返回用户显式跳过的块集合；manifest 读取失败按「无跳过」处理。
func skippedChunkSet(ctx *JobContext) map[string]struct{} {
	manifest, err := ctx.readManifest()
	if err != nil || manifest == nil {
		return nil
	}
	skipped := make(map[string]struct{}, len(manifest.SkippedChunks))
	for _, id := range manifest.SkippedChunks {
		skipped[id] = struct{}{}
	}
	return skipped
}

// mergeDraftsTool 构造 `merge_drafts`：合并校验全部草稿并写入合并报告与阅读器投影。
func mergeDraftsTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "merge_drafts",
		Description: "合并校验全部草稿：覆盖、顺序、重复、缺失与标记；写入合并报告与阅读器投影。",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}},
		Run: func(_ context.Context, _ string) (string, error) {
			return mergeDraftsImpl(ctx)
		},
	}
}

// mergeDraftsImpl 落盘合并报告与正式结果，并打上当前 global_review 版本戳。
func mergeDraftsImpl(ctx *JobContext) (string, error) {
	outcome, err := computeMerge(ctx)
	if err != nil {
		return "", toolError("merge_failed", err.Error())
	}
	if err := writeMergeReport(ctx, &outcome.report); err != nil {
		return "", storageError(err)
	}
	versions := phaseVersions(ctx)
	scope := ctx.scopeRef()
	result := translate.TranslationResult{
		NovelID:        scope.NovelID,
		JobID:          scope.JobID,
		TargetLanguage: ctx.targetLanguage,
		Pages:          outcome.pages,
		Status:         outcome.status,
		Unresolved:     outcome.unresolved,
	}
	if err := writeResult(ctx, &result); err != nil {
		return "", storageError(err)
	}
	stamp(ctx, "result", "result", versions.GlobalReview)
	_ = ctx.touchCheckpoint(agent.PhasePublish)
	_ = ctx.refreshCounts()
	return toolResult(map[string]any{
		"coverage_ok":   outcome.report.CoverageOK,
		"order_ok":      outcome.report.OrderOK,
		"duplicate_ids": outcome.report.DuplicateIDs,
		"missing_ids":   outcome.report.MissingIDs,
		"markup_issues": outcome.report.MarkupIssues,
		"all_ok":        MergeReportOK(outcome.report),
		"status":        publishStatusStr(outcome.status),
		"unresolved":    outcome.unresolved,
	})
}

// recordGlobalReviewTool 构造 `record_global_review`：记录整体复核结论。
func recordGlobalReviewTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "record_global_review",
		Description: "记录整体复核结论；passed=true 仅当抽样块无未解决 critical / major。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"sample_chunk_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"notes":            map[string]any{"type": "string"},
				"passed":           map[string]any{"type": "boolean"},
			},
			"required": []string{"sample_chunk_ids", "notes", "passed"},
		},
		Run: func(_ context.Context, raw string) (string, error) {
			args, err := decodeArgs(raw)
			if err != nil {
				return "", err
			}
			sample, err := argStrList(args, "sample_chunk_ids")
			if err != nil {
				return "", err
			}
			notes, _ := args["notes"].(string)
			passed, ok := args["passed"].(bool)
			if !ok {
				return "", toolError("invalid_args", "缺少参数 passed")
			}
			known, err := planIDs(ctx)
			if err != nil {
				return "", toolError("not_prepared", err.Error())
			}
			knownSet := make(map[string]struct{}, len(known))
			for _, id := range known {
				knownSet[id] = struct{}{}
			}
			for _, id := range sample {
				if _, exists := knownSet[id]; !exists {
					return "", toolErrorWith("unknown_chunk", "抽样块不在当前计划中",
						map[string]any{"chunk_id": id})
				}
			}
			review := translate.GlobalReview{
				Passed:         passed,
				SampleChunkIDs: sample,
				Notes:          truncateRunes(notes, 4_000),
			}
			versions := phaseVersions(ctx)
			if err := writeGlobalReview(ctx, &review); err != nil {
				return "", storageError(err)
			}
			stamp(ctx, "global_review", "global", versions.GlobalReview)
			_ = ctx.touchCheckpoint(agent.PhaseGlobalReview)
			return toolResult(map[string]any{"recorded": true, "passed": passed})
		},
	}
}

// renderMarkdownForPublish 渲染合并稿；原文映射缺失是存储错误。
func renderMarkdownForPublish(ctx *JobContext, pages map[uint32][]translate.TranslatedLine) (string, error) {
	source, found, err := readSource(ctx)
	if err != nil {
		return "", storageError(err)
	}
	if !found {
		return "", toolError("storage", "缺少原文映射")
	}
	return translate.RenderMarkdown(&source, pages), nil
}
