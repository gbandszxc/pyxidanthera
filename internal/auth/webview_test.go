package auth

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

type fakeWindow struct {
	mu             sync.Mutex
	url            string
	cookies        []sessionCookie
	destroyed      bool
	destroyCount   int
	closedFn       func()
	navFn          func(string) bool
	pageCalls      int
	cookieReads    int
	mainAfter      int
	mainURL        string
	cookiesWhenOff bool
}

func (f *fakeWindow) PageURL() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageCalls++
	if f.mainURL != "" && f.pageCalls >= f.mainAfter {
		f.url = f.mainURL
	}
	return f.url
}

func (f *fakeWindow) IsDestroyed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.destroyed
}

func (f *fakeWindow) Destroy() {
	f.mu.Lock()
	if f.destroyed {
		f.mu.Unlock()
		return
	}
	f.destroyed = true
	f.destroyCount++
	closed := f.closedFn
	f.mu.Unlock()
	if closed != nil {
		closed()
	}
}

func (f *fakeWindow) OnClosed(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closedFn = fn
}

func (f *fakeWindow) OnWillNavigate(fn func(string) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.navFn = fn
}

func (f *fakeWindow) SessionCookies() ([]sessionCookie, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cookieReads++
	f.cookiesWhenOff = f.destroyed
	out := make([]sessionCookie, len(f.cookies))
	copy(out, f.cookies)
	return out, nil
}

func (f *fakeWindow) fireNavigation(raw string) bool {
	f.mu.Lock()
	fn := f.navFn
	f.mu.Unlock()
	if fn == nil {
		return false
	}
	return fn(raw)
}

type fakeOpener struct {
	window *fakeWindow
	err    error
	spec   windowSpec
}

func (o *fakeOpener) Open(_ context.Context, spec windowSpec) (windowHandle, error) {
	o.spec = spec
	if o.err != nil {
		return nil, o.err
	}
	return o.window, nil
}

func withShortLoginTiming(t *testing.T) {
	t.Helper()
	oldTimeout, oldPoll := loginTimeout, loginPollInterval
	loginTimeout = time.Second
	loginPollInterval = time.Millisecond
	t.Cleanup(func() {
		loginTimeout, loginPollInterval = oldTimeout, oldPoll
	})
}

// 登录页和验证码阶段不读取凭据。主站跳转后，须等会话验证成功才能结束。
func TestWebviewWaitsForVerifiedMainSession(t *testing.T) {
	// 使用真实配置和虚拟时钟。第 600 轮是 299.5 s，验证可能跨过 300 s 的总上限。
	for _, mainAfter := range []int{1, 3, 501, 600, 700} {
		for _, invalid := range []int{0, 2, 4} {
			synctest.Test(t, func(t *testing.T) {
				window := &fakeWindow{
					url: LoginURL, mainAfter: mainAfter, mainURL: "https://www.pixiv.net/",
					cookies: []sessionCookie{{Name: "PHPSESSID", Value: "test-only", Domain: ".pixiv.net"}},
				}
				probes := 0
				start := time.Now()
				result := openWebviewLogin(t.Context(), &fakeOpener{window: window}, func(context.Context, string) (*pixiv.SessionProbe, error) {
					probes++
					if probes <= invalid {
						return nil, &pixiv.ProbeError{Kind: pixiv.ProbeInvalid}
					}
					return &pixiv.SessionProbe{CSRFToken: "verified", User: &pixiv.UserInfo{UserID: "42"}}, nil
				})
				if probes != max(0, window.pageCalls-mainAfter+1) || window.cookieReads != probes || window.destroyCount != 1 || window.cookiesWhenOff {
					t.Fatalf("第 %d 轮跳转，%d 次无效，实际轮询 %d、读取 %d、验证 %d", mainAfter, invalid, window.pageCalls, window.cookieReads, probes)
				}
				elapsed := time.Since(start)
				ready := time.Duration(mainAfter-1+invalid) * LoginPollInterval
				const timeout = LoginTimeoutSeconds * time.Second
				if ready < timeout {
					if elapsed != ready || result.Status != "success" || result.Cookies["x-csrf-token"] != "verified" {
						t.Fatalf("应在 %v 登录，实际 %v 为 %s", ready, elapsed, result.Status)
					}
				} else if elapsed < timeout || elapsed > timeout+LoginPollInterval || result.Status != "timeout" || len(result.Cookies) != 0 {
					t.Fatalf("登录超时应不带凭据，实际 %v 为 %s", elapsed, result.Status)
				}
			})
		}
	}
}

