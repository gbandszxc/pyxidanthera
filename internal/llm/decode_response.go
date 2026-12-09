package llm

import (
	"encoding/json/v2"
	"strings"
)

// decodeResponse 解码非流式响应体。
func decodeResponse(format Format, data []byte, key string) (*Response, error) {
	root := asObject(parseJSONValue(data))
	if root == nil {
		return nil, protocolFailure("模型响应不是合法 JSON")
	}
	switch format {
	case FormatChatCompletions:
		return decodeChatResponse(root, key)
	case FormatResponses:
		return decodeResponsesResponse(root, key)
	case FormatAnthropic:
		return decodeAnthropicResponse(root, key)
	default:
		return nil, protocolError("翻译接口协议无效，请在设置中选择")
	}
}

func protocolFailure(message string) *Error {
	return &Error{Kind: ErrorProtocol, Message: message, Class: FailureUnknownOutcome}
}

func decodeChatResponse(root map[string]any, key string) (*Response, error) {
	if errValue, present := root["error"]; present && errValue != nil {
		return nil, streamError(errValue, key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	}
	choices := arrayAt(root, "choices")
	if len(choices) == 0 {
		return nil, protocolFailure("模型响应缺少 choices")
	}
	choice := asObject(choices[0])
	if choice == nil {
		return nil, protocolFailure("模型响应缺少 choices")
	}
	result := &Response{StopReason: StopEnd}
	if message := objectAt(choice, "message"); message != nil {
		result.Text = chatContentText(message["content"])
		if text, ok := stringAt(message, "reasoning_content"); ok && text != "" {
			result.Reasoning = text
		} else if text, ok := stringAt(message, "reasoning"); ok && text != "" {
			result.Reasoning = text
		}
		for _, rawCall := range arrayAt(message, "tool_calls") {
			call := asObject(rawCall)
			if call == nil {
				continue
			}
			wire := objectAt(call, "function")
			if wire == nil {
				continue
			}
			id, _ := stringAt(call, "id")
			name, _ := stringAt(wire, "name")
			arguments, _ := stringAt(wire, "arguments")
			result.ToolCalls = append(result.ToolCalls, ToolCall{ID: id, Name: name, Arguments: arguments})
		}
	}
	if reason, ok := stringAt(choice, "finish_reason"); ok {
		result.StopReason = chatStopReason(reason)
	}
	if usage := objectAt(root, "usage"); usage != nil {
		prompt, okPrompt := looseUint(usage["prompt_tokens"])
		completion, okCompletion := looseUint(usage["completion_tokens"])
		if okPrompt && okCompletion {
			value := Usage{Input: prompt, Output: completion}.WithTotal()
			result.Usage = &value
		}
	}
	return result, nil
}

// chatContentText 提取 Chat assistant content：字符串或内容分片数组。
func chatContentText(content any) string {
	switch typed := content.(type) {
	case string:
		return typed
	case []any:
		var builder strings.Builder
		for _, rawPart := range typed {
			part := asObject(rawPart)
			if part == nil {
				continue
			}
			kind, _ := stringAt(part, "type")
			switch kind {
			case "text", "":
				if text, ok := stringAt(part, "text"); ok {
					builder.WriteString(text)
				}
			case "refusal":
				if text, ok := stringAt(part, "refusal"); ok {
					builder.WriteString(text)
				}
			}
		}
		return builder.String()
	default:
		return ""
	}
}

func decodeResponsesResponse(root map[string]any, key string) (*Response, error) {
	if errValue, present := root["error"]; present && errValue != nil {
		if _, hasOutput := root["output"]; !hasOutput {
			if _, hasStatus := root["status"]; !hasStatus {
				return nil, streamError(errValue, key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
			}
		}
	}
	result := &Response{StopReason: StopEnd}
	sawCall := false
	for _, rawItem := range arrayAt(root, "output") {
		item := asObject(rawItem)
		if item == nil {
			continue
		}
		if raw := rawJSON(item); raw != nil {
			result.OutputItems = append(result.OutputItems, raw)
		}
		kind, _ := stringAt(item, "type")
		switch kind {
		case "message":
			result.Text += responsesItemText(item)
		case "function_call":
			id, _ := stringAt(item, "call_id")
			if id == "" {
				id, _ = stringAt(item, "id")
			}
			name, _ := stringAt(item, "name")
			arguments, _ := stringAt(item, "arguments")
			result.ToolCalls = append(result.ToolCalls, ToolCall{ID: id, Name: name, Arguments: arguments})
			sawCall = true
		case "reasoning":
			for _, rawSummary := range arrayAt(item, "summary") {
				summary := asObject(rawSummary)
				if summary == nil {
					continue
				}
				if text, ok := stringAt(summary, "text"); ok {
					result.Reasoning += text
				}
			}
			if text, ok := stringAt(item, "encrypted_content"); ok {
				_ = text
			}
		}
	}
	status, _ := stringAt(root, "status")
	switch status {
	case "failed":
		return nil, streamError(root["error"], key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	case "cancelled":
		return nil, streamError(root["error"], key, "模型请求被取消")
	case "incomplete":
		reason := incompleteReason(root)
		if reason == "max_output_tokens" {
			result.StopReason = StopLength
		} else {
			result.StopReason = StopOther
		}
	default:
		if sawCall {
			result.StopReason = StopToolUse
		}
	}
	if usage := objectAt(root, "usage"); usage != nil {
		input, okInput := looseUint(usage["input_tokens"])
		output, okOutput := looseUint(usage["output_tokens"])
		if okInput && okOutput {
			value := Usage{Input: input, Output: output}.WithTotal()
			result.Usage = &value
		}
	}
	return result, nil
}

// responsesItemText 提取 Responses message item 的正文。
func responsesItemText(item map[string]any) string {
	var builder strings.Builder
	for _, rawPart := range arrayAt(item, "content") {
		part := asObject(rawPart)
		if part == nil {
			continue
		}
		kind, _ := stringAt(part, "type")
		switch kind {
		case "output_text", "text", "input_text":
			if text, ok := stringAt(part, "text"); ok {
				builder.WriteString(text)
			}
		case "refusal":
			if text, ok := stringAt(part, "refusal"); ok {
				builder.WriteString(text)
			}
		}
	}
	return builder.String()
}

func decodeAnthropicResponse(root map[string]any, key string) (*Response, error) {
	if kind, _ := stringAt(root, "type"); kind == "error" {
		node := root["error"]
		if node == nil {
			node = root
		}
		return nil, streamError(node, key, "模型请求失败，请检查模型 ID 与高级 JSON 后重试")
	}
	result := &Response{StopReason: StopEnd}
	for _, rawBlock := range arrayAt(root, "content") {
		block := asObject(rawBlock)
		if block == nil {
			continue
		}
		if raw := rawJSON(block); raw != nil {
			result.OutputItems = append(result.OutputItems, raw)
		}
		kind, _ := stringAt(block, "type")
		switch kind {
		case "text":
			text, _ := stringAt(block, "text")
			result.Text += text
		case "thinking":
			thinking, _ := stringAt(block, "thinking")
			result.Reasoning += thinking
		case "tool_use":
			id, _ := stringAt(block, "id")
			name, _ := stringAt(block, "name")
			arguments := "{}"
			if input := block["input"]; input != nil {
				if data, err := json.Marshal(input); err == nil {
					arguments = string(data)
				}
			}
			result.ToolCalls = append(result.ToolCalls, ToolCall{ID: id, Name: name, Arguments: arguments})
		}
	}
	if reason, ok := stringAt(root, "stop_reason"); ok {
		result.StopReason = anthropicStopReason(reason)
	}
	if usage := objectAt(root, "usage"); usage != nil {
		_, hasInput := usage["input_tokens"]
		_, hasCacheCreation := usage["cache_creation_input_tokens"]
		_, hasCacheRead := usage["cache_read_input_tokens"]
		_, hasOutput := usage["output_tokens"]
		if hasInput || hasCacheCreation || hasCacheRead || hasOutput {
			inputTokens, _ := looseUint(usage["input_tokens"])
			cacheCreation, _ := looseUint(usage["cache_creation_input_tokens"])
			cacheRead, _ := looseUint(usage["cache_read_input_tokens"])
			output, _ := looseUint(usage["output_tokens"])
			value := Usage{Input: inputTokens + cacheCreation + cacheRead, Output: output}.WithTotal()
			result.Usage = &value
		}
	}
	return result, nil
}
