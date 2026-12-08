package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAuthHeadersPerProtocol(t *testing.T) {
	cases := []struct {
		name      string
		format    Format
		endpoint  string
		session   string
		body      string
		wantAuth  string
		wantKey   string
		wantSess  string
		sessionOK bool
	}{
		{
			name:      "chat",
			format:    FormatChatCompletions,
			endpoint:  "https://opencode.ai/zen/go/v1/chat/completions",
			session:   "session-1",
			body:      "data: [DONE]\n\n",
			wantAuth:  "Bearer test-key",
			wantSess:  "session-1",
			sessionOK: true,
		},
		{
			name:     "responses",
			format:   FormatResponses,
			endpoint: "https://api.example.com/responses",
			body:     sseEvent("response.completed", `{"type":"response.completed","response":{"status":"completed"}}`),
			wantAuth: "Bearer test-key",
		},
		{
			name:      "anthropic",
			format:    FormatAnthropic,
			endpoint:  "https://opencode.ai/zen/go/v1/messages",
			session:   "session-1",
			body:      sseEvent("message_stop", `{"type":"message_stop"}`),
			wantKey:   "test-key",
			wantSess:  "session-1",
			sessionOK: true,
		},
	}
	for _, testcase := range cases {
		t.Run(testcase.name, func(t *testing.T) {
			doer := &fakeDoer{respond: func(*http.Request, []byte) (*http.Response, error) {
				return sseResponse(testcase.body), nil
			}}
			client, err := New(Options{
				Format: testcase.format, Endpoint: testcase.endpoint, Model: "mock-model",
				APIKey: "test-key", Session: testcase.session, HTTPClient: doer,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			stream, err := client.Stream(context.Background(), Request{
				Messages:  []Message{{Role: RoleUser, Text: "hi"}},
				MaxTokens: new(uint64(4096)),
			})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			_ = stream.Close()
			captured := doer.request(t, 0)
			if captured.URL != testcase.endpoint {
				t.Fatalf("请求 URL 被改写：%q, want %q", captured.URL, testcase.endpoint)
			}
			if testcase.wantAuth != "" && captured.Header.Get("authorization") != testcase.wantAuth {
				t.Fatalf("authorization = %q, want %q", captured.Header.Get("authorization"), testcase.wantAuth)
			}
			if testcase.wantKey != "" && captured.Header.Get("x-api-key") != testcase.wantKey {
				t.Fatalf("x-api-key = %q", captured.Header.Get("x-api-key"))
			}
			if testcase.format == FormatAnthropic {
				if captured.Header.Get("anthropic-version") != AnthropicVersion {
					t.Fatalf("anthropic-version = %q", captured.Header.Get("anthropic-version"))
				}
				if captured.Header.Get("authorization") != "" {
					t.Fatalf("Anthropic 不应带 authorization")
				}
			}
			session := captured.Header.Get(OpenCodeSessionHeader)
			if testcase.sessionOK && session != testcase.wantSess {
				t.Fatalf("会话头 = %q, want %q", session, testcase.wantSess)
			}
			if !testcase.sessionOK && session != "" {
				t.Fatalf("非 opencode 主机不应带会话头：%q", session)
			}
		})
	}
}

func TestSessionHeaderIgnoredForNonOpenCodeHost(t *testing.T) {
	doer := &fakeDoer{respond: func(*http.Request, []byte) (*http.Response, error) {
		return sseResponse("data: [DONE]\n\n"), nil
	}}
	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: "http://127.0.0.1:3425/v1/chat/completions",
		Model: "mock-model", APIKey: "test-key", Session: "session-1", HTTPClient: doer,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	stream, err := client.Stream(context.Background(), Request{
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	_ = stream.Close()
	if header := doer.request(t, 0).Header.Get(OpenCodeSessionHeader); header != "" {
		t.Fatalf("非 opencode 主机带上了会话头：%q", header)
	}
}

func TestNon2xxStructuredErrorRedacted(t *testing.T) {
	secret := "sk-live-123456"
	body := fmt.Sprintf(`{"error":{"code":"invalid_api_key","type":"invalid_request_error",`+
		`"message":"Incorrect API key provided: %s Authorization: Bearer %s api_key=%s",`+
		`"param":"api_key","request_id":"req_1","echo":"%s"}}`,
		secret, secret, secret, secret)
	doer := &fakeDoer{respond: func(*http.Request, []byte) (*http.Response, error) {
		return jsonResponse(401, body), nil
	}}
	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: "https://api.example.com/v1/chat/completions",
		Model: "mock-model", APIKey: secret, HTTPClient: doer,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Stream(context.Background(), Request{
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
	})
	if err == nil {
		t.Fatalf("非 2xx 应返回错误")
	}
	structured, ok := err.(*Error)
	if !ok {
		t.Fatalf("错误不是 *Error：%T", err)
	}
	if structured.Status != 401 || structured.Code != "invalid_api_key" ||
		structured.Type != "invalid_request_error" || structured.Param != "api_key" ||
		structured.RequestID != "req_1" {
		t.Fatalf("白名单字段未解析：%+v", structured)
	}
	if structured.Class != FailurePermanent {
		t.Fatalf("401 应归类 Permanent：%s", structured.Class)
	}
	for _, text := range []string{err.Error(), structured.Body, structured.Message} {
		if strings.Contains(text, secret) {
			t.Fatalf("错误文本泄漏凭据：%q", text)
		}
		if strings.Contains(text, "echo") {
			t.Fatalf("非白名单字段进入诊断：%q", text)
		}
	}
}

func TestErrorBodyTruncated(t *testing.T) {
	doer := &fakeDoer{respond: func(*http.Request, []byte) (*http.Response, error) {
		return jsonResponse(500, strings.Repeat("A", 100000)), nil
	}}
	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: "https://api.example.com/v1/chat/completions",
		HTTPClient: doer,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Stream(context.Background(), Request{Model: "m", Messages: []Message{{Role: RoleUser, Text: "hi"}}})
	structured, _ := err.(*Error)
	if structured == nil || len([]rune(structured.Body)) > maxRedactedRunes {
		t.Fatalf("错误正文未截断：%+v", structured)
	}
}

func TestIdleWatchdogFires(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, sseEvent("", `{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`))
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: server.URL + "/v1/chat/completions",
		Model: "mock-model", Timeout: 10 * time.Second, IdleTimeout: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	stream, err := client.Stream(context.Background(), Request{
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer stream.Close()
	first, err := stream.Next()
	if err != nil || first.Kind != EventTextDelta {
		t.Fatalf("首帧应可读：%+v %v", first, err)
	}
	started := time.Now()
	_, err = stream.Next()
	elapsed := time.Since(started)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("看门狗错误不可识别：%v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("看门狗未在秒级触发：%v", elapsed)
	}
	if structured, ok := err.(*Error); ok {
		if structured.Class != FailureUnknownOutcome {
			t.Fatalf("看门狗应归类 UnknownOutcome：%s", structured.Class)
		}
		if !strings.Contains(strings.ToLower(structured.Message), "timeout") {
			t.Fatalf("看门狗错误文本应含 timeout：%q", structured.Message)
		}
	}
}

func TestContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, sseEvent("", `{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`))
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: server.URL + "/v1/chat/completions",
		Model: "mock-model", Timeout: 10 * time.Second, IdleTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := client.Stream(ctx, Request{Messages: []Message{{Role: RoleUser, Text: "hi"}}})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer stream.Close()
	if _, err := stream.Next(); err != nil {
		t.Fatalf("首帧应可读：%v", err)
	}
	cancel()
	if _, err := stream.Next(); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后错误应可判定 context.Canceled：%v", err)
	}
}

func TestStreamingDeliversIncrementally(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, sseEvent("", `{"choices":[{"index":0,"delta":{"content":"first"},"finish_reason":null}]}`))
		flusher.Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, sseEvent("", `{"choices":[{"index":0,"delta":{"content":"second"},"finish_reason":null}]}`))
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: server.URL + "/v1/chat/completions",
		Model: "mock-model", Timeout: 10 * time.Second, IdleTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	stream, err := client.Stream(context.Background(), Request{Messages: []Message{{Role: RoleUser, Text: "hi"}}})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer stream.Close()
	first, err := stream.Next()
	if err != nil || first.Text != "first" {
		t.Fatalf("首帧未增量到达：%+v %v", first, err)
	}
	close(release)
	events, err := collectRest(stream)
	if err != nil {
		t.Fatalf("后续读取失败：%v", err)
	}
	if len(events) != 2 || events[0].Text != "second" || events[1].Kind != EventDone {
		t.Fatalf("后续事件不符：%+v", events)
	}
}

