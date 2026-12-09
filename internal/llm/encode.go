package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
)

// encodeRequestBody 构造某一协议的请求体。stream 固定由调用入口决定，
// 协议核心字段（model、messages/system/input/instructions、stream、store）
// 由编码器写入，AdditionalParams 在 typed 字段之后逐字段深合并（用户值
// 优先），随后再写回这些保留字段。
func encodeRequestBody(format Format, defaultModel string, req Request, stream bool) ([]byte, error) {
	model := req.Model
	if model == "" {
		model = defaultModel
	}
	if model == "" {
		return nil, protocolError("模型 ID 未设置")
	}
	body := make(map[string]any, len(req.AdditionalParams)+12)
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	switch format {
	case FormatChatCompletions:
		if len(req.Tools) > 0 {
			body["tools"] = chatTools(req.Tools)
		}
		if req.ToolChoice != nil && len(req.Tools) > 0 {
			body["tool_choice"] = chatToolChoice(req.ToolChoice)
		}
		if req.MaxTokens != nil {
			body[chatCapField(model)] = *req.MaxTokens
		}
		if req.Reasoning != nil {
			body["reasoning_effort"] = effortOr(req.Reasoning.Effort)
		}
	case FormatResponses:
		if len(req.Tools) > 0 {
			body["tools"] = responsesTools(req.Tools)
		}
		if req.ToolChoice != nil && len(req.Tools) > 0 {
			body["tool_choice"] = responsesToolChoice(req.ToolChoice)
		}
		if req.MaxTokens != nil {
			body["max_output_tokens"] = *req.MaxTokens
		}
		if req.Reasoning != nil {
			effort := effortOr(req.Reasoning.Effort)
			reasoning := map[string]any{"effort": effort}
			switch {
			case req.Reasoning.Summary == nil && effort != "none":
				reasoning["summary"] = "auto"
			case req.Reasoning.Summary != nil && *req.Reasoning.Summary:
				reasoning["summary"] = "auto"
			}
			body["reasoning"] = reasoning
		}
	case FormatAnthropic:
		if len(req.Tools) > 0 {
			body["tools"] = anthropicTools(req.Tools)
		}
		if req.ToolChoice != nil && len(req.Tools) > 0 {
			body["tool_choice"] = anthropicToolChoice(req.ToolChoice)
		}
		if req.MaxTokens != nil {
			body["max_tokens"] = *req.MaxTokens
		}
	default:
		return nil, protocolError("翻译接口协议无效，请在设置中选择")
	}

	if len(req.AdditionalParams) > 0 {
		deepMerge(body, req.AdditionalParams)
	}

	// 保留字段：编码器最后写入，用户扩展 JSON 不能覆盖。
	body["model"] = model
	body["stream"] = stream
	switch format {
	case FormatChatCompletions:
		body["messages"] = chatMessages(model, req)
		if req.Store != nil {
			body["store"] = *req.Store
		} else {
			delete(body, "store")
		}
	case FormatResponses:
		delete(body, "store")
		if req.Store != nil {
			body["store"] = *req.Store
		}
		instructions := responsesInstructions(req)
		if instructions != "" {
			body["instructions"] = instructions
		} else {
			delete(body, "instructions")
		}
		storeFalse := req.Store != nil && !*req.Store
		input := responsesInput(req, storeFalse)
		if input == nil {
			return nil, protocolError("Responses 请求缺少非系统消息")
		}
		body["input"] = input
	case FormatAnthropic:
		delete(body, "store")
		system := anthropicSystem(req)
		if system != "" {
			body["system"] = system
		} else {
			delete(body, "system")
		}
		messages, err := anthropicMessages(req)
		if err != nil {
			return nil, protocolError(err.Error())
		}
		body["messages"] = messages
	}

	// Responses：按 Rig 的条件请求 reasoning 密文（store:false 或请求带
	// reasoning 时）；用户 include 数组去重追加，不覆盖用户值。
	if format == FormatResponses {
		if _, present := body["reasoning"]; present {
			includeCiphertext(body)
		} else if flag, ok := body["store"].(bool); ok && !flag {
			includeCiphertext(body)
		}
	}

	// 协议收尾：流式开关与思考参数。
	if !stream {
		delete(body, "stream_options")
	} else if format == FormatChatCompletions {
		if existing, present := body["stream_options"]; !present {
			body["stream_options"] = map[string]any{"include_usage": true}
		} else if object, ok := existing.(map[string]any); ok {
			if _, present := object["include_usage"]; !present {
				object["include_usage"] = true
			}
		}
	} else {
		delete(body, "stream_options")
	}
	// typed 输出上限是调用方显式给定的本次运行值：配置默认值归一化后仍可能
	// 留在扩展字段里，这里以 typed 值重新覆盖，语义与 Rust 运行层的
	// max_tokens 覆盖一致。
	if req.MaxTokens != nil {
		switch format {
		case FormatChatCompletions:
			body[chatCapField(model)] = *req.MaxTokens
		case FormatResponses:
			body["max_output_tokens"] = *req.MaxTokens
		case FormatAnthropic:
			body["max_tokens"] = *req.MaxTokens
		}
	}
	if format == FormatAnthropic {
		if err := finishAnthropic(body, req); err != nil {
			return nil, err
		}
	}

	data, err := json.Marshal(body)
	if err != nil {
		return nil, protocolError("模型请求体无法序列化")
	}
	return data, nil
}

