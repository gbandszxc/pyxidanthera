package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/llm"
)

// recordedEvent 记录一次事件与一条日志，用于断言事件序列与诊断字段。
type recordedEvent struct {
	event contract.JobEvent
}

type recordedLog struct {
	level  slog.Level
	scope  JobScope
	role   Role
	phase  Phase
	event  string
	fields map[string]string
}

// fakeSink 是线程安全的事件出口。
type fakeSink struct {
	mu     sync.Mutex
	events []recordedEvent
	logs   []recordedLog
}

func (s *fakeSink) Emit(event contract.JobEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, recordedEvent{event: event})
}

func (s *fakeSink) Log(level slog.Level, scope JobScope, role Role, phase Phase, chunk, event string, fields []slog.Attr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	values := make(map[string]string, len(fields))
	for _, attr := range fields {
		values[attr.Key] = attr.Value.String()
	}
	s.logs = append(s.logs, recordedLog{level: level, scope: scope, role: role, phase: phase, event: event, fields: values})
}

func (s *fakeSink) last() (contract.JobEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) == 0 {
		return contract.JobEvent{}, false
	}
	return s.events[len(s.events)-1].event, true
}

func (s *fakeSink) all() []contract.JobEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	events := make([]contract.JobEvent, 0, len(s.events))
	for _, recorded := range s.events {
		events = append(events, recorded.event)
	}
	return events
}

func (s *fakeSink) logEvents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	events := make([]string, 0, len(s.logs))
	for _, record := range s.logs {
		events = append(events, record.event)
	}
	return events
}

// fakeScheduler 记录许可与上报。
type fakeScheduler struct {
	mu        sync.Mutex
	acquired  int
	released  int
	successes int
	failures  []llm.FailureClass
}

type fakePermit struct{ scheduler *fakeScheduler }

func (p fakePermit) Release() {
	p.scheduler.mu.Lock()
	defer p.scheduler.mu.Unlock()
	p.scheduler.released++
}

func (s *fakeScheduler) AcquireModelPermit(ctx context.Context, _ int64) (Permit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.acquired++
	s.mu.Unlock()
	return fakePermit{scheduler: s}, nil
}

func (s *fakeScheduler) ReportSuccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.successes++
}

func (s *fakeScheduler) ReportFailure(class llm.FailureClass) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, class)
}

// fakeCompactor 是空实现：测试只验证运行层对接口的调用形态。
type fakeCompactor struct {
	mu        sync.Mutex
	should    bool
	calls     int
	truncated int
}

func (c *fakeCompactor) ShouldCompact(uint32) bool { return c.should }

func (c *fakeCompactor) Compact(context.Context, []llm.Message) (CompactionResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return CompactionResult{History: []llm.Message{{Role: llm.RoleSystem, Text: "摘要"}}}, nil
}

func (c *fakeCompactor) EmergencyTruncate(history []llm.Message, _, _, _ uint32) ([]llm.Message, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.truncated++
	return history, 0
}

// scriptedServer 按顺序返回脚本体。
type scriptedServer struct {
	mu      sync.Mutex
	scripts []string
	bodies  []map[string]any
	server  *httptest.Server
}

func newScriptedServer(t *testing.T, scripts ...string) *scriptedServer {
	t.Helper()
	scripted := &scriptedServer{scripts: scripts}
	scripted.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("读取请求失败: %v", err)
		}
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		scripted.mu.Lock()
		scripted.bodies = append(scripted.bodies, decoded)
		var script string
		if len(scripted.scripts) > 0 {
			script = scripted.scripts[0]
			scripted.scripts = scripted.scripts[1:]
		}
		scripted.mu.Unlock()
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(writer, script)
	}))
	t.Cleanup(scripted.server.Close)
	return scripted
}

func (s *scriptedServer) client(t *testing.T) *llm.Client {
	t.Helper()
	client, err := llm.New(llm.Options{
		Format:     llm.FormatChatCompletions,
		Endpoint:   s.server.URL + "/v1/chat/completions",
		Model:      "mock-model",
		APIKey:     "test-key",
		HTTPClient: s.server.Client(),
	})
	if err != nil {
		t.Fatalf("构造模型客户端失败: %v", err)
	}
	return client
}

func (s *scriptedServer) requests() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := make([]map[string]any, len(s.bodies))
	copy(copied, s.bodies)
	return copied
}

// chatToolCallScript 生成一次工具调用流（含用量）。
func chatToolCallScript(callID, tool, arguments string) string {
	first := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"index": 0, "id": callID, "type": "function",
					"function": map[string]any{"name": tool, "arguments": arguments},
				}},
			},
			"finish_reason": nil,
		}},
	}
	finish := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
	}
	usage := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
	}
	return sseLine(first) + sseLine(finish) + sseLine(usage) + "data: [DONE]\n\n"
}

