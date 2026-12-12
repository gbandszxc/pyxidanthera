// Package translation 迁移 Rust `translation` 模块的 Agent 层：三角色工具集、
// 分块计划与阶段版本、翻译 Job 服务。
//
// 本文件只放工具契约常量与工具辅助：结构化错误、结果裁剪、参数解析与枚举
// 文案转换。工具名、参数与返回严格对齐内置资源（`resources/agent/**`），
// 参数错误在产生副作用之前以 JSON 载荷交还模型。
package translation

import (
	"encoding/json/v2"
	"fmt"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// ----------------------------------------------------------------------
// 工具契约摘要（协调者拼进系统提示；子 Agent 随首条用户消息注入）
// ----------------------------------------------------------------------

// CoordinatorToolContract 是协调者工具契约（与 SKILL.md §3.2 一致）。
const CoordinatorToolContract = `工具契约（参数名与返回字段固定，不得另造）：
- load_resource(resource_id) → 文本；
- prepare_source() → {pages, chunks, segments, budget}；
- read_chunk_summary(chunk_ids[]) → 每块摘要（不含全文）；
- read_chunk(chunk_id, include_context) → {segments, context, terms, style}；
- submit_scan(chunk_id, terms[], style, notes, confidence) → 已提交或冲突提示；
- freeze_constraints() → {version, terms, style, conflicts, unresolved}；
- dispatch_scan(chunk_ids[]) → 每块 {chunk_id, status, usage, issue_count}；
- dispatch_translation(chunk_ids[]) → 每块 {chunk_id, status, usage, issue_count}；
- dispatch_review(chunk_ids[]) → 每块 {chunk_id, status, usage, issue_count}；
- revise_draft(chunk_id, patches:[{segment_id, text}]) → {chunk_id, version, patched, pending_review}；
  只替换点名的片段，不新增 / 删除 / 重排；修订后旧审查结论失效，必须重新 dispatch_review 复检；
- read_review_summary(chunk_ids?) → 问题汇总与受影响块；
- merge_drafts() → {coverage_ok, order_ok, duplicate_ids, missing_ids, markup_issues}；
- record_global_review(sample_chunk_ids[], notes, passed)；
- publish() → {published, status, unresolved}；
- reset_phase(phase) → 使该阶段及下游产物失效；
- job_status() → 状态、阶段、计数、预算与待办
  （pending_scan / pending_translate / pending_rework / pending_review）。
派发工具返回 status=ok 才计为完成；paused / awaiting_confirmation / fatal 时立即停止派发。`

// TranslatorToolContract 是翻译子 Agent 工具契约（随首条用户消息注入，不进系统提示词）。
const TranslatorToolContract = `工具契约：
- load_resource(resource_id)：仅 role:translator、skill:smart-translator、reference:domain-*；
- read_chunk(chunk_id, include_context) → {segments, context, terms, style}；
- submit_translation(chunk_id, segments:[{id, text}]) → 提交结果。
必须先 read_chunk 再 submit_translation；每个输入 segment ID 恰好出现一次且顺序一致。`

// ReviewerToolContract 是审查子 Agent 工具契约（随首条用户消息注入，不进系统提示词）。
const ReviewerToolContract = `工具契约：
- load_resource(resource_id)：仅 role:reviewer、skill:smart-translator、reference:domain-*；
- read_chunk(chunk_id, include_context) → {segments, context, terms, style}；
- read_translation(chunk_id) → {draft_version, segments, constraints_version, terms, style}；
- submit_review(chunk_id, verdict, issues:[{segment_id, kind, severity, detail}], notes)。
分级：verdict=pass 允许 issues 为空或全部为 minor（minor 不阻塞，保留供展示与可选修订）；
存在任意 major / critical 时必须 verdict=needs_fix，且 needs_fix 必须至少一条 major / critical。
仅有 minor 建议时不要提交 needs_fix，工具会以 minor_only 拒绝。
输出纪律：读完一块就立即调用 submit_review；不要在回复里写审查分析、逐句评语或问题清单正文。
每条 detail 不超过 120 字、最多 5 条 issues；notes 不超过 200 字。超长输出会被网关截断并导致本块审查失败。`

// ScannerToolContract 是扫描子 Agent 工具契约（随首条用户消息注入，不进系统提示词）。
const ScannerToolContract = `工具契约：
- load_resource(resource_id)：仅 role:scanner、skill:smart-translator、reference:domain-*；
- read_chunk(chunk_id, include_context) → {segments, context, terms, style}；
- submit_scan(chunk_id, terms:[{source_term, locked_translation, term_type, aliases, notes}], style, notes, confidence) → 提交结果。
必须先 read_chunk 再 submit_scan；只提交本块；术语锁定译名不得为假名原文，风格不得要求保留拟声词/假名；
ruby 注释策略只描述「读音」的处理方式，不得要求改动标记数量与结构。`

// ----------------------------------------------------------------------
// 结构化错误与结果裁剪
// ----------------------------------------------------------------------

// toolResultTokenLimit 是单次工具结果回传上限；超出改为摘要。
const toolResultTokenLimit = agent.ToolResultTokenLimit

// toolError 构造结构化工具错误：载荷形如 `{"error":{"code","message"}}`。
func toolError(code, message string) *agent.ToolError {
	return agent.NewToolError(code, message)
}

// toolErrorWith 在结构化错误顶层追加字段（如候选块 ID、预估 token）。
//
// 只允许安全摘要：不得携带原文、译文或凭据。
func toolErrorWith(code, message string, extra map[string]any) *agent.ToolError {
	err := agent.NewToolError(code, message)
	if len(extra) > 0 {
		err.Data = make(map[string]any, len(extra))
		for key, value := range extra {
			err.Data[key] = value
		}
	}
	return err
}

// marshalCompact 序列化为紧凑 JSON（确定性键序）。
//
// 供会话记录、诊断载荷与工具结果共用：键序确定，用户已有 journal 可按行
// 回放，落盘内容不会因 map 迭代序而抖动。
func marshalCompact(value any) (string, error) {
	data, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return "", fmt.Errorf("无法序列化任务数据: %w", err)
	}
	return string(data), nil
}

