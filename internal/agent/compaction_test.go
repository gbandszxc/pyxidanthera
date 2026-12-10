package agent

import (
	"context"
	jsontext "encoding/json/jsontext"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/gbandszxc/Pyxidanthera/internal/llm"
)

// fakeCompletionClient 是脚本化的普通完成请求：成功返回固定摘要，或返回错误。
type fakeCompletionClient struct {
	mu       sync.Mutex
	reply    string
	fail     bool
	requests []llm.Request
}

func (f *fakeCompletionClient) Complete(_ context.Context, request llm.Request) (*llm.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.mu.Unlock()
	if f.fail {
		return nil, errors.New("mock failure")
	}
	return &llm.Response{
		Text:  f.reply,
		Usage: &llm.Usage{Input: 3, Output: 2, Total: 5},
	}, nil
}

func (f *fakeCompletionClient) requestsSnapshot() []llm.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.Request(nil), f.requests...)
}

func compactionScope() JobScope {
	return JobScope{NovelID: 5, JobID: "20261024210000-abc123", Generation: 1}
}

func compactionTestConfig() CompactionConfig {
	return NewCompactionConfig(BudgetConfig{
		ContextWindow: 4_096,
		OutputLimit:   1_024,
		CompactPct:    50,
		RecentTokens:  64,
		SummaryTokens: 128,
		CallBudget:    0,
	}, compactionScope())
}

func chineseText(count int) string {
	return strings.Repeat("中", count)
}

func userMessage(text string) llm.Message {
	return llm.Message{Role: llm.RoleUser, Text: text}
}

func assistantCall(id string) llm.Message {
	return llm.Message{
		Role: llm.RoleAssistant,
		ToolCalls: []llm.ToolCall{{
			ID:        id,
			Name:      "translate",
			Arguments: `{"chunk":"c0001"}`,
		}},
	}
}

func toolResultMessage(call string) llm.Message {
	return llm.Message{Role: llm.RoleTool, ToolCallID: call, Name: "translate", Text: chineseText(200)}
}

func bigToolResultMessage(call string, chars int) llm.Message {
	return llm.Message{Role: llm.RoleTool, ToolCallID: call, Name: "translate", Text: chineseText(chars)}
}

func errorToolResultMessage(call string, chars int) llm.Message {
	return llm.Message{Role: llm.RoleTool, ToolCallID: call, Name: "translate", Text: chineseText(chars), ToolError: true}
}

// TestTriggerUsesProjectedTokensOverThreshold 迁移自
// `trigger_uses_projected_tokens_over_threshold`。
func TestTriggerUsesProjectedTokensOverThreshold(t *testing.T) {
	compactor := NewCompactor(&fakeCompletionClient{}, compactionTestConfig())
	if compactor.ShouldCompact(projectedTokens([]llm.Message{userMessage("short")})) {
		t.Fatal("小历史不应触发压缩")
	}
	if !compactor.ShouldCompact(projectedTokens([]llm.Message{userMessage(chineseText(20_000))})) {
		t.Fatal("大历史应触发压缩")
	}
}

// TestRecentStartNeverSplitsToolPairs 迁移自 `recent_start_never_splits_tool_pairs`。
func TestRecentStartNeverSplitsToolPairs(t *testing.T) {
	history := []llm.Message{
		userMessage("goal"),
		assistantCall("call_1"),
		toolResultMessage("call_1"),
		userMessage("next"),
		assistantCall("call_2"),
		toolResultMessage("call_2"),
	}
	for _, budget := range []uint32{10, 30, 64, 128} {
		start := recentStart(history, budget)
		if start >= len(history) {
			continue
		}
		if isToolResult(history[start]) {
			t.Fatalf("保留区不能以孤立 tool result 开头（budget %d, start %d）", budget, start)
		}
		if start > 0 && history[start].Role == llm.RoleAssistant {
			if start+1 < len(history) && !isToolResult(history[start+1]) {
				t.Fatalf("assistant tool_call 后必须紧跟结果（budget %d）", budget)
			}
		}
	}
}

