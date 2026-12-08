// Package pixiv 实现 pixiv 的 HTTP 访问层：带 TLS 指纹的客户端（限速、重试、
// 429 全队列暂停）、Ajax API typed 封装与登录态/CSRF 探测。
//
// 行为以 Rust `src-tauri/src/pixiv/{client,api,csrf}.rs` 为规格：参数、阈值、
// 错误文案、Cookie 拆分与响应解析必须逐字一致。
package pixiv

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"

	jsonv2 "encoding/json/v2"
)

// ErrorKind 是 PixivError 的分类，对应 Rust PixivError 的六个变体。
type ErrorKind uint8

const (
	KindAuth ErrorKind = iota + 1
	KindNotFound
	KindRateLimit
	KindServer
	KindClient
	KindNetwork
)

// PixivError 是 pixiv 访问层的业务错误。Error() 返回 Rust thiserror 的中文
// Display 文案，供 IPC 层直接透传。
type PixivError struct {
	Kind   ErrorKind
	Detail string
}

func (e *PixivError) Error() string {
	switch e.Kind {
	case KindAuth:
		return "认证失败：登录态无效或已过期"
	case KindNotFound:
		return "资源不存在"
	case KindRateLimit:
		return "请求过于频繁（429），已触发全队列暂停"
	case KindServer:
		return "Pixiv 服务端错误"
	case KindClient:
		return "客户端错误: " + e.Detail
	case KindNetwork:
		return "网络错误: " + e.Detail
	default:
		return "Pixiv 请求失败"
	}
}

// 分类哨兵：errors.Is(err, ErrAuth) 等按下层 Kind 匹配；带 Detail 的
// PixivError 只在 Detail 也相等时匹配（用于「HTTP 400」这类精确判定）。
var (
	ErrAuth      = &PixivError{Kind: KindAuth}
	ErrNotFound  = &PixivError{Kind: KindNotFound}
	ErrRateLimit = &PixivError{Kind: KindRateLimit}
	ErrServer    = &PixivError{Kind: KindServer}
)

func (e *PixivError) Is(target error) bool {
	t, ok := target.(*PixivError)
	if !ok || e.Kind != t.Kind {
		return false
	}
	return t.Detail == "" || e.Detail == t.Detail
}

// IsBadRequest 判定 classifyStatus 产生的 HTTP 400；仅此一处产生该文案。
func IsBadRequest(err error) bool {
	var pe *PixivError
	return errors.As(err, &pe) && pe.Kind == KindClient && pe.Detail == "HTTP 400"
}

// classifyStatus 把状态码映射为错误分类；只有精确 200 视为成功（对齐 Python）。
func classifyStatus(status int) error {
	switch {
	case status == 200:
		return nil
	case status == 401 || status == 403:
		return ErrAuth
	case status == 404:
		return ErrNotFound
	case status == 429:
		return ErrRateLimit
	case status >= 500 && status <= 599:
		return ErrServer
	default:
		return &PixivError{Kind: KindClient, Detail: fmt.Sprintf("HTTP %d", status)}
	}
}

// jsonTruthy 复刻 Python 真值语义：null/false/0/""/[]/{} 为假。
func jsonTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// extractAjaxBody 按 Python `_get`：error 为真值 → Client("API error: …")，
// 否则取 body 字段（无 body 键时返回整个对象）。
func extractAjaxBody(body any) (any, error) {
	obj, ok := body.(map[string]any)
	if !ok {
		// 非对象响应（例如数组）没有 error/body 信封，原样返回。
		return body, nil
	}
	if errVal, exists := obj["error"]; exists && jsonTruthy(errVal) {
		message := ""
		if raw, ok := obj["message"]; ok {
			message = jsonValueToString(raw)
		}
		return nil, &PixivError{Kind: KindClient, Detail: "API error: " + message}
	}
	if value, ok := obj["body"]; ok {
		return value, nil
	}
	return obj, nil
}

// jsonValueToString 对齐 serde_json Value 的字符串化：字符串原样，数字用
// JSON 数字形态，其余为空串。
func jsonValueToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return formatJSONNumber(x)
	default:
		// Rust 的 `Value::to_string()` 对 bool/数组/对象返回 JSON 文本。
		if raw, err := jsonv2.Marshal(x); err == nil {
			return string(raw)
		}
		return ""
	}
}

func formatJSONNumber(f float64) string {
	if f >= math.MinInt64 && f <= math.MaxInt64 && f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// maskURL 去掉查询串与片段，日志/错误里不得出现凭据。
func maskURL(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		return raw[:i]
	}
	return raw
}

// networkErr 不把底层错误原文送进日志/IPC（原文可能含完整 URL 与代理信息）。
func networkErr(err error, url string) error {
	reason := "请求或响应读取失败"
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		reason = "请求超时"
	}
	return &PixivError{Kind: KindNetwork, Detail: reason + ": " + maskURL(url)}
}

// headerSafe 判断 header 名/值可安全入 HTTP 头（无控制字符 / DEL）。
func headerSafe(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// decodeJSON 用 encoding/json/v2 解析为通用树（与 MyGo IPC 同一实现）。
func decodeJSON(raw []byte) (any, error) {
	var v any
	if err := jsonv2.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return v, nil
}
