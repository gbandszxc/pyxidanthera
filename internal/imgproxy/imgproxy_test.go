package imgproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

// imageTarget 把 pximg URL 编码成协议请求地址（模拟前端 encodeURIComponent）。
func imageTarget(rawURL string) string {
	return "http://pixiv-img.localhost/" + url.QueryEscape(rawURL)
}

func serveImage(p *ImageProxy, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	p.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

// waitFor 轮询等待条件成立。
func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// waitInflightEmpty 等待后台落盘与在途条目回收完成（测试目录清理前必须等待）。
func waitInflightEmpty(t *testing.T, p *ImageProxy) {
	t.Helper()
	waitFor(t, func() bool {
		p.inflightMu.Lock()
		defer p.inflightMu.Unlock()
		return len(p.inflight) == 0
	}, "在途条目回收")
}

func TestHandleRejectsNonWhitelistWith403(t *testing.T) {
	p := New(WithCacheDir(t.TempDir()))
	response := serveImage(p, imageTarget("https://evil.example.com/a.jpg"))
	if response.Code != http.StatusForbidden {
		t.Fatalf("状态码 = %d，期望 403", response.Code)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q，期望 no-store", got)
	}
}

func TestHandleServesFromCacheWithoutNetwork(t *testing.T) {
	dir := t.TempDir()
	rawURL := "https://i.pximg.net/img/a.jpg"
	// 缓存文件必须写在 dir 下，路径由缓存键决定。
	if err := writeCacheFile(filepath.Join(dir, cacheKey(rawURL)), []byte("JPEGBYTES")); err != nil {
		t.Fatal(err)
	}
	p := New(WithCacheDir(dir)) // 不注入客户端：命中不应触发网络。
	response := serveImage(p, imageTarget(rawURL))
	if response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", response.Code)
	}
	if got := response.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control = %q", got)
	}
	if !bytes.Equal(response.Body.Bytes(), []byte("JPEGBYTES")) {
		t.Errorf("响应体 = %q", response.Body.String())
	}
}

func TestHandleNotFoundFromCDNIs404(t *testing.T) {
	cdn := newFakeCDN(t)
	cdn.setStatus("/img/missing.jpg", http.StatusNotFound)
	p := New(WithCacheDir(t.TempDir()), WithClient(cdn.client(t)))
	response := serveImage(p, imageTarget("https://i.pximg.net/img/missing.jpg"))
	if response.Code != http.StatusNotFound {
		t.Fatalf("状态码 = %d，期望 404", response.Code)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if hits := cdn.hits.Load(); hits != 1 {
		t.Errorf("终止态应只回源一次，实际 %d 次", hits)
	}
}

func TestHandleServerErrorRetriesThen502(t *testing.T) {
	cdn := newFakeCDN(t)
	cdn.setStatus("/img/failing.jpg", http.StatusInternalServerError)
	p := New(WithCacheDir(t.TempDir()), WithClient(cdn.client(t)))
	response := serveImage(p, imageTarget("https://i.pximg.net/img/failing.jpg"))
	if response.Code != http.StatusBadGateway {
		t.Fatalf("状态码 = %d，期望 502", response.Code)
	}
	if hits := cdn.hits.Load(); hits != 3 {
		t.Errorf("应尝试 3 次，实际 %d 次", hits)
	}
}

func TestConcurrentRequestsShareOneOriginFetch(t *testing.T) {
	const callers = 20
	rawURL := "https://i.pximg.net/img/coalesce.jpg"
	cdn := newFakeCDN(t)
	cdn.setBody("/img/coalesce.jpg", []byte("SHARED-IMAGE-BYTES"))
	cdn.block = make(chan struct{})
	dir := t.TempDir()
	p := New(WithCacheDir(dir), WithClient(cdn.client(t)))

	var wg sync.WaitGroup
	recorders := make([]*httptest.ResponseRecorder, callers)
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			recorders[idx] = serveImage(p, imageTarget(rawURL))
		}(i)
	}

	waitFor(t, func() bool { return cdn.hits.Load() >= 1 }, "首个回源请求")
	// 给其余请求足够时间登记到同一在途条目。
	time.Sleep(100 * time.Millisecond)
	close(cdn.block)
	wg.Wait()

	if hits := cdn.hits.Load(); hits != 1 {
		t.Fatalf("同一 URL 的并发请求应只回源 1 次，实际 %d 次", hits)
	}
	for i := range callers {
		if recorders[i].Code != http.StatusOK {
			t.Fatalf("第 %d 个响应状态 = %d", i, recorders[i].Code)
		}
		if !bytes.Equal(recorders[i].Body.Bytes(), []byte("SHARED-IMAGE-BYTES")) {
			t.Fatalf("第 %d 个响应体不一致: %q", i, recorders[i].Body.String())
		}
	}

	cachePath := filepath.Join(dir, cacheKey(rawURL))
	waitFor(t, func() bool {
		_, err := os.ReadFile(cachePath)
		return err == nil
	}, "后台缓存落盘")
	waitInflightEmpty(t, p)
	// 落盘后再请求：磁盘命中，不再回源。
	if response := serveImage(p, imageTarget(rawURL)); response.Code != http.StatusOK {
		t.Fatalf("缓存命中状态码 = %d", response.Code)
	}
	if hits := cdn.hits.Load(); hits != 1 {
		t.Fatalf("缓存命中不应回源，实际 %d 次", hits)
	}
}

