package llm

import (
	"encoding/json/v2"
	"fmt"
	"strings"
)

// DefaultReasoningEffort 是思考默认档：三协议默认 medium；用户显式给出的
// 思考字段优先。
const DefaultReasoningEffort = "medium"

// DynamicOutputCap 按输入字符数分档给出输出上限（token，ADR 0033）。
func DynamicOutputCap(inputChars int) uint64 {
	switch {
	case inputChars <= 6000:
		return 16384
	case inputChars <= 24000:
		return 65536
	default:
		return 262144
	}
}

// reservedExtraFields 是高级 JSON 不允许覆盖的核心契约字段。
var reservedExtraFields = []string{
	"model", "messages", "stream", "n", "tools", "tool_choice", "functions",
	"function_call", "response_format", "modalities", "audio", "store",
	"api_key", "authorization", "headers",
}

// ValidateExtra 校验高级 JSON：必须是对象、不得覆盖核心契约字段、序列化后
// 不超过 16KB（与 Rust providers.rs::validate_extra 同规则）。
func ValidateExtra(value any, format Format) error {
	object, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("翻译高级 JSON 必须是对象")
	}
	own := []string{}
	switch format {
	case FormatResponses:
		own = []string{"input", "instructions"}
	case FormatAnthropic:
		own = []string{"system"}
	}
	for key := range object {
		lower := strings.ToLower(key)
		for _, reserved := range reservedExtraFields {
			if lower == reserved {
				return fmt.Errorf("高级 JSON 不能覆盖模型、消息、系统提示、输出格式、流式、工具或凭据字段")
			}
		}
		for _, field := range own {
			if lower == field {
				return fmt.Errorf("高级 JSON 不能覆盖模型、消息、系统提示、输出格式、流式、工具或凭据字段")
			}
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("翻译高级 JSON 无法序列化")
	}
	if len(encoded) > 16384 {
		return fmt.Errorf("翻译高级 JSON 不能超过 16KB")
	}
	return nil
}

// NormalizeExtra 按协议归一化高级 JSON（ADR 0032 / 0033）：把 Chat 习惯的
// 上限/思考字段改名或搬进目标协议形状，并补输出上限分档与默认思考。
// 用户显式给出的同义字段永远优先，这里只补缺。返回新 map，不修改入参。
func NormalizeExtra(extra map[string]any, format Format, inputChars int) map[string]any {
	body := make(map[string]any, len(extra)+4)
	for key, value := range extra {
		body[key] = cloneJSON(value)
	}
	cap := DynamicOutputCap(inputChars)
	switch format {
	case FormatChatCompletions:
		if max, ok := takeValue(body, "max_tokens"); ok {
			if _, present := body["max_completion_tokens"]; !present {
				body["max_completion_tokens"] = max
			}
		} else if max, ok := takeValue(body, "max_output_tokens"); ok {
			if _, present := body["max_completion_tokens"]; !present {
				body["max_completion_tokens"] = max
			}
		}
		if _, present := body["max_completion_tokens"]; !present {
			body["max_completion_tokens"] = float64(cap)
		}
		if _, present := body["reasoning_effort"]; !present {
			if _, hasThinking := body["thinking"]; !hasThinking {
				if _, hasReasoning := body["reasoning"]; !hasReasoning {
					body["reasoning_effort"] = DefaultReasoningEffort
				}
			}
		}
	case FormatResponses:
		delete(body, "stream_options")
		if max, ok := takeValue(body, "max_completion_tokens"); ok {
			if _, present := body["max_output_tokens"]; !present {
				body["max_output_tokens"] = max
			}
		} else if max, ok := takeValue(body, "max_tokens"); ok {
			if _, present := body["max_output_tokens"]; !present {
				body["max_output_tokens"] = max
			}
		}
		if _, present := body["max_output_tokens"]; !present {
			body["max_output_tokens"] = float64(cap)
		}
		effort, hasEffort := body["reasoning_effort"]
		if !hasEffort {
			effort = DefaultReasoningEffort
		}
		delete(body, "reasoning_effort")
		if reasoning, ok := body["reasoning"].(map[string]any); ok {
			if _, present := reasoning["effort"]; !present {
				reasoning["effort"] = effort
			}
			if level, ok := reasoning["effort"].(string); ok && level != "none" {
				if _, present := reasoning["summary"]; !present {
					reasoning["summary"] = "auto"
				}
			}
			break
		}
		if _, present := body["reasoning"]; present {
			// 非对象形态交给服务判定，不擅自改写。
			break
		}
		reasoning := map[string]any{}
		if level, ok := effort.(string); ok && level != "none" {
			reasoning["summary"] = "auto"
		}
		reasoning["effort"] = effort
		body["reasoning"] = reasoning
	case FormatAnthropic:
		delete(body, "stream_options")
		if max, ok := takeValue(body, "max_completion_tokens"); ok {
			if _, present := body["max_tokens"]; !present {
				body["max_tokens"] = max
			}
		} else if max, ok := takeValue(body, "max_output_tokens"); ok {
			if _, present := body["max_tokens"]; !present {
				body["max_tokens"] = max
			}
		}
		if _, present := body["max_tokens"]; !present {
			body["max_tokens"] = float64(cap)
		}
		reasoning, hasReasoning := body["reasoning"]
		if hasReasoning {
			delete(body, "reasoning")
		}
		effort, hasEffort := body["reasoning_effort"]
		if hasEffort {
			delete(body, "reasoning_effort")
		} else if hasReasoning {
			if object, ok := reasoning.(map[string]any); ok {
				effort = object["effort"]
				hasEffort = effort != nil
			}
		}
		if _, present := body["thinking"]; present {
			pinAnthropicSampling(body)
			break
		}
		level, _ := effort.(string)
		if !hasEffort || level == "" {
			level = DefaultReasoningEffort
		}
		if level == "none" || level == "disabled" || level == "minimal" {
			break
		}
		maxTokens, ok := asUint(body["max_tokens"])
		if !ok || maxTokens == 0 {
			maxTokens = cap
		}
		if maxTokens <= 1024 {
			break
		}
		budget := uint64(8192)
		switch level {
		case "low":
			budget = 2048
		case "medium":
			budget = 4096
		}
		if limit := maxTokens - 1024; budget > limit {
			budget = limit
		}
		if budget < 1024 {
			budget = 1024
		}
		body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": float64(budget)}
		pinAnthropicSampling(body)
	}
	return body
}