// chatTextScript 生成一次文本回答流（含用量）。
func chatTextScript(text string) string {
	first := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": text}, "finish_reason": nil,
		}},
	}
	finish := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
	}
	usage := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
	}
	return sseLine(first) + sseLine(finish) + sseLine(usage) + "data: [DONE]\n\n"
}

// chatContentFilterScript 生成一次内容过滤拒绝流。
func chatContentFilterScript() string {
	first := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": "抱歉，我无法处理该内容。"}, "finish_reason": nil,
		}},
	}
	finish := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "content_filter"}},
	}
	return sseLine(first) + sseLine(finish) + "data: [DONE]\n\n"
}

func sseLine(payload map[string]any) string {
	encoded, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return "data: " + string(encoded) + "\n\n"
}

func runtimeScope() JobScope {
	return JobScope{NovelID: 11, JobID: "20261024210000-abc123", Generation: 1}
}

// runRequest 构造一次最小运行。
func runRequest(client *llm.Client, sink EventSink, tools []Tool) RunRequest {
	return RunRequest{
		Role:   RoleTranslator,
		System: "你是测试角色。",
		Prompt: "translate the chunk",
		Client: client,
		Tools:  tools,
		Limits: DefaultRunLimits(),
		Sink:   sink,
		Scope:  runtimeScope(),
		Phase:  PhaseTranslate,
	}
}

func fixedTool(name, output string) Tool {
	return Tool{
		Name:        name,
		Description: "测试工具：返回固定结果",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []any{}},
		Run: func(context.Context, string) (string, error) {
			return output, nil
		},
	}
}

// TestRunToolLoopThenContentRefusalIsTheEvidenceScenario 是本单元的一次性取证：
// 工具调用两轮 + 第二轮内容拒绝，验证事件序列、预算计数与失败分类。
func TestRunToolLoopThenContentRefusalIsTheEvidenceScenario(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{}"),
		chatContentFilterScript(),
	)
	sink := &fakeSink{}
	scheduler := &fakeScheduler{}
	budget := NewBudgetTracker(10)
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	request.Scheduler = scheduler
	request.Budget = budget
	request.ResultEstimator = fixedEstimator{value: 100}

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) {
		t.Fatalf("应返回运行错误：%v", err)
	}
	if runErr.Class != llm.FailureContentFiltered || !runErr.Class.Retryable() {
		t.Fatalf("内容过滤必须可重试分类：%+v", runErr)
	}
	if runErr.Code() != "content_filtered" || runErr.Status() != RunStatusFailed {
		t.Fatalf("错误码 / 状态不符：%s %s", runErr.Code(), runErr.Status())
	}
	if got := budget.Snapshot().Used; got != 2 {
		t.Fatalf("两次模型调用必须计入预算：%d", got)
	}
	requests := server.requests()
	if len(requests) != 2 {
		t.Fatalf("应恰好两次模型请求：%d", len(requests))
	}
	second := requests[1]
	messages, _ := second["messages"].([]any)
	if len(messages) < 3 {
		t.Fatalf("第二轮必须回传工具结果：%v", messages)
	}
	var foundToolResult bool
	for _, message := range messages {
		record, _ := message.(map[string]any)
		if record["role"] == "tool" && record["tool_call_id"] == "call_1" {
			foundToolResult = true
		}
	}
	if !foundToolResult {
		t.Fatalf("工具结果必须按 tool_call_id 回传：%v", messages)
	}
	// Chat 的输出上限字段名由模型规则决定（max_tokens / max_completion_tokens），
	// 运行层必须始终把 16_384 写进其中一个。
	capField := requests[0]["max_completion_tokens"]
	if capField == nil {
		capField = requests[0]["max_tokens"]
	}
	if capField != float64(16_384) {
		t.Fatalf("运行层必须写入输出上限：%v", requests[0])
	}
	events := sink.all()
	if len(events) < 3 {
		t.Fatalf("事件数量不足：%d", len(events))
	}
	if events[0].State != contract.JobStateRunning || events[0].Message != "run_start" {
		t.Fatalf("首事件应为 run_start：%+v", events[0])
	}
	last := events[len(events)-1]
	if last.State != contract.JobStateNeedsAttention || last.Message != "run_failed" {
		t.Fatalf("失败事件状态不符：%+v", last)
	}
	if last.ErrorCode == nil || *last.ErrorCode != "content_filtered" {
		t.Fatalf("失败事件错误码不符：%v", last.ErrorCode)
	}
	if last.Usage.Total != 15 {
		t.Fatalf("事件必须携带累计用量：%+v", last.Usage)
	}
	if scheduler.acquired != 2 || scheduler.released != 2 {
		t.Fatalf("每次模型请求的许可必须成对：acq=%d rel=%d", scheduler.acquired, scheduler.released)
	}
	if len(scheduler.failures) != 1 || scheduler.failures[0] != llm.FailureContentFiltered {
		t.Fatalf("负信号必须上报调度器：%v", scheduler.failures)
	}
	// 预览可能被 120ms 节流合并进终态事件（与 Rust 一致：失败事件携带当前
	// 预览快照），所以按所有事件里的预览内容判定。
	previewSeen := false
	for _, event := range events {
		if strings.Contains(event.Preview.Summary, "无法处理") {
			previewSeen = true
		}
	}
	if !previewSeen {
		t.Fatal("应产生正文预览")
	}
}