func TestResponseReturnsBeforeCacheWriteAndSharesUntilPersisted(t *testing.T) {
	rawURL := "https://i.pximg.net/img/background-cache.jpg"
	cdn := newFakeCDN(t)
	cdn.setBody("/img/background-cache.jpg", []byte("IMG"))
	dir := t.TempDir()
	p := New(WithCacheDir(dir), WithClient(cdn.client(t)))

	// 阻塞后台落盘，验证响应不等缓存。
	p.writeMu.Lock()
	if response := serveImage(p, imageTarget(rawURL)); response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", response.Code)
	}
	if _, err := os.ReadFile(filepath.Join(dir, cacheKey(rawURL))); err == nil {
		t.Fatal("回传不应等待缓存落盘")
	}
	// 落盘期间同一 URL 仍共享已下载字节，不再次回源。
	if response := serveImage(p, imageTarget(rawURL)); response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", response.Code)
	}
	p.writeMu.Unlock()

	cachePath := filepath.Join(dir, cacheKey(rawURL))
	waitFor(t, func() bool {
		data, err := os.ReadFile(cachePath)
		return err == nil && bytes.Equal(data, []byte("IMG"))
	}, "后台缓存落盘")
	if hits := cdn.hits.Load(); hits != 1 {
		t.Fatalf("缓存写入期间不应再次下载，实际回源 %d 次", hits)
	}
	waitInflightEmpty(t, p)
}

func TestSaturatedCacheQueueReturnsImageWithoutCaching(t *testing.T) {
	rawURL := "https://i.pximg.net/img/saturated.jpg"
	cdn := newFakeCDN(t)
	cdn.setBody("/img/saturated.jpg", []byte("IMG"))
	dir := t.TempDir()
	p := New(WithCacheDir(dir), WithClient(cdn.client(t)))
	for range cachePendingLimit {
		p.pending <- struct{}{}
	}
	if response := serveImage(p, imageTarget(rawURL)); response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", response.Code)
	}
	if _, err := os.ReadFile(filepath.Join(dir, cacheKey(rawURL))); err == nil {
		t.Fatal("缓存队列满时应跳过缓存")
	}
	waitFor(t, func() bool {
		p.inflightMu.Lock()
		defer p.inflightMu.Unlock()
		return len(p.inflight) == 0
	}, "在途条目回收")
}