func TestWebviewLoginReadsCookiesBeforeDestroy(t *testing.T) {
	withShortLoginTiming(t)
	window := &fakeWindow{
		url:       "https://accounts.pixiv.net/login",
		mainAfter: 2,
		mainURL:   "https://www.pixiv.net/",
		cookies: []sessionCookie{
			{Name: "PHPSESSID", Value: "web-session", Domain: ".pixiv.net"},
			{Name: "device_token", Value: "device", Domain: "www.pixiv.net"},
			{Name: "evil", Value: "x", Domain: "evilpixiv.net"},
		},
	}
	opener := &fakeOpener{window: window}
	probed := 0
	probe := func(_ context.Context, phpsessid string) (*pixiv.SessionProbe, error) {
		probed++
		if phpsessid != "web-session" {
			t.Fatalf("探测 PHPSESSID = %q", phpsessid)
		}
		return &pixiv.SessionProbe{
			CSRFToken: "web-csrf",
			User:      &pixiv.UserInfo{UserID: "42"},
		}, nil
	}

	result := openWebviewLogin(context.Background(), opener, probe)
	if result.Status != "success" || result.Cookies["PHPSESSID"] != "web-session" ||
		result.Cookies["x-csrf-token"] != "web-csrf" {
		t.Fatalf("结果 = %+v", result)
	}
	if _, leaked := result.Cookies["evil"]; leaked {
		t.Fatal("非 pixiv 域 Cookie 不应进入会话")
	}
	if result.User == nil || result.User.UserID != "42" {
		t.Fatalf("用户 = %+v", result.User)
	}
	if probed != 1 {
		t.Fatalf("探测次数 = %d，期望 1", probed)
	}
	if !window.IsDestroyed() || window.destroyCount != 1 {
		t.Fatal("登录完成后应销毁窗口")
	}
	if window.cookiesWhenOff {
		t.Fatal("必须在销毁窗口前读取 Cookie（Windows 临时会话随 webview 消失）")
	}
	if opener.spec.Title != loginWindowTitle || opener.spec.URL != LoginURL ||
		opener.spec.Width != loginWindowWidth || opener.spec.Height != loginWindowHeight {
		t.Fatalf("窗口参数 = %+v", opener.spec)
	}
	// 导航规则：pixiv 登录跳转放行，其它 origin 拒绝。
	if !window.fireNavigation("https://www.pixiv.net/") {
		t.Fatal("pixiv 主站导航应放行")
	}
	if window.fireNavigation("https://evil.com/") {
		t.Fatal("第三方导航应被拒绝")
	}
}

func TestWebviewLoginCancelledWhenWindowClosed(t *testing.T) {
	withShortLoginTiming(t)
	window := &fakeWindow{url: "https://accounts.pixiv.net/login"}
	window.Destroy() // 模拟窗口在建窗前已销毁
	opener := &fakeOpener{window: window}
	result := openWebviewLogin(context.Background(), opener, func(context.Context, string) (*pixiv.SessionProbe, error) {
		return nil, &pixiv.ProbeError{Kind: pixiv.ProbeInvalid, Msg: "PHPSESSID 无效或已过期"}
	})
	if result.Status != "cancelled" {
		t.Fatalf("关窗应返回 cancelled，实际 %+v", result)
	}
}

func TestWebviewLoginCreateFailureMessage(t *testing.T) {
	opener := &fakeOpener{err: context.DeadlineExceeded}
	result := openWebviewLogin(context.Background(), opener, pixiv.FetchSessionProbe)
	if result.Status != "error" || result.Message != "创建登录窗口失败: context deadline exceeded" {
		t.Fatalf("建窗失败文案 = %+v", result)
	}
}
