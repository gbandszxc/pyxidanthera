// Package fingerprint 提供带 Chrome 指纹与系统代理的 HTTP 传输。
//
// Rust 侧 pixiv 客户端用 wreq 的 Emulation::Chrome147：TLS ClientHello、HTTP/2
// SETTINGS 顺序/值、pseudo 头顺序与浏览器默认头都参与 pixiv 的风控判定。
// Go 侧用 tls-client 的 utls ClientHello（chrome_146，最接近 147 的可用版本）
// 与自定义 ClientProfile 复刻 wreq-util Chrome147 的 HTTP/2 参数；系统代理
// 走 MyGo 的 netproxy（WinHTTP/PAC/环境变量），按每次拨号解析。
//
// 传输层不做请求级超时（tls-client 库级 deadline 关闭），所有超时/取消都由
// context 控制，保证 SSE/下载的响应体逐块到达。
package fingerprint

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/bogdanfinn/fhttp/http2"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	"github.com/egoist/mygo/netproxy"
	xproxy "golang.org/x/net/proxy"
)

// Chrome147UserAgent 是 wreq-util Chrome147（Windows）的 UA，与 Rust 侧
// pixiv/client.rs 的 USER_AGENT 常量逐字节一致。
const Chrome147UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36"

// Chrome147SecCHUA 是同一 profile 的 sec-ch-ua；v147 的 macOS/Linux/Windows
// 三个平台分支在 wreq-util 里是同一个值。
const Chrome147SecCHUA = `"Google Chrome";v="147", "Not.A/Brand";v="8", "Chromium";v="147"`

// 复刻 wreq-util `chrome/http2.rs` 的 chrome147 目标参数。Chrome147 实际复用
// v132 的 http2 配置（`chrome.rs:1700` 的 `v132::build_emulation`），wreq 的
// variant(3) 没有显式 max_concurrent_streams；这里按 go-deps §1 已实测的目标
// 值补齐 3:1000 与 5:16384，使 SETTINGS 顺序为 1,2,3,4,5,6,8,9。
var (
	chrome147Settings = map[http2.SettingID]uint32{
		http2.SettingHeaderTableSize:       65536,
		http2.SettingEnablePush:            0,
		http2.SettingMaxConcurrentStreams:  1000,
		http2.SettingInitialWindowSize:     6291456,
		http2.SettingMaxFrameSize:          16384,
		http2.SettingMaxHeaderListSize:     262144,
		http2.SettingEnableConnectProtocol: 1,
		http2.SettingNoRFC7540Priorities:   1,
	}
	chrome147SettingsOrder = []http2.SettingID{
		http2.SettingHeaderTableSize,
		http2.SettingEnablePush,
		http2.SettingMaxConcurrentStreams,
		http2.SettingInitialWindowSize,
		http2.SettingMaxFrameSize,
		http2.SettingMaxHeaderListSize,
		http2.SettingEnableConnectProtocol,
		http2.SettingNoRFC7540Priorities,
	}
	chrome147PseudoOrder = []string{":method", ":authority", ":scheme", ":path"}
	// wreq `headers_stream_dependency(StreamDependency(StreamId::zero(), 219, true))`
	// 对应 HEADERS 帧的 priority 参数（不产生 PRIORITY 帧）。
	chrome147HeaderPriority = &http2.PriorityParam{StreamDep: 0, Weight: 219, Exclusive: true}
	// wreq `initial_connection_window_size(15728640)` → Akamai 指纹第二段。
	chrome147ConnectionFlow = uint32(15728640)
)

// chrome147Profile 构造自定义 profile：utls ClientHello 取 tls-client 的
// chrome_146（147 不可用；147 与 132 共用 ClientHello，146 是同一代的最近版本），
// HTTP/2 层完整复刻 wreq-util Chrome147。
func chrome147Profile() profiles.ClientProfile {
	base := profiles.MappedTLSClients["chrome_146"]
	return profiles.NewClientProfile(
		base.GetClientHelloId(),
		chrome147Settings,
		chrome147SettingsOrder,
		chrome147PseudoOrder,
		chrome147ConnectionFlow,
		nil,
		chrome147HeaderPriority,
		0,
		false,
		nil, nil, 0, nil, false,
	)
}

