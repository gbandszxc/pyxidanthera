package fingerprint

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/bogdanfinn/fhttp/http2"
)

// TestChrome147ProfileParams 固化 wreq-util Chrome147 的 HTTP/2 目标参数。
// 这些值是 pixiv 风控输入的一部分，任何一项漂移都可能改变指纹。
func TestChrome147ProfileParams(t *testing.T) {
	p := chrome147Profile()
	order := p.GetSettingsOrder()
	wantOrder := []http2.SettingID{
		http2.SettingHeaderTableSize,
		http2.SettingEnablePush,
		http2.SettingMaxConcurrentStreams,
		http2.SettingInitialWindowSize,
		http2.SettingMaxFrameSize,
		http2.SettingMaxHeaderListSize,
		http2.SettingEnableConnectProtocol,
		http2.SettingNoRFC7540Priorities,
	}
	if len(order) != len(wantOrder) {
		t.Fatalf("SETTINGS 数量 = %d, want %d", len(order), len(wantOrder))
	}
	for i := range order {
		if order[i] != wantOrder[i] {
			t.Fatalf("SETTINGS[%d] = %v, want %v", i, order[i], wantOrder[i])
		}
	}
	settings := p.GetSettings()
	want := map[http2.SettingID]uint32{
		http2.SettingHeaderTableSize:       65536,
		http2.SettingEnablePush:            0,
		http2.SettingMaxConcurrentStreams:  1000,
		http2.SettingInitialWindowSize:     6291456,
		http2.SettingMaxFrameSize:          16384,
		http2.SettingMaxHeaderListSize:     262144,
		http2.SettingEnableConnectProtocol: 1,
		http2.SettingNoRFC7540Priorities:   1,
	}
	for id, wantVal := range want {
		if got := settings[id]; got != wantVal {
			t.Errorf("SETTING %v = %d, want %d", id, got, wantVal)
		}
	}
	if got := p.GetConnectionFlow(); got != 15728640 {
		t.Errorf("connectionFlow = %d, want 15728640", got)
	}
	gotPseudo := p.GetPseudoHeaderOrder()
	wantPseudo := []string{":method", ":authority", ":scheme", ":path"}
	if len(gotPseudo) != len(wantPseudo) {
		t.Fatalf("pseudo order = %v, want %v", gotPseudo, wantPseudo)
	}
	for i := range wantPseudo {
		if gotPseudo[i] != wantPseudo[i] {
			t.Fatalf("pseudo[%d] = %q, want %q", i, gotPseudo[i], wantPseudo[i])
		}
	}
	hp := p.GetHeaderPriority()
	if hp == nil || hp.StreamDep != 0 || hp.Weight != 219 || !hp.Exclusive {
		t.Errorf("header priority = %+v, want {StreamDep:0 Weight:219 Exclusive:true}", hp)
	}
	if !strings.Contains(p.GetClientHelloStr(), "146") {
		t.Error("TLS ClientHello 应取 chrome_146（最接近 Chrome147 的可用版本）")
	}
}

func TestDefaultHeadersRespectOverrides(t *testing.T) {
	// 穷举调用者已经提供的默认头子集。大小写不同时也只能有一个值。
	for mask := range 1 << len(browserDefaultHeaders) {
		src := make(http.Header)
		for i, d := range browserDefaultHeaders {
			if mask&(1<<i) != 0 {
				src.Set(d.name, "custom")
			}
		}
		h := cloneHeader(src)
		applyBrowserDefaults(h)
		ensureOrderKeys(h)
		if len(h) != len(browserDefaultHeaders)+2 || !slices.Equal(h[fhttp.HeaderOrderKey], defaultHeaderOrder) {
			t.Fatalf("重复头或顺序错误，mask=%d", mask)
		}
		for i, d := range browserDefaultHeaders {
			if defaultHeaderOrder[i] != d.name {
				t.Fatalf("默认头顺序与插入顺序不同，index=%d", i)
			}
			if mask&(1<<i) != 0 {
				if h[http.CanonicalHeaderKey(d.name)][0] != "custom" {
					t.Fatalf("覆盖调用方的 %s", d.name)
				}
			} else if h[d.name][0] != d.value {
				t.Fatalf("缺少 %s", d.name)
			}
		}
		again := cloneHeader(http.Header(h))
		applyBrowserDefaults(again)
		ensureOrderKeys(again)
		if !reflect.DeepEqual(again, h) {
			t.Fatalf("重复补全改变了头，mask=%d", mask)
		}
		for _, values := range again {
			values[0] = "changed"
		}
		if !slices.Equal(h[fhttp.HeaderOrderKey], defaultHeaderOrder) {
			t.Fatal("修改克隆污染请求头顺序")
		}
		for key := range src {
			if src.Get(key) != "custom" {
				t.Fatal("修改克隆污染调用方")
			}
		}
	}
}

