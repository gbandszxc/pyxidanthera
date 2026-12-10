package pixiv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/fingerprint"
)

// 与 Rust pixiv/client.rs 一致的常量（V1 写死，不暴露给用户）。
const (
	// Concurrency 是并发许可数。
	Concurrency = 2
	// RequestInterval 是同一信号量持有期内的最小请求间隔。
	RequestInterval = 400 * time.Millisecond
	// RequestTimeout 是单次尝试的超时。
	RequestTimeout = 15 * time.Second
	// MaxRetries 是最大尝试次数（含首次）。
	MaxRetries = 3
	// PauseOn429 是命中 429 后整个客户端的暂停时长。
	PauseOn429 = 60 * time.Second

	BaseURL        = "https://www.pixiv.net"
	AjaxURL        = BaseURL + "/ajax"
	UserAgent      = fingerprint.Chrome147UserAgent
	Referer        = "https://www.pixiv.net/"
	AcceptLanguage = "zh-CN,zh;q=0.9,en;q=0.8"
)

// RetryBackoff 与 Python RETRY_BACKOFF = [1, 2, 4] 对齐；第 3 次尝试的 4s
// 不可达（最后一次失败直接返回），保留常量仅为语义完整。
var RetryBackoff = []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}

// 测试可缩短的时序参数；生产值即上面的常量。
var (
	requestInterval = RequestInterval
	requestTimeout  = RequestTimeout
	pauseOn429      = PauseOn429
	retryBackoff    = RetryBackoff
)

type clientConfig struct {
	httpClient *http.Client
	baseURL    string
}

// Option 配置 Client；生产环境不应传入任何选项。
type Option func(*clientConfig)

