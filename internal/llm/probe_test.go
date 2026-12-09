package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestListModels 保护 v1「获取模型列表」的请求形状与解析：端点后缀剥离 → /models、
// 按协议鉴权、id 过滤排序去重、非 2xx / 格式错误 / 空列表的逐字文案。
func TestListModels(t *testing.T) {
	ctx := context.Background()
	newServer := func(t *testing.T, handler http.HandlerFunc) *httptest.Server {
		t.Helper()
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return server
	}

	t.Run("chat_auth_and_parse", func(t *testing.T) {
		var gotMethod, gotPath, gotAuth string
		server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("authorization")
			_, _ = io.WriteString(w, `{"data":[{"id":"zeta"},{"id":"alpha"},{"id":"alpha"},{"id":""},{"id":"bad\u0001"},{"id":7}]}`)
		})
		models, err := ListModels(ctx, http.DefaultClient, ModelListOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL + "/v1",
			APIKey:  "sk-draft",
		})
		if err != nil {
			t.Fatalf("ListModels: %v", err)
		}
		if gotMethod != http.MethodGet || gotPath != "/v1/models" {
			t.Fatalf("请求 = %s %s，期望 GET /v1/models", gotMethod, gotPath)
		}
		if gotAuth != "Bearer sk-draft" {
			t.Fatalf("Authorization = %q", gotAuth)
		}
		if len(models) != 2 || models[0] != "alpha" || models[1] != "zeta" {
			t.Fatalf("模型列表 = %v", models)
		}
	})

	t.Run("anthropic_auth", func(t *testing.T) {
		var gotKey, gotVersion string
		server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				t.Errorf("请求路径 = %q，期望 /v1/models", r.URL.Path)
			}
			gotKey = r.Header.Get("x-api-key")
			gotVersion = r.Header.Get("anthropic-version")
			_, _ = io.WriteString(w, `{"data":[{"id":"claude"}]}`)
		})
		models, err := ListModels(ctx, http.DefaultClient, ModelListOptions{
			Format:  FormatAnthropic,
			BaseURL: server.URL,
			APIKey:  "sk-anthropic",
		})
		if err != nil {
			t.Fatalf("ListModels(anthropic): %v", err)
		}
		if gotKey != "sk-anthropic" || gotVersion != AnthropicVersion {
			t.Fatalf("鉴权头 = %q / %q", gotKey, gotVersion)
		}
		if len(models) != 1 || models[0] != "claude" {
			t.Fatalf("模型列表 = %v", models)
		}
	})

	t.Run("http_error", func(t *testing.T) {
		server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})
		_, err := ListModels(ctx, http.DefaultClient, ModelListOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL,
			APIKey:  "sk-draft",
		})
		want := "翻译服务返回 HTTP 401：请检查 API Key 是否有效；部分服务不提供 /models 列表，可手动填写模型 ID"
		if err == nil || err.Error() != want {
			t.Fatalf("HTTP 401 文案 = %v，期望 %q", err, want)
		}
	})

	t.Run("invalid_json", func(t *testing.T) {
		server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "not json")
		})
		_, err := ListModels(ctx, http.DefaultClient, ModelListOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL,
			APIKey:  "sk-draft",
		})
		if err == nil || err.Error() != "翻译服务返回格式无效" {
			t.Fatalf("非法 JSON 文案 = %v", err)
		}
	})

	t.Run("empty_models", func(t *testing.T) {
		server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"data":[{"id":" "},{"id":""}]}`)
		})
		_, err := ListModels(ctx, http.DefaultClient, ModelListOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL,
			APIKey:  "sk-draft",
		})
		if err == nil || err.Error() != "服务未返回可选模型，可手动填写模型 ID" {
			t.Fatalf("空列表文案 = %v", err)
		}
	})

	t.Run("transport_error", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		server.Close()
		_, err := ListModels(ctx, http.DefaultClient, ModelListOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL,
			APIKey:  "sk-draft",
		})
		if err == nil || err.Error() != "无法获取模型列表，请检查 URL 和网络，或手动填写模型 ID" {
			t.Fatalf("连接失败文案 = %v", err)
		}
	})
}

// TestTestConnection 保护 v1「连接检测」：真实流式生成请求的形状（模型、流式、
// 固定提示词）与 `{"ok":true}` 判定，以及 HTTP / 非预期 JSON 的逐字文案。
func TestTestConnection(t *testing.T) {
	ctx := context.Background()
	sse := func(content string) string {
		return "data: {\"choices\":[{\"delta\":{\"content\":\"" + content + "\"}}]}\n\n" +
			"data: [DONE]\n\n"
	}

	t.Run("ok", func(t *testing.T) {
		var gotMethod, gotPath, gotAuth, gotBody string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("authorization")
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, sse(`{\"ok\":true}`))
		}))
		t.Cleanup(server.Close)

		if err := TestConnection(ctx, http.DefaultClient, ConnectionOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL + "/v1",
			Model:   "test-model",
			APIKey:  "sk-draft",
			Timeout: 120 * time.Second,
			Extra:   map[string]any{},
		}); err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		if gotMethod != http.MethodPost || gotPath != "/v1/chat/completions" {
			t.Fatalf("请求 = %s %s", gotMethod, gotPath)
		}
		if gotAuth != "Bearer sk-draft" {
			t.Fatalf("Authorization = %q", gotAuth)
		}
		if !strings.Contains(gotBody, `"stream":true`) || !strings.Contains(gotBody, `"model":"test-model"`) {
			t.Fatalf("请求体缺少流式 / 模型字段: %s", gotBody)
		}
		if !strings.Contains(gotBody, "这是连接检测") {
			t.Fatalf("请求体缺少检测提示词: %s", gotBody)
		}
	})

	t.Run("unexpected_json", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, sse(`{\"ok\":false}`))
		}))
		t.Cleanup(server.Close)
		err := TestConnection(ctx, http.DefaultClient, ConnectionOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL,
			Model:   "test-model",
			APIKey:  "sk-draft",
			Timeout: 120 * time.Second,
		})
		want := "服务已响应，但未返回预期 JSON，请调整高级配置或更换模型"
		if err == nil || err.Error() != want {
			t.Fatalf("非预期 JSON 文案 = %v，期望 %q", err, want)
		}
	})

	t.Run("http_error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(server.Close)
		err := TestConnection(ctx, http.DefaultClient, ConnectionOptions{
			Format:  FormatChatCompletions,
			BaseURL: server.URL,
			Model:   "test-model",
			APIKey:  "sk-draft",
			Timeout: 120 * time.Second,
		})
		want := "翻译服务返回 HTTP 401：请检查 API Key 是否有效"
		if err == nil || err.Error() != want {
			t.Fatalf("HTTP 401 文案 = %v，期望 %q", err, want)
		}
	})
}

// TestParseModelJSON 保护模型输出围栏剥离与失败文案（Rust `parse_model_json`）。
func TestParseModelJSON(t *testing.T) {
	value, err := parseModelJSON("```json\n{\"ok\":true}\n```")
	if err != nil {
		t.Fatalf("围栏解析失败: %v", err)
	}
	object, _ := value.(map[string]any)
	if ok, _ := object["ok"].(bool); !ok {
		t.Fatalf("ok 判定失败: %+v", value)
	}
	if _, err := parseModelJSON("```json\n{\"ok\":true"); err == nil ||
		err.Error() != "模型 JSON 代码块不完整" {
		t.Fatalf("不完整围栏错误 = %v", err)
	}
	if _, err := parseModelJSON("not json"); err == nil ||
		err.Error() != "模型未返回合法 JSON，请重试或更换模型" {
		t.Fatalf("非法 JSON 错误 = %v", err)
	}
}