// tlsServer 启动启用 HTTP/2 的本机 TLS 服务。
func tlsServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func mustClient(t *testing.T, opts ...Option) *http.Client {
	t.Helper()
	opts = append(opts, WithInsecureSkipVerify())
	c, err := New(opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// TestBrowserDefaultsAndOptOut 验证浏览器默认头注入与 pixiv 下载用的关闭开关。
func TestBrowserDefaultsAndOptOut(t *testing.T) {
	var mu sync.Mutex
	var seen http.Header
	srv := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Clone()
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	hdr := func(name string) string {
		mu.Lock()
		defer mu.Unlock()
		return seen.Get(name)
	}

	c := mustClient(t, WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil }))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/ajax/illust/1", nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if got := hdr("User-Agent"); got != Chrome147UserAgent {
		t.Errorf("User-Agent = %q", got)
	}
	if got := hdr("sec-ch-ua"); got != Chrome147SecCHUA {
		t.Errorf("sec-ch-ua = %q", got)
	}
	if got := hdr("sec-ch-ua-platform"); got != `"macOS"` {
		t.Errorf("sec-ch-ua-platform = %q", got)
	}
	if got := hdr("priority"); got != "u=0, i" {
		t.Errorf("priority = %q", got)
	}
	if got := hdr("Accept-Encoding"); got != "" {
		t.Errorf("不应发送 Accept-Encoding（wreq emulation-compression 未启用）: %q", got)
	}

	// 显式关闭默认头：下载通道只带 UA/Referer/Accept-Language。
	ctx := WithoutBrowserDefaults(context.Background())
	req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/img.jpg", nil)
	req2.Header.Set("User-Agent", Chrome147UserAgent)
	req2.Header.Set("Referer", "https://www.pixiv.net/")
	req2.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	resp2, err := c.Do(req2)
	if err != nil {
		t.Fatalf("Do(no defaults): %v", err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()
	if got := hdr("sec-ch-ua"); got != "" {
		t.Errorf("关闭默认头后不应有 sec-ch-ua: %q", got)
	}
	if got := hdr("Cookie"); got != "" {
		t.Errorf("下载请求不应带 Cookie: %q", got)
	}
}

// TestStreamingAndCancel 验证响应体逐块到达，ctx 取消立即中断读取。
func TestStreamingAndCancel(t *testing.T) {
	release := make(chan struct{})
	firstWritten := make(chan struct{})
	srv := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Errorf("服务端不支持 Flush")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: one\n\n")
		fl.Flush()
		close(firstWritten)
		<-release
		_, _ = io.WriteString(w, "data: two\n\n")
		fl.Flush()
	}))
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := mustClient(t, WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil }))
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/sse", nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	br := bufio.NewReader(resp.Body)
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		line, err := br.ReadString('\n')
		if err != nil {
			errCh <- err
			return
		}
		lineCh <- line
	}()
	select {
	case line := <-lineCh:
		if line != "data: one\n" {
			t.Errorf("首帧 = %q", line)
		}
	case err := <-errCh:
		t.Fatalf("读取首帧失败: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("首帧未到达：响应体没有逐块返回")
	}
	// 吃掉帧间空行，避免取消后被误判为「仍读到数据」。
	if blank, err := br.ReadString('\n'); err != nil || blank != "\n" {
		t.Fatalf("帧分隔行 = %q, %v", blank, err)
	}
	select {
	case <-firstWritten:
	default:
		t.Fatal("首帧到达前服务端未 flush")
	}

	start := time.Now()
	cancel()
	readDone := make(chan error, 1)
	go func() {
		_, err := br.ReadString('\n')
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if err == nil {
			t.Fatal("取消后仍读到数据")
		}
		if time.Since(start) > time.Second {
			t.Fatalf("取消未立即生效：耗时 %v", time.Since(start))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后读取未返回：ctx 取消未传到响应体")
	}
}

// startConnectProxy 启动一个仅支持 CONNECT 的本机代理，返回代理 URL 与命中计数。
func startConnectProxy(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		count.Add(1)
		targetConn, err := net.DialTimeout("tcp", r.Host, 5*time.Second)
		if err != nil {
			http.Error(w, "dial target failed", http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = targetConn.Close()
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			_ = targetConn.Close()
			return
		}
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() {
			defer clientConn.Close()
			defer targetConn.Close()
			_, _ = io.Copy(clientConn, targetConn)
		}()
		go func() {
			defer clientConn.Close()
			defer targetConn.Close()
			_, _ = io.Copy(targetConn, clientConn)
		}()
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &count
}

func targetCounterHandler(t *testing.T, hits *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
}

// TestProxyConnectAndDirect 覆盖 CONNECT 代理与直连两条拨号路径。
func TestProxyConnectAndDirect(t *testing.T) {
	var targetHits atomic.Int32
	target := tlsServer(t, targetCounterHandler(t, &targetHits))
	proxyURL, proxyHits := startConnectProxy(t)
	parsed, _ := url.Parse(proxyURL)

	proxied := mustClient(t, WithProxy(func(*http.Request) (*url.URL, error) { return parsed, nil }))
	resp, err := proxied.Get(target.URL + "/x")
	if err != nil {
		t.Fatalf("经代理请求失败: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != `{"ok":true}` {
		t.Fatalf("经代理响应异常: %d %q", resp.StatusCode, body)
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("代理 CONNECT 次数 = %d, want 1", proxyHits.Load())
	}

	direct := mustClient(t, WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil }))
	resp, err = direct.Get(target.URL + "/y")
	if err != nil {
		t.Fatalf("直连请求失败: %v", err)
	}
	_ = resp.Body.Close()
	if proxyHits.Load() != 1 {
		t.Fatalf("直连不应命中代理，CONNECT 次数 = %d", proxyHits.Load())
	}
	if targetHits.Load() != 2 {
		t.Fatalf("目标命中 = %d, want 2", targetHits.Load())
	}
}

// TestProxyCancel 验证经 CONNECT 隧道的请求被 ctx 超时立即中断。
func TestProxyCancel(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	target := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-gate
	}))
	proxyURL, _ := startConnectProxy(t)
	parsed, _ := url.Parse(proxyURL)
	c := mustClient(t, WithProxy(func(*http.Request) (*url.URL, error) { return parsed, nil }))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target.URL+"/slow", nil)
	start := time.Now()
	_, err := c.Do(req)
	if err == nil {
		t.Fatal("超时请求应失败")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("ctx 超时未及时中断：%v", time.Since(start))
	}
}