// WithHTTPClient 替换底层 HTTP 客户端（测试注入、或调用方自备指纹传输）。
func WithHTTPClient(hc *http.Client) Option {
	return func(c *clientConfig) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithBaseURL 替换 pixiv 主站前缀（仅测试/离线调试使用）。
func WithBaseURL(base string) Option {
	return func(c *clientConfig) {
		if base != "" {
			c.baseURL = strings.TrimRight(base, "/")
		}
	}
}

// Client 是带限速、重试与 429 全队列暂停的 pixiv HTTP 客户端。
type Client struct {
	http    *http.Client
	baseURL string
	sem     chan struct{}
	pause   pauseGate
	// defaultHeaders 保存 UA / Referer / Accept-Language / x-csrf-token；
	// 请求时按「缺省才补」合并。
	defaultHeaders http.Header
	// cookieHeader 只含非 csrf 的 Cookie 对，仅 ajax 请求携带。
	cookieHeader string
}

// NewClient 构造客户端：cookie 拆分（x-csrf-token → 默认头，其余 → 排序后的
// Cookie 头），底层用带 Chrome147 指纹与系统代理的传输。
func NewClient(cookies map[string]string, opts ...Option) (*Client, error) {
	cfg := clientConfig{baseURL: BaseURL}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.httpClient == nil {
		hc, err := fingerprint.New()
		if err != nil {
			return nil, fmt.Errorf("创建 HTTP 客户端失败: %w", err)
		}
		cfg.httpClient = hc
	}

	headers := make(http.Header)
	headers.Set("user-agent", UserAgent)
	headers.Set("referer", Referer)
	headers.Set("accept-language", AcceptLanguage)

	var pairs []string
	for name, value := range cookies {
		if !headerSafe(name) || !headerSafe(value) {
			// 不记录值（凭据）；Rust 侧也只记录名字。
			slog.Warn("cookie 含非法字符，忽略", "name", name)
			continue
		}
		if name == "x-csrf-token" {
			if value != "" {
				headers.Set("x-csrf-token", value)
			}
		} else if name != "" && value != "" {
			pairs = append(pairs, name+"="+value)
		}
	}
	sort.Strings(pairs)
	cookieHeader := ""
	if len(pairs) > 0 {
		cookieHeader = strings.Join(pairs, "; ")
	}

	slog.Debug("PixivClient 就绪", "default_headers", len(headers), "cookies", len(pairs))

	return &Client{
		http:           cfg.httpClient,
		baseURL:        cfg.baseURL,
		sem:            make(chan struct{}, Concurrency),
		defaultHeaders: headers,
		cookieHeader:   cookieHeader,
	}, nil
}

// triggerGlobalPause 置全队列暂停，pauseOn429 后自动恢复；重复触发以更晚的
// 截止时间生效。
func (c *Client) triggerGlobalPause() {
	slog.Warn("429 Rate Limit — 全队列暂停", "seconds", pauseOn429.Seconds())
	c.pause.trigger(pauseOn429)
}

// runGated 是限速 + 重试核心管线：取许可 → 等 429 闸门 → 最多 attempts 次
// 尝试（Auth/NotFound/RateLimit 立即终止）→ 无论成败在许可内 sleep 间隔。
func runGated[T any](ctx context.Context, c *Client, attempts int, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	if err := c.pause.wait(ctx); err != nil {
		return zero, err
	}

	var lastErr error
	for idx := range attempts {
		attemptCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		value, err := fn(attemptCtx)
		cancel()
		if err == nil {
			if sleepErr := sleepCtx(ctx, requestInterval); sleepErr != nil {
				return zero, sleepErr
			}
			return value, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		var pe *PixivError
		abort := errorsAsPixiv(err, &pe) && (pe.Kind == KindAuth || pe.Kind == KindNotFound || pe.Kind == KindRateLimit)
		if abort || idx+1 == attempts {
			break
		}
		wait := retryBackoff[min(idx, len(retryBackoff)-1)]
		slog.Info("重试请求", "attempt", idx+1, "attempts", attempts, "wait", wait.String())
		if sleepErr := sleepCtx(ctx, wait); sleepErr != nil {
			return zero, sleepErr
		}
	}
	_ = sleepCtx(ctx, requestInterval)
	if lastErr != nil {
		return zero, lastErr
	}
	return zero, &PixivError{Kind: KindNetwork, Detail: "请求失败"}
}

func errorsAsPixiv(err error, target **PixivError) bool {
	return errors.As(err, target)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// buildRequest 构造请求：默认头缺省才补，ajax 请求额外带 Cookie。
func (c *Client) buildRequest(ctx context.Context, method, rawURL string, body io.Reader, withCookies bool) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	for name, values := range c.defaultHeaders {
		if req.Header.Get(name) == "" {
			req.Header[name] = append([]string(nil), values...)
		}
	}
	if withCookies && c.cookieHeader != "" {
		req.Header.Set("cookie", c.cookieHeader)
	}
	return req, nil
}

// newDownloadRequest 构造下载请求：`.default_headers(false)` 语义——不带
// csrf/Cookie，也不注入浏览器默认头，只保留 UA/Referer/Accept-Language。
func (c *Client) newDownloadRequest(ctx context.Context, rawURL string) (*http.Request, error) {
	ctx = fingerprint.WithoutBrowserDefaults(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("user-agent", UserAgent)
	req.Header.Set("referer", Referer)
	req.Header.Set("accept-language", AcceptLanguage)
	return req, nil
}

// sendAjax 发 ajax GET（带 Cookie 头），非 200 分类；429 触发全队列暂停。
func (c *Client) sendAjax(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := c.buildRequest(ctx, http.MethodGet, rawURL, nil, true)
	if err != nil {
		return nil, &PixivError{Kind: KindClient, Detail: err.Error()}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, networkErr(err, rawURL)
	}
	return classifyResponse(resp, rawURL, c)
}

func classifyResponse(resp *http.Response, rawURL string, c *Client) (*http.Response, error) {
	slog.Debug("响应", "url", maskURL(rawURL), "status", resp.StatusCode)
	if err := classifyStatus(resp.StatusCode); err != nil {
		_ = resp.Body.Close()
		if resp.StatusCode == 429 && c != nil {
			c.triggerGlobalPause()
		}
		return nil, err
	}
	return resp, nil
}

// sendDownload 发下载 GET（只带 Referer，不带 pixiv 凭据），先做 pximg 白名单。
func (c *Client) sendDownload(ctx context.Context, rawURL string) (*http.Response, error) {
	if !isAllowedPximgURL(rawURL) {
		return nil, &PixivError{Kind: KindClient, Detail: "下载地址不在 pximg HTTPS 白名单"}
	}
	req, err := c.newDownloadRequest(ctx, rawURL)
	if err != nil {
		return nil, &PixivError{Kind: KindClient, Detail: err.Error()}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, networkErr(err, rawURL)
	}
	return classifyResponse(resp, rawURL, c)
}

// GetJSON GET `{BASE_URL}{path}` 并返回 body 字段（无 body 时返回整个对象）。
// JSON 解析在重试管线之外（解析失败不重试）。
func (c *Client) GetJSON(ctx context.Context, path string) (any, error) {
	rawURL := c.baseURL + path
	text, err := runGated(ctx, c, MaxRetries, func(ctx context.Context) (string, error) {
		resp, err := c.sendAjax(ctx, rawURL)
		if err != nil {
			return "", err
		}
		data, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return "", networkErr(readErr, rawURL)
		}
		return string(data), nil
	})
	if err != nil {
		return nil, err
	}
	body, err := decodeJSON([]byte(text))
	if err != nil {
		return nil, &PixivError{Kind: KindClient, Detail: "Pixiv 响应不是有效 JSON: " + err.Error()}
	}
	return extractAjaxBody(body)
}

// PostJSON POST `{BASE_URL}{path}`（JSON body + x-csrf-token），镜像 get_json
// 的 cookie/闸门/重试/限速/error-body 语义。
func (c *Client) PostJSON(ctx context.Context, path, csrfToken string, body any) (any, error) {
	rawURL := c.baseURL + path
	payload, err := marshalJSON(body)
	if err != nil {
		return nil, &PixivError{Kind: KindClient, Detail: "请求体序列化失败: " + err.Error()}
	}
	text, err := runGated(ctx, c, MaxRetries, func(ctx context.Context) (string, error) {
		req, reqErr := c.buildRequest(ctx, http.MethodPost, rawURL, bytes.NewReader(payload), true)
		if reqErr != nil {
			return "", &PixivError{Kind: KindClient, Detail: reqErr.Error()}
		}
		req.Header.Set("content-type", "application/json")
		req.Header.Set("x-csrf-token", csrfToken)
		resp, sendErr := c.http.Do(req)
		if sendErr != nil {
			return "", networkErr(sendErr, rawURL)
		}
		resp, sendErr = classifyResponse(resp, rawURL, c)
		if sendErr != nil {
			return "", sendErr
		}
		data, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return "", networkErr(readErr, rawURL)
		}
		return string(data), nil
	})
	if err != nil {
		return nil, err
	}
	parsed, err := decodeJSON([]byte(text))
	if err != nil {
		return nil, &PixivError{Kind: KindClient, Detail: "Pixiv 响应不是有效 JSON: " + err.Error()}
	}
	return extractAjaxBody(parsed)
}

// sendFormOnce 发一次 form 请求；2xx/3xx 放行（旧式表单端点用 302 表示成功）。
func (c *Client) sendFormOnce(ctx context.Context, rawURL string, csrfToken *string, form string) (string, error) {
	req, err := c.buildRequest(ctx, http.MethodPost, rawURL, strings.NewReader(form), true)
	if err != nil {
		return "", &PixivError{Kind: KindClient, Detail: err.Error()}
	}
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	if csrfToken != nil {
		req.Header.Set("x-csrf-token", *csrfToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", networkErr(err, rawURL)
	}
	slog.Debug("表单响应", "url", maskURL(rawURL), "status", resp.StatusCode)
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		if resp.StatusCode == 429 {
			c.triggerGlobalPause()
		}
		if err := classifyStatus(resp.StatusCode); err != nil {
			return "", err
		}
		return "", &PixivError{Kind: KindClient, Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	data, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return "", networkErr(readErr, rawURL)
	}
	return string(data), nil
}

// PostForm POST form 体（`application/x-www-form-urlencoded`），带重试。
func (c *Client) PostForm(ctx context.Context, path string, csrfToken *string, form string) (string, error) {
	rawURL := c.baseURL + path
	return runGated(ctx, c, MaxRetries, func(ctx context.Context) (string, error) {
		return c.sendFormOnce(ctx, rawURL, csrfToken, form)
	})
}

// PostFormOnce 是不重试变体：确定性 4xx 不应退避重试（关注/取关端点）。
func (c *Client) PostFormOnce(ctx context.Context, path string, csrfToken *string, form string) (string, error) {
	rawURL := c.baseURL + path
	return runGated(ctx, c, 1, func(ctx context.Context) (string, error) {
		return c.sendFormOnce(ctx, rawURL, csrfToken, form)
	})
}

// DownloadBytes 下载二进制（i.pximg.net 原图 / ugoira zip），与 ajax 共用
// 限速/重试/429 暂停；空 body → Client 错误。
func (c *Client) DownloadBytes(ctx context.Context, rawURL string) ([]byte, error) {
	data, err := runGated(ctx, c, MaxRetries, func(ctx context.Context) ([]byte, error) {
		resp, err := c.sendDownload(ctx, rawURL)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, networkErr(readErr, rawURL)
		}
		return body, nil
	})
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, &PixivError{Kind: KindClient, Detail: "响应无内容: " + maskURL(rawURL)}
	}
	return data, nil
}

