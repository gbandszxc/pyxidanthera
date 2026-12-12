package llm

import (
	"encoding/json/v2"
	"fmt"
	"strings"
)

// FailureClass 是失败分类；取值与 Rust agent/recovery.rs 的 FailureClass
// 字符串一致，Agent 内核的恢复策略直接复用。
type FailureClass string

const (
	FailureNotSent         FailureClass = "not_sent"
	FailureRetryable       FailureClass = "retryable"
	FailureContentFiltered FailureClass = "content_filtered"
	FailureContentRefused  FailureClass = "content_refused"
	FailurePermanent       FailureClass = "permanent"
	FailureUnknownOutcome  FailureClass = "unknown_outcome"
	FailureInputTooLarge   FailureClass = "input_too_large"
	FailureOutputTruncated FailureClass = "output_truncated"
	FailureInvalidToolArgs FailureClass = "invalid_tool_args"
	FailureReviewIssues    FailureClass = "review_issues"
)

// Retryable 判断是否允许自动重试同一请求（与 Rust 语义一致）。
func (c FailureClass) Retryable() bool {
	return c == FailureNotSent || c == FailureRetryable || c == FailureContentFiltered
}

// Recoverable 判断是否可以自动恢复（不重放同一请求，而是压缩/缩块/纠正）。
func (c FailureClass) Recoverable() bool {
	return c != FailurePermanent && c != FailureUnknownOutcome && c != FailureContentRefused
}

// ClassifyHTTP 按 HTTP 状态、机器码与脱敏后的消息分类（Rust
// agent/recovery.rs::classify_http 的等价实现）。顺序很重要：先识别输入/
// 输出超限与工具参数错误（它们可能是 400），再按状态码判定永久/可重试。
func ClassifyHTTP(status int, code, message string) FailureClass {
	codeLower := strings.ToLower(code)
	messageLower := strings.ToLower(message)
	mentions := func(needles ...string) bool {
		for _, needle := range needles {
			if strings.Contains(messageLower, needle) {
				return true
			}
		}
		return false
	}
	codeMatches := func(needles ...string) bool {
		for _, needle := range needles {
			if strings.Contains(codeLower, needle) {
				return true
			}
		}
		return false
	}

	if codeMatches("context_length_exceeded", "context_window_exceeded", "input_too_long",
		"prompt_too_long", "request_too_large", "string_above_max_length") ||
		mentions("context length", "context_length", "maximum context", "context window",
			"too many tokens", "prompt is too long", "input is too long",
			"request is too large") {
		return FailureInputTooLarge
	}

	if codeMatches("max_output_tokens", "output_too_long", "length_limit") ||
		mentions("max_tokens", "max_output_tokens", "max_completion_tokens", "output limit",
			"output was truncated", "finish_reason=length", "length limit") {
		return FailureOutputTruncated
	}

	if codeMatches("content_filter", "content_filtering") ||
		mentions("finish_reason: content_filter", "finish_reason=content_filter",
			"content_filter", "content filter", "content policy", "content filtering") {
		return FailureContentFiltered
	}

	if codeMatches("invalid_tool", "tool_arguments", "tool_call_parse", "malformed_function_call") ||
		(mentions("tool arguments", "tool_call", "function.arguments") &&
			mentions("invalid", "malformed", "parse")) {
		return FailureInvalidToolArgs
	}

	if codeMatches("insufficient_quota", "billing_hard_limit_reached", "invalid_api_key",
		"model_not_found", "account_deactivated", "authentication_error",
		"permission_denied") {
		return FailurePermanent
	}

	switch {
	case status == 401 || status == 402 || status == 403 || status == 404:
		return FailurePermanent
	case status == 408 || status == 409 || status == 425 || status == 429:
		return FailureRetryable
	case status >= 500 && status <= 599:
		return FailureRetryable
	case status >= 400 && status <= 499:
		return FailurePermanent
	case status != 0:
		return FailurePermanent
	}

	if mentions("connection refused", "connection reset", "dns", "no route",
		"failed to connect", "connect error", "proxy", "tls") {
		return FailureNotSent
	}
	if mentions("timeout", "timed out", "deadline", "stream", "eof") {
		return FailureUnknownOutcome
	}
	if mentions("not sent", "before sending", "request not sent") {
		return FailureNotSent
	}
	return FailureUnknownOutcome
}

// ErrorKind 标明错误来自哪一层。
type ErrorKind string

const (
	// ErrorTransport 是请求未拿到可用响应（连接、超时、看门狗、取消）。
	ErrorTransport ErrorKind = "transport"
	// ErrorHTTP 是非 2xx 响应。
	ErrorHTTP ErrorKind = "http"
	// ErrorStream 是 2xx 流内的服务端错误帧。
	ErrorStream ErrorKind = "stream"
	// ErrorProtocol 是响应体不符合协议（非法 JSON、缺少字段）。
	ErrorProtocol ErrorKind = "protocol"
)

