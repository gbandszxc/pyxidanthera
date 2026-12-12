package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

func TestParseMintResultURL(t *testing.T) {
	cases := []struct {
		raw    string
		token  string
		failed bool
		errMsg string
		ok     bool
	}{
		{"pixivtool-recaptcha://done?t=abc123", "abc123", false, "", true},
		{"pixivtool-recaptcha://done?t=a%2Fb%3Dc", "a/b=c", false, "", true},
		{"pixivtool-recaptcha://error?m=grecaptcha%20timeout", "", true, "grecaptcha timeout", true},
		{"pixivtool-recaptcha://error", "", true, "未知原因", true},
		// 正常页面导航 / 其它 scheme / 非法 URL / 空 token / 缺参数
		{"https://www.pixiv.net/", "", false, "", false},
		{"https://www.google.com/recaptcha", "", false, "", false},
		{"pixiv-tool://done?t=x", "", false, "", false},
		{"not a url", "", false, "", false},
		{"pixivtool-recaptcha://done?t=", "", false, "", false},
		{"pixivtool-recaptcha://done", "", false, "", false},
		{"pixivtool-recaptcha://other?t=x", "", false, "", false},
	}
	for _, c := range cases {
		outcome, ok := parseMintResultURL(c.raw)
		if ok != c.ok {
			t.Fatalf("parse(%q) ok = %v，期望 %v", c.raw, ok, c.ok)
		}
		if !ok {
			continue
		}
		if outcome.Token != c.token || outcome.Failed != c.failed || outcome.ErrMsg != c.errMsg {
			t.Fatalf("parse(%q) = %+v，期望 token=%q failed=%v msg=%q", c.raw, outcome, c.token, c.failed, c.errMsg)
		}
	}
}

func TestThirdPartyWindowIsolation(t *testing.T) {
	for _, disableFocus := range []bool{false, true} {
		for _, preload := range []string{"", "void 0"} {
			for _, title := range []string{"", "登录", "验证"} {
				spec := windowSpec{Title: title, URL: "https://example.invalid/", Width: 400, Height: 600, DisableFocus: disableFocus, PreloadScript: preload}
				for _, session := range []*mygo.Session{nil, new(mygo.Session)} {
					opts := windowOptionsFor(spec, session)
					if opts.Hidden || opts.DisableFocus != disableFocus || !opts.Page.Untrusted || opts.Page.BackgroundThrottling != mygo.ThrottlingOff {
						t.Fatalf("第三方窗口的可见、焦点或隔离设置错误，disableFocus=%t", disableFocus)
					}
					if opts.Page.Session != session || opts.Page.PreloadScript != preload || opts.Title != title || opts.URL != spec.URL {
						t.Fatal("窗口选项串用了其他会话或页面参数")
					}
				}
			}
		}
	}
}

func TestJSStringLiteral(t *testing.T) {
	if got := jsStringLiteral("6Lc123ABC-_x"); got != "6Lc123ABC-_x" {
		t.Fatalf("普通字符 = %q", got)
	}
	if got := jsStringLiteral("a\"b'c\\d"); got != `a\"b\'c\\d` {
		t.Fatalf("引号 / 反斜杠 = %q", got)
	}
	if got := jsStringLiteral("<script>"); !strings.Contains(got, `\x3cscript\x3e`) {
		t.Fatalf("< > 转义 = %q", got)
	}
	if got := jsStringLiteral("a\nb\rc"); got != `a\nb\rc` {
		t.Fatalf("换行转义 = %q", got)
	}
	if got := jsStringLiteral("a\tb"); got != `a\u{0009}b` {
		t.Fatalf("控制字符转义 = %q", got)
	}
}

func TestMintFollowTokenSuccess(t *testing.T) {
	window := &fakeWindow{}
	opener := &fakeOpener{window: window}
	service := &Service{opener: opener}

	oldTimeout := mintTimeout
	mintTimeout = time.Second
	t.Cleanup(func() { mintTimeout = oldTimeout })

	go func() {
		time.Sleep(10 * time.Millisecond)
		window.fireNavigation("pixivtool-recaptcha://done?t=token-123")
	}()
	token, err := service.MintFollowToken(context.Background(), `6Lc"KEY<>`)
	if err != nil {
		t.Fatalf("MintFollowToken: %v", err)
	}
	if token != "token-123" {
		t.Fatalf("token = %q", token)
	}
	if !opener.spec.DisableFocus || opener.spec.URL != mintPageURL ||
		opener.spec.Width != mintWindowWidth || opener.spec.Height != mintWindowHeight {
		t.Fatalf("铸造窗应为可见但不抢焦点的小窗（Rust .focused(false).center()）: %+v", opener.spec)
	}
	if !strings.Contains(opener.spec.PreloadScript, `6Lc\"KEY\x3c\x3e`) {
		t.Fatalf("site key 注入脚本 = %s", opener.spec.PreloadScript)
	}
	if !window.IsDestroyed() {
		t.Fatal("铸完应立即销毁窗口")
	}
}

