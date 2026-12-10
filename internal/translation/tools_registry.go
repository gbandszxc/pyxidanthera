// 四个角色的工具集装配（对应 Rust `coordinator_tools` / `translator_tools` /
// `scanner_tools` / `reviewer_tools`）。
//
// 工具集是角色权限边界：协调者有派发与阶段写入，子 Agent 只有「读本块 + 提交
// 本块产物」。装配顺序与内置资源里的工具签名表一致（`resources/agent/**`），
// 新增工具必须同时更新契约文本与角色提示词，否则模型看不到它。
package translation

import (
	"github.com/gbandszxc/Pyxidanthera/internal/agent"
)

// coordinatorTools 返回协调者工具集（16 个工具实例，19 个不同工具名之一部分）。
func coordinatorTools(ctx *JobContext) []agent.Tool {
	return []agent.Tool{
		loadResourceTool(),
		prepareSourceTool(ctx),
		readChunkSummaryTool(ctx),
		readChunkTool(ctx),
		submitScanTool(ctx),
		freezeConstraintsTool(ctx),
		dispatchTool(ctx, DispatchScan),
		dispatchTool(ctx, DispatchTranslate),
		dispatchTool(ctx, DispatchReview),
		reviseDraftTool(ctx),
		readReviewSummaryTool(ctx),
		mergeDraftsTool(ctx),
		recordGlobalReviewTool(ctx),
		publishTool(ctx),
		resetPhaseTool(ctx),
		jobStatusTool(ctx),
	}
}

// translatorTools 返回翻译子 Agent 工具集。
func translatorTools(ctx *JobContext, chunkID string) []agent.Tool {
	return []agent.Tool{
		loadResourceTool(),
		readChunkTool(ctx),
		submitTranslationTool(ctx, chunkID),
	}
}

// scannerTools 返回扫描子 Agent 工具集。
func scannerTools(ctx *JobContext, chunkID string) []agent.Tool {
	return []agent.Tool{
		loadResourceTool(),
		readChunkTool(ctx),
		submitScanToolLocked(ctx, chunkID),
	}
}

// reviewerTools 返回审查子 Agent 工具集。
func reviewerTools(ctx *JobContext, chunkID string) []agent.Tool {
	return []agent.Tool{
		loadResourceTool(),
		readChunkTool(ctx),
		readTranslationTool(ctx),
		submitReviewTool(ctx, chunkID),
	}
}