// DownloadBytesUngated 与 DownloadBytes 同语义，但不占 ajax 信号量、不等
// 429 闸门、不做请求间隔限速（供 image_proxy 的独立闸门使用）。
func (c *Client) DownloadBytesUngated(ctx context.Context, rawURL string) ([]byte, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := c.sendDownload(attemptCtx, rawURL)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, networkErr(readErr, rawURL)
	}
	if len(data) == 0 {
		return nil, &PixivError{Kind: KindClient, Detail: "响应无内容: " + maskURL(rawURL)}
	}
	return data, nil
}

// GetJSONProbe 登录态探测专用：保留 HTTP 状态码（4xx/5xx 也作为 Ok 返回），
// 只有网络错误走重试管线。parsed 表示响应体是合法 JSON；非法 JSON 时 body
// 为 nil（此时调用方应按 Csrf 分类，而不是 Invalid）。
func (c *Client) GetJSONProbe(ctx context.Context, path string) (status int, body any, parsed bool, err error) {
	rawURL := c.baseURL + path
	type probeResult struct {
		status int
		text   string
	}
	res, err := runGated(ctx, c, MaxRetries, func(ctx context.Context) (probeResult, error) {
		req, reqErr := c.buildRequest(ctx, http.MethodGet, rawURL, nil, true)
		if reqErr != nil {
			return probeResult{}, &PixivError{Kind: KindClient, Detail: reqErr.Error()}
		}
		resp, sendErr := c.http.Do(req)
		if sendErr != nil {
			return probeResult{}, networkErr(sendErr, rawURL)
		}
		defer resp.Body.Close()
		slog.Debug("探测响应", "url", maskURL(rawURL), "status", resp.StatusCode)
		data, _ := io.ReadAll(resp.Body) // 读失败按空串处理（对齐 Rust unwrap_or_default）
		return probeResult{status: resp.StatusCode, text: string(data)}, nil
	})
	if err != nil {
		return 0, nil, false, err
	}
	body, parseErr := decodeJSON([]byte(res.text))
	if parseErr != nil {
		return res.status, nil, false, nil
	}
	return res.status, body, true, nil
}