// 浏览器默认头：wreq-util Chrome147 macOS 分支经
// header_initializer_with_zstd_priority 的输出（`src/emulate/profile/chrome.rs:1699`、
// `chrome/header.rs:39-58`）。平台的默认变体是 MacOS（`emulate.rs:182` 的
// define_enum! 默认项），且 Rust 侧 `.emulation(Emulation::Chrome147)` 未调用
// `.platform(...)`，因此实际发送 sec-ch-ua-platform = "macOS"，而 user-agent
// 被 pixiv/client.rs 的 default_headers 覆写成 Windows UA（自相矛盾但线上在用）。
// emulation-compression 未启用 → 没有 accept-encoding；upgrade-insecure-requests
// 在 wreq/wreq-util 中都不存在。
var browserDefaultHeaders = []struct{ name, value string }{
	{"sec-ch-ua", Chrome147SecCHUA},
	{"sec-ch-ua-mobile", "?0"},
	{"sec-ch-ua-platform", `"macOS"`},
	{"user-agent", Chrome147UserAgent},
	{"sec-fetch-dest", "document"},
	{"sec-fetch-mode", "navigate"},
	{"sec-fetch-site", "none"},
	{"accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"},
	{"accept-language", "en-US,en;q=0.9"},
	{"priority", "u=0, i"},
}

// defaultHeaderOrder 复刻 wreq 的 HeaderMap 插入序（http::HeaderMap 按插入序
// 迭代，即线上顺序）：emulation 头依次插入 → client.rs 的 default_headers 先
// 替换已有的 user-agent/accept-language（位置不变），再把 referer、
// x-csrf-token 追加到尾部。未列出的头由 fhttp 按名称排序追加。
var defaultHeaderOrder = []string{
	"sec-ch-ua",
	"sec-ch-ua-mobile",
	"sec-ch-ua-platform",
	"user-agent",
	"sec-fetch-dest",
	"sec-fetch-mode",
	"sec-fetch-site",
	"accept",
	"accept-language",
	"priority",
	"referer",
	"x-csrf-token",
	"cookie",
	"content-type",
}

type config struct {
	proxy              func(*http.Request) (*url.URL, error)
	redirectLimit      int // 0 = 不跟随（wreq 默认）；>0 = 最多跟随次数
	insecureSkipVerify bool
}

type noProxyCtxKey struct{}

// WithoutBrowserDefaults 让本次请求不注入浏览器默认头。pixiv 的下载请求
// （i.pximg.net）在 Rust 侧用 `.default_headers(false)` 清空默认头，仅保留
// UA/Referer/Accept-Language；此函数复刻该语义。
func WithoutBrowserDefaults(ctx context.Context) context.Context {
	return context.WithValue(ctx, noProxyCtxKey{}, true)
}

func browserDefaultsDisabled(ctx context.Context) bool {
	v, _ := ctx.Value(noProxyCtxKey{}).(bool)
	return v
}

// Option 配置指纹传输。
type Option func(*config)

// WithProxy 替换代理解析函数（默认 mygo 的 netproxy.Proxy）。函数返回 nil
// 表示直连。主要用于测试与需要自定义代理来源的调用方。
func WithProxy(f func(*http.Request) (*url.URL, error)) Option {
	return func(c *config) {
		if f != nil {
			c.proxy = f
		}
	}
}

// WithoutProxy 强制直连（等价 http.Transport 的 Proxy=nil）。本机回环由
// netproxy 自身短路，无需此选项；它用于明确不走任何系统代理的场景。
func WithoutProxy() Option {
	return func(c *config) { c.proxy = func(*http.Request) (*url.URL, error) { return nil, nil } }
}

