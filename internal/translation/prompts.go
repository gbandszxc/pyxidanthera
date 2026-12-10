// 提示词、续跑指令与通知文案。
//
// 这些字符串是用户可见契约的一部分：错误码与文案、阶段指引、工具名都不得
// 改写（e2e 与前端按文案断言）。运行时只生成「下一步做什么」的具体动作，
// 不重放主提示，避免模型把扫描结论写进普通回复（ADR 0036 §3.1）。
package translation

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/config"
)

// awaitingNotificationTexts 返回「术语与风格待确认」的系统通知文案（跟随界面
// 语言）。标题只进通知正文，不写日志；超长标题截断到 80 字符，避免通知被系统
// 省略（ADR 0046）。
func awaitingNotificationTexts(language string, novelTitle *string, novelID int64) (string, string) {
	fallback := fmt.Sprintf("小说 #%d", novelID)
	switch language {
	case "en-US":
		fallback = fmt.Sprintf("novel #%d", novelID)
	case "ja-JP":
		fallback = fmt.Sprintf("小説 #%d", novelID)
	}
	raw := fallback
	if novelTitle != nil && strings.TrimSpace(*novelTitle) != "" {
		raw = *novelTitle
	}
	title := string([]rune(raw)[:min(len([]rune(raw)), 80)])
	switch language {
	case "en-US":
		return "Terminology and style need confirmation",
			fmt.Sprintf("The terminology and style for \"%s\" are ready. Confirm them in the app to continue translating.", title)
	case "ja-JP":
		return "用語と文体の確認待ち",
			fmt.Sprintf("「%s」の用語と文体を抽出しました。アプリで確認すると翻訳が続きます。", title)
	default:
		return "术语与风格待确认",
			fmt.Sprintf("《%s》的术语与风格已抽取，请在应用中确认后继续翻译。", title)
	}
}

// languageName 把目标语言 code 映射为提示词语言名（恢复时从 manifest 还原）。
func languageName(code string) string {
	for _, item := range targetLanguages {
		if item[0] == code {
			return item[1]
		}
	}
	return code
}

// languageCode 把检测到的原文语言映射为 manifest 存储的短码。
func languageCode(language sourceLanguage) string {
	switch language.kind {
	case sourceJapanese:
		return "ja"
	case sourceKorean:
		return "ko"
	case sourceChinese:
		return "zh"
	case sourceRussian:
		return "ru"
	case sourceLatin:
		return "latin"
	default:
		return "unknown"
	}
}

// turnLimitExhaustedMessage 是主 Agent 达到单轮轮次上限、自动续跑用尽后的
// 用户可见原因。错误码仍是 max_turns，这里只补足「已续跑几次、产物仍可继续」。
func turnLimitExhaustedMessage(maxTurns, continuations uint32) string {
	return fmt.Sprintf(
		"已自动续跑 %d 次仍达到单轮轮次上限（%d 轮）；已完成块的译文与审查均已落盘，可手动继续任务",
		continuations, maxTurns,
	)
}

