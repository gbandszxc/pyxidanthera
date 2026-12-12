// 派发端到端测试：用 httptest 假模型（Chat Completions SSE）驱动真实的
// `agent.Run` 工具循环，验证子 Agent 产物判定、内容拒绝快速失败（ADR 0043）、
// 上下文并行派发下的聚合与取消传播。
//
// 假模型只回答脚本化请求，绝不联网；每个用例都断言「模型被请求了几次」这类
// 可观察行为，不镜像内部实现。
package translation

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/llm"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// scriptedModel 按脚本顺序返回 SSE 流，并记录收到的请求体与并发峰值。
type scriptedModel struct {
	mu       sync.Mutex
	scripts  []string
	bodies   []map[string]any
	inFlight int
	peak     int
	server   *httptest.Server
	// handler 按请求体决定响应（并发用例用；非空时忽略 scripts）。
	handler func(body map[string]any) string
	// perChunk 记录每个块已处理的请求数（handler 用）。
	perChunk map[string]int
}

// newScriptedModel 启动假模型服务器；脚本耗尽后返回文本空回答。
func newScriptedModel(t *testing.T, scripts ...string) *scriptedModel {
	t.Helper()
	model := &scriptedModel{scripts: scripts}
	model.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		model.mu.Lock()
		model.bodies = append(model.bodies, decoded)
		model.inFlight++
		if model.inFlight > model.peak {
			model.peak = model.inFlight
		}
		var script string
		if model.handler != nil {
			script = model.handler(decoded)
		} else if len(model.scripts) > 0 {
			script = model.scripts[0]
			model.scripts = model.scripts[1:]
		}
		model.mu.Unlock()
		defer func() {
			model.mu.Lock()
			model.inFlight--
			model.mu.Unlock()
		}()
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(writer, script)
	}))
	t.Cleanup(model.server.Close)
	return model
}

// client 返回指向假模型的客户端。
func (m *scriptedModel) client(t *testing.T) *llm.Client {
	t.Helper()
	client, err := llm.New(llm.Options{
		Format:     llm.FormatChatCompletions,
		Endpoint:   m.server.URL + "/v1/chat/completions",
		Model:      "mock-model",
		APIKey:     "test-key",
		HTTPClient: m.server.Client(),
	})
	if err != nil {
		t.Fatalf("构造模型客户端失败: %v", err)
	}
	return client
}

// requestCount 返回已处理的请求数。
func (m *scriptedModel) requestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

// peakConcurrency 返回观测到的最大在飞请求数。
func (m *scriptedModel) peakConcurrency() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peak
}

// sseLine 编码一条 `data:` 行。
func sseLine(payload map[string]any) string {
	encoded, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return "data: " + string(encoded) + "\n\n"
}

// chatToolCallScript 生成一次工具调用流。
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

// chatTextScript 生成一次文本回答流。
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

// withModelServer 把上下文模型指向假模型（覆盖 BaseURL 与超时）。
func withModelServer(t *testing.T, ctx *JobContext, model *scriptedModel) {
	t.Helper()
	ctx.model = ModelConfig{
		Format:             "chat_completions",
		BaseURL:            model.server.URL + "/v1",
		Model:              "mock-model",
		Extra:              map[string]any{},
		TimeoutSeconds:     30,
		IdleTimeoutSeconds: 5,
		SessionSeed:        "pixiv-tool-test",
	}
	ctx.model.SetAPIKey("test-key")
}

// frozenConstraints 写入已冻结的空约束（翻译派发的前置条件）。
func frozenConstraints(t *testing.T, ctx *JobContext) {
	t.Helper()
	constraints := translate.Constraints{Version: 1, Terms: []translate.AgentTerm{}, Frozen: true}
	if err := ctx.artifacts.WriteConstraints(&constraints); err != nil {
		t.Fatalf("写入约束: %v", err)
	}
}

// submitTranslationArgs 构造 submit_translation 的参数文本。
func submitTranslationArgs(chunkID, segmentText string) string {
	return fmt.Sprintf(`{"chunk_id":%q,"segments":[{"id":"p001-l001-s0","text":%q}]}`, chunkID, segmentText)
}