func TestCoalescePropagatesFailureToWaiters(t *testing.T) {
	const callers = 4
	rawURL := "https://i.pximg.net/img/fail.jpg"
	cdn := newFakeCDN(t)
	cdn.setStatus("/img/fail.jpg", http.StatusNotFound)
	cdn.block = make(chan struct{})
	dir := t.TempDir()
	p := New(WithCacheDir(dir), WithClient(cdn.client(t)))

	var wg sync.WaitGroup
	codes := make([]int, callers)
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			codes[idx] = serveImage(p, imageTarget(rawURL)).Code
		}(i)
	}
	waitFor(t, func() bool { return cdn.hits.Load() >= 1 }, "首个回源请求")
	time.Sleep(50 * time.Millisecond)
	close(cdn.block)
	wg.Wait()

	if hits := cdn.hits.Load(); hits != 1 {
		t.Fatalf("失败结果也应共享，回源 %d 次", hits)
	}
	for i, code := range codes {
		if code != http.StatusNotFound {
			t.Fatalf("第 %d 个失败响应 = %d，期望 404", i, code)
		}
	}
}

func TestCoalesceDifferentURLsAreIndependent(t *testing.T) {
	cdn := newFakeCDN(t)
	cdn.setBody("/img/a.jpg", []byte("A"))
	cdn.setBody("/img/b.jpg", []byte("B"))
	dir := t.TempDir()
	p := New(WithCacheDir(dir), WithClient(cdn.client(t)))

	const callers = 2
	var wg sync.WaitGroup
	bodies := make([][]byte, callers)
	urls := []string{"https://i.pximg.net/img/a.jpg", "https://i.pximg.net/img/b.jpg"}
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			bodies[idx] = serveImage(p, imageTarget(urls[idx])).Body.Bytes()
		}(i)
	}
	wg.Wait()
	if hits := cdn.hits.Load(); hits != 2 {
		t.Fatalf("不同 URL 应各自取数，回源 %d 次", hits)
	}
	if !bytes.Equal(bodies[0], []byte("A")) || !bytes.Equal(bodies[1], []byte("B")) {
		t.Fatalf("响应体 = %q / %q", bodies[0], bodies[1])
	}
	waitInflightEmpty(t, p)
}

func TestCoalesceRefetchesAfterCompletion(t *testing.T) {
	rawURL := "https://i.pximg.net/img/refetch.jpg"
	cdn := newFakeCDN(t)
	cdn.setBody("/img/refetch.jpg", []byte("IMG"))
	dir := t.TempDir()
	p := New(WithCacheDir(dir), WithClient(cdn.client(t)))

	if response := serveImage(p, imageTarget(rawURL)); response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", response.Code)
	}
	cachePath := filepath.Join(dir, cacheKey(rawURL))
	waitFor(t, func() bool {
		_, err := os.ReadFile(cachePath)
		return err == nil
	}, "缓存落盘")
	waitInflightEmpty(t, p)
	if err := os.Remove(cachePath); err != nil {
		t.Fatal(err)
	}
	if response := serveImage(p, imageTarget(rawURL)); response.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", response.Code)
	}
	if hits := cdn.hits.Load(); hits != 2 {
		t.Fatalf("缓存被删除后应重新取数，实际回源 %d 次", hits)
	}
	waitInflightEmpty(t, p)
}

func TestCoalesceCancelledWaiterDoesNotCancelSharedFetch(t *testing.T) {
	rawURL := "https://i.pximg.net/img/cancel.jpg"
	cdn := newFakeCDN(t)
	cdn.setBody("/img/cancel.jpg", []byte("IMG"))
	cdn.block = make(chan struct{})
	dir := t.TempDir()
	p := New(WithCacheDir(dir), WithClient(cdn.client(t)))

	claimed := make(chan struct{})
	go func() {
		close(claimed)
		serveImage(p, imageTarget(rawURL))
	}()
	<-claimed
	waitFor(t, func() bool { return cdn.hits.Load() >= 1 }, "首个回源请求")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.coalesce(ctx, rawURL, filepath.Join(dir, cacheKey(rawURL)), DefaultMaxCacheBytes); err == nil {
		t.Fatal("已取消的等待者应返回错误")
	}
	close(cdn.block)
	waitFor(t, func() bool {
		p.inflightMu.Lock()
		defer p.inflightMu.Unlock()
		return cdn.hits.Load() == 1 && len(p.inflight) == 0
	}, "共享下载完成")
}