type fixedEstimator struct{ value uint32 }

func (e fixedEstimator) Estimate(string, string) uint32 { return e.value }

func TestRunToolCallThenTextCompletesAndReportsUsage(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{}"),
		chatTextScript("translated text"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})

	outcome, err := Run(context.Background(), request)
	if err != nil {
		t.Fatalf("运行应成功：%v", err)
	}
	if outcome.Text != "translated text" || outcome.Status != RunStatusCompleted {
		t.Fatalf("结果不符：%+v", outcome)
	}
	if outcome.ToolCalls != 1 {
		t.Fatalf("工具调用数 = %d", outcome.ToolCalls)
	}
	if outcome.Usage != (TokenUsage{Input: 20, Output: 10, Total: 30}) {
		t.Fatalf("用量必须累加两次调用：%+v", outcome.Usage)
	}
	if len(outcome.History) != 4 {
		t.Fatalf("带回历史 = prompt + assistant + tool result + final text：%+v", outcome.History)
	}
	if outcome.History[1].Role != llm.RoleAssistant || len(outcome.History[1].ToolCalls) != 1 {
		t.Fatalf("历史必须含工具调用轮：%+v", outcome.History[1])
	}
	if outcome.History[2].Role != llm.RoleTool || outcome.History[2].ToolCallID != "call_1" {
		t.Fatalf("历史必须含配对工具结果：%+v", outcome.History[2])
	}
	if outcome.History[3].Role != llm.RoleAssistant || outcome.History[3].Text != "translated text" {
		t.Fatalf("历史必须以最终回答收尾：%+v", outcome.History[3])
	}
	events := sink.all()
	last := events[len(events)-1]
	if last.State != contract.JobStateCompleted || last.Message != "completed" {
		t.Fatalf("终态事件不符：%+v", last)
	}
	if last.Preview.Summary != "translated text" {
		t.Fatalf("终态预览应携带最终回答：%+v", last.Preview)
	}
	if last.Usage.Total != 30 {
		t.Fatalf("终态事件用量 = %d", last.Usage.Total)
	}
}