// Error 是脱敏后的结构化模型接口错误。
//
// 字段来自服务错误载荷的白名单（code/type/message/param/request_id），全部
// 已过 Redact；Body 是脱敏后的非 2xx 正文（≤64 KiB 读取上限，Redact 再截到
// 4096 字符）。错误文本绝不包含 API key、Cookie、Authorization 头原文或
// 带查询参数的 URL。
type Error struct {
	Kind      ErrorKind
	Status    int
	Code      string
	Type      string
	Message   string
	Param     string
	RequestID string
	Body      string
	Class     FailureClass
	cause     error
}

// Error 实现 error；只输出状态、归类字段与脱敏消息。
func (e *Error) Error() string {
	label := e.Code
	if label == "" {
		label = e.Type
	}
	switch {
	case e.Status > 0 && label != "" && e.Message != "":
		return fmt.Sprintf("模型接口返回 HTTP %d（%s）：%s", e.Status, label, e.Message)
	case e.Status > 0 && e.Message != "":
		return fmt.Sprintf("模型接口返回 HTTP %d：%s", e.Status, e.Message)
	case e.Status > 0:
		return fmt.Sprintf("模型接口返回 HTTP %d", e.Status)
	case e.Message != "":
		return e.Message
	default:
		return "模型请求失败"
	}
}

// Unwrap 暴露底层错误，便于 errors.Is 判定 context.Canceled / ErrStreamIdle。
func (e *Error) Unwrap() error { return e.cause }

// streamError 由流内错误帧或协议失败构造，状态为 0。
func streamError(payload any, key, fallback string) *Error {
	e := newErrorFromPayload(payload, key, 0)
	if e.Message == "" {
		e.Message = Redact(fallback, key)
	}
	e.Kind = ErrorStream
	e.Class = ClassifyHTTP(0, e.Code, e.Message)
	// 已经收到流内错误。网关消息里的连接诊断不足以证明原请求未发出。
	if e.Class == FailureNotSent {
		e.Class = FailureUnknownOutcome
	}
	return e
}

// newHTTPError 由非 2xx 响应构造：正文有界读取、脱敏、解析白名单字段。
func newHTTPError(status int, body []byte, key string) *Error {
	redacted := Redact(string(body), key)
	e := newErrorFromPayload(parseJSONValue(body), key, status)
	e.Kind = ErrorHTTP
	e.Status = status
	e.Body = redacted
	if e.Message == "" {
		e.Message = redacted
	}
	e.Class = ClassifyHTTP(status, e.Code, e.Message)
	return e
}

// newErrorFromPayload 解析服务错误载荷；载荷可能是 {"error":{...}}、错误
// 对象本身或纯文本。字段只取白名单，所有字符串先脱敏。
func newErrorFromPayload(payload any, key string, status int) *Error {
	e := &Error{Status: status}
	root, _ := payload.(map[string]any)
	node := any(root)
	if nested, ok := root["error"]; ok && nested != nil {
		node = nested
	}
	switch typed := node.(type) {
	case string:
		e.Message = Redact(typed, key)
	case map[string]any:
		for _, field := range []string{"code", "type", "message", "param", "request_id"} {
			value, present := typed[field]
			if !present {
				continue
			}
			text := ""
			switch value := value.(type) {
			case string:
				text = Redact(value, key)
			case float64, bool:
				text = valueString(value)
			default:
				continue
			}
			switch field {
			case "code":
				e.Code = text
			case "type":
				e.Type = text
			case "message":
				e.Message = text
			case "param":
				e.Param = text
			case "request_id":
				e.RequestID = text
			}
		}
	}
	if e.RequestID == "" {
		if id, ok := root["request_id"].(string); ok {
			e.RequestID = Redact(id, key)
		}
	}
	return e
}

// transportError 把传输层错误脱敏并归类；cause 保留以便 errors.Is。
func transportError(err error, key string) *Error {
	message := Redact(err.Error(), key)
	return &Error{
		Kind:    ErrorTransport,
		Message: message,
		Class:   ClassifyHTTP(0, "", message),
		cause:   err,
	}
}

// parseJSONValue 宽松解析一段 JSON 文本；失败返回 nil。
func parseJSONValue(data []byte) any {
	if len(data) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil
	}
	return value
}

// valueString 把数字/布尔转成诊断文本。
func valueString(value any) string {
	switch typed := value.(type) {
	case float64:
		if typed == float64(int64(typed)) {
			return fmt.Sprintf("%d", int64(typed))
		}
		return fmt.Sprintf("%v", typed)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprintf("%v", typed)
	}
}