func collectRest(stream *Stream) ([]Event, error) {
	var events []Event
	for {
		event, err := stream.Next()
		if err == io.EOF {
			return events, nil
		}
		if err != nil {
			return events, err
		}
		events = append(events, event)
	}
}

func TestCompleteDecodesChat(t *testing.T) {
	doer := &fakeDoer{respond: func(*http.Request, []byte) (*http.Response, error) {
		return jsonResponse(200, `{"id":"chatcmpl-mock","object":"chat.completion","created":0,"model":"mock-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`), nil
	}}
	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: "https://api.example.com/v1/chat/completions",
		Model: "mock-model", APIKey: "test-key", HTTPClient: doer,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Complete(context.Background(), Request{
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if response.Text != "ok" || response.StopReason != StopEnd {
		t.Fatalf("非流式解码不符：%+v", response)
	}
	if response.Usage == nil || response.Usage.Input != 1 || response.Usage.Output != 1 || response.Usage.Total != 2 {
		t.Fatalf("非流式 usage 不符：%+v", response.Usage)
	}
	captured := doer.request(t, 0)
	if captured.Header.Get("accept") != "application/json" {
		t.Fatalf("非流式 Accept 头不符：%q", captured.Header.Get("accept"))
	}
}

func TestDecodeResponseProtocols(t *testing.T) {
	cases := []struct {
		format Format
		body   string
		want   Response
	}{
		{
			FormatChatCompletions,
			`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
			Response{Text: "ok", StopReason: StopEnd, Usage: &Usage{Input: 1, Output: 1, Total: 2}},
		},
		{
			FormatResponses,
			`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`,
			Response{Text: "ok", StopReason: StopEnd, Usage: &Usage{Input: 1, Output: 1, Total: 2}},
		},
		{
			FormatAnthropic,
			`{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
			Response{Text: "ok", StopReason: StopEnd, Usage: &Usage{Input: 1, Output: 1, Total: 2}},
		},
	}
	for _, testcase := range cases {
		response, err := decodeResponse(testcase.format, []byte(testcase.body), "test-key")
		if err != nil {
			t.Fatalf("%s: %v", testcase.format, err)
		}
		if response.Text != testcase.want.Text || response.StopReason != testcase.want.StopReason {
			t.Fatalf("%s: %+v, want %+v", testcase.format, response, testcase.want)
		}
		if testcase.want.Usage == nil {
			continue
		}
		if response.Usage == nil || *response.Usage != *testcase.want.Usage {
			t.Fatalf("%s usage: %+v, want %+v", testcase.format, response.Usage, testcase.want.Usage)
		}
	}
}

func TestCloseClosesConnection(t *testing.T) {
	disconnected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, sseEvent("", `{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`))
		flusher.Flush()
		<-r.Context().Done()
		close(disconnected)
	}))
	defer server.Close()

	client, err := New(Options{
		Format: FormatChatCompletions, Endpoint: server.URL + "/v1/chat/completions",
		Model: "mock-model", Timeout: 10 * time.Second, IdleTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	stream, err := client.Stream(context.Background(), Request{Messages: []Message{{Role: RoleUser, Text: "hi"}}})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if _, err := stream.Next(); err != nil {
		t.Fatalf("首帧应可读：%v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-disconnected:
	case <-time.After(5 * time.Second):
		t.Fatalf("关闭流后服务端未观察到连接断开")
	}
}
