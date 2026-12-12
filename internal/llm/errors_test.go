package llm

import (
	"errors"
	"strings"
	"testing"
)

func TestClassifyHTTPTable(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		code    string
		message string
		want    FailureClass
	}{
		{"unauthorized", 401, "", "", FailurePermanent},
		{"payment", 402, "", "", FailurePermanent},
		{"forbidden", 403, "", "", FailurePermanent},
		{"missing model", 404, "model_not_found", "no such model", FailurePermanent},
		{"rate limit", 429, "", "", FailureRetryable},
		{"conflict", 409, "", "", FailureRetryable},
		{"server", 500, "", "", FailureRetryable},
		{"bad request", 400, "", "bad request", FailurePermanent},
		{"context overflow", 400, "context_length_exceeded", "", FailureInputTooLarge},
		{"context message", 0, "", "maximum context length exceeded", FailureInputTooLarge},
		{"output cap", 400, "max_output_tokens", "", FailureOutputTruncated},
		{"length finish", 200, "", "finish_reason=length", FailureOutputTruncated},
		{"content filter", 400, "content_filter", "", FailureContentFiltered},
		{"tool args", 400, "invalid_tool_arguments", "", FailureInvalidToolArgs},
		{"api key", 0, "invalid_api_key", "invalid api key", FailurePermanent},
		{"network not sent", 0, "", "connection refused", FailureNotSent},
		{"timeout", 0, "", "stream idle timeout", FailureUnknownOutcome},
		{"unknown", 0, "", "something odd", FailureUnknownOutcome},
	}
	for _, testcase := range cases {
		got := ClassifyHTTP(testcase.status, testcase.code, testcase.message)
		if got != testcase.want {
			t.Fatalf("%s: ClassifyHTTP = %s, want %s", testcase.name, got, testcase.want)
		}
	}
}

func TestResponseErrorsNeverBecomeUnsent(t *testing.T) {
	for _, detail := range []string{"connection reset", "connection refused", "DNS", "no route", "proxy", "TLS", "EOF", "request not sent"} {
		for _, prefix := range []string{"", "read: ", "upstream timeout: "} {
			cause := errors.New(prefix + detail)
			var e *Error
			if err := readError(t.Context(), cause, ""); !errors.As(err, &e) || !errors.Is(err, cause) || e.Class != FailureUnknownOutcome || e.Class.Retryable() {
				t.Errorf("响应体中断被错误分类 %q，%v", cause, err)
			}
			remote := streamError(map[string]any{"message": prefix + detail}, "", "")
			if remote.Class == FailureNotSent {
				t.Errorf("已收到服务端错误，仍判为未发送 %q", cause)
			}
		}
	}
}

func TestHTTPRetryStatusRange(t *testing.T) {
	for status := 400; status < 600; status++ {
		want := status >= 500 || status == 408 || status == 409 || status == 425 || status == 429
		for _, message := range []string{"", "proxy", "connection reset", "EOF"} {
			if got := ClassifyHTTP(status, "", message); got.Retryable() != want || got == FailureNotSent {
				t.Fatalf("HTTP %d 被归为 %s", status, got)
			}
		}
	}
}

func TestFailureClassRetryability(t *testing.T) {
	for _, class := range []FailureClass{FailureNotSent, FailureRetryable, FailureContentFiltered} {
		if !class.Retryable() {
			t.Fatalf("%s 应可重试", class)
		}
	}
	for _, class := range []FailureClass{FailurePermanent, FailureUnknownOutcome, FailureContentRefused} {
		if class.Retryable() || class.Recoverable() {
			t.Fatalf("%s 不应自动重试/恢复", class)
		}
	}
}

func TestTransportErrorKeepsCause(t *testing.T) {
	cause := errors.New("connection refused by peer")
	err := transportError(cause, "secret-key")
	if err.Class != FailureNotSent {
		t.Fatalf("连接失败应归类 NotSent：%s", err.Class)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("错误链丢失底层原因")
	}
}

func TestStreamErrorFieldsRedacted(t *testing.T) {
	payload := map[string]any{
		"code":       float64(1301),
		"type":       "invalid_request_error",
		"message":    "审核失败 secret-key Authorization: Bearer abc",
		"param":      "messages",
		"request_id": "req_9",
		"extra":      "must-not-lead",
	}
	err := streamError(payload, "secret-key", "fallback")
	if err.Code != "1301" || err.Type != "invalid_request_error" || err.Param != "messages" || err.RequestID != "req_9" {
		t.Fatalf("白名单字段解析不符：%+v", err)
	}
	if strings.Contains(err.Error(), "secret-key") || strings.Contains(err.Error(), "abc") {
		t.Fatalf("流内错误泄漏凭据：%v", err)
	}
	if err.Class != FailureUnknownOutcome {
		t.Fatalf("流内错误归类不符：%s", err.Class)
	}
}
