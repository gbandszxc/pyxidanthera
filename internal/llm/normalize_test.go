package llm

import (
	"math"
	"reflect"
	"testing"
)

func TestNormalizeExtraChatKeepsUserFieldsAndAddsDefaults(t *testing.T) {
	params := NormalizeExtra(map[string]any{
		"max_tokens": 123, "temperature": 0.2, "custom": true,
	}, FormatChatCompletions, 1000)
	if number, ok := asUint(params["max_completion_tokens"]); !ok || number != 123 {
		t.Fatalf("max_tokens 未改名为 max_completion_tokens：%v", params)
	}
	if params["reasoning_effort"] != DefaultReasoningEffort {
		t.Fatalf("默认思考档未注入：%v", params)
	}
	if params["temperature"] != 0.2 || params["custom"] != true {
		t.Fatalf("用户字段被改写：%v", params)
	}
	if _, present := params["max_tokens"]; present {
		t.Fatalf("旧上限字段未移除：%v", params)
	}
}

func TestUnsignedValuesStayIntegral(t *testing.T) {
	for _, v := range []any{math.NaN(), math.Inf(1), -1.0, 0.5, 1.5, float64(1 << 64)} {
		if _, ok := asUint(v); ok {
			t.Errorf("无效上限 %v 被转换为整数", v)
		}
		if _, ok := looseUint(v); ok {
			t.Errorf("无效用量 %v 被转换为整数", v)
		}
	}
	for _, v := range []any{0.0, float64(1 << 50), uint64(math.MaxUint64), int(3), int64(2)} {
		n, ok := asUint(v)
		if m, valid := looseUint(v); !ok || !valid || n != m {
			t.Fatal("有效非负整数被改变")
		}
	}
	if got, ok := looseUint(" 42 "); !ok || got != 42 {
		t.Fatal("无法读取兼容网关发送的用量字符串")
	}
}

// 三协议 × 三个上限字段的所有子集 × 三个输入分档。
// 目标协议字段优先，其余别名之间沿用历史优先级。配置与线上请求只应出现一个上限。
func TestOutputCapPowerSet(t *testing.T) {
	const chat, responses, anthropic = "max_completion_tokens", "max_output_tokens", "max_tokens"
	for _, tc := range []struct {
		format      Format
		model, wire string
		keys        [3]string
	}{
		{FormatChatCompletions, "gpt-5", chat, [3]string{chat, anthropic, responses}},
		{FormatChatCompletions, "vendor/gpt-5", anthropic, [3]string{chat, anthropic, responses}},
		{FormatResponses, "m", responses, [3]string{responses, chat, anthropic}},
		{FormatAnthropic, "m", anthropic, [3]string{anthropic, chat, responses}},
	} {
		for mask := range 8 {
			for _, size := range []int{6000, 6001, 24001} {
				in := map[string]any{"custom": true}
				want := float64(DynamicOutputCap(size))
				for i := 2; i >= 0; i-- {
					if mask&(1<<i) != 0 {
						want = float64(5000 + i)
						in[tc.keys[i]] = want
					}
				}
				before := cloneJSON(in)
				got := NormalizeExtra(in, tc.format, size)
				if !reflect.DeepEqual(in, before) || !reflect.DeepEqual(got, NormalizeExtra(got, tc.format, size)) {
					t.Fatalf("%v/%03b 归一化修改输入或重复执行不稳定 %v", tc.format, mask, got)
				}
				req := Request{Model: tc.model, Messages: []Message{{Role: RoleUser, Text: "hello"}}, MaxTokens: new(uint64(9999)), AdditionalParams: got}
				body := encodedBody(t, tc.format, "", req)
				for i, key := range tc.keys {
					if v, ok := got[key]; ok != (i == 0) || ok && v != want {
						t.Fatalf("%v/%03b 归一化上限预期 %s=%v，得到 %v", tc.format, mask, tc.keys[0], want, got)
					}
					if v, ok := body[key]; ok != (key == tc.wire) || ok && v != float64(9999) {
						t.Fatalf("%v/%03b 运行上限预期 %s=9999，得到 %v", tc.format, mask, tc.wire, body)
					}
				}
			}
		}
	}
}

func TestNormalizeExtraEmptyDefaultsPerFormat(t *testing.T) {
	chat := NormalizeExtra(map[string]any{}, FormatChatCompletions, 10000)
	if number, ok := asUint(chat["max_completion_tokens"]); !ok || number != 65536 {
		t.Fatalf("Chat 分档上限不符：%v", chat["max_completion_tokens"])
	}
	if chat["reasoning_effort"] != "medium" {
		t.Fatalf("Chat 默认思考不符：%v", chat["reasoning_effort"])
	}

	responses := NormalizeExtra(map[string]any{}, FormatResponses, 1000)
	if number, ok := asUint(responses["max_output_tokens"]); !ok || number != 16384 {
		t.Fatalf("Responses 分档上限不符：%v", responses["max_output_tokens"])
	}
	reasoning, _ := responses["reasoning"].(map[string]any)
	if reasoning["effort"] != "medium" || reasoning["summary"] != "auto" {
		t.Fatalf("Responses 默认 reasoning 不符：%v", responses["reasoning"])
	}

	anthropic := NormalizeExtra(map[string]any{}, FormatAnthropic, 30000)
	if number, ok := asUint(anthropic["max_tokens"]); !ok || number != 262144 {
		t.Fatalf("Anthropic 分档上限不符：%v", anthropic["max_tokens"])
	}
	thinking, _ := anthropic["thinking"].(map[string]any)
	budget, _ := asUint(thinking["budget_tokens"])
	if thinking["type"] != "enabled" || budget != 4096 {
		t.Fatalf("Anthropic 默认 thinking 不符：%v", anthropic["thinking"])
	}
}