func TestRunContinuationReplaysFinalAssistantReasoning(t *testing.T) {
	reasoning := "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"check remaining chunks\"}}]}\n\n"
	server := newScriptedServer(t, reasoning+chatTextScript("More work remains"), chatTextScript("Done"))
	request := runRequest(server.client(t), &fakeSink{}, nil)
	request.Model = "commandcode/reflection/beam-contributor:free"
	outcome, err := Run(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	request.History = outcome.History
	request.Prompt = "Continue the remaining work"
	if _, err := Run(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	messages := server.requests()[1]["messages"].([]any)
	previous := messages[len(messages)-2].(map[string]any)
	if previous["role"] != "assistant" || previous["content"] != "More work remains" || previous["reasoning_content"] != "check remaining chunks" {
		t.Fatalf("续跑必须回传上一轮最终助手消息及原始推理：%v", previous)
	}
}

func TestRunCancellationEndsWithCancelled(t *testing.T) {
	server := newScriptedServer(t, "") // 立刻结束的空流：必须报流截断，不会成功
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, nil)
	cancel := NewCancelToken()
	cancel.Cancel()
	request.Cancel = cancel

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Kind != RunErrorKindCancelled {
		t.Fatalf("已取消令牌必须直接取消：%v", err)
	}
	last, ok := sink.last()
	if !ok || last.State != contract.JobStateCancelled || last.ErrorCode == nil || *last.ErrorCode != "cancelled" {
		t.Fatalf("取消事件不符：%+v", last)
	}
	if len(server.requests()) != 0 {
		t.Fatal("已取消运行不应发出模型请求")
	}
}

func TestRunBudgetExhaustionStopsBeforeNextModelCall(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{}"),
		chatTextScript("never requested"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	budget := NewBudgetTracker(1)
	request.Budget = budget

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Kind != RunErrorKindBudgetExceeded {
		t.Fatalf("预算耗尽必须停止：%v", err)
	}
	if len(server.requests()) != 1 {
		t.Fatalf("第二次模型请求不得发出：%d", len(server.requests()))
	}
	if budget.Snapshot().Used != 1 {
		t.Fatalf("预算计数 = %d", budget.Snapshot().Used)
	}
	last, _ := sink.last()
	if last.ErrorCode == nil || *last.ErrorCode != "budget_exhausted" {
		t.Fatalf("事件错误码不符：%v", last.ErrorCode)
	}
}

func TestRunRepeatedInvalidToolCallsStopOnNoProgress(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "ghost", "{}"),
		chatToolCallScript("call_2", "ghost", "{}"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	request.Limits = RunLimits{MaxTurns: 8, MaxNoProgress: 2, MaxToolCorrections: 10}

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Kind != RunErrorKindNoProgress {
		t.Fatalf("连续无效工具调用必须按无进展停止：%v", err)
	}
	if len(server.requests()) != 2 {
		t.Fatalf("第三次调用前必须停止：%d", len(server.requests()))
	}
	last, _ := sink.last()
	if last.ErrorCode == nil || *last.ErrorCode != "no_progress" {
		t.Fatalf("事件错误码不符：%v", last.ErrorCode)
	}
}

func TestRunInvalidToolArgsExhaustsCorrections(t *testing.T) {
	scripts := []string{
		chatToolCallScript("call_1", "ghost", "{}"),
		chatToolCallScript("call_2", "ghost", "{}"),
		chatToolCallScript("call_3", "ghost", "{}"),
	}
	server := newScriptedServer(t, scripts...)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	request.Limits = RunLimits{MaxTurns: 8, MaxNoProgress: 8, MaxToolCorrections: 1}

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Kind != RunErrorKindInvalidToolArgs {
		t.Fatalf("纠正次数用尽必须停止：%v", err)
	}
	requests := server.requests()
	// corrections 从 0 递增：第一次无效 → 1（允许重试），第二次无效 → 2 > 1 → 停止。
	if len(requests) != 2 {
		t.Fatalf("第二次无效调用即判定纠正次数用尽：%d", len(requests))
	}
	second := requests[1]
	messages, _ := second["messages"].([]any)
	// system + 首轮 user + assistant 工具调用 + 纠正反馈（tool 结果）。
	if len(messages) != 4 {
		t.Fatalf("重试请求必须带纠正反馈：%v", messages)
	}
	feedback := messages[len(messages)-1].(map[string]any)
	if feedback["role"] != "tool" || !strings.Contains(feedback["content"].(string), "只使用已提供的工具（translate_chunk）") {
		t.Fatalf("纠正反馈文案不符：%v", feedback)
	}
}

func TestRunInvalidJSONArgumentsIsRetriedWithFeedback(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{not json"),
		chatTextScript("ok"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})

	outcome, err := Run(context.Background(), request)
	if err != nil {
		t.Fatalf("运行应成功：%v", err)
	}
	if outcome.Text != "ok" {
		t.Fatalf("结果 = %q", outcome.Text)
	}
	second := server.requests()[1]
	messages, _ := second["messages"].([]any)
	feedback := messages[len(messages)-1].(map[string]any)
	if !strings.Contains(feedback["content"].(string), "参数不是合法 JSON 对象") {
		t.Fatalf("参数错误反馈不符：%v", feedback["content"])
	}
}

func TestRunMaxTurnsStops(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{}"),
		chatToolCallScript("call_2", "translate_chunk", "{}"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	request.Limits = RunLimits{MaxTurns: 1, MaxNoProgress: 8, MaxToolCorrections: 2}

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Kind != RunErrorKindMaxTurns || runErr.Limit != 1 {
		t.Fatalf("轮次上限必须停止：%v", err)
	}
	if len(server.requests()) != 1 {
		t.Fatalf("只允许一次模型调用：%d", len(server.requests()))
	}
}

func TestRunToolErrorIsMarkedAndModelSeesPayload(t *testing.T) {
	failing := Tool{
		Name:        "submit",
		Description: "失败工具",
		Parameters:  map[string]any{"type": "object"},
		Run: func(context.Context, string) (string, error) {
			return "", NewToolError("draft_invalid", "草稿不合法")
		},
	}
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "submit", "{}"),
		chatTextScript("done"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{failing})
	if _, err := Run(context.Background(), request); err != nil {
		t.Fatalf("工具失败不应中断运行：%v", err)
	}
	second := server.requests()[1]
	messages, _ := second["messages"].([]any)
	toolResult := messages[len(messages)-1].(map[string]any)
	content := toolResult["content"].(string)
	if !strings.Contains(content, `"code":"draft_invalid"`) || !strings.Contains(content, `"message":"草稿不合法"`) {
		t.Fatalf("工具错误载荷不符：%s", content)
	}
	if !strings.Contains(strings.Join(sink.logEvents(), ","), "tool_end") {
		t.Fatal("必须记录 tool_end 诊断")
	}
}

func TestRunToolBudgetSkipMessageAndCounting(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{}"),
		chatTextScript("done"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	request.BudgetConfig = BudgetConfig{ContextWindow: 16_384, OutputLimit: 1_024, RecentTokens: 4_096, SummaryTokens: 2_048}
	request.ResultEstimator = fixedEstimator{value: 100_000}

	if _, err := Run(context.Background(), request); err != nil {
		t.Fatalf("运行应成功：%v", err)
	}
	second := server.requests()[1]
	messages, _ := second["messages"].([]any)
	skip := messages[len(messages)-1].(map[string]any)
	content := skip["content"].(string)
	if !strings.Contains(content, "本轮工具结果预算已用尽") || !strings.Contains(content, "本次调用被跳过") {
		t.Fatalf("跳过提示文案不符：%s", content)
	}
}

func TestRunCompactionPatchesHistoryAndCountsUsage(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{}"),
		chatTextScript("done"),
	)
	sink := &fakeSink{}
	compactor := &fakeCompactor{should: true}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	request.Compaction = compactor

	outcome, err := Run(context.Background(), request)
	if err != nil {
		t.Fatalf("运行应成功：%v", err)
	}
	if compactor.calls != 2 {
		t.Fatalf("每轮模型调用前都要检查并压缩：%d", compactor.calls)
	}
	second := server.requests()[1]
	messages, _ := second["messages"].([]any)
	if messages[0].(map[string]any)["role"] != "system" {
		t.Fatalf("第二轮首条消息应为压缩摘要：%v", messages[0])
	}
	if got, want := outcome.Usage.Total, uint64(30); got != want {
		t.Fatalf("压缩用量必须并入总计：got %d want %d", got, want)
	}
	if !strings.Contains(strings.Join(sink.logEvents(), ","), "completion_compacted") {
		t.Fatal("必须记录 completion_compacted 诊断")
	}
}

// errorCompactor 是固定返回指定错误的压缩能力。
type errorCompactor struct{ err error }

func (c errorCompactor) ShouldCompact(uint32) bool { return true }

func (c errorCompactor) Compact(context.Context, []llm.Message) (CompactionResult, error) {
	return CompactionResult{}, c.err
}

func (c errorCompactor) EmergencyTruncate(history []llm.Message, _, _, _ uint32) ([]llm.Message, int) {
	return history, 0
}

// truncatingCompactor 记录紧急截断输入并返回一条被缩短的历史。
type truncatingCompactor struct {
	mu        sync.Mutex
	calls     int
	received  int
	shouldHit bool
}

func (c *truncatingCompactor) ShouldCompact(uint32) bool { return c.shouldHit }

func (c *truncatingCompactor) Compact(context.Context, []llm.Message) (CompactionResult, error) {
	return CompactionResult{}, ErrNothingToCompact
}

func (c *truncatingCompactor) EmergencyTruncate(history []llm.Message, currentTokens, targetTokens, perResultTokens uint32) ([]llm.Message, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	c.received = int(currentTokens)
	truncated := make([]llm.Message, len(history))
	copy(truncated, history)
	for index := range truncated {
		if truncated[index].Role == llm.RoleTool {
			truncated[index].Text = "截断"
		}
	}
	return truncated, 1
}

func TestRunCompactionNothingToCompactFallsThroughToFitCheck(t *testing.T) {
	server := newScriptedServer(t, chatTextScript("ok"))
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, nil)
	request.Compaction = errorCompactor{err: ErrNothingToCompact}

	if _, err := Run(context.Background(), request); err != nil {
		t.Fatalf("没有可压缩历史不应失败：%v", err)
	}
	if !strings.Contains(strings.Join(sink.logEvents(), ","), "compact_skipped") {
		t.Fatal("必须记录 compact_skipped")
	}
}

func TestRunCompactionFailureStops(t *testing.T) {
	server := newScriptedServer(t, chatTextScript("ok"))
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, nil)
	request.Compaction = errorCompactor{err: errors.New("上游失败")}

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Kind != RunErrorKindCompactionFailed {
		t.Fatalf("压缩失败必须停止：%v", err)
	}
	if runErr.Error() != "上下文压缩失败: 摘要请求失败" {
		t.Fatalf("错误文案不符：%q", runErr.Error())
	}
	if len(server.requests()) != 0 {
		t.Fatal("摘要失败后不得再发模型请求")
	}
}

