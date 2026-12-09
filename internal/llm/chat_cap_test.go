package llm

import "testing"

// TestChatCapFieldMatchesRigRule 对应 Rig 的 OutputCapRename 条件：
// `!model.contains('/') && reasons(facts, model) == Some(true)`。
func TestChatCapFieldMatchesRigRule(t *testing.T) {
	cases := map[string]string{
		// 非 reasoning 模型 → 基础编码的 max_tokens。
		"m":                   "max_tokens",
		"deepseek-v4.1-flash": "max_tokens",
		"gpt-4o":              "max_tokens",
		"gpt-4-turbo":         "max_tokens",
		"claude-sonnet-4-6":   "max_tokens",
		// reasoning 模型（命名规则）。
		"gpt-5":       "max_completion_tokens",
		"gpt-5.2":     "max_completion_tokens",
		"gpt-6-astra": "max_completion_tokens",
		"o1-preview":  "max_completion_tokens",
		"o4-mini":     "max_completion_tokens",
		// 目录覆盖命名规则的行。
		"gpt-5.3-chat-latest":      "max_tokens",
		"gpt-daybreak-blue-latest": "max_completion_tokens",
		"gpt-realtime-2.1":         "max_completion_tokens",
		// 快照后缀按基名命中目录。
		"gpt-5.3-chat-latest-2025-08-07": "max_tokens",
		"gpt-5.2-2025-08-07":             "max_completion_tokens",
		// 带 vendor 前缀时重写不生效（Rig: !model.contains('/')）。
		"openai/gpt-5.2": "max_tokens",
		"vendor/o3":      "max_tokens",
	}
	for model, want := range cases {
		if got := chatCapField(model); got != want {
			t.Fatalf("chatCapField(%q) = %q, want %q", model, got, want)
		}
	}
}
