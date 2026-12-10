// 约束冻结与发布：汇总扫描结果生成约束版本，按完成条件写入正式结果。
package translation

import (
	"context"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// publishTool 构造 `publish`：仅在全部完成条件满足时写入合并稿与正式结果。
func publishTool(ctx *JobContext) agent.Tool {
	return agent.Tool{
		Name:        "publish",
		Description: "发布整篇译文：仅在全部完成条件满足时写入合并稿与正式结果。",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}},
		Run: func(_ context.Context, _ string) (string, error) {
			return publishImpl(ctx)
		},
	}
}

// publishImpl 判定完成条件；完成时写 `output/merged.md` 并把状态推进到 completed。
func publishImpl(ctx *JobContext) (string, error) {
	outcome, err := computeMerge(ctx)
	if err != nil {
		return "", toolError("publish_failed", err.Error())
	}
	versions := phaseVersions(ctx)
	complete := outcome.status == translate.PublishStatusComplete && MergeReportOK(outcome.report)
	status := outcome.status
	if complete {
		status = translate.PublishStatusComplete
	}
	unresolved := outcome.unresolved
	if complete {
		unresolved = 0
	} else if unresolved < 1 {
		unresolved = 1
	}
	if complete {
		markdown, err := renderMarkdownForPublish(ctx, outcome.pages)
		if err != nil {
			return "", err
		}
		if _, err := requireStore(ctx); err != nil {
			return "", storageError(err)
		}
		if err := ctx.store.WriteAtomic("output/merged.md", []byte(markdown)); err != nil {
			return "", toolError("storage", err.Error())
		}
	}
	scope := ctx.scopeRef()
	result := translate.TranslationResult{
		NovelID:        scope.NovelID,
		JobID:          scope.JobID,
		TargetLanguage: ctx.targetLanguage,
		Pages:          outcome.pages,
		Status:         status,
		Unresolved:     unresolved,
	}
	if err := writeResult(ctx, &result); err != nil {
		return "", storageError(err)
	}
	stamp(ctx, "result", "result", versions.GlobalReview)
	if complete {
		_ = ctx.touchCheckpoint(agent.PhasePublish)
		_ = ctx.updateManifest(func(manifest *agent.Manifest) {
			manifest.State = agent.JobStateCompleted
			manifest.Phase = agent.PhasePublish
		})
	}
	_ = ctx.refreshCounts()
	return toolResult(map[string]any{
		"published":  complete,
		"status":     publishStatusStr(status),
		"unresolved": unresolved,
	})
}