// finishAnthropic 补齐/校验 Anthropic 的思考参数与 max_tokens 必填约束。
func finishAnthropic(body map[string]any, req Request) error {
	maxTokens, ok := asUint(body["max_tokens"])
	if !ok || maxTokens == 0 {
		return protocolError("Anthropic 请求必须设置 max_tokens")
	}
	if _, present := body["thinking"]; !present && req.Reasoning != nil {
		if thinking, ok := anthropicThinking(maxTokens, req.Reasoning); ok {
			body["thinking"] = thinking
		}
	}
	if _, present := body["thinking"]; present {
		pinAnthropicSampling(body)
	}
	return nil
}

func anthropicThinking(maxTokens uint64, reasoning *Reasoning) (map[string]any, bool) {
	level := effortOr(reasoning.Effort)
	switch level {
	case "none", "disabled", "minimal":
		return nil, false
	}
	if maxTokens <= 1024 {
		return nil, false
	}
	budget := uint64(reasoning.BudgetTokens)
	if budget == 0 {
		switch level {
		case "low":
			budget = 2048
		case "medium":
			budget = 4096
		default:
			budget = 8192
		}
	}
	if limit := maxTokens - 1024; budget > limit {
		budget = limit
	}
	if budget < 1024 {
		budget = 1024
	}
	return map[string]any{"type": "enabled", "budget_tokens": budget}, true
}

func effortOr(effort string) string {
	if strings.TrimSpace(effort) == "" {
		return DefaultReasoningEffort
	}
	return effort
}

func protocolError(message string) *Error {
	return &Error{Kind: ErrorProtocol, Message: message, Class: FailurePermanent}
}

// ---------------------------------------------------------------------------
// Chat Completions
// ---------------------------------------------------------------------------

func chatTools(tools []Tool) []any {
	result := make([]any, 0, len(tools))
	for _, tool := range tools {
		result = append(result, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        tool.Name,
				"description": tool.Description,
				"parameters":  schemaOrEmpty(tool.Parameters),
			},
		})
	}
	return result
}

func chatToolChoice(choice *ToolChoice) any {
	switch choice.Mode {
	case ToolChoiceFunction:
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": choice.Name},
		}
	default:
		return string(choice.Mode)
	}
}

func chatMessages(model string, req Request) []any {
	requiresReasoning := strings.HasPrefix(model, "commandcode/reflection/")
	reasoningField := req.ReasoningField
	if requiresReasoning && reasoningField == "" {
		reasoningField = "reasoning_content"
	}
	messages := make([]any, 0, len(req.Messages)+1)
	if req.System != "" {
		messages = append(messages, map[string]any{"role": "system", "content": req.System})
	}
	for _, message := range req.Messages {
		switch message.Role {
		case RoleSystem:
			if message.Text != "" {
				messages = append(messages, map[string]any{"role": "system", "content": message.Text})
			}
		case RoleUser:
			if message.Text != "" {
				messages = append(messages, map[string]any{"role": "user", "content": message.Text})
			}
		case RoleAssistant:
			wire := map[string]any{"role": "assistant"}
			if message.Text != "" {
				wire["content"] = message.Text
			}
			if reasoningField != "" && (requiresReasoning || message.Reasoning != "") {
				wire[reasoningField] = message.Reasoning
			}
			if len(message.ToolCalls) > 0 {
				calls := make([]any, 0, len(message.ToolCalls))
				for _, call := range message.ToolCalls {
					calls = append(calls, map[string]any{
						"id":   call.ID,
						"type": "function",
						"function": map[string]any{
							"name":      call.Name,
							"arguments": call.Arguments,
						},
					})
				}
				wire["tool_calls"] = calls
			}
			if message.Text == "" && len(message.ToolCalls) == 0 {
				continue
			}
			messages = append(messages, wire)
		case RoleTool:
			// Rig 的 tool 消息只有 role / tool_call_id / content
			//（openai/wire/chat.rs:151），多下发 name 会被严格校验的网关 400。
			messages = append(messages, map[string]any{
				"role":         "tool",
				"tool_call_id": message.ToolCallID,
				"content":      message.Text,
			})
		}
	}
	return messages
}

