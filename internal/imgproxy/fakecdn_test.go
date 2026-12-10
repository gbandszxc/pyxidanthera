package imgproxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

// fakeCDN 是 httptest TLS 服务器 + URL 重写传输：pximg 白名单要求 https 与
// *.pximg.net，测试把请求重写到本机 TLS 端口，不触碰真实网络。
type fakeCDN struct {
	srv      *httptest.Server
	hits     atomic.Int64
	mu       sync.Mutex
	bodies   map[string][]byte
	statuses map[string]int
	// block 非 nil 时，处理器在计数后等待该 channel 关闭（制造慢 CDN）。
	block chan struct{}
}

func newFakeCDN(t *testing.T) *fakeCDN {
	t.Helper()
	f := &fakeCDN{bodies: map[string][]byte{}, statuses: map[string]int{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if f.block != nil {
			<-f.block
		}
		f.mu.Lock()
		body, hasBody := f.bodies[r.URL.Path]
		status := f.statuses[r.URL.Path]
		f.mu.Unlock()
		if status == 0 {
			if hasBody {
				status = http.StatusOK
			} else {
				status = http.StatusNotFound
			}
		}
		w.WriteHeader(status)
		if status == http.StatusOK && len(body) > 0 {
			_, _ = w.Write(body)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCDN) setBody(path string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies[path] = body
}

func (f *fakeCDN) setStatus(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[path] = status
}

func (f *fakeCDN) client(t *testing.T) *pixiv.Client {
	t.Helper()
	parsed, err := url.Parse(f.srv.URL)
	if err != nil {
		t.Fatalf("解析测试服务器地址失败: %v", err)
	}
	client, err := pixiv.NewClient(nil, pixiv.WithHTTPClient(&http.Client{
		Transport: rewriteTransport{base: f.srv.Client().Transport, target: parsed},
	}))
	if err != nil {
		t.Fatalf("构造测试客户端失败: %v", err)
	}
	return client
}

// rewriteTransport 把所有请求改写到测试服务器（保留路径）。
type rewriteTransport struct {
	base   http.RoundTripper
	target *url.URL
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	rewritten := *req.URL
	rewritten.Scheme = rt.target.Scheme
	rewritten.Host = rt.target.Host
	clone.URL = &rewritten
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}
