package browse

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

type sessionTransport func(*http.Request) (*http.Response, error)

func (f sessionTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 多个浏览 API 各自构建客户端，但共享同一会话。检查首位等待者也可独立取消。
func TestSharedSessionCancellation(t *testing.T) {
	for mask := range 4 {
		synctest.Test(t, func(t *testing.T) {
			session := pixiv.NewSessionCache(SessionTTL)
			var requests, aborted atomic.Int32
			release := make(chan struct{})
			rt := sessionTransport(func(r *http.Request) (*http.Response, error) {
				requests.Add(1)
				select {
				case <-r.Context().Done():
					aborted.Add(1)
					return nil, r.Context().Err()
				case <-release:
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"error":false,"token":"fixture","userData":{"id":"7"}}`))}, nil
				}
			})
			newAPI := func() *API {
				client, err := pixiv.NewClient(nil, pixiv.WithBaseURL("https://example.invalid"), pixiv.WithHTTPClient(&http.Client{Transport: rt}))
				if err != nil {
					t.Fatal(err)
				}
				return New(client, session)
			}
			var cancels [2]context.CancelFunc
			var done [2]chan error
			for i := range 2 {
				api := newAPI()
				ctx, cancel := context.WithCancel(t.Context())
				cancels[i] = cancel
				defer cancel()
				done[i] = make(chan error, 1)
				go func() { _, err := api.selfUserID(ctx); done[i] <- err }()
				synctest.Wait()
			}
			for i, cancel := range cancels {
				if mask&(1<<i) != 0 {
					cancel()
				}
			}
			synctest.Wait()
			close(release)
			for i, c := range done {
				err := <-c
				if mask&(1<<i) != 0 && !errors.Is(err, context.Canceled) || mask&(1<<i) == 0 && err != nil {
					t.Fatalf("取消组合 %d 的调用 %d 返回 %v", mask, i, err)
				}
			}
			synctest.Wait()
			if requests.Load() != 1 || (aborted.Load() == 1) != (mask == 3) {
				t.Fatalf("组合 %d 发出 %d 次，取消 %d 次", mask, requests.Load(), aborted.Load())
			}
			api := newAPI()
			uid, err := api.selfUserID(t.Context())
			want := int32(1)
			if mask == 3 {
				want++
			}
			if err != nil || uid != 7 || requests.Load() != want {
				t.Fatal("共享缓存未命中或已取消的请求被缓存")
			}
			api.InvalidateSessionCaches()
			if _, err := newAPI().selfUserID(t.Context()); err != nil || requests.Load() != want+1 {
				t.Fatal("浏览服务未清空共享缓存")
			}
		})
	}
}