// ---------------------------------------------------------------------------
// Responses
// ---------------------------------------------------------------------------

func responsesTools(tools []Tool) []any {
	result := make([]any, 0, len(tools))
	for _, tool := range tools {
		result = append(result, map[string]any{
			"type":        "function",
			"name":        tool.Name,
			"description": tool.Description,
			"parameters":  schemaOrEmpty(tool.Parameters),
		})
	}
	return result
}

func responsesToolChoice(choice *ToolChoice) any {
	switch choice.Mode {
	case ToolChoiceFunction:
		return map[string]any{"type": "function", "name": choice.Name}
	default:
		return string(choice.Mode)
	}
}

func responsesInstructions(req Request) string {
	parts := make([]string, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.System) != "" {
		parts = append(parts, req.System)
	}
	for _, message := range req.Messages {
		if message.Role == RoleSystem && strings.TrimSpace(message.Text) != "" {
			parts = append(parts, message.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// responsesInput 编码 input：只有一条用户文本且没有工具时用字符串（与
// Rust 翻译路径一致），其余情况用 input items 数组。
//
// assistant 消息的 ProviderItems 按 provider 项语义回放（Rig Responses
// input 的等价实现）：reasoning 项原样放在对应 function_call 之前；stateless
// （store=false）且无 encrypted_content 的 reasoning 项跳过，且紧随其后、
// 没有文本隔开的调用项不再沿用 provider item 的 id。
func responsesInput(req Request, storeFalse bool) any {
	if len(req.Messages) == 1 && req.Messages[0].Role == RoleUser && len(req.Tools) == 0 {
		if req.Messages[0].Text == "" {
			return nil
		}
		return req.Messages[0].Text
	}
	items := make([]any, 0, len(req.Messages))
	for _, message := range req.Messages {
		switch message.Role {
		case RoleUser:
			if message.Text == "" {
				continue
			}
			items = append(items, map[string]any{
				"type": "message",
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": message.Text},
				},
			})
		case RoleAssistant:
			callItems := make(map[string]jsontext.Value)
			skippedReasoning := false
			for _, raw := range message.ProviderItems {
				item := rawObject(raw)
				if item == nil {
					continue
				}
				switch kind, _ := stringAt(item, "type"); kind {
				case "reasoning":
					if id, _ := stringAt(item, "id"); id == "" {
						// 没有 id 的 reasoning 项无法配对，Rig 同样跳过。
						continue
					}
					if storeFalse && !hasCiphertext(item) {
						skippedReasoning = true
						continue
					}
					items = append(items, raw)
				case "function_call", "custom_tool_call":
					if callID, ok := stringAt(item, "call_id"); ok && callID != "" {
						callItems[callID] = raw
					}
				}
			}
			if message.Text != "" {
				items = append(items, map[string]any{
					"type":   "message",
					"role":   "assistant",
					"status": "completed",
					"content": []any{
						map[string]any{"type": "output_text", "text": message.Text, "annotations": []any{}},
					},
				})
			}
			dropCallItems := skippedReasoning && message.Text == ""
			for _, call := range message.ToolCalls {
				if raw, present := callItems[call.ID]; present && !dropCallItems {
					items = append(items, raw)
					continue
				}
				items = append(items, map[string]any{
					"type":      "function_call",
					"call_id":   call.ID,
					"name":      call.Name,
					"arguments": call.Arguments,
				})
			}
		case RoleTool:
			items = append(items, map[string]any{
				"type":    "function_call_output",
				"call_id": message.ToolCallID,
				"output":  message.Text,
				"status":  "completed",
			})
		case RoleSystem:
			// 已提升到 instructions。
		}
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

// ---------------------------------------------------------------------------
// Anthropic Messages
// ---------------------------------------------------------------------------

func anthropicTools(tools []Tool) []any {
	result := make([]any, 0, len(tools))
	for _, tool := range tools {
		result = append(result, map[string]any{
			"name":         tool.Name,
			"description":  tool.Description,
			"input_schema": schemaOrEmpty(tool.Parameters),
		})
	}
	return result
}

func anthropicToolChoice(choice *ToolChoice) any {
	switch choice.Mode {
	case ToolChoiceAuto:
		return map[string]any{"type": "auto"}
	case ToolChoiceNone:
		return map[string]any{"type": "none"}
	case ToolChoiceRequired:
		return map[string]any{"type": "any"}
	case ToolChoiceFunction:
		return map[string]any{"type": "tool", "name": choice.Name}
	default:
		return map[string]any{"type": "auto"}
	}
}

func anthropicSystem(req Request) string {
	parts := make([]string, 0, len(req.Messages)+1)
	if req.System != "" {
		parts = append(parts, req.System)
	}
	for _, message := range req.Messages {
		if message.Role == RoleSystem && message.Text != "" {
			parts = append(parts, message.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

type anthropicTurn struct {
	role   string
	blocks []any
}

// anthropicMessages 把协议无关消息映射为 Anthropic 消息；相邻同角色消息
// （并行工具结果、文本+工具结果）合并成一条，避免部分网关拒绝连续同角色。
func anthropicMessages(req Request) ([]any, error) {
	turns := make([]anthropicTurn, 0, len(req.Messages))
	appendBlocks := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		if last := len(turns) - 1; last >= 0 && turns[last].role == role {
			turns[last].blocks = append(turns[last].blocks, blocks...)
			return
		}
		turns = append(turns, anthropicTurn{role: role, blocks: blocks})
	}
	for _, message := range req.Messages {
		switch message.Role {
		case RoleUser:
			if message.Text == "" {
				continue
			}
			appendBlocks("user", []any{map[string]any{"type": "text", "text": message.Text}})
		case RoleAssistant:
			if len(message.ProviderItems) > 0 {
				// provider 原生块原样按序回放（Rig 的 Replay::Item：带签名
				// thinking / redacted_thinking / text / tool_use 逐块一致），
				// 不再由 Reasoning / Text / ToolCalls 重建，避免重复。
				blocks := make([]any, 0, len(message.ProviderItems))
				for _, raw := range message.ProviderItems {
					if item := rawObject(raw); item != nil {
						blocks = append(blocks, item)
					}
				}
				appendBlocks("assistant", blocks)
				continue
			}
			blocks := make([]any, 0, len(message.ToolCalls)+2)
			if message.Reasoning != "" {
				if message.Signature != "" {
					// 同 provider 的带签名 thinking 块原样回放（Rig
					// current_provider_items_replay_verbatim）。
					blocks = append(blocks, map[string]any{
						"type":      "thinking",
						"thinking":  message.Reasoning,
						"signature": message.Signature,
					})
				} else {
					// 无签名 thinking 不保留 provider item；按 Rig 的
					// Rebuild 语义以普通 text 块回放（pi 的规则）。
					blocks = append(blocks, map[string]any{"type": "text", "text": message.Reasoning})
				}
			}
			if message.Text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": message.Text})
			}
			for _, call := range message.ToolCalls {
				input, err := decodeArguments(call.Arguments)
				if err != nil {
					return nil, err
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    call.ID,
					"name":  call.Name,
					"input": input,
				})
			}
			appendBlocks("assistant", blocks)
		case RoleTool:
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": message.ToolCallID,
				"content":     []any{map[string]any{"type": "text", "text": message.Text}},
			}
			if message.ToolError {
				block["is_error"] = true
			}
			appendBlocks("user", []any{block})
		case RoleSystem:
			// 已提升到顶层 system。
		}
	}
	result := make([]any, 0, len(turns))
	for _, turn := range turns {
		var content any
		if turn.role == "user" && len(turn.blocks) == 1 {
			if text, ok := turn.blocks[0].(map[string]any); ok {
				if kind, _ := text["type"].(string); kind == "text" {
					content = text["text"]
				}
			}
		}
		if content == nil {
			content = turn.blocks
		}
		result = append(result, map[string]any{"role": turn.role, "content": content})
	}
	return result, nil
}

// decodeArguments 把模型给出的 JSON 文本解析为 Anthropic tool_use.input 所需
// 的对象；空字符串按空对象处理。
func decodeArguments(arguments string) (any, error) {
	if strings.TrimSpace(arguments) == "" {
		return map[string]any{}, nil
	}
	var value any
	if err := json.Unmarshal([]byte(arguments), &value); err != nil {
		return nil, fmt.Errorf("工具调用参数不是合法 JSON")
	}
	return value, nil
}

func schemaOrEmpty(schema map[string]any) any {
	if schema == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return schema
}