func TestMintFollowTokenFailureAndTimeout(t *testing.T) {
	window := &fakeWindow{}
	opener := &fakeOpener{window: window}
	service := &Service{opener: opener}
	oldTimeout := mintTimeout
	mintTimeout = 100 * time.Millisecond
	t.Cleanup(func() { mintTimeout = oldTimeout })

	go func() {
		time.Sleep(10 * time.Millisecond)
		window.fireNavigation("pixivtool-recaptcha://error?m=grecaptcha%20timeout")
	}()
	if _, err := service.MintFollowToken(context.Background(), "site-key"); err == nil || err.Error() != "grecaptcha timeout" {
		t.Fatalf("失败文案 = %v", err)
	}

	// 无回传 → 超时（窗口销毁在最后）。
	if _, err := service.MintFollowToken(context.Background(), "site-key"); err == nil ||
		!strings.HasPrefix(err.Error(), "人机验证获取超时（") {
		t.Fatalf("超时文案 = %v", err)
	}

	// 窗口被用户关闭 → 明确终态。
	closedWindow := &fakeWindow{}
	service.opener = &fakeOpener{window: closedWindow}
	go func() {
		time.Sleep(10 * time.Millisecond)
		closedWindow.Destroy()
	}()
	if _, err := service.MintFollowToken(context.Background(), "site-key"); err == nil || err.Error() != "人机验证窗口已关闭" {
		t.Fatalf("关窗文案 = %v", err)
	}
}

func TestMintFollowTokenRequiresSiteKey(t *testing.T) {
	service := &Service{opener: &fakeOpener{window: &fakeWindow{}}}
	if _, err := service.MintFollowToken(context.Background(), ""); err == nil ||
		err.Error() != "无法从 pixiv 页面解析 recaptcha site key" {
		t.Fatalf("缺 site key 错误 = %v", err)
	}
}

// TestMintWindowOptionsAreVisibleAndNotFocused 保护 ADR 0055 的窗口规格：
// 铸造窗必须「可见（非 Hidden）且不抢焦点」，并关闭后台节流。
// MyGo 的 Hidden 窗永不 Show，页面计时器被节流（macOS 可能挂起），
// recaptcha-mint.js 全靠 setTimeout 轮询，回退成隐藏窗会让铸造 40s 超时。
func TestMintWindowOptionsAreVisibleAndNotFocused(t *testing.T) {
	opener := &fakeOpener{window: &fakeWindow{}}
	service := &Service{opener: opener}
	oldTimeout := mintTimeout
	mintTimeout = 50 * time.Millisecond
	t.Cleanup(func() { mintTimeout = oldTimeout })

	_, _ = service.MintFollowToken(context.Background(), "site-key")

	options := windowOptionsFor(opener.spec, nil)
	if options.Hidden {
		t.Fatal("铸造窗被设为 Hidden：隐藏窗永不 Show，页面计时器被节流，reCAPTCHA 铸造会超时（ADR 0055 弃选方案）")
	}
	if !options.DisableFocus {
		t.Fatal("铸造窗应禁用抢焦点（对齐 Rust .focused(false)），避免打断用户输入")
	}
	if options.Page.BackgroundThrottling != mygo.ThrottlingOff {
		t.Fatal("铸造窗必须关闭后台节流，否则窗口被遮挡 / 失焦时 setTimeout 轮询被降频")
	}
	if options.Width != mintWindowWidth || options.Height != mintWindowHeight || options.URL != mintPageURL {
		t.Fatalf("铸造窗尺寸 / 页面 = %dx%d %q，期望 %dx%d %q",
			options.Width, options.Height, options.URL, mintWindowWidth, mintWindowHeight, mintPageURL)
	}
}

// TestLoginWindowIsVisibleAndFocusable 保护登录窗规格：用户要输入账号密码，
// 必须可见并接受焦点；同样关闭后台节流（轮询 URL 与 Cookie 的计时器不应降频）。
func TestLoginWindowIsVisibleAndFocusable(t *testing.T) {
	withShortLoginTiming(t)
	window := &fakeWindow{url: "https://accounts.pixiv.net/login"}
	window.Destroy()
	opener := &fakeOpener{window: window}
	_ = openWebviewLogin(context.Background(), opener, pixiv.FetchSessionProbe)

	options := windowOptionsFor(opener.spec, nil)
	if options.Hidden {
		t.Fatal("登录窗被设为 Hidden：用户看不到登录表单，登录必然超时")
	}
	if options.DisableFocus {
		t.Fatal("登录窗需要用户输入，不应禁用焦点")
	}
	if options.Page.BackgroundThrottling != mygo.ThrottlingOff {
		t.Fatal("登录窗必须关闭后台节流，避免轮询计时器降频")
	}
	if !options.Page.Untrusted {
		t.Fatal("登录窗加载第三方页面，必须标记 Untrusted")
	}
	if options.Width != loginWindowWidth || options.Height != loginWindowHeight {
		t.Fatalf("登录窗尺寸 = %dx%d，期望 %dx%d", options.Width, options.Height, loginWindowWidth, loginWindowHeight)
	}
}
