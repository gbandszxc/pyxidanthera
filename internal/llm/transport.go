package llm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/netproxy"
)

// DefaultStreamIdleTimeout 是流间空闲看门狗默认值：流式生成两次增量之间
// 超过 60 秒视为挂死（ADR 0050）。
const DefaultStreamIdleTimeout = 60 * time.Second

// MaxErrorBody 是非 2xx 响应最多读取的正文长度；超出即截断。
const MaxErrorBody = 64 * 1024

// Doer 是客户端可注入的 HTTP 传输接口；测试用 httptest 或假 Doer 替换。
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Options 构造 Client。
type Options struct {
	// Format 是协议；必须由 ResolveFormat 得到（或直接使用常量）。
	Format Format
	// Endpoint 是完整端点（如 https://api.example.com/v1/chat/completions），
	// 由 CompletionEndpoint 推导；客户端不会自行追加路径后缀。
	Endpoint string
	// Model 是请求体 model 字段的默认值（Request.Model 为空时使用）。
	Model string
	// APIKey 只用于鉴权头与错误脱敏，绝不写入错误文本或日志。
	APIKey string
	// Timeout 是单请求总超时（含响应体读取）；0 表示不限。
	Timeout time.Duration
	// IdleTimeout 是流间空闲看门狗时长；0 表示用默认 60 秒。
	IdleTimeout time.Duration
	// Session 是会话标识值（ADR 0021）：仅当 Endpoint host 含 opencode 时
	// 作为 x-opencode-session 发送，其它 host 自动忽略。
	Session string
	// Headers 是调用方静态请求头（可覆盖生成的头）。
	Headers http.Header
	// HTTPClient 是可注入传输；nil 用 DefaultDoer（标准库 + 系统代理）。
	HTTPClient Doer
}

// Client 是一个并发安全的三协议模型客户端：构造后只读，可被多个
// goroutine 同时使用；每个请求使用独立 context。
type Client struct {
	format        Format
	endpoint      string
	model         string
	apiKey        string
	timeout       time.Duration
	idleTimeout   time.Duration
	sessionHeader string
	headers       http.Header
	doer          Doer
}

// New 构造客户端。端点必须是绝对的 HTTP(S) URL；错误文本不包含 URL 细节。
func New(options Options) (*Client, error) {
	switch options.Format {
	case FormatChatCompletions, FormatResponses, FormatAnthropic:
	default:
		return nil, fmt.Errorf("模型接口协议无效")
	}
	parsed, err := url.Parse(options.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("模型端点无效")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if !parsed.IsAbs() || parsed.Host == "" ||
		(scheme != "http" && scheme != "https") ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("模型端点无效")
	}
	idle := options.IdleTimeout
	if idle <= 0 {
		idle = DefaultStreamIdleTimeout
	}
	headers := make(http.Header, len(options.Headers))
	for name, values := range options.Headers {
		headers[name] = append([]string(nil), values...)
	}
	session := ""
	if options.Session != "" && NeedsSessionHeader(options.Endpoint) {
		session = options.Session
	}
	doer := options.HTTPClient
	if doer == nil {
		doer = DefaultDoer()
	}
	return &Client{
		format:        options.Format,
		endpoint:      options.Endpoint,
		model:         options.Model,
		apiKey:        options.APIKey,
		timeout:       options.Timeout,
		idleTimeout:   idle,
		sessionHeader: session,
		headers:       headers,
		doer:          doer,
	}, nil
}

var (
	defaultDoerOnce sync.Once
	defaultDoer     Doer
)

// DefaultDoer 返回进程级共享的 HTTP 客户端：系统代理（netproxy，不做
// TLS 指纹伪装）、禁止跟随重定向（与 Rust 的 redirect Policy::none 一致）。
func DefaultDoer() Doer {
	defaultDoerOnce.Do(func() {
		defaultDoer = &http.Client{
			Transport: netproxy.Transport(),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	})
	return defaultDoer
}

// Format 返回协议。
func (c *Client) Format() Format { return c.format }

// Endpoint 返回最终端点。
func (c *Client) Endpoint() string { return c.endpoint }

// IdleTimeout 返回流间空闲看门狗时长（供测试与诊断断言）。
func (c *Client) IdleTimeout() time.Duration { return c.idleTimeout }

// requestHeaders 构造鉴权与协议头；静态头最后覆盖。
func (c *Client) requestHeaders(stream bool) http.Header {
	headers := make(http.Header, 8)
	headers.Set("Content-Type", "application/json")
	if stream {
		headers.Set("Accept", "text/event-stream")
	} else {
		headers.Set("Accept", "application/json")
	}
	if c.format == FormatAnthropic {
		if c.apiKey != "" {
			headers.Set("x-api-key", c.apiKey)
		}
		headers.Set("anthropic-version", AnthropicVersion)
	} else if c.apiKey != "" {
		headers.Set("authorization", "Bearer "+c.apiKey)
	}
	if c.sessionHeader != "" {
		headers.Set(OpenCodeSessionHeader, c.sessionHeader)
	}
	for name, values := range c.headers {
		headers[name] = append([]string(nil), values...)
	}
	return headers
}

// post 执行一次 POST；成功返回响应与 cancel（调用方负责关闭响应体并调用
// cancel）。非 2xx 响应在读取有界脱敏正文后转成 *Error。
func (c *Client) post(ctx context.Context, body []byte, stream bool) (*http.Response, context.CancelFunc, error) {
	requestCtx := ctx
	cancel := func() {}
	if c.timeout > 0 {
		requestCtx, cancel = context.WithTimeout(ctx, c.timeout)
	} else {
		requestCtx, cancel = context.WithCancel(ctx)
	}
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, nil, protocolError("模型请求无法构造")
	}
	request.Header = c.requestHeaders(stream)
	response, err := c.doer.Do(request)
	if err != nil {
		cancel()
		return nil, nil, transportError(err, c.apiKey)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		body := readErrorBody(response.Body)
		_ = response.Body.Close()
		cancel()
		return nil, nil, newHTTPError(response.StatusCode, body, c.apiKey)
	}
	return response, cancel, nil
}

// readErrorBody 有界读取非 2xx 正文：最多 MaxErrorBody 字节。
func readErrorBody(body io.Reader) []byte {
	data, _ := io.ReadAll(io.LimitReader(body, MaxErrorBody+1))
	if len(data) > MaxErrorBody {
		data = data[:MaxErrorBody]
	}
	return data
}

// readError 把响应体读取错误转成脱敏的结构化错误；空闲看门狗与 ctx 取消
// 都保留可识别性（errors.Is）。
func readError(ctx context.Context, err error, key string) error {
	if err == nil {
		return nil
	}
	if isStreamIdle(err) {
		return &Error{
			Kind:    ErrorTransport,
			Message: Redact(err.Error(), key),
			Class:   FailureUnknownOutcome,
			cause:   err,
		}
	}
	if contextError := ctx.Err(); contextError != nil {
		message := "模型请求中断：" + contextError.Error()
		return &Error{
			Kind:    ErrorTransport,
			Message: Redact(message, key),
			Class:   FailureUnknownOutcome,
			cause:   contextError,
		}
	}
	return transportError(err, key)
}

// isStreamIdle 判定看门狗错误（ErrStreamIdle 可能被包装）。
func isStreamIdle(err error) bool {
	return errors.Is(err, ErrStreamIdle)
}
