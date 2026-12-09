// Agent 运行层端到端验收（迁移自 Rust `src-tauri/tests/agent_runtime.rs`）。
//
// 本文件只用导出 API（`agent.Run` + 真实 `llm.Client` + `httptest` 假模型）验证
// 可观察行为：HTTP 请求形状、工具结果回传、用量与事件、取消时真正断开流、预算
// 耗尽前停止下一次调用、真实压缩器（非假实现）的摘要请求与工具配对。
//
// 与包内 `runtime_test.go` 的分工：包内测试聚焦运行层状态机；这里守住跨包契约
// （导出 API + 真实 HTTP + 真实 Compactor / Scheduler）。
//
// 每个用例都有 context 超时与显式清理：假模型的所有阻塞脚本都会在请求 context
// 结束时返回，避免 httptest.Server.Close 等待悬挂连接。
package agent_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gbandszxc/pixiv-tool/internal/agent"
	"github.com/gbandszxc/pixiv-tool/internal/contract"
	"github.com/gbandszxc/pixiv-tool/internal/llm"
)

// e2eAgentAPIKey 是测试凭据（只走请求头，不得进入错误文本）。
const e2eAgentAPIKey = "e2e-test-key-5150"

// e2eReply 是一次假模型响应：只填一个分支。
type e2eReply struct {
	sse    string
	json   map[string]any
	status int
	body   string
	hang   bool
}

// e2eModel 是脚本化假模型服务器，记录请求体、方法与鉴权头。
type e2eModel struct {
	mu       sync.Mutex
	handler  func(body map[string]any) e2eReply
	bodies   []map[string]any
	methods  []string
	paths    []string
	auths    []string
	hangDone chan struct{}
	hangOnce sync.Once
	server   *httptest.Server
}

func newE2EModel(t *testing.T, handler func(body map[string]any) e2eReply) *e2eModel {
	t.Helper()
	model := &e2eModel{handler: handler, hangDone: make(chan struct{})}
	model.server = httptest.NewServer(http.HandlerFunc(model.serve))
	t.Cleanup(func() {
		// 先强制断开活动连接，再关闭：即使脚本仍在阻塞，Close 也不会无限等待。
		model.server.CloseClientConnections()
		model.server.Close()
	})
	return model
}

func (m *e2eModel) serve(writer http.ResponseWriter, request *http.Request) {
	raw, err := io.ReadAll(request.Body)
	if err != nil {
		return
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	m.mu.Lock()
	m.bodies = append(m.bodies, body)
	m.methods = append(m.methods, request.Method)
	m.paths = append(m.paths, request.URL.Path)
	m.auths = append(m.auths, request.Header.Get("Authorization"))
	handler := m.handler
	m.mu.Unlock()

	reply := handler(body)
	if reply.hang {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		flusher, _ := writer.(http.Flusher)
		write := func(payload string) bool {
			if _, err := io.WriteString(writer, payload); err != nil {
				return false
			}
			if flusher != nil {
				flusher.Flush()
			}
			return true
		}
		if !write(": ready\n\n") {
			m.markHangDone()
			return
		}
		for {
			select {
			case <-request.Context().Done():
				m.markHangDone()
				return
			case <-time.After(10 * time.Millisecond):
				if !write(": keepalive\n\n") {
					m.markHangDone()
					return
				}
			}
		}
	}
	if reply.status >= 400 {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(reply.status)
		_, _ = io.WriteString(writer, reply.body)
		return
	}
	if reply.json != nil {
		encoded, err := json.Marshal(reply.json)
		if err != nil {
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write(encoded)
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(writer, reply.sse)
}

func (m *e2eModel) markHangDone() {
	m.hangOnce.Do(func() { close(m.hangDone) })
}

func (m *e2eModel) client(t *testing.T) *llm.Client {
	t.Helper()
	client, err := llm.New(llm.Options{
		Format:     llm.FormatChatCompletions,
		Endpoint:   m.server.URL + "/v1/chat/completions",
		Model:      "mock-model",
		APIKey:     e2eAgentAPIKey,
		HTTPClient: m.server.Client(),
	})
	if err != nil {
		t.Fatalf("构造模型客户端失败：%v", err)
	}
	return client
}

func (m *e2eModel) snapshot() ([]map[string]any, []string, []string, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.bodies...), append([]string(nil), m.methods...),
		append([]string(nil), m.paths...), append([]string(nil), m.auths...)
}

func (m *e2eModel) requestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

func sseChunk(payload map[string]any) string {
	encoded, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return "data: " + string(encoded) + "\n\n"
}

func chatToolCallSSE(callID, tool, arguments string) string {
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
	return sseChunk(first) + sseChunk(finish) + "data: [DONE]\n\n"
}

func chatTextSSE(text string) string {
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
	return sseChunk(first) + sseChunk(finish) + sseChunk(usage) + "data: [DONE]\n\n"
}

func chatJSONCompletion(text string) map[string]any {
	return map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion", "created": 0, "model": "mock-model",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70},
	}
}

func e2eScope() agent.JobScope {
	return agent.JobScope{NovelID: 11, JobID: "20261024210000-abc123", Generation: 1}
}

func e2eRequest(client *llm.Client, sink agent.EventSink, tools []agent.Tool) agent.RunRequest {
	return agent.RunRequest{
		Role:   agent.RoleTranslator,
		System: "你是测试角色。",
		Prompt: "translate the chunk",
		Client: client,
		Tools:  tools,
		Limits: agent.DefaultRunLimits(),
		Sink:   sink,
		Scope:  e2eScope(),
		Phase:  agent.PhaseTranslate,
	}
}

func e2eFixedTool(name, output string) agent.Tool {
	return agent.Tool{
		Name:        name,
		Description: "测试工具：返回固定结果",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []any{}},
		Run: func(context.Context, string) (string, error) {
			return output, nil
		},
	}
}

