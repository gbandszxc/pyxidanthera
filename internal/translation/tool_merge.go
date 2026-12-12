// 合并与发布工具：合并校验、阅读器投影、正式结果写入与阶段重置。
package translation

import (
	"context"
	"errors"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/textutil"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// mergeOutcome 是一次合并校验的产物：报告、发布状态、未解决计数与页行投影。
type mergeOutcome struct {
	version    uint64 // 此次扫描使用的整体复核版本
	report     translate.MergeReport
	status     translate.PublishStatus
	unresolved uint32
	pages      map[uint32][]translate.TranslatedLine
}

// computeMerge 计算合并校验与发布状态（纯读，不落盘）。
//
// 跳过块以原文回退，免译文检查和审查。最终投影仍必须覆盖整份计划且没有重复片段。
func computeMerge(ctx *JobContext) (mergeOutcome, error) {
	versions := phaseVersions(ctx)
	if versions.GlobalReview == 0 {
		return mergeOutcome{}, errPhaseVersions
	}
	chunks, err := planChunks(ctx)
	if err != nil {
		return mergeOutcome{}, err
	}
	if len(chunks) == 0 {
		return mergeOutcome{}, errNoMergeChunks
	}
	skipped := skippedChunkSet(ctx)
	activeChunks := make([]translate.Chunk, 0, len(chunks))
	drafts := make([]translate.Draft, 0, len(chunks))
	for _, chunk := range chunks {
		if _, fallback := skipped[chunk.ID]; fallback {
			segments := make([]translate.TranslatedSegment, len(chunk.Segments))
			for i, seg := range chunk.Segments {
				segments[i] = translate.TranslatedSegment{ID: seg.ID, Text: seg.Text}
			}
			drafts = append(drafts, translate.Draft{ChunkID: chunk.ID, Segments: segments})
			continue
		}
		activeChunks = append(activeChunks, chunk)
		draft, found, err := ctx.artifacts.ReadDraft(chunk.ID)
		if err != nil {
			return mergeOutcome{}, err
		}
		if found && stamped(ctx, "draft", chunk.ID, versions.Translate) {
			drafts = append(drafts, draft)
		}
	}
	if len(activeChunks) == 0 {
		return mergeOutcome{}, errAllChunksSkipped
	}
	reviews := make([]translate.Review, 0, len(activeChunks))
	for _, chunk := range activeChunks {
		review, found, err := ctx.artifacts.ReadReview(chunk.ID)
		if err != nil {
			return mergeOutcome{}, err
		}
		if found && stamped(ctx, "review", chunk.ID, versions.Review) {
			reviews = append(reviews, review)
		}
	}
	globalReview, hasGlobalReview, err := ctx.artifacts.ReadGlobalReview()
	if err != nil {
		return mergeOutcome{}, err
	}
	var global *translate.GlobalReview
	if hasGlobalReview && stamped(ctx, "global_review", "global", versions.GlobalReview) {
		global = &globalReview
	}

	pages := translate.MergePages(chunks, drafts)
	exempt := kanaExemptTerms(ctx)
	report := translate.ValidateMergeWithFallbacks(chunks, drafts, pages, &ctx.targetLanguage, exempt, skipped)
	status := translate.PublishStatusWithPolicy(activeChunks, drafts, reviews, global, &ctx.targetLanguage, exempt)

	var unresolved uint32
	for _, review := range reviews {
		for _, issue := range review.Issues {
			if translate.IsBlocking(issue) {
				unresolved++
			}
		}
	}
	unresolved += uint32(len(report.MissingIDs) + len(report.DuplicateIDs) + len(report.MarkupIssues))
	// 跨块重复等错误只有合并时才能看见。工具、正式文件和收尾必须给出同一个结论。
	if status == translate.PublishStatusComplete && !MergeReportOK(report) {
		status = translate.PublishStatusNeedsAttention
	}
	if status != translate.PublishStatusComplete {
		unresolved = max(unresolved, 1)
	}
	return mergeOutcome{version: versions.GlobalReview, report: report, status: status, unresolved: unresolved, pages: pages}, nil
}

// errNoMergeChunks 是「没有可合并的分块」的统一文案。
var errNoMergeChunks = errors.New("没有可合并的分块")

// errAllChunksSkipped 是「全部分块都被跳过」的统一文案。
var errAllChunksSkipped = errors.New("全部分块都被跳过，没有可合并的内容")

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
	if err := ctx.artifacts.WriteMergeReport(&outcome.report); err != nil {
		return "", storageError(err)
	}
	if err := outcome.writeResult(ctx); err != nil {
		return "", storageError(err)
	}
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

func (m *mergeOutcome) writeResult(ctx *JobContext) error {
	result := translate.TranslationResult{
		NovelID: ctx.scope.NovelID, JobID: ctx.scope.JobID, TargetLanguage: ctx.targetLanguage,
		Pages: m.pages, Status: m.status, Unresolved: m.unresolved,
	}
	return writeStamped(ctx, "result", "result", m.version, ctx.artifacts.WriteResult, &result)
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
			known, err := ctx.planIDs()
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
				Notes:          textutil.Head(notes, 4_000),
			}
			if err := writeStamped(ctx, "global_review", "global", phaseVersions(ctx).GlobalReview, ctx.artifacts.WriteGlobalReview, &review); err != nil {
				return "", storageError(err)
			}
			_ = ctx.touchCheckpoint(agent.PhaseGlobalReview)
			return toolResult(map[string]any{"recorded": true, "passed": passed})
		},
	}
}

// renderMarkdownForPublish 渲染合并稿；原文映射缺失是存储错误。
func renderMarkdownForPublish(ctx *JobContext, pages map[uint32][]translate.TranslatedLine) (string, error) {
	source, found, err := ctx.artifacts.ReadSource()
	if err != nil {
		return "", storageError(err)
	}
	if !found {
		return "", toolError("storage", "缺少原文映射")
	}
	return translate.RenderMarkdown(&source, pages), nil
}