// WithProxyURL 固定使用一个代理 URL（http/https/socks5）。
func WithProxyURL(raw string) Option {
	return func(c *config) {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" {
			c.proxy = func(*http.Request) (*url.URL, error) {
				return nil, fmt.Errorf("代理地址无效")
			}
			return
		}
		c.proxy = func(*http.Request) (*url.URL, error) { return parsed, nil }
	}
}

// WithRedirectLimit 允许最多 n 次重定向（0 = 不跟随，与 wreq 默认一致）。
func WithRedirectLimit(n int) Option {
	return func(c *config) {
		if n < 0 {
			n = 0
		}
		c.redirectLimit = n
	}
}

// WithInsecureSkipVerify 关闭证书校验。仅供测试（本机自签 TLS 服务）。
func WithInsecureSkipVerify() Option {
	return func(c *config) { c.insecureSkipVerify = true }
}

func newConfig(opts []Option) *config {
	c := &config{
		proxy:         netproxy.Proxy,
		redirectLimit: 0,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Transport 把 tls-client 的 fhttp 客户端适配为 http.RoundTripper。
type Transport struct {
	client tls_client.HttpClient
}

// NewTransport 返回指纹传输。超时与取消完全由请求 context 控制。
func NewTransport(opts ...Option) (http.RoundTripper, error) {
	cfg := newConfig(opts)
	return buildTransport(cfg)
}

func buildTransport(cfg *config) (*Transport, error) {
	options := []tls_client.HttpClientOption{
		tls_client.WithClientProfile(chrome147Profile()),
		tls_client.WithTimeoutMilliseconds(0),
		tls_client.WithNotFollowRedirects(),
		tls_client.WithDisableHttp3(),
		tls_client.WithTransportOptions(&tls_client.TransportOptions{DisableCompression: true}),
		tls_client.WithProxyDialerFactory(newDialerFactory(cfg.proxy)),
	}
	if cfg.insecureSkipVerify {
		options = append(options, tls_client.WithInsecureSkipVerify())
	}
	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
	if err != nil {
		return nil, fmt.Errorf("创建指纹 HTTP 客户端失败: %w", err)
	}
	return &Transport{client: client}, nil
}

// New 返回带指纹传输的 http.Client。默认不跟随重定向（wreq 默认），
// 也不设客户端级 Timeout（由调用方 context 控制）。
func New(opts ...Option) (*http.Client, error) {
	cfg := newConfig(opts)
	rt, err := buildTransport(cfg)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Transport: rt}
	if cfg.redirectLimit <= 0 {
		hc.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	} else {
		limit := cfg.redirectLimit
		hc.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
			if len(via) > limit {
				return fmt.Errorf("stopped after %d redirects", limit)
			}
			return nil
		}
	}
	return hc, nil
}

// RoundTrip 实现 http.RoundTripper：请求体先读完再转 fhttp，响应体原样
// 返回（逐块读取），Request 指回原请求。
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()

	var body []byte
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("读取请求体失败: %w", err)
		}
		body = data
	}

	var reader io.Reader
	if req.Body != nil {
		reader = bytes.NewReader(body)
	}
	freq, err := fhttp.NewRequestWithContext(ctx, req.Method, req.URL.String(), reader)
	if err != nil {
		return nil, err
	}
	if req.Body != nil {
		freq.ContentLength = int64(len(body))
		freq.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
	}
	freq.Host = req.Host
	freq.Close = req.Close
	freq.Header = cloneHeader(req.Header)

	if !browserDefaultsDisabled(ctx) {
		applyBrowserDefaults(freq.Header)
	}
	ensureOrderKeys(freq.Header)

	resp, err := t.client.Do(freq)
	if err != nil {
		return nil, err
	}
	header := toHTTPHeader(resp.Header)
	for _, k := range []string{fhttp.HeaderOrderKey, fhttp.PHeaderOrderKey} {
		delete(header, k)
	}
	return &http.Response{
		Status:        resp.Status,
		StatusCode:    resp.StatusCode,
		Proto:         resp.Proto,
		ProtoMajor:    resp.ProtoMajor,
		ProtoMinor:    resp.ProtoMinor,
		Header:        header,
		Body:          resp.Body,
		ContentLength: resp.ContentLength,
		Request:       req,
	}, nil
}