// waitFor 轮询条件，直到成立或超时（有界，避免测试挂住）。
func waitFor(t *testing.T, timeout time.Duration, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// TestRuntimeE2EToolLoopCompletesAndReportsUsage 迁移自
// `tool_call_then_text_completes_and_reports_usage`：工具轮次后最终文本完成，
// 请求形状（路径 / 鉴权 / 输出上限 / 工具定义 / 工具结果回传）与事件终态正确。
func TestRuntimeE2EToolLoopCompletesAndReportsUsage(t *testing.T) {
	replies := []e2eReply{
		{sse: chatToolCallSSE("call_1", "translate_chunk", "{}")},
		{sse: chatTextSSE("translated text")},
	}
	var mu sync.Mutex
	model := newE2EModel(t, func(map[string]any) e2eReply {
		mu.Lock()
		defer mu.Unlock()
		reply := replies[0]
		replies = replies[1:]
		return reply
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sink := agent.NewRecordingSink()
	request := e2eRequest(model.client(t), sink, []agent.Tool{e2eFixedTool("translate_chunk", "ok")})
	outcome, err := agent.Run(ctx, request)
	if err != nil {
		t.Fatalf("运行应成功：%v", err)
	}
	if outcome.Text != "translated text" || outcome.Status != agent.RunStatusCompleted {
		t.Fatalf("结果不符：%+v", outcome)
	}
	if outcome.ToolCalls != 1 {
		t.Fatalf("工具调用数 = %d", outcome.ToolCalls)
	}
	if outcome.Usage != (agent.TokenUsage{Input: 10, Output: 5, Total: 15}) {
		t.Fatalf("使用模型上报的用量：%+v", outcome.Usage)
	}

	bodies, methods, paths, auths := model.snapshot()
	if len(bodies) != 2 {
		t.Fatalf("一次工具轮次 + 一次最终回答，实际 %d 次请求", len(bodies))
	}
	for index := range bodies {
		if methods[index] != http.MethodPost {
			t.Errorf("第 %d 次请求方法 = %s", index+1, methods[index])
		}
		if paths[index] != "/v1/chat/completions" {
			t.Errorf("第 %d 次请求路径 = %s", index+1, paths[index])
		}
		if auths[index] != "Bearer "+e2eAgentAPIKey {
			t.Errorf("第 %d 次请求鉴权头 = %q", index+1, auths[index])
		}
	}
	first := bodies[0]
	capField := first["max_tokens"]
	if capField == nil {
		capField = first["max_completion_tokens"]
	}
	if capField != float64(16_384) {
		t.Fatalf("运行层必须写入输出上限 16384：%v", first["max_tokens"])
	}
	tools, _ := first["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("首次请求必须携带工具定义：%v", first["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	function, _ := tool["function"].(map[string]any)
	if function["name"] != "translate_chunk" {
		t.Fatalf("工具定义名称不符：%v", function)
	}
	secondMessages, _ := bodies[1]["messages"].([]any)
	foundToolResult := false
	for _, raw := range secondMessages {
		message, _ := raw.(map[string]any)
		if message["role"] == "tool" && message["tool_call_id"] == "call_1" {
			foundToolResult = true
		}
	}
	if !foundToolResult {
		t.Fatalf("第二轮必须按 tool_call_id 回传工具结果：%v", secondMessages)
	}

	events := sink.Events()
	if len(events) < 2 {
		t.Fatalf("事件数量不足：%d", len(events))
	}
	previewSeen := false
	for _, event := range events {
		if strings.Contains(event.Preview.Summary, "translated") {
			previewSeen = true
		}
	}
	if !previewSeen {
		t.Fatal("应产生生成预览事件")
	}
	last := events[len(events)-1]
	if last.State != contract.JobStateCompleted {
		t.Fatalf("终态事件状态 = %s", last.State)
	}
	if last.Usage.Total != 15 {
		t.Fatalf("终态事件用量 = %d", last.Usage.Total)
	}
}

// TestRuntimeE2ECancellationDropsStreamAndReportsCancelled 迁移自
// `cancellation_drops_the_stream_and_returns_cancelled`：取消后运行尽快结束、
// 终态事件为 cancelled，且服务端观察到流连接确实被断开。
func TestRuntimeE2ECancellationDropsStreamAndReportsCancelled(t *testing.T) {
	model := newE2EModel(t, func(map[string]any) e2eReply {
		return e2eReply{hang: true}
	})
	sink := agent.NewRecordingSink()
	cancelToken := agent.NewCancelToken()
	request := e2eRequest(model.client(t), sink, nil)
	request.Cancel = cancelToken

	type runResult struct {
		outcome agent.RunOutcome
		err     error
	}
	finished := make(chan runResult, 1)
	go func() {
		outcome, err := agent.Run(context.Background(), request)
		finished <- runResult{outcome: outcome, err: err}
	}()

	waitFor(t, 10*time.Second, "假模型收到第一次请求", func() bool {
		return model.requestCount() >= 1
	})
	cancelToken.Cancel()

	var result runResult
	select {
	case result = <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后运行应在 5 秒内结束")
	}
	runErr, ok := result.err.(*agent.RunError)
	if !ok || runErr.Kind != agent.RunErrorKindCancelled {
		t.Fatalf("应返回 cancelled 运行错误：%v", result.err)
	}
	last, hasLast := sink.Last()
	if !hasLast || last.State != contract.JobStateCancelled {
		t.Fatalf("取消事件状态不符：%+v", last)
	}
	if last.ErrorCode == nil || *last.ErrorCode != "cancelled" {
		t.Fatalf("取消事件错误码不符：%v", last.ErrorCode)
	}
	select {
	case <-model.hangDone:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后必须关闭模型流连接")
	}
}

// TestRuntimeE2EBudgetExhaustionStopsBeforeNextCall 迁移自
// `budget_exhaustion_stops_before_the_next_model_call`。
func TestRuntimeE2EBudgetExhaustionStopsBeforeNextCall(t *testing.T) {
	replies := []e2eReply{
		{sse: chatToolCallSSE("call_1", "translate_chunk", "{}")},
		{sse: chatTextSSE("never requested")},
	}
	var mu sync.Mutex
	model := newE2EModel(t, func(map[string]any) e2eReply {
		mu.Lock()
		defer mu.Unlock()
		reply := replies[0]
		replies = replies[1:]
		return reply
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sink := agent.NewRecordingSink()
	budget := agent.NewBudgetTracker(1)
	request := e2eRequest(model.client(t), sink, []agent.Tool{e2eFixedTool("translate_chunk", "ok")})
	request.Budget = budget
	_, err := agent.Run(ctx, request)
	runErr, ok := err.(*agent.RunError)
	if !ok || runErr.Kind != agent.RunErrorKindBudgetExceeded {
		t.Fatalf("预算耗尽必须停止：%v", err)
	}
	if count := model.requestCount(); count != 1 {
		t.Fatalf("第二次模型请求不得发出：%d", count)
	}
	if used := budget.Snapshot().Used; used != 1 {
		t.Fatalf("预算计数 = %d", used)
	}
	last, _ := sink.Last()
	if last.ErrorCode == nil || *last.ErrorCode != "budget_exhausted" {
		t.Fatalf("事件错误码不符：%v", last.ErrorCode)
	}
}

// TestRuntimeE2ECompactionKeepsToolPairing 迁移自
// `compaction_summarizes_middle_history_and_keeps_tool_pairing`：真实压缩器通过
// HTTP 摘要请求压缩中段历史，最终请求携带摘要且工具调用 / 结果严格配对，调度
// 许可全部归还。
func TestRuntimeE2ECompactionKeepsToolPairing(t *testing.T) {
	var streamCalls int
	model := newE2EModel(t, func(body map[string]any) e2eReply {
		if stream, _ := body["stream"].(bool); !stream {
			return e2eReply{json: chatJSONCompletion("目标：翻译；约束：无；进度：2/2；下一步：复核")}
		}
		streamCalls++
		if streamCalls < 3 {
			return e2eReply{sse: chatToolCallSSE(fmt.Sprintf("call_%d", streamCalls), "translate_chunk", "{}")}
		}
		return e2eReply{sse: chatTextSSE("done")}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	budgetConfig := agent.BudgetConfig{
		ContextWindow: 4_096,
		OutputLimit:   1_024,
		CompactPct:    50,
		RecentTokens:  1_100,
		SummaryTokens: 128,
	}
	scheduler := agent.NewScheduler(agent.RuntimeConfig{
		GlobalConcurrency:   1,
		NovelConcurrency:    1,
		ActiveNovels:        2,
		AdaptiveConcurrency: false,
	})
	client := model.client(t)
	compactor := agent.NewCompactor(client, agent.NewCompactionConfig(budgetConfig, e2eScope()).WithScheduler(scheduler))

	sink := agent.NewRecordingSink()
	request := e2eRequest(client, sink, []agent.Tool{e2eFixedTool("translate_chunk", strings.Repeat("y", 4_000))})
	request.Limits = agent.RunLimits{MaxTurns: 6, MaxNoProgress: 8, MaxToolCorrections: 2}
	request.BudgetConfig = budgetConfig
	request.Compaction = compactor
	request.Scheduler = scheduler

	outcome, err := agent.Run(ctx, request)
	if err != nil {
		t.Fatalf("运行应成功：%v", err)
	}
	if outcome.Text != "done" {
		t.Fatalf("最终文本 = %q", outcome.Text)
	}

	bodies, _, _, _ := model.snapshot()
	if len(bodies) != 4 {
		t.Fatalf("工具 ×2 + 摘要 + 最终回答，实际 %d 次请求", len(bodies))
	}
	summary := bodies[2]
	if stream, _ := summary["stream"].(bool); stream {
		t.Fatal("摘要请求必须是非流式完成请求")
	}
	summaryMessages, _ := summary["messages"].([]any)
	if len(summaryMessages) == 0 {
		t.Fatal("摘要请求缺少消息")
	}
	system, _ := summaryMessages[0].(map[string]any)
	if system["role"] != "system" {
		t.Fatalf("摘要请求首条消息应为 system：%v", summaryMessages[0])
	}
	if content, _ := system["content"].(string); !strings.Contains(content, "只输出结构化摘要") {
		t.Fatalf("摘要请求必须使用固定系统提示：%q", content)
	}
	if tools, _ := summary["tools"].([]any); len(tools) != 0 {
		t.Fatalf("摘要请求不应携带工具定义：%v", tools)
	}

	finalMessages, _ := bodies[3]["messages"].([]any)
	hasSummary := false
	toolCalls := 0
	toolResults := 0
	for index, raw := range finalMessages {
		message, _ := raw.(map[string]any)
		content, _ := message["content"].(string)
		if strings.Contains(content, "【历史摘要") {
			hasSummary = true
		}
		calls, _ := message["tool_calls"].([]any)
		if len(calls) > 0 {
			toolCalls++
			next, ok := finalMessages[index+1].(map[string]any)
			if !ok || next["role"] != "tool" {
				t.Fatalf("工具结果必须紧跟调用：%v", finalMessages)
			}
			call, _ := calls[0].(map[string]any)
			if next["tool_call_id"] != call["id"] {
				t.Fatalf("tool_call_id 必须配对：%v vs %v", next["tool_call_id"], call["id"])
			}
		}
		if message["role"] == "tool" {
			toolResults++
		}
	}
	if !hasSummary {
		t.Fatal("最终请求应携带历史摘要消息")
	}
	if toolCalls != toolResults || toolCalls < 1 {
		t.Fatalf("工具调用与结果必须成对：calls=%d results=%d", toolCalls, toolResults)
	}
	if got := scheduler.AvailableGlobal(); got != 1 {
		t.Fatalf("运行结束后调度许可必须全部归还（含压缩请求）：%d", got)
	}
	if outcome.Usage.Total != 85 {
		t.Fatalf("用量必须包含压缩摘要（15 + 70）：%d", outcome.Usage.Total)
	}
}