func TestNormalizeExtraResponsesMovesCapAndReasoning(t *testing.T) {
	params := NormalizeExtra(map[string]any{
		"max_completion_tokens": 999,
		"reasoning_effort":      "low",
	}, FormatResponses, 1000)
	if number, ok := asUint(params["max_output_tokens"]); !ok || number != 999 {
		t.Fatalf("Responses 上限未改名：%v", params)
	}
	if _, present := params["max_completion_tokens"]; present {
		t.Fatalf("旧上限字段未移除：%v", params)
	}
	reasoning, _ := params["reasoning"].(map[string]any)
	if reasoning["effort"] != "low" || reasoning["summary"] != "auto" {
		t.Fatalf("Responses reasoning 未归一：%v", params["reasoning"])
	}
	if _, present := params["reasoning_effort"]; present {
		t.Fatalf("顶层 reasoning_effort 未移除：%v", params)
	}
}

func TestNormalizeExtraAnthropicExplicitThinkingPinsSampling(t *testing.T) {
	params := NormalizeExtra(map[string]any{
		"thinking":    map[string]any{"type": "enabled", "budget_tokens": float64(2048)},
		"temperature": 0.3,
		"top_p":       0.5,
	}, FormatAnthropic, 1000)
	if params["max_tokens"] == nil {
		t.Fatalf("Anthropic 输出上限缺失")
	}
	thinking, _ := params["thinking"].(map[string]any)
	budget, _ := asUint(thinking["budget_tokens"])
	if budget != 2048 {
		t.Fatalf("显式 thinking 被覆盖：%v", params["thinking"])
	}
	if params["temperature"] != float64(1) {
		t.Fatalf("temperature 未固定为 1：%v", params["temperature"])
	}
	if _, present := params["top_p"]; present {
		t.Fatalf("低 top_p 未剔除：%v", params["top_p"])
	}
}

func TestNormalizeExtraAnthropicDisablesThinking(t *testing.T) {
	params := NormalizeExtra(map[string]any{"reasoning_effort": "none"}, FormatAnthropic, 1000)
	if _, present := params["thinking"]; present {
		t.Fatalf("none 档不应开启思考：%v", params)
	}
	if params["temperature"] != 0.0 {
		// 用户没写 temperature 时保持未设置。
		if _, present := params["temperature"]; present {
			t.Fatalf("未开启思考时不应写入 temperature：%v", params["temperature"])
		}
	}
}

func TestRequestDefaultsExtractTypedCap(t *testing.T) {
	chat := RequestDefaults(map[string]any{"max_tokens": 777}, FormatChatCompletions, 1000)
	if chat.MaxTokens != nil {
		t.Fatalf("Chat 不应使用 typed 上限")
	}
	if number, ok := asUint(chat.AdditionalParams["max_completion_tokens"]); !ok || number != 777 {
		t.Fatalf("Chat 上限未落在扩展字段：%v", chat.AdditionalParams)
	}

	responses := RequestDefaults(map[string]any{"max_output_tokens": 2048}, FormatResponses, 1000)
	if responses.MaxTokens == nil || *responses.MaxTokens != 2048 {
		t.Fatalf("Responses typed 上限不符：%v", responses.MaxTokens)
	}
	if _, present := responses.AdditionalParams["max_output_tokens"]; present {
		t.Fatalf("typed 上限未从扩展字段移除：%v", responses.AdditionalParams)
	}

	anthropic := RequestDefaults(map[string]any{"max_tokens": 4096}, FormatAnthropic, 1000)
	if anthropic.MaxTokens == nil || *anthropic.MaxTokens != 4096 {
		t.Fatalf("Anthropic typed 上限不符：%v", anthropic.MaxTokens)
	}
}

func TestMergeParamsRuntimeWins(t *testing.T) {
	merged := MergeParams(
		map[string]any{"reasoning": map[string]any{"effort": "low", "summary": "auto"}, "custom": true},
		map[string]any{"reasoning": map[string]any{"effort": "high"}},
	)
	reasoning, _ := merged["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("运行时扩展未覆盖配置值：%v", merged)
	}
	if reasoning["summary"] != "auto" || merged["custom"] != true {
		t.Fatalf("深合并丢失字段：%v", merged)
	}
}

func TestDynamicOutputCapBoundaries(t *testing.T) {
	cases := map[int]uint64{
		0: 16384, 6000: 16384, 6001: 65536, 24000: 65536, 24001: 262144,
	}
	for input, want := range cases {
		if got := DynamicOutputCap(input); got != want {
			t.Fatalf("DynamicOutputCap(%d) = %d, want %d", input, got, want)
		}
	}
}

func TestNormalizeExtraDoesNotMutateInput(t *testing.T) {
	input := map[string]any{
		"max_tokens": 123,
		"reasoning":  map[string]any{"effort": "low"},
	}
	before := cloneJSON(input)
	NormalizeExtra(input, FormatResponses, 1000)
	if !reflect.DeepEqual(input, before) {
		t.Fatalf("NormalizeExtra 改写了入参：%v -> %v", before, input)
	}
}