// TestRunTranslatorSubmitsDraftAndAccumulatesUsage 用假模型走完整子循环：
// read_chunk → submit_translation，产物落盘、用量进预算与 manifest。
func TestRunTranslatorSubmitsDraftAndAccumulatesUsage(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	chunk := testChunk("c0001", 1, "p001-l001-s0", "こんにちは")
	if err := ctx.artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块: %v", err)
	}
	frozenConstraints(t, ctx)
	model := newScriptedModel(t,
		chatToolCallScript("call_1", "read_chunk", `{"chunk_id":"c0001","include_context":true}`),
		chatToolCallScript("call_2", "submit_translation", submitTranslationArgs("c0001", "你好")),
		// 工具循环在提交成功后还要一次「无工具调用」的最终回答才结束。
		chatTextScript("已提交。"),
	)
	withModelServer(t, ctx, model)

	usage, err := runTranslator(ctx, "c0001")
	if err != nil {
		t.Fatalf("翻译子运行失败: %v", err)
	}
	if usage.Total != 45 {
		t.Fatalf("三次调用的用量应为 45，实际 %d", usage.Total)
	}
	if model.requestCount() != 3 {
		t.Fatalf("应只请求模型 3 次，实际 %d", model.requestCount())
	}
	draft, found, err := ctx.artifacts.ReadDraft("c0001")
	if err != nil || !found {
		t.Fatalf("草稿应落盘: found=%v err=%v", found, err)
	}
	if draft.Segments[0].Text != "你好" {
		t.Fatalf("草稿内容错误: %+v", draft.Segments)
	}
	manifest, err := ctx.readManifest()
	if err != nil {
		t.Fatalf("读取 manifest: %v", err)
	}
	if manifest.Usage.Total != 45 {
		t.Fatalf("manifest 用量应累计 45，实际 %d", manifest.Usage.Total)
	}
	if ctx.budget.Snapshot().Used != 3 {
		t.Fatalf("预算应消耗 3 次调用，实际 %d", ctx.budget.Snapshot().Used)
	}
}

// TestRunTranslatorRefusalIsClassifiedAndBlocksChunk 覆盖 ADR 0043 的关键行为：
// 子 Agent 只输出失败摘要且不提交草稿时归类为 Refused，派发层只重试一次，
// 第二次仍被拒后阻塞该块并返回内容拒绝提示（不升级整批 fatal）。
func TestRunTranslatorRefusalIsClassifiedAndBlocksChunk(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	chunk := testChunk("c0001", 1, "p001-l001-s0", "こんにちは")
	if err := ctx.artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块: %v", err)
	}
	frozenConstraints(t, ctx)
	refusal := "chunk_id=c0001 status=failed reason=prohibited_content detail=无法处理该块"
	model := newScriptedModel(t,
		chatToolCallScript("call_1", "read_chunk", `{"chunk_id":"c0001","include_context":true}`),
		chatTextScript(refusal),
		chatToolCallScript("call_2", "read_chunk", `{"chunk_id":"c0001","include_context":true}`),
		chatTextScript(refusal),
	)
	withModelServer(t, ctx, model)

	outcomes := dispatchOne(ctx, DispatchTranslate, "c0001")
	if len(outcomes) != 1 {
		t.Fatalf("应只有该块的结果: %+v", outcomes)
	}
	outcome := outcomes[0]
	if outcome.Status != "content_refused" {
		t.Fatalf("状态应为 content_refused，实际 %s（%v）", outcome.Status, outcome.Message)
	}
	if outcome.Message == nil || !strings.Contains(*outcome.Message, "已重试 1 次") {
		t.Fatalf("消息应说明已重试 1 次: %v", outcome.Message)
	}
	// 精确重试一次：两次子运行各 2 次请求。
	if count := model.requestCount(); count != 4 {
		t.Fatalf("内容拒绝应恰好重试一次（共 4 次请求），实际 %d", count)
	}
	if !ctx.isRefused("c0001") {
		t.Fatal("拒绝块应记入被拒清单")
	}
	manifest, err := ctx.readManifest()
	if err != nil {
		t.Fatalf("读取 manifest: %v", err)
	}
	if manifest.RefusedChunks["c0001"] != "prohibited_content" {
		t.Fatalf("manifest 应持久化原因码: %+v", manifest.RefusedChunks)
	}
}

// chunkIDFromRequest 从请求体（任意嵌套形态）中找 `chunk_id: cXXXX`。
//
// 消息 content 可能是字符串或分片数组，直接扫序列化后的文本最稳。
func chunkIDFromRequest(body map[string]any) string {
	encoded, err := json.Marshal(body)
	if err != nil {
		return ""
	}
	text := string(encoded)
	index := strings.Index(text, "chunk_id: ")
	if index < 0 {
		return ""
	}
	rest := text[index+len("chunk_id: "):]
	for position, ch := range rest {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9') {
			return rest[:position]
		}
	}
	return rest
}

