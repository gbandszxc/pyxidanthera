package llm

import (
	"math"
	"strconv"
	"strings"
)

// deepMerge 把 upper 逐字段合并到 lower：对象递归合并，其它值整体替换。
// 与 Rig 的 additional_params 合并语义一致（用户值覆盖应用默认值）。
func deepMerge(lower, upper map[string]any) {
	for key, value := range upper {
		if lowerObject, ok := lower[key].(map[string]any); ok {
			if upperObject, ok := value.(map[string]any); ok {
				deepMerge(lowerObject, upperObject)
				continue
			}
		}
		lower[key] = cloneJSON(value)
	}
}

// cloneJSON 深拷贝 JSON 值，保证编码器不会改写调用方共享的 AdditionalParams
// （一个客户端会被多个 goroutine 同时使用）。
func cloneJSON(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		clone := make(map[string]any, len(typed))
		for key, item := range typed {
			clone[key] = cloneJSON(item)
		}
		return clone
	case []any:
		clone := make([]any, len(typed))
		for index, item := range typed {
			clone[index] = cloneJSON(item)
		}
		return clone
	default:
		return value
	}
}

func asObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func asArray(value any) []any {
	array, _ := value.([]any)
	return array
}

func asString(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func asFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	default:
		return 0, false
	}
}

func objectAt(object map[string]any, key string) map[string]any {
	if object == nil {
		return nil
	}
	return asObject(object[key])
}

func arrayAt(object map[string]any, key string) []any {
	if object == nil {
		return nil
	}
	return asArray(object[key])
}

func stringAt(object map[string]any, key string) (string, bool) {
	if object == nil {
		return "", false
	}
	return asString(object[key])
}

// intAt 读取协议内的序号字段。
func intAt(object map[string]any, key string, fallback int) int {
	number, ok := asFloat(object[key])
	if !ok || number < 0 {
		return fallback
	}
	return int(number)
}

// asUint 只接受可表示的非负整数，避免小数截断和越界浮点转换。
func asUint(value any) (uint64, bool) {
	switch n := value.(type) {
	case float64:
		if n >= 0 && n < 1<<64 && n == math.Trunc(n) {
			return uint64(n), true
		}
	case int:
		if n >= 0 {
			return uint64(n), true
		}
	case int64:
		if n >= 0 {
			return uint64(n), true
		}
	case uint32:
		return uint64(n), true
	case uint64:
		return n, true
	}
	return 0, false
}

// looseUint 读取用量时额外兼容把计数编码为字符串的网关。
func looseUint(value any) (uint64, bool) {
	if s, ok := value.(string); ok {
		n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return asUint(value)
}