func TestRunCompactionBudgetExhaustedStops(t *testing.T) {
	server := newScriptedServer(t, chatTextScript("ok"))
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, nil)
	request.Compaction = errorCompactor{err: ErrCompactionBudgetExhausted}

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Kind != RunErrorKindBudgetExceeded {
		t.Fatalf("摘要预算耗尽必须停止：%v", err)
	}
}

func TestRunEmergencyTruncateFitsAfterTruncation(t *testing.T) {
	// 续跑注入的历史里有一个超大的成功工具结果：窗口预算装不下时，运行层必须
	// 先尝试紧急截断历史（与 Rust 一致：只有历史里的旧结果可截断，当轮 prompt
	// 不截），截断后继续请求。
	server := newScriptedServer(t, chatTextScript("ok"))
	sink := &fakeSink{}
	compactor := &truncatingCompactor{}
	request := runRequest(server.client(t), sink, nil)
	request.BudgetConfig = BudgetConfig{ContextWindow: 2_048, OutputLimit: 128, RecentTokens: 0, SummaryTokens: 0, CompactPct: 75}
	request.Compaction = compactor
	request.History = []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call_0", Name: "read_chunk", Arguments: "{}"}}},
		{Role: llm.RoleTool, ToolCallID: "call_0", Name: "read_chunk", Text: strings.Repeat("长", 3_000)},
	}

	if _, err := Run(context.Background(), request); err != nil {
		t.Fatalf("截断后应装得下：%v", err)
	}
	if compactor.calls == 0 {
		t.Fatal("超窗时必须尝试紧急截断")
	}
	if !strings.Contains(strings.Join(sink.logEvents(), ","), "emergency_truncate") {
		t.Fatal("必须记录 emergency_truncate 诊断")
	}
	if !strings.Contains(strings.Join(sink.logEvents(), ","), "completion_call") {
		t.Fatal("截断后仍应继续模型调用")
	}
}