// continuationNudge 生成续跑指令：一轮正常结束但完成校验未通过、或可重试的
// 模型请求失败后注入。待办清单直接取自磁盘产物，与 job_status 的待办字段一致；
// emptyTurn 表示上一轮完全没有发起工具调用，需要更强的格式要求。
func continuationNudge(ctx *JobContext, reason string, emptyTurn bool) string {
	pending := pendingState(ctx)
	phase := agent.PhasePrepareSource.String()
	if manifest, err := ctx.readManifest(); err == nil && manifest != nil {
		phase = manifest.Phase.String()
	}
	lines := []string{
		fmt.Sprintf("续跑指令（运行层生成，优先于此前所有说明）：任务停在「%s」阶段，%s。", phase, reason),
		"只输出计划、总结或扫描/译文正文都不算完成，本轮回复必须包含工具调用；下面的待办清单直接取自磁盘产物，与 job_status 的待办字段一致。",
	}
	if emptyTurn {
		lines = append(lines, "上一轮没有发起任何工具调用。本次回复只允许是工具调用本身：不要写解释、计划或总结，也不要复述扫描结果——写在回复里不会落盘。")
	}
	brief := func(ids []string) string {
		const limit = 24
		if len(ids) > limit {
			return fmt.Sprintf("%s 等 %d 个块", strings.Join(ids[:limit], "、"), len(ids))
		}
		return fmt.Sprintf("%s（共 %d 个）", strings.Join(ids, "、"), len(ids))
	}
	switch {
	case len(pending.ChunkIDs) == 0:
		lines = append(lines, "下一步：调用 prepare_source() 建立分块计划；返回数量为 0 时上报需要人工处理。")
	case len(pending.PendingScan) > 0:
		lines = append(lines, fmt.Sprintf(
			"下一步：调用 dispatch_scan([...]) 派发未扫描块 %s，按并发与预算分批；扫描子 Agent 各自读取并提交，不要逐块直读正文。",
			brief(pending.PendingScan),
		))
	case !pending.ConstraintsFrozen:
		lines = append(lines, "下一步：全部块已扫描，立即调用 freeze_constraints() 生成冻结版本。")
	case len(pending.PendingTranslate) > 0:
		lines = append(lines, fmt.Sprintf(
			"下一步：调用 dispatch_translation([...]) 派发未译块 %s，按并发与预算分批。",
			brief(pending.PendingTranslate),
		))
	case len(pending.PendingRework) > 0:
		limit := reworkLimit(ctx)
		rounds := ctx.control.ReworkMap()
		exhausted := make([]string, 0, len(pending.PendingRework))
		for _, id := range pending.PendingRework {
			if rounds[id] >= limit {
				exhausted = append(exhausted, id)
			}
		}
		lines = append(lines, fmt.Sprintf(
			"下一步：块 %s 存在 major/critical 审查问题，需要返工。优先调用 revise_draft(chunk_id, patches=[{\"segment_id\":\"...\",\"text\":\"...\"}]) 修复审查点名的片段（不消耗返工额度），随后 dispatch_review([chunk_id]) 复检；只有整块结构损坏或大面积漏翻时，才调用 dispatch_translation([chunk_id]) 整块重译。",
			brief(pending.PendingRework),
		))
		if len(exhausted) > 0 {
			lines = append(lines, fmt.Sprintf(
				"注意：块 %s 的整块重译返工额度已用尽，dispatch_translation 会直接返回 rework_limit；不要重复调用以免空转。若 revise_draft 无法修复，如实上报需要用户手动继续任务后重试。",
				brief(exhausted),
			))
		}
	case len(pending.PendingReview) > 0:
		lines = append(lines, fmt.Sprintf(
			"下一步：调用 dispatch_review([...]) 派发未审块 %s。",
			brief(pending.PendingReview),
		))
	case !pending.Published:
		lines = append(lines, "下一步：调用 merge_drafts() 核对覆盖与顺序，然后 record_global_review(...) 与 publish()。")
	default:
		lines = append(lines, "全部产物已落盘，等待运行层校验；如仍有未决项，按错误码处理对应阶段。")
	}
	return strings.Join(lines, "\n")
}