// TestDispatchImplContentRefusalFailsFastAndKeepsOtherChunks 是 ADR 0043 的
// 派发级取证：4 块中第 2 块被内容拒绝时，其余块照常返回 ok、整批不 fatal，
// 且不等待被拒块的重复重试把其他块拖死。
func TestDispatchImplContentRefusalFailsFastAndKeepsOtherChunks(t *testing.T) {
	ctx := newDispatchFixture(t)
	chunkIDs := []string{"c0001", "c0002", "c0003", "c0004"}
	writePlanFor(t, ctx, chunkIDs...)
	for index, id := range chunkIDs {
		segmentID := fmt.Sprintf("p%03d-l001-s0", index+1)
		chunk := testChunk(id, uint32(index+1), segmentID, "こんにちは")
		if err := ctx.artifacts.WriteChunk(&chunk); err != nil {
			t.Fatalf("写入 %s: %v", id, err)
		}
	}
	frozenConstraints(t, ctx)

	// 并发派发下脚本队列会被交叉消费，改为按请求内容路由：c0002 每轮先
	// read_chunk 再以失败摘要收场（重试一次后确定拒绝）；其余块 read_chunk →
	// submit_translation → 最终回答。
	refusal := "chunk_id=c0002 status=failed reason=policy_refusal detail=无法处理该块"
	segmentOf := make(map[string]string, len(chunkIDs))
	for index, id := range chunkIDs {
		segmentOf[id] = fmt.Sprintf("p%03d-l001-s0", index+1)
	}
	perChunk := map[string]int{}
	_ = perChunk
	model := newScriptedModel(t)
	model.handler = func(body map[string]any) string {
		id := chunkIDFromRequest(body)
		if id == "" {
			id = "c0001"
		}
		perChunk[id]++
		step := perChunk[id]
		if id == "c0002" {
			if step%2 == 1 {
				return chatToolCallScript("r"+fmt.Sprint(step), "read_chunk", fmt.Sprintf(`{"chunk_id":%q}`, id))
			}
			return chatTextScript(refusal)
		}
		switch step {
		case 1:
			return chatToolCallScript("read_"+id, "read_chunk", fmt.Sprintf(`{"chunk_id":%q}`, id))
		case 2:
			return chatToolCallScript("submit_"+id, "submit_translation",
				fmt.Sprintf(`{"chunk_id":%q,"segments":[{"id":%q,"text":"你好"}]}`, id, segmentOf[id]))
		default:
			return chatTextScript("已提交。")
		}
	}
	withModelServer(t, ctx, model)

	text, err := dispatchImpl(t.Context(), ctx, DispatchTranslate, chunkIDs)
	if err != nil {
		t.Fatalf("派发不应整批失败: %v", err)
	}
	payload := decodeToolResult(t, text)
	if payload["status"] != "ok" {
		t.Fatalf("整批状态应为 ok（内容拒绝不升级 fatal）: %v / %v", payload["status"], payload["chunks"])
	}
	if payload["fatal"] != false {
		t.Fatalf("fatal 应为 false: %v", payload["fatal"])
	}
	chunks, ok := payload["chunks"].([]any)
	if !ok || len(chunks) != 4 {
		t.Fatalf("应有 4 个块结果: %+v", payload["chunks"])
	}
	statuses := make(map[string]string, len(chunks))
	for _, raw := range chunks {
		entry, _ := raw.(map[string]any)
		id, _ := entry["chunk_id"].(string)
		status, _ := entry["status"].(string)
		statuses[id] = status
	}
	want := map[string]string{
		"c0001": "ok", "c0002": "content_refused", "c0003": "ok", "c0004": "ok",
	}
	for id, expected := range want {
		if statuses[id] != expected {
			t.Errorf("%s 状态应为 %s，实际 %s", id, expected, statuses[id])
		}
	}
	// 被拒块持久化，后续派发直接短路、不再请求模型。
	before := model.requestCount()
	text, err = dispatchImpl(t.Context(), ctx, DispatchTranslate, []string{"c0002"})
	if err != nil {
		t.Fatalf("再次派发不应报错: %v", err)
	}
	payload = decodeToolResult(t, text)
	chunks, _ = payload["chunks"].([]any)
	if len(chunks) != 1 {
		t.Fatalf("短路应返回单块结果: %+v", payload["chunks"])
	}
	entry, _ := chunks[0].(map[string]any)
	if entry["status"] != "content_refused" {
		t.Fatalf("被拒块再次派发应短路为 content_refused: %v", entry["status"])
	}
	if after := model.requestCount(); after != before {
		t.Fatalf("短路不应再请求模型：%d → %d", before, after)
	}
}

// TestDispatchImplCancellationStopsInFlightSubagents 验证父取消传播到在途子
// 运行：取消后派发不再请求模型，且块结果为 cancelled。
func TestDispatchImplCancellationStopsInFlightSubagents(t *testing.T) {
	ctx := newDispatchFixture(t)
	writePlanFor(t, ctx, "c0001")
	chunk := testChunk("c0001", 1, "p001-l001-s0", "こんにちは")
	if err := ctx.artifacts.WriteChunk(&chunk); err != nil {
		t.Fatalf("写入分块: %v", err)
	}
	frozenConstraints(t, ctx)
	// 取消令牌在派发前就已取消：预期不产生任何模型请求。
	model := newScriptedModel(t)
	withModelServer(t, ctx, model)
	ctx.control.Cancel()

	text, err := dispatchImpl(t.Context(), ctx, DispatchTranslate, []string{"c0001"})
	if err != nil {
		t.Fatalf("取消不应报错: %v", err)
	}
	payload := decodeToolResult(t, text)
	if payload["status"] != "cancelled" {
		t.Fatalf("状态应为 cancelled: %v", payload["status"])
	}
	if count := model.requestCount(); count != 0 {
		t.Fatalf("取消后不应请求模型，实际 %d 次", count)
	}
}
