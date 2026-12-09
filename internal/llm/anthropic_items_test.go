package llm

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// anthropicRichStream 覆盖两种思考块（带分片签名 + redacted）+ 文本 + 工具调用。
const anthropicRichStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"mock-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"第一步"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-A"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-B"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"redacted-block"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: content_block_start
data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"你好，"}}

event: content_block_stop
data: {"type":"content_block_stop","index":2}

event: content_block_start
data: {"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call_1","name":"add","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"a\":2,\"b\":3}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":3}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicUnsignedThinkingReplaysAsText(t *testing.T) {
	body := sseEvent("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"thought"}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)
	decoder := newWireDecoder(FormatAnthropic, "test-key")
	if _, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(body))); err != nil {
		t.Fatalf("%v", err)
	}
	items := decoder.outputItems()
	if len(items) != 1 {
		t.Fatalf("无签名 thinking 应归一为单个 text 项：%v", items)
	}
	item := rawObject(items[0])
	if item["type"] != "text" || item["text"] != "thought" {
		t.Fatalf("无签名 thinking 应以 text 块回放（Rig rebuild 规则）：%v", item)
	}
}

func TestAnthropicSignatureDeltasAccumulate(t *testing.T) {
	events, err := decodeSSE(t, FormatAnthropic, anthropicRichStream)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var signatures []string
	for _, event := range events {
		if event.Kind == EventReasoningSignature {
			signatures = append(signatures, event.Text)
		}
	}
	if len(signatures) != 2 || signatures[0] != "sig-A" || signatures[1] != "sig-Asig-B" {
		t.Fatalf("签名未累积：%v", signatures)
	}
}

func TestAnthropicStreamCapturesProviderItems(t *testing.T) {
	decoder := newWireDecoder(FormatAnthropic, "test-key")
	if _, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(anthropicRichStream))); err != nil {
		t.Fatalf("%v", err)
	}
	items := decoder.outputItems()
	if len(items) != 4 {
		t.Fatalf("provider 项数量不符（thinking/redacted/text/tool_use）：%d %v", len(items), items)
	}
	thinking := rawObject(items[0])
	if thinking["type"] != "thinking" || thinking["thinking"] != "第一步" || thinking["signature"] != "sig-Asig-B" {
		t.Fatalf("带签名 thinking 块未原样捕获：%v", thinking)
	}
	redacted := rawObject(items[1])
	if redacted["type"] != "redacted_thinking" || redacted["data"] != "redacted-block" {
		t.Fatalf("redacted_thinking 块未捕获：%v", redacted)
	}
	text := rawObject(items[2])
	if text["type"] != "text" || text["text"] != "你好，" {
		t.Fatalf("text 块未捕获：%v", text)
	}
	call := rawObject(items[3])
	if call["type"] != "tool_use" || call["id"] != "call_1" || call["name"] != "add" {
		t.Fatalf("tool_use 块未捕获：%v", call)
	}
	input := asObject(call["input"])
	if input["a"] != float64(2) || input["b"] != float64(3) {
		t.Fatalf("tool_use input 未累积为对象：%v", call["input"])
	}
}

func TestAnthropicSecondRoundReplaysProviderItemsVerbatim(t *testing.T) {
	decoder := newWireDecoder(FormatAnthropic, "test-key")
	if _, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(anthropicRichStream))); err != nil {
		t.Fatalf("%v", err)
	}
	providerItems := decoder.outputItems()
	request := Request{
		Model:     "mock-model",
		MaxTokens: new(uint64(4096)),
		Messages: []Message{
			{Role: RoleUser, Text: "What is 2 + 3?"},
			// 调用方只回传 provider 项：Reasoning/Text/ToolCalls 即使为空也不得
			// 额外重建块（否则会与 provider 项重复）。
			{Role: RoleAssistant, ProviderItems: providerItems},
			{Role: RoleTool, ToolCallID: "call_1", Text: "5"},
		},
	}
	body := encodedBody(t, FormatAnthropic, "", request)
	messages := asArray(body["messages"])
	if len(messages) != 3 {
		t.Fatalf("第二轮消息数量不符：%v", messages)
	}
	blocks := asArray(asObject(messages[1])["content"])
	if len(blocks) != 4 {
		t.Fatalf("第二轮 assistant 块应为原样的 4 个 provider 项：%v", blocks)
	}
	if first := asObject(blocks[0]); first["type"] != "thinking" || first["signature"] != "sig-Asig-B" {
		t.Fatalf("thinking 块未原样回放：%v", first)
	}
	if second := asObject(blocks[1]); second["type"] != "redacted_thinking" || second["data"] != "redacted-block" {
		t.Fatalf("redacted_thinking 块未回放：%v", second)
	}
	if third := asObject(blocks[2]); third["type"] != "text" || third["text"] != "你好，" {
		t.Fatalf("text 块未回放：%v", third)
	}
	if fourth := asObject(blocks[3]); fourth["type"] != "tool_use" || fourth["id"] != "call_1" {
		t.Fatalf("tool_use 块未回放：%v", fourth)
	}
	results := asArray(asObject(messages[2])["content"])
	if len(results) != 1 || asObject(results[0])["type"] != "tool_result" {
		t.Fatalf("工具结果块不符：%v", messages[2])
	}
}