// TestRedirectDefaultsToNoFollow 验证 wreq 默认不跟随重定向（pixiv 依赖 302 语义）。
func TestRedirectDefaultsToNoFollow(t *testing.T) {
	var finalHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/final", http.StatusFound)
	})
	mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
		finalHits.Add(1)
		_, _ = io.WriteString(w, "final")
	})
	srv := tlsServer(t, mux)
	proxyNil := WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil })

	c := mustClient(t, proxyNil)
	resp, err := c.Get(srv.URL + "/start")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("默认应返回 302，实际 %d", resp.StatusCode)
	}
	if finalHits.Load() != 0 {
		t.Fatalf("默认不应跟随重定向，/final 命中 %d", finalHits.Load())
	}

	c2 := mustClient(t, proxyNil, WithRedirectLimit(1))
	resp2, err := c2.Get(srv.URL + "/start")
	if err != nil {
		t.Fatalf("Do(follow): %v", err)
	}
	body, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != 200 || string(body) != "final" {
		t.Fatalf("跟随重定向后应为 200 final，实际 %d %q", resp2.StatusCode, body)
	}
	if finalHits.Load() != 1 {
		t.Fatalf("/final 命中 = %d, want 1", finalHits.Load())
	}
}

// TestProxyResolutionError 验证代理解析失败会中止请求而不是静默直连。
func TestProxyResolutionError(t *testing.T) {
	var hits atomic.Int32
	target := tlsServer(t, targetCounterHandler(t, &hits))
	proxyNil := WithProxy(func(*http.Request) (*url.URL, error) {
		return nil, &net.OpError{Op: "proxy", Err: io.ErrUnexpectedEOF}
	})
	c := mustClient(t, proxyNil)
	_, err := c.Get(target.URL + "/x")
	if err == nil {
		t.Fatal("代理解析失败时不应发出请求")
	}
	if hits.Load() != 0 {
		t.Fatalf("代理解析失败时不应直连目标，命中 %d", hits.Load())
	}
}

// TestTransportPostBody 验证请求体在转 fhttp 后完整送达（含 Content-Length）。
func TestTransportPostBody(t *testing.T) {
	var gotBody []byte
	var gotMethod, gotCL string
	srv := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCL = r.Header.Get("Content-Length")
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	c := mustClient(t, WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil }))
	payload := strings.Repeat("表单正文", 100)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/submit", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("Do POST: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if gotMethod != http.MethodPost || string(gotBody) != payload {
		t.Fatalf("method=%q bodyLen=%d want %d", gotMethod, len(gotBody), len(payload))
	}
	if gotCL != fmt.Sprint(len(payload)) {
		t.Errorf("Content-Length = %q, want %d", gotCL, len(payload))
	}
}
