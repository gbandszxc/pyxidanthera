package browse

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// jsonObj 把 JSON 对象视图转为 map；非对象返回 nil（nil map 读取安全）。
// 客户端统一用 encoding/json/v2 解析为 any，对象即 map[string]any。
func jsonObj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// jsonArr 把 JSON 数组视图转为 []any；非数组返回 nil。
func jsonArr(v any) []any {
	a, _ := v.([]any)
	return a
}

// jsonPointer 按 RFC 6901 取子值（如 /page/ranking/items、/pages/0/urls）。
// 数组段必须是十进制下标；缺键、越界或类型不符都返回 nil。
func jsonPointer(v any, pointer string) any {
	if pointer == "" {
		return v
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil
	}
	cur := v
	for _, raw := range strings.Split(pointer[1:], "/") {
		seg := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		switch node := cur.(type) {
		case map[string]any:
			cur = node[seg]
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			cur = node[idx]
		default:
			return nil
		}
		if cur == nil {
			return nil
		}
	}
	return cur
}

// field 取对象键值；非对象或缺键返回 nil。
func field(v any, key string) any {
	return jsonObj(v)[key]
}

// asStrOr 对齐 Rust as_str_or：字符串原样，否则返回 default。
func asStrOr(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

// asI64Loose 对齐 Rust as_i64_loose：整数/整值浮点/去空白后的数字字符串。
func asI64Loose(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x != math.Trunc(x) {
			return 0, false
		}
		if x < math.MinInt64 || x >= math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	case float32:
		return asI64Loose(float64(x))
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		if uint64(x) > math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint64:
		if x > math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return 0, false
		}
		return n, true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

// asBoolLoose 对齐 Rust as_bool_loose：bool 与 "true"/"false" 字符串两形态。
func asBoolLoose(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.TrimSpace(x) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

// asBoolStrict 对齐 serde `Value::as_bool`：仅 bool 类型。
func asBoolStrict(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

// strField 取非空字符串字段；缺失、非字符串或空串返回 nil。
func strField(v any, key string) *string {
	s, ok := field(v, key).(string)
	if !ok || s == "" {
		return nil
	}
	return &s
}

// titleField 取标题；缺失/空串回退 id 字符串（pixiv 偶有空标题）。
func titleField(v any, id int64) string {
	if s := strField(v, "title"); s != nil {
		return *s
	}
	return strconv.FormatInt(id, 10)
}

// timestampField 对齐 Rust timestamp_field：数字或非空字符串 epoch 原样字符串化。
func timestampField(v any, key string) *string {
	switch x := field(v, key).(type) {
	case string:
		if x == "" {
			return nil
		}
		return &x
	}
	if n, ok := asI64Loose(field(v, key)); ok {
		s := strconv.FormatInt(n, 10)
		return &s
	}
	return nil
}

// jsonNumberString 对齐 serde_json Number::to_string：整值数字不带小数点。
func jsonNumberString(v any) (string, bool) {
	switch x := v.(type) {
	case float64:
		if x == math.Trunc(x) && x >= math.MinInt64 && x < math.MaxInt64 {
			return strconv.FormatInt(int64(x), 10), true
		}
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case float32:
		return jsonNumberString(float64(x))
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case uint64:
		return strconv.FormatUint(x, 10), true
	case json.Number:
		return x.String(), true
	default:
		return "", false
	}
}

// parseTags 解析 tags：兼容字符串数组与对象数组两种实测形态。
// 对象形字段名兼容 `name`（street 缩略图）与 `tag`（详情/排行）；空数组视为无标签。
func parseTags(value any) []string {
	if value == nil {
		return nil
	}
	arr := jsonArr(value)
	if arr == nil {
		arr = jsonArr(field(value, "tags"))
	}
	if arr == nil {
		return nil
	}
	tags := make([]string, 0, len(arr))
	for _, item := range arr {
		switch t := item.(type) {
		case string:
			if t != "" {
				tags = append(tags, t)
			}
		case map[string]any:
			// Rust 先取 name 键，键存在但非字符串时不再回退 tag。
			var name any
			if v, ok := t["name"]; ok {
				name = v
			} else {
				name = t["tag"]
			}
			if s, ok := name.(string); ok && s != "" {
				tags = append(tags, s)
			}
		}
	}
	if len(tags) == 0 {
		return nil
	}
	return tags
}

// kindOf 判定作品类型：illustType 数字优先，其次 type 字符串，最后 fallback。
func kindOf(v any, fallback string) string {
	if n, ok := asI64Loose(field(v, "illustType")); ok {
		switch n {
		case 0:
			return "illust"
		case 1:
			return "manga"
		case 2:
			return "ugoira"
		}
	}
	if s, ok := field(v, "type").(string); ok {
		switch s {
		case "illust", "manga", "ugoira", "novel":
			return s
		}
	}
	return fallback
}

// parseIntKey 解析 users 对象的字符串键（Rust i64::from_str 语义，不 trim）。
func parseIntKey(key string) (int64, error) {
	return strconv.ParseInt(key, 10, 64)
}

// pct 把整数格式化为十进制字符串（共享路径拼接辅助）。
func pct(n int64) string { return strconv.FormatInt(n, 10) }

// nonNilSlice 让空列表序列化为 [] 而不是 null（Rust Vec 的线格式）。
func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// stringAtPointer 取 JSON 指针处的字符串（接受空串），用于封面档位兜底链。
func stringAtPointer(v any, pointer string) *string {
	if s, ok := jsonPointer(v, pointer).(string); ok {
		return &s
	}
	return nil
}

// firstI64 返回 keys 中第一个可宽松解析为整数（含 0）的字段值。
func firstI64(v any, keys ...string) *int64 {
	for _, key := range keys {
		if n, ok := asI64Loose(field(v, key)); ok {
			return &n
		}
	}
	return nil
}