func TestClientPublication(t *testing.T) {
	for _, callers := range []int{1, 2, 16, 64} {
		for _, mode := range []string{"success", "failure", "injected"} {
			want := new(pixiv.Client)
			p := New()
			if mode == "injected" {
				p = New(WithClient(want))
			}
			var builds atomic.Int32
			failure := errors.New("fixture")
			p.newClient = func() (*pixiv.Client, error) {
				builds.Add(1)
				if mode == "failure" {
					return nil, failure
				}
				return want, nil
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			for range callers {
				wg.Go(func() {
					<-start
					got, err := p.httpClient()
					if mode == "failure" {
						if got != nil || !errors.Is(err, failure) {
							t.Error("构造错误未共享")
						}
					} else if got != want || err != nil {
						t.Error("并发获得了不同客户端")
					}
				})
			}
			close(start)
			wg.Wait()
			if builds.Load() != 1 && mode != "injected" || builds.Load() != 0 && mode == "injected" {
				t.Fatalf("%s/%d 次调用，构造 %d 次", mode, callers, builds.Load())
			}
		}
	}
}

func TestLazyClientInitializedOnceUnderConcurrency(t *testing.T) {
	const callers = 16
	cdn := newFakeCDN(t)
	urls := make([]string, callers)
	for i := range callers {
		path := fmt.Sprintf("/img/lazy-%d.jpg", i)
		cdn.setBody(path, []byte(fmt.Sprintf("BODY-%d", i)))
		urls[i] = "https://i.pximg.net" + path
	}
	client := cdn.client(t)
	var constructed atomic.Int64
	p := New(WithCacheDir(t.TempDir())) // 不注入 WithClient：走惰性初始化。
	p.newClient = func() (*pixiv.Client, error) {
		constructed.Add(1)
		// 放大并发首建的竞争窗口：旧实现（判空在 Once 外）会被 -race 捕获。
		time.Sleep(20 * time.Millisecond)
		return client, nil
	}

	var wg sync.WaitGroup
	codes := make([]int, callers)
	bodies := make([][]byte, callers)
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			response := serveImage(p, imageTarget(urls[idx]))
			codes[idx] = response.Code
			bodies[idx] = response.Body.Bytes()
		}(i)
	}
	wg.Wait()

	if got := constructed.Load(); got != 1 {
		t.Fatalf("惰性客户端构造 %d 次，期望恰好 1 次", got)
	}
	for i := range callers {
		if codes[i] != http.StatusOK {
			t.Fatalf("第 %d 个响应状态 = %d", i, codes[i])
		}
		if want := fmt.Sprintf("BODY-%d", i); string(bodies[i]) != want {
			t.Fatalf("第 %d 个响应体 = %q，期望 %q", i, bodies[i], want)
		}
	}
	waitInflightEmpty(t, p)
}

func TestShouldRetrySkipsTerminalErrors(t *testing.T) {
	terminal := []error{
		pixiv.ErrNotFound,
		pixiv.ErrAuth,
		pixiv.ErrRateLimit,
	}
	for _, err := range terminal {
		if shouldRetry(err) {
			t.Errorf("%v 不应重试", err)
		}
	}
	retryable := []error{
		&pixiv.PixivError{Kind: pixiv.KindServer},
		&pixiv.PixivError{Kind: pixiv.KindClient, Detail: "HTTP 400"},
		&pixiv.PixivError{Kind: pixiv.KindNetwork, Detail: "超时"},
	}
	for _, err := range retryable {
		if !shouldRetry(err) {
			t.Errorf("%v 应重试", err)
		}
	}
}