// anthropicClient 用同一脚本服务器构造 Anthropic Messages 客户端。
func (s *scriptedServer) anthropicClient(t *testing.T) *llm.Client {
	t.Helper()
	client, err := llm.New(llm.Options{
		Format:     llm.FormatAnthropic,
		Endpoint:   s.server.URL + "/v1/messages",
		Model:      "mock-model",
		APIKey:     "test-key",
		HTTPClient: s.server.Client(),
	})
	if err != nil {
		t.Fatalf("构造 Anthropic 客户端失败: %v", err)
	}
	return client
}

func anthropicEvent(kind string, payload map[string]any) string {
	encoded, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return "event: " + kind + "\ndata: " + string(encoded) + "\n\n"
}

// anthropicThinkingToolScript：两个思考块（其一签名分片）+ redacted_thinking
// + 一个 tool_use，用于验证多思考块与分片签名的回放。
func anthropicThinkingToolScript() string {
	payloads := []struct {
		kind   string
		object map[string]any
	}{
		{"message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "mock-model",
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 1},
		}}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "thinking", "thinking": "思考一"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "thinking_delta", "thinking": "补一"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "signature_delta", "signature": "sig-a-"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "signature_delta", "signature": "sig-a-end"}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 1,
			"content_block": map[string]any{"type": "thinking", "thinking": "思考二"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 1,
			"delta": map[string]any{"type": "signature_delta", "signature": "sig-b"}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 1}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 2,
			"content_block": map[string]any{"type": "redacted_thinking", "data": "encrypted-blob"}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 2}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 3,
			"content_block": map[string]any{"type": "tool_use", "id": "toolu_1", "name": "translate_chunk", "input": map[string]any{}}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 3,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 3}},
		{"message_delta", map[string]any{"type": "message_delta",
			"delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": 20}}},
		{"message_stop", map[string]any{"type": "message_stop"}},
	}
	var builder strings.Builder
	for _, payload := range payloads {
		builder.WriteString(anthropicEvent(payload.kind, payload.object))
	}
	return builder.String()
}

// anthropicTextScript：一个 text 块的自然结束。
func anthropicTextScript(text string) string {
	payloads := []struct {
		kind   string
		object map[string]any
	}{
		{"message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": "msg_2", "type": "message", "role": "assistant", "model": "mock-model",
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 1},
		}}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": text}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
		{"message_delta", map[string]any{"type": "message_delta",
			"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": 5}}},
		{"message_stop", map[string]any{"type": "message_stop"}},
	}
	var builder strings.Builder
	for _, payload := range payloads {
		builder.WriteString(anthropicEvent(payload.kind, payload.object))
	}
	return builder.String()
}

