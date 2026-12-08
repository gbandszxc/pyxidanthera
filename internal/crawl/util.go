// util.go 收集本包的 JSON / 时间小工具，避免在业务文件里重复口径。
package crawl

import (
	"encoding/json/v2"
	"sort"
	"strconv"
	"strings"
	"time"
)

// marshalIntArray 把 []int 序列化为 JSON 数组；nil 视为空数组（Rust `Vec`
// 序列化恒为 `[]`，不能是 Go 的 `null`）。
func marshalIntArray(values []int) string {
	if values == nil {
		return "[]"
	}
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

// sortInts 升序排序（页码去重后归一）。
func sortInts(values []int) {
	sort.Ints(values)
}

// jsonUnmarshal 是 encoding/json/v2 的薄封装（集中导入口径）。
func jsonUnmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// joinInt64 把 int64 切片用逗号拼接（重试任务的 source_id）。
func joinInt64(values []int64) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.FormatInt(v, 10)
	}
	return strings.Join(parts, ",")
}

// timeNow / timeSince 是时间接缝（统一入口，便于将来替换时钟）。
func timeNow() time.Time { return time.Now() }

func timeSince(start time.Time) time.Duration { return time.Since(start) }

// timeDuration 是 time.Duration 的别名，保持主循环变量声明可读。
type timeDuration = time.Duration

// timeNowUnixNano 返回当前 Unix 纳秒（UUID 兜底路径使用）。
func timeNowUnixNano() int64 { return time.Now().UnixNano() }
