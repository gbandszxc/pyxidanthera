package llm

import (
	"encoding/json/v2"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode"
)

// maxRedactedRunes 是脱敏文本的字符上限（含控制字符压平后的结果）。
const maxRedactedRunes = 4096

var (
	credentialPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)(?:authorization|cookie|set-cookie)["']?\s*[=:]\s*[^\r\n]+|(?:bearer\s+|(?:api[_-]?key|x-api-key|access[_-]?token|refresh[_-]?token|password|PHPSESSID)["']?\s*[=:]\s*["']?)[^\s,;"'}\]]+|sk-[A-Za-z0-9_-]+`)
	})
	urlPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`https?://[^\s"'<>]+`)
	})
)

// Redact 按 Rust translation_diagnostics::redact 的规则脱敏一段文本：
// 先按配置的 API key 原文替换，再抹掉凭据形态（Authorization / Cookie /
// api_key / Bearer / sk-…）与 URL，最后截断到 4096 字符并把控制字符压平为
// 空格。错误文本、日志与诊断载荷都必须先过这里。
func Redact(text, key string) string {
	if key != "" {
		text = strings.ReplaceAll(text, key, "[REDACTED]")
	}
	text = credentialPattern().ReplaceAllString(text, "[REDACTED]")
	text = urlPattern().ReplaceAllString(text, "[URL]")
	var b strings.Builder
	b.Grow(len(text))
	count := 0
	for _, r := range text {
		if count == maxRedactedRunes {
			break
		}
		if unicode.IsControl(r) {
			r = ' '
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

// ServiceError 把服务错误载荷整理成只含白名单字段的脱敏 JSON 文本，供诊断
// 日志使用（不记录请求、正文或凭据）。字段白名单：code、type、message、
// param、request_id；字符串值先脱敏，数字与布尔保留原值。
func ServiceError(errorValue any, key string) string {
	details := make(map[string]any, 5)
	if text, ok := errorValue.(string); ok {
		details["message"] = Redact(text, key)
	} else if object, ok := errorValue.(map[string]any); ok {
		for _, field := range []string{"code", "type", "message", "param", "request_id"} {
			value, present := object[field]
			if !present {
				continue
			}
			switch typed := value.(type) {
			case string:
				details[field] = Redact(typed, key)
			case float64, bool:
				details[field] = typed
			}
		}
	}
	data, err := json.Marshal(details)
	if err != nil {
		return fmt.Sprintf(`{"message":%q}`, Redact(err.Error(), key))
	}
	return string(data)
}