// HTTPClient 暴露底层客户端（仅供诊断/复用，不应绕过限速语义）。
func (c *Client) HTTPClient() *http.Client { return c.http }

// BaseURL 返回当前主站前缀。
func (c *Client) BaseURL() string { return c.baseURL }

// pauseGate 是 429 全队列暂停闸门。
type pauseGate struct {
	mu    sync.Mutex
	until time.Time
	wake  chan struct{}
}

func (g *pauseGate) trigger(d time.Duration) {
	g.mu.Lock()
	g.until = time.Now().Add(d)
	if g.wake == nil {
		g.wake = make(chan struct{})
	}
	w := g.wake
	g.mu.Unlock()
	time.AfterFunc(d, func() { g.expire(w) })
}

func (g *pauseGate) expire(w chan struct{}) {
	g.mu.Lock()
	if g.wake != w {
		g.mu.Unlock()
		return
	}
	if remain := time.Until(g.until); remain > 0 {
		g.mu.Unlock()
		time.AfterFunc(remain, func() { g.expire(w) })
		return
	}
	close(w)
	g.wake = nil
	g.mu.Unlock()
}

func (g *pauseGate) wait(ctx context.Context) error {
	for {
		g.mu.Lock()
		wake := g.wake
		paused := wake != nil && time.Now().Before(g.until)
		g.mu.Unlock()
		if !paused {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
	}
}

func (g *pauseGate) paused() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.wake != nil && time.Now().Before(g.until)
}
