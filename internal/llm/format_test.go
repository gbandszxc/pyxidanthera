package llm

import (
	"strings"
	"testing"
)

func TestCompletionEndpointDerivation(t *testing.T) {
	cases := []struct {
		base   string
		format Format
		want   string
	}{
		{"https://example.com/v1/", FormatChatCompletions, "https://example.com/v1/chat/completions"},
		{"http://localhost:1234/v1/chat/completions", FormatChatCompletions, "http://localhost:1234/v1/chat/completions"},
		{"https://api.anthropic.com/v1", FormatAnthropic, "https://api.anthropic.com/v1/messages"},
		{"http://127.0.0.1:3425/messages", FormatAnthropic, "http://127.0.0.1:3425/messages"},
		{"https://api.anthropic.com/v1/messages", FormatChatCompletions, "https://api.anthropic.com/v1/chat/completions"},
		{"https://example.com", FormatResponses, "https://example.com/v1/responses"},
		{"https://example.com/responses", FormatResponses, "https://example.com/responses"},
		{"https://example.com/chat/completions", FormatAnthropic, "https://example.com/v1/messages"},
	}
	for _, testcase := range cases {
		got, err := CompletionEndpoint(testcase.base, testcase.format)
		if err != nil {
			t.Fatalf("CompletionEndpoint(%q, %s): %v", testcase.base, testcase.format, err)
		}
		if got != testcase.want {
			t.Fatalf("CompletionEndpoint(%q, %s) = %q, want %q", testcase.base, testcase.format, got, testcase.want)
		}
	}
}

func TestSessionHeaderDependsOnlyOnHost(t *testing.T) {
	for _, host := range []string{"opencode.ai", "API.OpenCode.example", "example.invalid", "localhost"} {
		for _, tail := range []string{"/", ":443/v1/", "/opencode?q=opencode.ai", "/v1#opencode"} {
			for _, seed := range []string{"", "任务", "42", "43"} {
				id := SessionID(seed)
				name, value, ok := SessionHeaderFor("https://"+host+tail, id)
				want := host == "opencode.ai" || host == "API.OpenCode.example"
				if ok != want || ok && (name != OpenCodeSessionHeader || value != SessionID(seed)) || !ok && (name != "" || value != "") {
					t.Fatalf("会话头不符合主机匹配条件，host=%s", host)
				}
			}
		}
	}
}

func TestCompletionEndpointRejectsUnsafeURLs(t *testing.T) {
	for _, base := range []string{
		"http://example.com/v1",
		"https://user:hunter2@example.com/v1",
		"https://example.com/v1?key=secret",
		"https://example.com/v1#fragment",
		"",
		"not a url",
	} {
		if _, err := CompletionEndpoint(base, FormatChatCompletions); err == nil {
			t.Fatalf("危险 URL 未被拒绝：%q", base)
		}
	}
}

func TestResolveFormat(t *testing.T) {
	cases := map[string]Format{
		"":                   FormatChatCompletions,
		" chat_completions ": FormatChatCompletions,
		"responses":          FormatResponses,
		"anthropic":          FormatAnthropic,
	}
	for input, want := range cases {
		got, err := ResolveFormat(input)
		if err != nil || got != want {
			t.Fatalf("ResolveFormat(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := ResolveFormat("grpc"); err == nil || err.Error() != "翻译接口协议无效，请在设置中选择" {
		t.Fatalf("无效协议错误文案不符：%v", err)
	}
}

func TestSessionIDAndHeader(t *testing.T) {
	first := SessionID("pixiv-tool-probe")
	second := SessionID("pixiv-tool-probe")
	if first != second {
		t.Fatalf("同一 seed 的会话 ID 不稳定：%q vs %q", first, second)
	}
	if len(first) != 36 || first[8] != '-' || first[13] != '-' || first[18] != '-' || first[23] != '-' {
		t.Fatalf("会话 ID 非 UUID 形态：%q", first)
	}
	if SessionID("other") == first {
		t.Fatalf("不同 seed 得到相同会话 ID")
	}
	if !NeedsSessionHeader("https://opencode.ai/zen/go/v1") {
		t.Fatalf("opencode 主机未识别")
	}
	if NeedsSessionHeader("http://127.0.0.1:3425/v1") {
		t.Fatalf("本机端点不应要求会话头")
	}
	if name, value, ok := SessionHeaderFor("https://opencode.ai/zen/go/v1", first); !ok ||
		name != OpenCodeSessionHeader || value != first {
		t.Fatalf("opencode 会话头不符：%q %q %v", name, value, ok)
	}
	if _, _, ok := SessionHeaderFor("https://example.com/v1", first); ok {
		t.Fatalf("非 opencode 主机不应带会话头")
	}
}

func TestValidateExtra(t *testing.T) {
	if err := ValidateExtra(map[string]any{"tools": []any{}}, FormatChatCompletions); err == nil {
		t.Fatalf("保留字段 tools 未被拒绝")
	}
	if err := ValidateExtra(map[string]any{"instructions": "x"}, FormatResponses); err == nil {
		t.Fatalf("Responses instructions 未被拒绝")
	}
	if err := ValidateExtra(map[string]any{"system": "x"}, FormatAnthropic); err == nil {
		t.Fatalf("Anthropic system 未被拒绝")
	}
	if err := ValidateExtra(map[string]any{"max_tokens": 10}, FormatAnthropic); err != nil {
		t.Fatalf("合法扩展被拒绝：%v", err)
	}
	if err := ValidateExtra("not object", FormatChatCompletions); err == nil {
		t.Fatalf("非对象高级 JSON 未被拒绝")
	}
	large := map[string]any{"custom": strings.Repeat("x", 17000)}
	if err := ValidateExtra(large, FormatChatCompletions); err == nil ||
		!strings.Contains(err.Error(), "16KB") {
		t.Fatalf("超大高级 JSON 未被拒绝：%v", err)
	}
}