// Defaults 是一次请求的协议侧补丁：typed 输出上限 + 其余扩展字段。
type Defaults struct {
	// MaxTokens 走编码器的 typed 上限（Responses max_output_tokens /
	// Anthropic max_tokens）。Chat 的上限留在 AdditionalParams 里
	//（max_completion_tokens），与该协议的既有行为一致。
	MaxTokens *uint64
	// AdditionalParams 是已归一化的扩展字段。
	AdditionalParams map[string]any
}

// RequestDefaults 把高级 JSON 归一化为一次请求的协议侧补丁。
//
// 优先级：内置默认 < 高级 JSON 显式字段；inputChars 只影响内置默认分档。
func RequestDefaults(extra map[string]any, format Format, inputChars int) Defaults {
	params := NormalizeExtra(extra, format, inputChars)
	var maxTokens *uint64
	switch format {
	case FormatResponses:
		maxTokens = takeOutputCap(params, "max_output_tokens")
	case FormatAnthropic:
		maxTokens = takeOutputCap(params, "max_tokens")
	}
	return Defaults{MaxTokens: maxTokens, AdditionalParams: params}
}

// MergeParams 把运行时扩展字段覆盖到配置默认值之上（逐字段，runtime 优先）。
func MergeParams(config, runtime map[string]any) map[string]any {
	merged := make(map[string]any, len(config)+len(runtime))
	deepMerge(merged, config)
	deepMerge(merged, runtime)
	return merged
}

// takeOutputCap 从扩展字段里取走 typed 输出上限；非数字形状留给服务判定。
func takeOutputCap(body map[string]any, key string) *uint64 {
	number, ok := asUint(body[key])
	if !ok {
		return nil
	}
	delete(body, key)
	return &number
}

func takeValue(body map[string]any, key string) (any, bool) {
	value, present := body[key]
	if !present {
		return nil, false
	}
	delete(body, key)
	return value, true
}

func asUint(value any) (uint64, bool) {
	switch typed := value.(type) {
	case float64:
		if typed < 0 {
			return 0, false
		}
		return uint64(typed), true
	case int:
		if typed < 0 {
			return 0, false
		}
		return uint64(typed), true
	case int64:
		if typed < 0 {
			return 0, false
		}
		return uint64(typed), true
	case uint64:
		return typed, true
	default:
		return 0, false
	}
}

// pinAnthropicSampling 落实 Anthropic 开启思考后的采样硬约束：temperature
// 只能是 1，top_p 必须 ≥0.95 或不传（ADR 0032）。
func pinAnthropicSampling(body map[string]any) {
	if _, present := body["temperature"]; present {
		body["temperature"] = float64(1)
	}
	if topP, present := body["top_p"]; present {
		number, ok := asFloat(topP)
		if !ok || number < 0.95 {
			delete(body, "top_p")
		}
	}
}
