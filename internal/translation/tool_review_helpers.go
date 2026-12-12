// 审查请求降档与分块细分：都是「纯计算 + 一次落盘」的小工具，不持有模型许可。
package translation

import (
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
	"github.com/gbandszxc/pyxidanthera/internal/textutil"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// applyReviewThinking 把审查请求的思考强度降到 low 档（按协议写对应字段）。
//
// params 来自模型配置的 request_params，已经过三协议归一化（ADR 0032）：Chat 在
// 顶层 reasoning_effort，Responses 嵌套在 reasoning.effort，Anthropic 是
// thinking.budget_tokens（档位表同 providers：low=2048，且不超过输出上限 − 1024）。
// 只在归一化已建好对应字段时降档——用户显式关闭思考（无 reasoning / thinking
// 字段）时不强行开启。
//
// 审查是结构化输出任务：长思考只会挤占网关常见的 8~10k 输出封顶，让
// submit_review 因 finish_reason=Length 失败。
func applyReviewThinking(params map[string]any, format string, outputCap *uint64) {
	protocol, err := llm.ResolveFormat(format)
	if err != nil {
		return
	}
	key := "reasoning_effort"
	switch protocol {
	case llm.FormatAnthropic:
		thinking, _ := params["thinking"].(map[string]any)
		if thinking["type"] != "enabled" || outputCap == nil || *outputCap <= 1024 {
			return
		}
		budget := max(uint64(1024), min(uint64(2048), *outputCap-1024))
		switch old := thinking["budget_tokens"].(type) {
		case uint64:
			if old <= budget {
				return
			}
		case float64:
			if old <= float64(budget) {
				return
			}
		}
		thinking["budget_tokens"] = budget
		return
	case llm.FormatResponses:
		params, _ = params["reasoning"].(map[string]any)
		key = "effort"
	}
	if level, _ := params[key].(string); level == "medium" || level == "high" || level == "xhigh" {
		params[key] = "low"
	}
}

// splitChunk 细分一个超限块：拆成两个派生块（不超过 split_depth）。
//
// 计划变更全程持锁：read_plan → 算派生 ID → write_chunk → write_plan 是多步
// 组合操作。并发派发同时命中缩块时（dispatch 闸门允许多块并行），无锁的后写会
// 覆盖先写（丢 split 条目），两批派生块也会从同一 max_number 起算而分到相同
// ID（产物相互覆盖）。同步临界区，不跨 await 持有。
//
// 返回派生块 ID；无法细分时返回的状态字符串直接成为 `ChunkOutcome.status`
// （`too_large`，或计划/块缺失时的同一码）。
func splitChunk(ctx *JobContext, chunkID string) ([]string, string) {
	maxDepth := clampInt64(ctx.settings.TranslationAgentSplitDepth, 0, 5)
	ctx.planLock.Lock()
	defer ctx.planLock.Unlock()

	plan, ok := readPlan(ctx)
	if !ok {
		return nil, "too_large"
	}
	index := -1
	for position, entry := range plan.Entries {
		if entry.ID == chunkID {
			index = position
			break
		}
	}
	if index < 0 {
		return nil, "too_large"
	}
	depth := plan.Entries[index].Depth
	if int64(depth) >= maxDepth {
		return nil, "too_large"
	}
	chunk, found, err := ctx.artifacts.ReadChunk(chunkID)
	if err != nil || !found {
		return nil, "too_large"
	}
	take := len(chunk.Segments) / 2
	if take == 0 || take >= len(chunk.Segments) {
		return nil, "too_large"
	}
	halves := [2][]translate.SourceSegment{
		chunk.Segments[:take:take],
		chunk.Segments[take:],
	}
	maxNumber := uint32(0)
	for _, entry := range plan.Entries {
		if number, ok := chunkNumber(entry.ID); ok && number > maxNumber {
			maxNumber = number
		}
	}
	if maxNumber > math.MaxUint32-2 {
		return nil, "too_large"
	}
	contextChars := ctx.chunkConfig().ContextChars
	derived := make([]string, 0, 2)
	for position, half := range halves {
		maxNumber++
		id := formatChunkNumber(maxNumber)
		prevContext := chunk.PrevContext
		if position != 0 {
			prevContext = textutil.Tail(translate.SegmentsText(halves[0]), contextChars)
		}
		nextContext := chunk.NextContext
		if position == 0 {
			nextContext = textutil.Head(translate.SegmentsText(halves[1]), contextChars)
		}
		charCount := 0
		for _, segment := range half {
			charCount += utf8.RuneCountInString(segment.Text)
		}
		derivedChunk := translate.Chunk{
			ID:          id,
			Order:       chunk.Order,
			Segments:    half,
			PrevContext: prevContext,
			NextContext: nextContext,
			Chars:       saturatingUint32(charCount),
		}
		if err := ctx.artifacts.WriteChunk(&derivedChunk); err != nil {
			return nil, "too_large"
		}
		derived = append(derived, id)
	}
	plan.Entries[index] = PlanEntry{
		ID:     derived[0],
		Order:  chunk.Order,
		Parent: &chunkID,
		Depth:  depth + 1,
	}
	second := PlanEntry{
		ID:     derived[1],
		Order:  chunk.Order,
		Parent: &chunkID,
		Depth:  depth + 1,
	}
	plan.Entries = append(plan.Entries, PlanEntry{})
	copy(plan.Entries[index+2:], plan.Entries[index+1:])
	plan.Entries[index+1] = second
	if err := writePlan(ctx, plan); err != nil {
		return nil, "too_large"
	}
	// 计划已落盘：派生块与条目作为整体发布，日志与会话记录不要求在锁内。
	logToolWarn(ctx, agent.RoleMain, agent.PhaseTranslate, chunkID, "chunk_split",
		map[string]string{"depth": formatUint32(depth + 1)})
	ctx.appendSession(map[string]any{
		"kind":            "chunk_split",
		"chunk":           chunkID,
		"depth":           depth + 1,
		"derived":         derived,
		"source_segments": len(chunk.Segments),
	})
	return derived, ""
}

// chunkNumber 提取块 ID 数值，拒绝空串、符号、非十进制与溢出。
func chunkNumber(id string) (uint32, bool) {
	digits, ok := strings.CutPrefix(id, "c")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(digits, 10, 32)
	return uint32(n), err == nil
}

func formatChunkNumber(number uint32) string { return fmt.Sprintf("c%04d", number) }

// formatUint32 把数值转为十进制文本（日志字段用）。
func formatUint32(value uint32) string { return strconv.FormatUint(uint64(value), 10) }

// roleCoordinator 是协调者在诊断日志里的角色名（与 Rust `log_job` 的
// "coordinator" 逐字一致；运行层 Role 枚举没有该取值）。
const roleCoordinator = agent.Role("coordinator")

// logToolEvent 发一条工具层诊断日志。
//
// fields 的值必须是计数、耗时、原因码或长度一类安全摘要；调用方不得传入原文、
// 译文、提示词或凭据。键按字典序排序，保证同一组输入产生相同日志行。
func logToolEvent(ctx *JobContext, level slog.Level, role agent.Role, phase agent.Phase, chunk, event string, fields map[string]string) {
	if ctx == nil || ctx.emitter == nil {
		return
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	attrs := make([]slog.Attr, 0, len(keys))
	for _, key := range keys {
		attrs = append(attrs, slog.String(key, fields[key]))
	}
	ctx.emitter.Log(level, ctx.scope, role, phase, chunk, event, attrs)
}

// logToolWarn 是 logToolEvent 的 warn 档快捷方式。
func logToolWarn(ctx *JobContext, role agent.Role, phase agent.Phase, chunk, event string, fields map[string]string) {
	logToolEvent(ctx, slog.LevelWarn, role, phase, chunk, event, fields)
}

// logToolInfo 是 logToolEvent 的 info 档快捷方式。
func logToolInfo(ctx *JobContext, role agent.Role, phase agent.Phase, chunk, event string, fields map[string]string) {
	logToolEvent(ctx, slog.LevelInfo, role, phase, chunk, event, fields)
}