// TestRunAnthropicReplaysThinkingBlocksVerbatim 验证：两轮工具循环中，第二轮
// assistant 消息携带本轮全部 provider 原始块（两个思考块、redacted_thinking、
// tool_use），按块序，且分片签名是拼接结果而不是最后一段。
func TestRunAnthropicReplaysThinkingBlocksVerbatim(t *testing.T) {
	server := newScriptedServer(t,
		anthropicThinkingToolScript(),
		anthropicTextScript("translated"),
	)
	sink := &fakeSink{}
	request := runRequest(server.anthropicClient(t), sink, []Tool{fixedTool("translate_chunk", "ok")})

	outcome, err := Run(context.Background(), request)
	if err != nil {
		t.Fatalf("Anthropic 两轮工具循环应成功：%v", err)
	}
	if outcome.Text != "translated" {
		t.Fatalf("结果 = %q", outcome.Text)
	}
	if outcome.ToolCalls != 1 {
		t.Fatalf("工具调用数 = %d", outcome.ToolCalls)
	}
	// 展示视图照旧填充：两个思考块正文拼接、签名是全部签名分片的拼接结果。
	if !strings.Contains(outcome.History[1].Reasoning, "思考一") ||
		!strings.Contains(outcome.History[1].Reasoning, "思考二") {
		t.Fatalf("思考正文缺失：%q", outcome.History[1].Reasoning)
	}
	if got, want := outcome.History[1].Signature, "sig-a-sig-a-endsig-b"; got != want {
		t.Fatalf("签名必须累积拼接：got %q want %q", got, want)
	}

	second := server.requests()[1]
	messages, _ := second["messages"].([]any)
	var assistant map[string]any
	for _, message := range messages {
		record, _ := message.(map[string]any)
		if record["role"] == "assistant" {
			assistant = record
		}
	}
	if assistant == nil {
		t.Fatalf("第二轮必须回传 assistant 消息：%v", messages)
	}
	blocks, _ := assistant["content"].([]any)
	if len(blocks) != 4 {
		t.Fatalf("provider 原始块必须完整按序回放（2 thinking + redacted + tool_use）：%v", blocks)
	}
	first, _ := blocks[0].(map[string]any)
	if first["type"] != "thinking" || first["signature"] != "sig-a-sig-a-end" {
		t.Fatalf("第一个思考块不符：%v", first)
	}
	if thinking, _ := first["thinking"].(string); !strings.Contains(thinking, "思考一") {
		t.Fatalf("第一个思考块正文缺失：%v", first)
	}
	secondBlock, _ := blocks[1].(map[string]any)
	if secondBlock["type"] != "thinking" || secondBlock["signature"] != "sig-b" {
		t.Fatalf("第二个思考块不符：%v", secondBlock)
	}
	redacted, _ := blocks[2].(map[string]any)
	if redacted["type"] != "redacted_thinking" || redacted["data"] != "encrypted-blob" {
		t.Fatalf("redacted_thinking 必须原样回放：%v", redacted)
	}
	toolUse, _ := blocks[3].(map[string]any)
	if toolUse["type"] != "tool_use" || toolUse["id"] != "toolu_1" || toolUse["name"] != "translate_chunk" {
		t.Fatalf("tool_use 块不符：%v", toolUse)
	}
}

// TestAssistantMessageFromResponseKeepsProviderItems 验证非流式 Complete 路径：
// 展示字段照旧填充，同时把 Response.OutputItems 原样交给下一轮回放。
func TestAssistantMessageFromResponseKeepsProviderItems(t *testing.T) {
	items := []jsontext.Value{
		jsontext.Value(`{"type":"thinking","thinking":"想","signature":"sig"}`),
		jsontext.Value(`{"type":"redacted_thinking","data":"blob"}`),
	}
	response := &llm.Response{
		Text:        "正文",
		Reasoning:   "想",
		ToolCalls:   []llm.ToolCall{{ID: "call_1", Name: "t", Arguments: "{}"}},
		OutputItems: items,
	}
	message := AssistantMessageFromResponse(response)
	if message.Role != llm.RoleAssistant || message.Text != "正文" || message.Reasoning != "想" {
		t.Fatalf("展示字段必须照旧填充：%+v", message)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].ID != "call_1" {
		t.Fatalf("工具调用必须保留：%+v", message.ToolCalls)
	}
	if len(message.ProviderItems) != 2 {
		t.Fatalf("provider 原始块必须原样保留：%d", len(message.ProviderItems))
	}
	if !strings.Contains(string(message.ProviderItems[1]), "redacted_thinking") {
		t.Fatalf("块序必须保持：%s", message.ProviderItems[1])
	}
	if empty := AssistantMessageFromResponse(nil); empty.Role != llm.RoleAssistant {
		t.Fatalf("nil 响应必须返回空 assistant 消息：%+v", empty)
	}
}