// CloseIdleConnections 关闭底层空闲连接。
func (t *Transport) CloseIdleConnections() {
	t.client.CloseIdleConnections()
}

// Close 释放底层资源（HTTP/3 关闭等；本传输禁用 HTTP/3）。
func (t *Transport) Close() {
	t.client.Close()
}

func cloneHeader(src http.Header) fhttp.Header {
	dst := make(fhttp.Header, len(src))
	for k, vv := range src {
		dst[k] = append([]string(nil), vv...)
	}
	return dst
}

func toHTTPHeader(src fhttp.Header) http.Header {
	dst := make(http.Header, len(src))
	for k, vv := range src {
		dst[k] = append([]string(nil), vv...)
	}
	return dst
}

func headerHas(h fhttp.Header, name string) bool {
	for k := range h {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func applyBrowserDefaults(h fhttp.Header) {
	for _, d := range browserDefaultHeaders {
		if !headerHas(h, d.name) {
			h[d.name] = []string{d.value}
		}
	}
}

func ensureOrderKeys(h fhttp.Header) {
	if !headerHas(h, fhttp.PHeaderOrderKey) {
		h[fhttp.PHeaderOrderKey] = append([]string(nil), chrome147PseudoOrder...)
	}
	if !headerHas(h, fhttp.HeaderOrderKey) {
		order := make([]string, 0, len(defaultHeaderOrder))
		order = append(order, defaultHeaderOrder...)
		h[fhttp.HeaderOrderKey] = order
	}
}

// dialerFactory 把 netproxy 的每请求解析接到 tls-client 的拨号层。
type dialerFactory struct {
	proxyFor func(*http.Request) (*url.URL, error)
}

func newDialerFactory(proxyFor func(*http.Request) (*url.URL, error)) tls_client.ProxyDialerFactory {
	f := &dialerFactory{proxyFor: proxyFor}
	return f.create
}

func (f *dialerFactory) create(_ string, timeout time.Duration, localAddr *net.TCPAddr, connectHeaders fhttp.Header, _ tls_client.Logger) (xproxy.ContextDialer, error) {
	d := &systemDialer{
		proxyFor:       f.proxyFor,
		timeout:        timeout,
		connectHeaders: connectHeaders,
	}
	d.direct.Timeout = timeout
	if localAddr != nil {
		d.direct.LocalAddr = localAddr
	}
	return d, nil
}

type systemDialer struct {
	direct         net.Dialer
	proxyFor       func(*http.Request) (*url.URL, error)
	timeout        time.Duration
	connectHeaders fhttp.Header
}

// resolveProxy 在 goroutine 中解析系统代理，保证 PAC 阻塞时 ctx 取消仍能返回。
func (d *systemDialer) resolveProxy(ctx context.Context, req *http.Request) (*url.URL, error) {
	type result struct {
		u   *url.URL
		err error
	}
	done := make(chan result, 1)
	go func() {
		u, err := d.proxyFor(req)
		done <- result{u: u, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-done:
		return r.u, r.err
	}
}

func (d *systemDialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

// DialContext 按每次拨号解析系统代理：nil → 直连；http/https → 自己发 CONNECT；
// socks5 → x/net/proxy。TLS 指纹由 tls-client 在返回的隧道上完成，代理只承载字节。
func (d *systemDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("不支持的拨号网络: %s", network)
	}
	req := &http.Request{URL: &url.URL{Scheme: "https", Host: addr}}
	proxyURL, err := d.resolveProxy(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("解析系统代理失败: %w", err)
	}
	if proxyURL == nil {
		return d.direct.DialContext(ctx, network, addr)
	}
	switch strings.ToLower(proxyURL.Scheme) {
	case "http", "https":
		return d.connectHTTPProxy(ctx, proxyURL, addr)
	case "socks5", "socks5h":
		return d.dialSOCKS5(ctx, proxyURL, network, addr)
	default:
		// netproxy 文档明确 SOCKS4 会被跳过；未知 scheme 直接报错而不是静默直连，
		// 否则用户的代理设置会被绕过（可能泄露真实 IP）。
		return nil, fmt.Errorf("不支持的代理协议: %s", proxyURL.Scheme)
	}
}

func proxyAddress(u *url.URL) string {
	host := u.Host
	if u.Port() != "" {
		return host
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return net.JoinHostPort(u.Hostname(), "443")
	case "socks5", "socks5h":
		return net.JoinHostPort(u.Hostname(), "1080")
	default:
		return net.JoinHostPort(u.Hostname(), "80")
	}
}

func (d *systemDialer) connectHTTPProxy(ctx context.Context, proxyURL *url.URL, target string) (net.Conn, error) {
	conn, err := d.direct.DialContext(ctx, "tcp", proxyAddress(proxyURL))
	if err != nil {
		return nil, fmt.Errorf("连接代理失败: %w", err)
	}
	if strings.EqualFold(proxyURL.Scheme, "https") {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: proxyURL.Hostname(), MinVersion: tls.VersionTLS12})
		if err := handshakeContext(ctx, tlsConn); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("代理 TLS 握手失败: %w", err)
		}
		conn = tlsConn
	}

	deadline := deadlineFor(ctx, d.timeout)
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })

	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Host: target},
		Host:   target,
		Header: make(http.Header),
	}
	req.Header.Set("Proxy-Connection", "keep-alive")
	for k, vv := range d.connectHeaders {
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}
	if proxyURL.User != nil {
		password, _ := proxyURL.User.Password()
		req.Header.Set("Proxy-Authorization", basicAuth(proxyURL.User.Username(), password))
	}
	if err := req.Write(conn); err != nil {
		stop()
		_ = conn.Close()
		return nil, fmt.Errorf("发送 CONNECT 失败: %w", err)
	}
	br := newBufferedConn(conn)
	resp, err := http.ReadResponse(br.reader, req)
	if err != nil {
		stop()
		_ = conn.Close()
		return nil, fmt.Errorf("读取 CONNECT 响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		stop()
		_ = conn.Close()
		return nil, fmt.Errorf("代理 CONNECT 返回 %s", resp.Status)
	}
	if !stop() {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	return br, nil
}

func (d *systemDialer) dialSOCKS5(ctx context.Context, proxyURL *url.URL, network, addr string) (net.Conn, error) {
	var auth *xproxy.Auth
	if proxyURL.User != nil {
		password, _ := proxyURL.User.Password()
		auth = &xproxy.Auth{User: proxyURL.User.Username(), Password: password}
	}
	dialer, err := xproxy.SOCKS5("tcp", proxyAddress(proxyURL), auth, &d.direct)
	if err != nil {
		return nil, fmt.Errorf("创建 SOCKS5 拨号器失败: %w", err)
	}
	if cd, ok := dialer.(xproxy.ContextDialer); ok {
		return cd.DialContext(ctx, network, addr)
	}
	return nil, fmt.Errorf("SOCKS5 拨号器不支持 context")
}

func handshakeContext(ctx context.Context, conn *tls.Conn) error {
	return conn.HandshakeContext(ctx)
}

func deadlineFor(ctx context.Context, timeout time.Duration) time.Time {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	if d, ok := ctx.Deadline(); ok && (deadline.IsZero() || d.Before(deadline)) {
		deadline = d
	}
	return deadline
}

func basicAuth(user, proxySecret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+proxySecret))
}

// bufferedConn 保留 CONNECT 响应读取时 bufio 预读进隧道的字节。
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func newBufferedConn(conn net.Conn) *bufferedConn {
	return &bufferedConn{Conn: conn, reader: bufio.NewReader(conn)}
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	if c.reader != nil && c.reader.Buffered() > 0 {
		return c.reader.Read(p)
	}
	return c.Conn.Read(p)
}

func (c *bufferedConn) Close() error {
	if c.reader != nil {
		c.reader = nil
	}
	return c.Conn.Close()
}