// TestCompactionReturnsNewHistoryAndKeepsOriginal 迁移自
// `compaction_returns_new_history_and_keeps_original`。
func TestCompactionReturnsNewHistoryAndKeepsOriginal(t *testing.T) {
	original := []llm.Message{
		userMessage("goal"),
		assistantCall("call_1"),
		toolResultMessage("call_1"),
		assistantCall("call_2"),
		toolResultMessage("call_2"),
	}
	snapshotLen := len(original)
	client := &fakeCompletionClient{reply: "目标：翻译；约束：无；进度：2/2；下一步：复核"}
	compactor := NewCompactor(client, compactionTestConfig())
	ctx := context.Background()
	outcome, err := compactor.Compact(ctx, original)
	if err != nil {
		t.Fatalf("摘要成功: %v", err)
	}
	if strings.TrimSpace(outcome.History[0].Text) == "" {
		t.Fatal("摘要应作为首条消息")
	}
	if !strings.Contains(outcome.History[0].Text, "【历史摘要") {
		t.Fatalf("摘要消息应带固定前缀，实际 %q", outcome.History[0].Text)
	}
	if len(original) != snapshotLen {
		t.Fatal("原历史不被覆盖")
	}
	calls, results := 0, 0
	for i := range outcome.History {
		if outcome.History[i].Role == llm.RoleAssistant && len(outcome.History[i].ToolCalls) > 0 {
			calls++
		}
		if isToolResult(outcome.History[i]) {
			results++
		}
	}
	if calls != results || calls < 1 {
		t.Fatalf("保留区工具调用与结果必须成对（calls=%d results=%d）", calls, results)
	}
	requests := client.requestsSnapshot()
	if len(requests) != 1 {
		t.Fatalf("应只发一次摘要请求，实际 %d", len(requests))
	}
	if requests[0].System != SummarySystem {
		t.Fatal("摘要请求使用固定系统提示")
	}
	if requests[0].MaxTokens == nil || *requests[0].MaxTokens < 256 {
		t.Fatalf("摘要输出上限至少 256，实际 %v", requests[0].MaxTokens)
	}
	before := projectedTokens(original)
	after := projectedTokens(outcome.History)
	if after > before {
		t.Fatalf("压缩后估算不应变大：%d → %d", before, after)
	}
	if outcome.Usage.Total != 5 {
		t.Fatalf("用量应来自摘要响应，实际 %+v", outcome.Usage)
	}
}

// TestFailureKeepsOriginalHistory 迁移自 `failure_keeps_original_history`。
func TestFailureKeepsOriginalHistory(t *testing.T) {
	client := &fakeCompletionClient{fail: true}
	original := []llm.Message{userMessage("goal"), userMessage(chineseText(100))}
	compactor := NewCompactor(client, compactionTestConfig())
	_, err := compactor.Compact(context.Background(), original)
	if err == nil || errors.Is(err, ErrCompactionCancelled) || errors.Is(err, ErrCompactionBudgetExhausted) {
		t.Fatalf("模型失败应返回压缩失败错误，实际 %v", err)
	}
	if len(original) != 2 {
		t.Fatal("失败时原历史必须保留")
	}
}