func TestPreviewTailKeepsWindowWithoutSplittingRunes(t *testing.T) {
	var state runState
	state.text.WriteString("开头")
	state.text.WriteString(strings.Repeat("长", 300))
	state.reasoning.WriteString(strings.Repeat("𠀋", 300))
	before := state.preview()
	state.text.WriteString("新")
	state.reasoning.Reset()
	if before.Summary != strings.Repeat("长", previewTailChars) || before.Reasoning != strings.Repeat("𠀋", previewTailChars) {
		t.Fatal("已发送的快照应保留两路独立的完整字符尾窗")
	}
	if next := state.preview(); next.Reasoning != "" || next.Summary != strings.Repeat("长", previewTailChars-1)+"新" {
		t.Fatal("新快照应反映清空和追加后的尾窗")
	}
}

func TestToolErrorCodeReadsStructuredCodeOnly(t *testing.T) {
	cases := map[string]string{
		`{"error":{"code":"draft_invalid","message":"x"}}`: "draft_invalid",
		"{}":           "unknown",
		"plain text":   "unknown",
		`{"code":"x"}`: "unknown",
	}
	for text, want := range cases {
		if got := toolErrorCode(text); got != want {
			t.Fatalf("toolErrorCode(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestRunStreamErrorMapsToProviderClass(t *testing.T) {
	// 500 响应：llm 返回 *llm.Error，运行层按 ClassifyHTTP 归类为 retryable。
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(writer, `{"error":{"code":"server_error","message":"upstream overloaded"}}`)
	}))
	defer server.Close()
	client, err := llm.New(llm.Options{
		Format:     llm.FormatChatCompletions,
		Endpoint:   server.URL + "/v1/chat/completions",
		Model:      "mock-model",
		APIKey:     "test-key",
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	sink := &fakeSink{}
	scheduler := &fakeScheduler{}
	request := runRequest(client, sink, nil)
	request.Scheduler = scheduler

	_, runErr := Run(context.Background(), request)
	var typed *RunError
	if !errors.As(runErr, &typed) {
		t.Fatalf("应返回运行错误：%v", runErr)
	}
	if typed.Class != llm.FailureRetryable {
		t.Fatalf("5xx 必须归类为可重试：%+v", typed)
	}
	if len(scheduler.failures) != 1 || scheduler.failures[0] != llm.FailureRetryable {
		t.Fatalf("负信号必须上报调度器：%v", scheduler.failures)
	}
	if strings.Contains(typed.Message, "test-key") {
		t.Fatal("错误消息不得包含 API Key")
	}
}

// lengthScript 生成一次以 finish_reason=length 结束的流；content 为空时等价
// 「没有产出任何答案」。
func lengthScript(content string) string {
	delta := map[string]any{"role": "assistant"}
	if content != "" {
		delta["content"] = content
	}
	first := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}},
	}
	finish := map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "length"}},
	}
	return sseLine(first) + sseLine(finish) + "data: [DONE]\n\n"
}

func TestRunAnswerlessLengthIsOutputTruncated(t *testing.T) {
	server := newScriptedServer(t, lengthScript(""))
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, nil)

	_, err := Run(context.Background(), request)
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.Class != llm.FailureOutputTruncated {
		t.Fatalf("没有答案的输出截断必须归类：%v", err)
	}
	if runErr.Class.Retryable() {
		t.Fatal("输出截断不应原样重发")
	}
}

func TestRunLengthWithAnswerIsAccepted(t *testing.T) {
	server := newScriptedServer(t, lengthScript("半截但有正文"))
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, nil)

	outcome, err := Run(context.Background(), request)
	if err != nil {
		t.Fatalf("有正文的 length 按成功接受（与 Rig 一致）：%v", err)
	}
	if outcome.Text != "半截但有正文" {
		t.Fatalf("结果 = %q", outcome.Text)
	}
}

func TestEventSequenceHasNoSequentialStateJump(t *testing.T) {
	server := newScriptedServer(t,
		chatToolCallScript("call_1", "translate_chunk", "{}"),
		chatTextScript("done"),
	)
	sink := &fakeSink{}
	request := runRequest(server.client(t), sink, []Tool{fixedTool("translate_chunk", "ok")})
	request.Current = &CurrentWork{Role: RoleTranslator, ChunkID: new("c0001")}
	if _, err := Run(context.Background(), request); err != nil {
		t.Fatalf("运行应成功：%v", err)
	}
	events := sink.all()
	for _, event := range events {
		if event.Current == nil || event.Current.Role != "translator" {
			t.Fatalf("预览归属必须带到事件：%+v", event)
		}
	}
}

func TestRunRequestDefaultsAndRolePhase(t *testing.T) {
	request := RunRequest{}
	if request.Limits != (RunLimits{}) {
		t.Fatal("零值限制必须可被检出")
	}
	if got := RoleScanner.DefaultPhase(); got != PhasePrepareConstraints {
		t.Fatalf("扫描角色默认阶段 = %s", got)
	}
}