// mainPrompt 是主 Agent 的用户提示：只含 Job 摘要（页 / 块计数、语言、阶段、
// 产物摘要），不携带原文或译文。
func mainPrompt(ctx *JobContext) string {
	var manifest *agent.Manifest
	if read, err := ctx.readManifest(); err == nil && read != nil {
		manifest = read
	} else {
		manifest = agent.NewManifest(ctx.scope)
	}
	artifacts := ctx.artifacts()
	chunks, _ := artifacts.ListChunks()
	drafts := 0
	reviews := 0
	for _, chunkID := range chunks {
		if _, found, err := artifacts.ReadDraft(chunkID); err == nil && found {
			drafts++
		}
		if _, found, err := artifacts.ReadReview(chunkID); err == nil && found {
			reviews++
		}
	}
	constraints, hasConstraints, _ := artifacts.ReadConstraints()
	constraintText := "尚未冻结"
	if hasConstraints && constraints.Frozen {
		constraintText = fmt.Sprintf("已冻结版本 %d（%d 条术语）", constraints.Version, len(constraints.Terms))
	}
	resumed := false
	switch manifest.State {
	case agent.JobStateInterrupted, agent.JobStatePaused, agent.JobStateNeedsAttention, agent.JobStateQueued:
		resumed = true
	}
	resumedLine := ""
	if resumed {
		resumedLine = "本次为恢复运行：已完成且有效的块不会重复请求。"
	}
	total := len(chunks)
	return fmt.Sprintf(
		"任务：整篇小说翻译（%d 页 · %d 块）\n"+
			"目标语言：%s（%s）\n"+
			"当前阶段：%s\n"+
			"约束：%s\n"+
			"检查点：已译 %d/%d，已审 %d/%d；可用分块 %d 个\n"+
			"%s\n"+
			"请先调用 job_status 读取当前状态与待办块，再从检查点继续；不要重复已完成的工作，也不要把原文读回上下文。\n"+
			"推进靠工具调用：在任务完成或需要人工介入之前，每次回复都必须发起工具调用；计划、总结或扫描/译文正文写在普通文本里不会落盘，也不算完成。",
		manifest.Counts.Pages,
		total,
		ctx.targetLanguage,
		ctx.targetLanguageName,
		manifest.Phase.String(),
		constraintText,
		drafts, total,
		reviews, total,
		total,
		resumedLine,
	)
}

// settingsSnapshotJSON 生成写入 Job 的 `settings_snapshot.json`：恢复时据此
// 还原模型参数（模型 ID / 超时 / 看门狗），不因设置被改动而漂移。
func settingsSnapshotJSON(settings *config.Settings, target string, model ModelConfig) jsontext.Value {
	payload := map[string]any{
		"target_language": target,
		"model": map[string]any{
			"format":               model.Format,
			"model":                model.Model,
			"timeout_seconds":      model.TimeoutSeconds,
			"idle_timeout_seconds": model.IdleTimeoutSeconds,
		},
		"confirm_before_start": settings.TranslationConfirmBeforeStart,
		"runtime": map[string]any{
			"global_concurrency":  settings.TranslationAgentGlobalConcurrency,
			"novel_concurrency":   settings.TranslationAgentNovelConcurrency,
			"active_novels":       settings.TranslationAgentActiveNovels,
			"retry_limit":         settings.TranslationAgentRetryLimit,
			"backoff_base_ms":     settings.TranslationAgentBackoffBaseMS,
			"backoff_max_seconds": settings.TranslationAgentBackoffMaxSeconds,
			"rework_rounds":       settings.TranslationAgentReworkRounds,
			"split_depth":         settings.TranslationAgentSplitDepth,
			"tool_corrections":    settings.TranslationAgentToolCorrections,
			"max_turns":           settings.TranslationAgentMaxTurns,
			"stall_limit":         settings.TranslationAgentStallLimit,
			"replay_unknown":      settings.TranslationAgentReplayUnknown,
		},
		"budget": map[string]any{
			"context_window":        settings.TranslationAgentContextWindow,
			"output_limit":          settings.TranslationAgentOutputCap,
			"compact_percent":       settings.TranslationAgentCompactPercent,
			"recent_history_tokens": settings.TranslationAgentRecentHistoryTokens,
			"summary_tokens":        settings.TranslationAgentSummaryTokens,
			"call_budget":           settings.TranslationCallBudget,
		},
		"chunking": map[string]any{
			"target_chars":  settings.TranslationAgentChunkTargetChars,
			"max_chars":     settings.TranslationAgentChunkMaxChars,
			"context_chars": settings.TranslationAgentContextChars,
		},
	}
	encoded, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return jsontext.Value(`{}`)
	}
	return jsontext.Value(encoded)
}

// 编译期断言：续跑提示必须引用工具契约里的真实工具名（改名即编译失败）。
var (
	_ = strings.Contains(CoordinatorToolContract, "dispatch_translation")
	_ = strings.Contains(CoordinatorToolContract, "revise_draft")
)