// toolResult 是工具结果统一出口：JSON 文本 + token 上限。
//
// 超限时给摘要与引用而不是静默丢内容：模型据此缩小范围或改用摘要工具。
func toolResult(value any) (string, error) {
	text, err := marshalCompact(value)
	if err != nil {
		return "", toolError("internal", err.Error())
	}
	tokens := agent.EstimateTokens(text)
	if tokens <= toolResultTokenLimit {
		return text, nil
	}
	summary, err := marshalCompact(map[string]any{
		"truncated":      true,
		"token_estimate": tokens,
		"limit":          toolResultTokenLimit,
		"summary":        agent.TruncateToTokens(text, toolResultTokenLimit/2),
		"hint":           "结果超过单次读取上限；请缩小 chunk_ids 范围或改用摘要工具",
	})
	if err != nil {
		return "", toolError("internal", err.Error())
	}
	return summary, nil
}

// decodeArgs 把模型给出的参数文本解析为对象。
//
// 运行层已把空白 / null 归一为 `{}`，并把字符串包对象解包一次；这里只兜底
// 非法 JSON，返回结构化参数错误而不是让工具 panic。
func decodeArgs(raw string) (map[string]any, error) {
	args := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return args, nil
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil, toolError("invalid_args", "参数必须是 JSON 对象")
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

// boundArgs 在读取产物或消耗额度前，校验子任务只能提交派发给自己的块。
func boundArgs(raw, chunkID string) (map[string]any, error) {
	args, err := decodeArgs(raw)
	if err != nil {
		return nil, err
	}
	id, err := argStr(args, "chunk_id")
	if err != nil {
		return nil, err
	}
	if id != chunkID {
		return nil, toolErrorWith("out_of_scope", "只能提交本次派发的分块", map[string]any{"expected": chunkID, "actual": id})
	}
	return args, nil
}

// argStr 读取必填非空字符串参数。
//
// 保留原始字符串（不 trim），只要求 trim 后非空；缺失或类型不符返回
// `invalid_args`，与 Rust `arg_str` 文案一致。
func argStr(args map[string]any, key string) (string, error) {
	value, ok := args[key].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", toolError("invalid_args", "缺少参数 "+key)
	}
	return value, nil
}

// argStrList 读取非空字符串数组：逐项 trim 后非空，保留首现顺序去重。
//
// 重复 ID 只保留首现：模型偶发重复列出同一块时，避免同一块在同一批里被
// 并发派发两次（双倍 token 消耗、草稿版本的读改写竞争）。
func argStrList(args map[string]any, key string) ([]string, error) {
	raw, ok := args[key].([]any)
	if !ok {
		return nil, toolError("invalid_args", "缺少数组参数 "+key)
	}
	values := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			return nil, toolError("invalid_args", key+" 只能包含非空字符串")
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return nil, toolError("invalid_args", key+" 只能包含非空字符串")
		}
		values = append(values, text)
	}
	if len(values) == 0 {
		return nil, toolError("invalid_args", key+" 不能为空数组")
	}
	return dedupStrings(values), nil
}

// dedupStrings 保留首现顺序去重（dispatch ids 与统计类工具的列表参数共用）。
func dedupStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

// argBool 读取可选布尔参数；缺失或类型不符时取默认值。
func argBool(args map[string]any, key string, fallback bool) bool {
	if value, ok := args[key].(bool); ok {
		return value
	}
	return fallback
}

// ----------------------------------------------------------------------
// 枚举文案与用量转换
// ----------------------------------------------------------------------

// severityStr 返回问题严重度的线上字符串。
func severityStr(severity translate.Severity) string { return string(severity) }

// verdictStr 返回审查结论的线上字符串。
func verdictStr(verdict translate.ReviewVerdict) string { return string(verdict) }

// confidenceStr 返回扫描置信度的线上字符串。
func confidenceStr(confidence translate.Confidence) string { return string(confidence) }

// publishStatusStr 返回发布状态的线上字符串。
func publishStatusStr(status translate.PublishStatus) string { return string(status) }

// segmentKindStr 返回片段语义类型的线上字符串。
func segmentKindStr(kind translate.SegmentKind) string { return string(kind) }

// agentUsage 把产物层 token 用量转换为运行层用量。
func agentUsage(usage translate.TokenUsage) agent.TokenUsage {
	return agent.TokenUsage{Input: usage.Input, Output: usage.Output, Total: usage.Total}
}