func TestAnthropicProviderItemsDoNotDuplicateRebuiltBlocks(t *testing.T) {
	thinking := []byte(`{"type":"thinking","thinking":"step one","signature":"sig-1"}`)
	request := Request{
		Model:     "mock-model",
		MaxTokens: new(uint64(4096)),
		Messages: []Message{
			{Role: RoleUser, Text: "q"},
			{Role: RoleAssistant, Text: "answer", Reasoning: "step one", Signature: "sig-1",
				ProviderItems: []jsontextValue{thinking}},
			{Role: RoleTool, ToolCallID: "call_1", Text: "r"},
		},
	}
	blocks := asArray(asObject(asArray(encodedBody(t, FormatAnthropic, "", request)["messages"])[1])["content"])
	if len(blocks) != 1 {
		t.Fatalf("ProviderItems 非空时不应再重建块：%v", blocks)
	}
	if item := asObject(blocks[0]); item["type"] != "thinking" || item["signature"] != "sig-1" {
		t.Fatalf("provider 项未原样回放：%v", item)
	}
}

func TestAnthropicTruncatedStreamHasNoProviderItems(t *testing.T) {
	body := sseEvent("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"plan"}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`)
	decoder := newWireDecoder(FormatAnthropic, "test-key")
	if _, err := decodeSSEWith(t, decoder, newSSEReader(strings.NewReader(body))); err != ErrStreamTruncated {
		t.Fatalf("提前断流应报 ErrStreamTruncated：%v", err)
	}
	if items := decoder.outputItems(); items != nil {
		t.Fatalf("提前断流不应返回 provider items：%v", items)
	}
}

func TestAnthropicStopReasonMapping(t *testing.T) {
	cases := map[string]StopReason{
		"end_turn":                      StopEnd,
		"stop_sequence":                 StopEnd,
		"pause_turn":                    StopEnd,
		"tool_use":                      StopToolUse,
		"max_tokens":                    StopLength,
		"model_context_window_exceeded": StopLength,
		"refusal":                       StopContentFilter,
		"something_new":                 StopOther,
	}
	for reason, want := range cases {
		if got := anthropicStopReason(reason); got != want {
			t.Fatalf("anthropicStopReason(%q) = %s, want %s", reason, got, want)
		}
	}
}

func TestChatToolMessageShape(t *testing.T) {
	request := Request{
		Model: "m",
		Messages: []Message{
			{Role: RoleUser, Text: "hi"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_1", Name: "add", Arguments: `{}`}}},
			{Role: RoleTool, ToolCallID: "call_1", Name: "add", Text: "2"},
		},
	}
	body := encodedBody(t, FormatChatCompletions, "", request)
	messages := asArray(body["messages"])
	tool := asObject(messages[len(messages)-1])
	keys := make([]string, 0, len(tool))
	for key := range tool {
		keys = append(keys, key)
	}
	if len(tool) != 3 || tool["role"] != "tool" || tool["tool_call_id"] != "call_1" || tool["content"] != "2" {
		t.Fatalf("Chat tool 消息字段不符：%v", tool)
	}
	for _, key := range keys {
		if key == "name" {
			t.Fatalf("Chat tool 消息不应下发 name：%v", tool)
		}
	}
}

func TestAnthropicNonStreamingOutputItems(t *testing.T) {
	body := `{"type":"message","content":[{"type":"thinking","thinking":"plan","signature":"sig-1"},` +
		`{"type":"redacted_thinking","data":"redacted"},{"type":"text","text":"ok"},` +
		`{"type":"tool_use","id":"call_1","name":"add","input":{"a":2}}],"stop_reason":"tool_use"}`
	response, err := decodeResponse(FormatAnthropic, []byte(body), "test-key")
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(response.OutputItems) != 4 {
		t.Fatalf("非流式 provider 项数量不符：%d", len(response.OutputItems))
	}
	if item := rawObject(response.OutputItems[1]); item["type"] != "redacted_thinking" || item["data"] != "redacted" {
		t.Fatalf("非流式 redacted_thinking 项不符：%v", item)
	}
	if item := rawObject(response.OutputItems[0]); item["signature"] != "sig-1" {
		t.Fatalf("非流式 thinking 签名不符：%v", item)
	}
	want := []string{"thinking", "redacted_thinking", "text", "tool_use"}
	got := make([]string, 0, len(response.OutputItems))
	for _, raw := range response.OutputItems {
		item := rawObject(raw)
		kind, _ := stringAt(item, "type")
		got = append(got, kind)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("非流式 provider 项顺序不符：%v", got)
	}
}

// TestAnthropicRichTwoRoundToolLoop 走真实客户端与本地 httptest：第一轮下发
// 分片签名思考 + redacted_thinking + 文本 + 工具调用，第二轮把 ProviderItems
// 原样回传，断言请求体逐块与 Rig 的 wire 规格一致（顺序与内容不变）。
func TestAnthropicRichTwoRoundToolLoop(t *testing.T) {
	var mu sync.Mutex
	requests := make([]map[string]any, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		mu.Lock()
		index := len(requests)
		requests = append(requests, body)
		mu.Unlock()

		frames := anthropicRichStream
		if index > 0 {
			second := `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":3,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"答案是 5"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`
			frames = second
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, frames)
	}))
	defer server.Close()

	client, err := New(Options{
		Format: FormatAnthropic, Endpoint: server.URL + "/messages", Model: "mock-model",
		APIKey: "test-key", Timeout: 10 * time.Second, IdleTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	firstEvents, providerItems := func() ([]Event, []jsontextValue) {
		stream, err := client.Stream(context.Background(), Request{
			Messages:  []Message{{Role: RoleUser, Text: "What is 2 + 3?"}},
			Tools:     []Tool{addTool()},
			MaxTokens: new(uint64(4096)),
		})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		events, err := collectStream(t, stream)
		if err != nil {
			t.Fatalf("%v", err)
		}
		return events, stream.OutputItems()
	}()
	if len(firstEvents) == 0 {
		t.Fatalf("第一轮没有事件")
	}

	secondEvents, err := func() ([]Event, error) {
		stream, err := client.Stream(context.Background(), Request{
			Messages: []Message{
				{Role: RoleUser, Text: "What is 2 + 3?"},
				{Role: RoleAssistant, ProviderItems: providerItems},
				{Role: RoleTool, ToolCallID: "call_1", Text: "5"},
			},
			Tools:     []Tool{addTool()},
			MaxTokens: new(uint64(4096)),
		})
		if err != nil {
			return nil, err
		}
		return collectStream(t, stream)
	}()
	if err != nil {
		t.Fatalf("第二轮：%v", err)
	}
	if len(secondEvents) != 3 || secondEvents[0].Text != "答案是 5" || secondEvents[2].StopReason != StopEnd {
		t.Fatalf("第二轮事件序列不符：%+v", secondEvents)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("请求数量不符：%d", len(requests))
	}
	body := requests[1]
	messages := asArray(body["messages"])
	if len(messages) != 3 {
		t.Fatalf("第二轮消息数量不符：%v", messages)
	}
	blocks := asArray(asObject(messages[1])["content"])
	if len(blocks) != 4 {
		t.Fatalf("第二轮 assistant 块数量不符：%v", blocks)
	}
	want := []struct{ kind, signature, data, text string }{
		{kind: "thinking", signature: "sig-Asig-B"},
		{kind: "redacted_thinking", data: "redacted-block"},
		{kind: "text", text: "你好，"},
		{kind: "tool_use"},
	}
	for index, expected := range want {
		item := asObject(blocks[index])
		if item["type"] != expected.kind {
			t.Fatalf("块 %d 类型 = %v, want %s", index, item["type"], expected.kind)
		}
		if expected.signature != "" && item["signature"] != expected.signature {
			t.Fatalf("块 %d 签名 = %v, want %s", index, item["signature"], expected.signature)
		}
		if expected.data != "" && item["data"] != expected.data {
			t.Fatalf("块 %d data = %v, want %s", index, item["data"], expected.data)
		}
		if expected.text != "" && item["text"] != expected.text {
			t.Fatalf("块 %d text = %v, want %s", index, item["text"], expected.text)
		}
	}
	thinking := asObject(blocks[0])
	if thinking["thinking"] != "第一步" {
		t.Fatalf("思考文本未回放：%v", thinking)
	}
	results := asArray(asObject(messages[2])["content"])
	if len(results) != 1 || asObject(results[0])["tool_use_id"] != "call_1" {
		t.Fatalf("工具结果块不符：%v", messages[2])
	}
}
