// util.go 收集本包的 JSON / 时间小工具，避免在业务文件里重复口径。
package crawl

import (
	"encoding/json/v2"
	"strconv"
	"strings"
)

// marshalArray 用于任务页码、失败 ID 和保存路径。json/v2 将 nil 切片编码为 []。
func marshalArray[T int | int64 | string](values []T) string {
	raw, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// parseInt64Array 解析 JSON 整数数组；坏 JSON / 非数组 → nil。
func parseInt64Array(raw string) []int64 {
	if raw == "" {
		return nil
	}
	var values []int64
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

// joinInt64 把 int64 切片用逗号拼接（重试任务的 source_id）。
func joinInt64(values []int64) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.FormatInt(v, 10)
	}
	return strings.Join(parts, ",")
}
