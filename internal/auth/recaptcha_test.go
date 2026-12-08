package auth

import (
	"context"
	"strings"
	"testing"
	"time"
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
	if !opener.spec.Hidden || opener.spec.URL != mintPageURL ||
		opener.spec.Width != mintWindowWidth || opener.spec.Height != mintWindowHeight {
		t.Fatalf("窗口参数 = %+v", opener.spec)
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