// TestCancellationStopsSummaryRequest 迁移自 `cancellation_stops_summary_request`。
func TestCancellationStopsSummaryRequest(t *testing.T) {
	client := &fakeCompletionClient{reply: "不会到达"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	history := []llm.Message{userMessage("goal"), userMessage(chineseText(100))}
	compactor := NewCompactor(client, compactionTestConfig())
	if _, err := compactor.Compact(ctx, history); !errors.Is(err, ErrCompactionCancelled) {
		t.Fatalf("已取消应返回 ErrCompactionCancelled，实际 %v", err)
	}
	if len(client.requestsSnapshot()) != 0 {
		t.Fatal("取消后不得发出摘要请求")
	}
}

// TestBudgetExhaustedStopsSummaryRequest 保护压缩摘要计入任务预算。
func TestBudgetExhaustedStopsSummaryRequest(t *testing.T) {
	client := &fakeCompletionClient{reply: "unused"}
	tracker := NewBudgetTracker(1)
	if !tracker.TryConsumeCall() {
		t.Fatal("首次消耗应成功")
	}
	config := compactionTestConfig().WithTracker(tracker)
	history := []llm.Message{userMessage("goal"), assistantCall("call_1"), toolResultMessage("call_1")}
	compactor := NewCompactor(client, config)
	if _, err := compactor.Compact(context.Background(), history); !errors.Is(err, ErrCompactionBudgetExhausted) {
		t.Fatalf("预算耗尽应返回哨兵错误，实际 %v", err)
	}
	if len(client.requestsSnapshot()) != 0 {
		t.Fatal("预算耗尽不得发出摘要请求")
	}
}

// TestSummaryLengthIsBounded 迁移自 `summary_length_is_bounded`。
func TestSummaryLengthIsBounded(t *testing.T) {
	text := chineseText(10_000)
	clipped := TruncateToTokens(text, 128)
	if EstimateTokens(clipped) > 128 {
		t.Fatalf("摘要长度超出上限：%d", EstimateTokens(clipped))
	}
	clipped = clipMiddle(text, 128)
	if !strings.Contains(clipped, "中间历史省略") {
		t.Fatal("中段省略标注必须可见")
	}
}

// TestBelowThresholdReturnsWithoutRequest 迁移自
// `below_threshold_returns_none_without_request`。
func TestBelowThresholdReturnsWithoutRequest(t *testing.T) {
	client := &fakeCompletionClient{reply: "unused"}
	compactor := NewCompactor(client, compactionTestConfig())
	if compactor.ShouldCompact(projectedTokens([]llm.Message{userMessage("small")})) {
		t.Fatal("未达阈值不应触发")
	}
	if len(client.requestsSnapshot()) != 0 {
		t.Fatal("未达阈值不得发起请求")
	}
}

// TestEmergencyTruncateShrinksResults 迁移自
// `emergency_truncate_shrinks_results_and_keeps_structure`。
func TestEmergencyTruncateShrinksResults(t *testing.T) {
	history := []llm.Message{
		userMessage("goal"),
		assistantCall("call_1"),
		toolResultMessage("call_1"),
		assistantCall("call_2"),
		bigToolResultMessage("call_2", 2_000),
		assistantCall("call_3"),
		bigToolResultMessage("call_3", 3_000),
	}
	current := projectedTokens(history)
	compactor := NewCompactor(&fakeCompletionClient{}, compactionTestConfig())
	truncated, count := compactor.EmergencyTruncate(history, current, current/3, 256)
	if count < 2 {
		t.Fatalf("两个大结果都应被截断，实际 %d", count)
	}
	if len(truncated) != len(history) {
		t.Fatal("消息条数不变")
	}
	if truncated[1].Role != llm.RoleAssistant {
		t.Fatal("配对结构不变")
	}
	if truncated[2].Role != llm.RoleTool {
		t.Fatal("配对结构不变")
	}
	after := projectedTokens(truncated)
	if after >= current {
		t.Fatalf("截断后估算必须下降（%d → %d）", current, after)
	}
	rendered := renderTranscript(truncated)
	if !strings.Contains(rendered, "已截断") {
		t.Fatal("截断标注必须可见")
	}
	if !strings.Contains(rendered, "[tool_result translate]") {
		t.Fatal("未截的小结果应原样保留")
	}
}

// TestEmergencyTruncateNeverTouchesErrorResults 迁移自
// `emergency_truncate_never_touches_error_results`。
func TestEmergencyTruncateNeverTouchesErrorResults(t *testing.T) {
	history := []llm.Message{
		userMessage("goal"),
		assistantCall("call_1"),
		errorToolResultMessage("call_1", 2_000),
	}
	current := projectedTokens(history)
	compactor := NewCompactor(&fakeCompletionClient{}, compactionTestConfig())
	truncated, count := compactor.EmergencyTruncate(history, current, 64, 256)
	if count != 0 {
		t.Fatalf("错误结果不得截断，实际 %d", count)
	}
	if projectedTokens(truncated) != current {
		t.Fatal("历史应原样保留")
	}
}

// TestEmergencyTruncateNoopWhenWithinTarget 迁移自
// `emergency_truncate_noop_when_already_within_target`。
func TestEmergencyTruncateNoopWhenWithinTarget(t *testing.T) {
	history := []llm.Message{userMessage("goal"), assistantCall("call_1"), toolResultMessage("call_1")}
	current := projectedTokens(history)
	compactor := NewCompactor(&fakeCompletionClient{}, compactionTestConfig())
	truncated, count := compactor.EmergencyTruncate(history, current, current, 256)
	if count != 0 || len(truncated) != len(history) {
		t.Fatalf("已达目标不应截断（count=%d len=%d）", count, len(truncated))
	}
}

// TestCompactionKeepsProviderItems 保护 Responses 协议的原始输出项回放。
func TestCompactionKeepsProviderItems(t *testing.T) {
	item := jsontext.Value(`{"type":"reasoning","encrypted_content":"enc-1"}`)
	history := []llm.Message{
		userMessage("goal"),
		{Role: llm.RoleAssistant, ProviderItems: []jsontext.Value{item}, ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "translate"}}},
		toolResultMessage("call_1"),
		userMessage("next"),
		{Role: llm.RoleAssistant, ProviderItems: []jsontext.Value{item}, ToolCalls: []llm.ToolCall{{ID: "call_2", Name: "translate"}}},
		toolResultMessage("call_2"),
	}
	// 保留区只保留最后一组：ProviderItems 必须原样留在投影里。
	config := NewCompactionConfig(BudgetConfig{
		ContextWindow: 4_096, OutputLimit: 1_024, CompactPct: 50,
		RecentTokens: 64, SummaryTokens: 128,
	}, compactionScope())
	client := &fakeCompletionClient{reply: "摘要"}
	compactor := NewCompactor(client, config)
	outcome, err := compactor.Compact(context.Background(), history)
	if err != nil {
		t.Fatalf("压缩: %v", err)
	}
	found := false
	for i := range outcome.History {
		if len(outcome.History[i].ProviderItems) > 0 {
			found = true
		}
	}
	if !found {
		t.Fatal("压缩后必须保留 assistant 的 ProviderItems")
	}
}

// TestJournalRecordsStartDone 保护压缩事件的 journal 记录（只含计数与范围）。
func TestJournalRecordsStartDone(t *testing.T) {
	var records []CompactionRecord
	config := compactionTestConfig().WithJournal(func(record CompactionRecord) {
		records = append(records, record)
	})
	history := []llm.Message{userMessage("goal"), assistantCall("call_1"), toolResultMessage("call_1")}
	compactor := NewCompactor(&fakeCompletionClient{reply: "摘要"}, config)
	if _, err := compactor.Compact(context.Background(), history); err != nil {
		t.Fatalf("压缩: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("成功压缩应记录 start + done，实际 %d", len(records))
	}
	if records[0].Event != CompactionEventStart || records[1].Event != CompactionEventDone {
		t.Fatalf("事件顺序不符: %+v", records)
	}
	if records[1].BeforeTokens == nil || records[1].AfterTokens == nil || records[1].Retained == nil {
		t.Fatalf("完成记录应含估算与保留范围: %+v", records[1])
	}
}
