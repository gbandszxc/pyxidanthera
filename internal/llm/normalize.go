package llm

import (
	"encoding/json/v2"
	"fmt"
	"slices"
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
		if slices.Contains(reservedExtraFields, lower) || slices.Contains(own, lower) {
			return fmt.Errorf("高级 JSON 不能覆盖模型、消息、系统提示、输出格式、流式、工具或凭据字段")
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
	deepMerge(body, extra)
	cap := DynamicOutputCap(inputChars)
	switch format {
	case FormatChatCompletions:
		normalizeCap(body, "max_completion_tokens", cap)
		_, effort := body["reasoning_effort"]
		_, thinking := body["thinking"]
		_, reasoning := body["reasoning"]
		if !effort && !thinking && !reasoning {
			body["reasoning_effort"] = DefaultReasoningEffort
		}
	case FormatResponses:
		delete(body, "stream_options")
		normalizeCap(body, "max_output_tokens", cap)
		effort, provided := body["reasoning_effort"]
		delete(body, "reasoning_effort")
		if !provided {
			effort = DefaultReasoningEffort
		}
		value, present := body["reasoning"]
		reasoning, ok := value.(map[string]any)
		if present && !ok {
			// 非对象形态交给服务判定，不擅自改写。
			break
		}
		if reasoning == nil {
			reasoning = map[string]any{}
			body["reasoning"] = reasoning
		}
		if _, present := reasoning["effort"]; !present {
			reasoning["effort"] = effort
		}
		if level, ok := reasoning["effort"].(string); ok && level != "none" {
			if _, present := reasoning["summary"]; !present {
				reasoning["summary"] = "auto"
			}
		}
	case FormatAnthropic:
		delete(body, "stream_options")
		normalizeCap(body, "max_tokens", cap)
		effort, provided := body["reasoning_effort"]
		if !provided {
			effort = asObject(body["reasoning"])["effort"]
		}
		delete(body, "reasoning")
		delete(body, "reasoning_effort")
		if _, present := body["thinking"]; !present {
			maxTokens, ok := asUint(body["max_tokens"])
			if !ok || maxTokens == 0 {
				maxTokens = cap
			}
			level, _ := effort.(string)
			thinking, enabled := anthropicThinking(maxTokens, &Reasoning{Effort: level})
			if !enabled {
				break
			}
			body["thinking"] = thinking
		}
		pinAnthropicSampling(body)
	}
	return body
}

// 目标字段优先，剩余别名按历史优先级选第一个。不论命中哪一个都要清除其他别名。
var outputCapKeys = [...]string{"max_completion_tokens", "max_tokens", "max_output_tokens"}

func normalizeCap(body map[string]any, key string, fallback uint64) {
	value, found := body[key]
	for _, alias := range outputCapKeys {
		if !found {
			value, found = body[alias]
		}
		delete(body, alias)
	}
	if !found {
		value = float64(fallback)
	}
	body[key] = value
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
