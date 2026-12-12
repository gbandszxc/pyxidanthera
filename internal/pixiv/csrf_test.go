package pixiv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestNormalizePHPSESSID(t *testing.T) {
	ok := []struct{ in, want string }{
		{"12345_deadbeef", "12345_deadbeef"},
		{"  12345_x  ", "12345_x"},
		{"PHPSESSID=12345_x", "12345_x"},
		{"a=1; PHPSESSID=12345_x; b=2", "12345_x"},
		{"a=1; PHPSESSID=ok_value", "ok_value"},
		{strings.Repeat("a", 4096), strings.Repeat("a", 4096)},
	}
	for _, tc := range ok {
		got, err := NormalizePHPSESSID(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("Normalize(%q) = %q,%v want %q", tc.in, got, err, tc.want)
		}
	}
	cases := []struct{ in, msg string }{
		{"", "PHPSESSID 不能为空"},
		{"   ", "PHPSESSID 不能为空"},
		{"PHPSESSID=", "PHPSESSID 不能为空"},
		{strings.Repeat("a", 4097), "PHPSESSID 格式不正确"},
		{"123\r45", "PHPSESSID 格式不正确"},
		{"123\n45", "PHPSESSID 格式不正确"},
		{"123;45", "PHPSESSID 格式不正确"},
		{"123\x0045", "PHPSESSID 格式不正确"},
	}
	for _, tc := range cases {
		_, err := NormalizePHPSESSID(tc.in)
		if err == nil || err.Error() != tc.msg {
			t.Errorf("Normalize(%q) err = %v, want %q", tc.in, err, tc.msg)
		}
		if pe, ok := err.(*ProbeError); !ok || pe.Kind != ProbeInvalid {
			t.Errorf("错误分类应为 Invalid: %#v", err)
		}
	}
}

func TestParseSelfSuccess(t *testing.T) {
	probe, err := ParseSelfResponse(200, decodeFixture(t, `{
		"token":"csrf-tok",
		"userData":{"id":"28640","pixivId":"pixiv_id_x","name":"用户名","profileImg":"","profileImgBig":"https://i.pximg.net/user-profile-big/img.png"}
	}`))
	if err != nil {
		t.Fatalf("ParseSelfResponse: %v", err)
	}
	if !probe.IsLoggedIn || probe.CSRFToken != "csrf-tok" || probe.User == nil {
		t.Fatalf("probe = %+v", probe)
	}
	if probe.User.UserID != "28640" || probe.User.PixivID != "pixiv_id_x" || probe.User.Name != "用户名" {
		t.Errorf("用户字段不符: %+v", probe.User)
	}
	if probe.User.ProfileImg != "https://i.pximg.net/user-profile-big/img.png" {
		t.Errorf("profileImg 应兜底 profileImgBig: %q", probe.User.ProfileImg)
	}
}

func TestParseSelfAnonymousAndStatus(t *testing.T) {
	for _, raw := range []string{
		`{"token":"t","userData":{"name":"_guest_"}}`,
		`{"token":"t"}`,
		`{"token":"t","userData":"x"}`,
		`{"token":"t","userData":{}}`,
		`{"token":"t","userData":{"id":""}}`,
	} {
		_, err := ParseSelfResponse(200, decodeFixture(t, raw))
		pe, ok := err.(*ProbeError)
		if !ok || pe.Kind != ProbeInvalid || pe.Msg != "PHPSESSID 无效或已过期" {
			t.Errorf("%s → %#v", raw, err)
		}
	}
	for _, status := range []int{401, 403} {
		_, err := ParseSelfResponse(status, decodeFixture(t, `{}`))
		pe, ok := err.(*ProbeError)
		if !ok || pe.Kind != ProbeInvalid || pe.Msg != "PHPSESSID 无效或已过期" {
			t.Errorf("status %d → %#v", status, err)
		}
	}
	_, err := ParseSelfResponse(500, nil)
	pe, ok := err.(*ProbeError)
	if !ok || pe.Kind != ProbeInvalid || pe.Msg != "Pixiv 登录态校验失败：HTTP 500" {
		t.Errorf("500 → %#v", err)
	}
}

func TestParseSelfBadJSONAndMissingToken(t *testing.T) {
	_, err := parseSelfResponse(200, nil, false)
	if pe, ok := err.(*ProbeError); !ok || pe.Kind != ProbeCsrf || pe.Msg != "Pixiv 登录态响应不是有效 JSON" {
		t.Errorf("非法 JSON → %#v", err)
	}
	// 合法 JSON null 不是「解析失败」，应按缺 userData.id 归为 Invalid。
	if _, err := parseSelfResponse(200, nil, true); !errors.Is(err, ErrProbeInvalid) {
		t.Errorf("JSON null 应归为 Invalid: %v", err)
	}
	for _, raw := range []string{`{"userData":{"id":"1","name":"n"}}`, `{"userData":{"id":"1"},"token":""}`} {
		_, err := ParseSelfResponse(200, decodeFixture(t, raw))
		if pe, ok := err.(*ProbeError); !ok || pe.Kind != ProbeCsrf || pe.Msg != "登录态有效，但 Pixiv 响应缺少 csrf token" {
			t.Errorf("%s → %#v", raw, err)
		}
	}
}

func nextDataHTML(stateJSON string) string {
	return `<script type="application/json" id="__NEXT_DATA__">{"props":{"pageProps":{"serverSerializedPreloadedState":` + stateJSON + `}}}</script>`
}

func TestParseNextDataToken(t *testing.T) {
	for _, value := range []string{"x", "a0123456", "unit-test-42"} {
		state := `{"api":{"token":"` + value + `"},"ads":{}}`
		for _, raw := range []string{state, strconv.Quote(state)} {
			if got, ok := ParseNextDataToken(nextDataHTML(raw)); !ok || got != value {
				t.Fatal("对象和字符串包装态的解析结果应一致")
			}
		}
	}
	if token, ok := ParseNextDataToken(nextDataHTML(`{"api":{"token":"abc123def"}}`)); !ok || token != "abc123def" {
		t.Errorf("token = %q,%v", token, ok)
	}
	// serverSerializedPreloadedState 是 JSON 字符串（2026-10-01 登录态实测形态）。
	wrapped := `"{\"api\":{\"token\":\"ed56bce3\"},\"ads\":{}}"`
	if token, ok := ParseNextDataToken(nextDataHTML(wrapped)); !ok || token != "ed56bce3" {
		t.Errorf("字符串包裹 state → %q,%v", token, ok)
	}
	// id 属性在 type 之前同样可定位。
	html := `<script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"serverSerializedPreloadedState":{"api":{"token":"x"}}}}}</script>`
	if token, ok := ParseNextDataToken(html); !ok || token != "x" {
		t.Errorf("属性顺序变体 → %q,%v", token, ok)
	}
	for _, raw := range []string{
		`<html><body>403</body></html>`,
		`<script id="__NEXT_DATA__">not json</script>`,
		`<script id="__NEXT_DATA__">{"props":{"pageProps":{}}}</script>`,
		nextDataHTML(`{"api":{"token":""}}`),
		`<script id="__NEXT_DATA__">{"props":{"pageProps":{"serverSerializedPreloadedState":"not json"}}}</script>`,
	} {
		if token, ok := ParseNextDataToken(raw); ok || token != "" {
			t.Errorf("%q 应解析失败: %q", raw, token)
		}
	}
}

func TestParseRecaptchaPageConfig(t *testing.T) {
	state := `{"api":{"token":"t"},"misc":{"grecaptcha":{"recaptchaEnterpriseScoreSiteKey":"6LcKEY"}},"test":{"ab":{"recaptcha_follow_user":true}}}`
	cfg := ParseRecaptchaPageConfig(nextDataHTML(state))
	if cfg.SiteKey != "6LcKEY" || cfg.FollowRequiresToken == nil || *cfg.FollowRequiresToken != true {
		t.Errorf("完整配置 = %+v", cfg)
	}
	if !cfg.Mintable() {
		t.Error("有 site key 应可铸造")
	}

	cfg = ParseRecaptchaPageConfig(nextDataHTML(`{"misc":{"grecaptcha":{"recaptchaEnterpriseScoreSiteKey":"6LcKEY"}},"test":{"ab":{"recaptcha_follow_user":false}}}`))
	if cfg.SiteKey != "6LcKEY" || cfg.FollowRequiresToken == nil || *cfg.FollowRequiresToken != false || !cfg.Mintable() {
		t.Errorf("flag=false 配置 = %+v", cfg)
	}

	for _, raw := range []string{
		`<html><body>login</body></html>`,
		nextDataHTML(`{"api":{"token":"t"}}`),
		nextDataHTML(`{"misc":{"grecaptcha":{"recaptchaEnterpriseScoreSiteKey":""}}}`),
	} {
		cfg := ParseRecaptchaPageConfig(raw)
		if cfg.SiteKey != "" || cfg.FollowRequiresToken != nil || cfg.Mintable() {
			t.Errorf("%q → %+v", raw, cfg)
		}
	}
}

func TestIsPixivCookieDomain(t *testing.T) {
	allowed := []string{"pixiv.net", ".pixiv.net", "www.pixiv.net", ".www.pixiv.net", "..pixiv.net", "PIXIV.NET"}
	blocked := []string{"evilpixiv.net", "pixiv.net.evil.com", "accounts.pixiv.net.evil", "", ".", "notpixiv.net"}
	for _, d := range allowed {
		if !IsPixivCookieDomain(d) {
			t.Errorf("应放行: %q", d)
		}
	}
	for _, d := range blocked {
		if IsPixivCookieDomain(d) {
			t.Errorf("应拒绝: %q", d)
		}
	}
}

func TestSessionCacheUIDAndInvalidate(t *testing.T) {
	fastTiming(t)
	synctest.Test(t, func(t *testing.T) {
		for _, ttl := range []time.Duration{-1, 0, time.Second, time.Hour} {
			var hits atomic.Int32
			rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
				hits.Add(1)
				return jsonResponse(200, `{"error":false,"token":"t","userData":{"id":"7"}}`), nil
			})
			c := newTestClient(t, rt, nil)
			cache := NewSessionCache(ttl)
			read := func(want int32) {
				t.Helper()
				uid, err := cache.SelfUID(t.Context(), c)
				if err != nil || uid != 7 || hits.Load() != want {
					t.Fatalf("TTL %v，期望 %d 次探测，实际 %d，uid %d，%v", ttl, want, hits.Load(), uid, err)
				}
			}
			read(1)
			if ttl > 0 {
				time.Sleep(ttl - time.Nanosecond)
				read(1)
				time.Sleep(time.Nanosecond)
			}
			read(2)
			cache.Invalidate()
			read(3)
		}
	})
}

func TestSessionCacheClassifiesProbeErrors(t *testing.T) {
	fastTiming(t)
	c := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(200, `{"token":"t","userData":{"name":"_guest_"}}`), nil
	}), nil)
	_, err := NewSessionCache(time.Minute).SelfUID(context.Background(), c)
	if !errors.Is(err, ErrAuth) {
		t.Errorf("匿名/无效会话应归为 Auth: %v", err)
	}

	c2 := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(200, `{"userData":{"id":"1"}}`), nil
	}), nil)
	_, err = NewSessionCache(time.Minute).SelfUID(context.Background(), c2)
	var pe *PixivError
	if !errors.As(err, &pe) || pe.Kind != KindClient || pe.Detail != "登录态有效，但 Pixiv 响应缺少 csrf token" {
		t.Errorf("缺 token 应归为 Client: %v", err)
	}
}

func TestSessionCacheWebContext(t *testing.T) {
	fastTiming(t)
	var hits atomic.Int32
	html := nextDataHTML(`{"api":{"token":"web-token"}}`)
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
		hits.Add(1)
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"Content-Type": {"text/html"}}, Body: &stringBody{s: html}}, nil
	})
	c := newTestClient(t, rt, nil)
	cache := NewSessionCache(time.Minute)
	ctx := context.Background()
	web, err := cache.WebContext(ctx, c)
	if err != nil || web.CSRFToken != "web-token" {
		t.Fatalf("WebContext = %+v,%v", web, err)
	}
	if _, err := cache.WebContext(ctx, c); err != nil || hits.Load() != 1 {
		t.Fatalf("缓存未命中: hits=%d err=%v", hits.Load(), err)
	}
	cache.Invalidate()
	if _, err := cache.WebContext(ctx, c); err != nil || hits.Load() != 2 {
		t.Fatalf("Invalidate 后应重新抓取: hits=%d err=%v", hits.Load(), err)
	}
}

// stringBody 是可读的响应体。
type stringBody struct{ s string }

func (b *stringBody) Read(p []byte) (int, error) {
	if b.s == "" {
		return 0, io.EOF
	}
	n := copy(p, b.s)
	b.s = b.s[n:]
	return n, nil
}
func (b *stringBody) Close() error { return nil }

// 同一个缓存实例服务于多个 API 实例。旧请求晚于失效和新读取完成，不能覆盖新结果。
func TestSessionCacheLateResponse(t *testing.T) {
	fastTiming(t)
	for _, web := range []bool{false, true} {
		for _, resets := range []int{1, 2, 5} {
			cache := NewSessionCache(time.Hour)
			started, release := make(chan struct{}), make(chan struct{})
			var hits atomic.Int32
			client := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
				n := hits.Add(1)
				if n == 1 {
					close(started)
					<-release
				}
				id := strconv.Itoa(int(n))
				if web {
					return jsonResponse(200, nextDataHTML(`{"api":{"token":"`+id+`"}}`)), nil
				}
				return jsonResponse(200, `{"error":false,"token":"stub","userData":{"id":"`+id+`"}}`), nil
			}), nil)
			read := func() (int64, error) {
				if !web {
					return cache.SelfUID(t.Context(), client)
				}
				value, err := cache.WebContext(t.Context(), client)
				if err != nil {
					return 0, err
				}
				return strconv.ParseInt(value.CSRFToken, 10, 64)
			}
			done := make(chan error, 1)
			go func() { _, err := read(); done <- err }()
			<-started
			for range resets {
				cache.Invalidate()
			}
			fresh, err := read()
			close(release)
			if e := <-done; e != nil {
				t.Fatal(e)
			}
			if err != nil || fresh != 2 {
				t.Fatal("失效后没有独立刷新会话")
			}
			if again, e := read(); e != nil || again != fresh || hits.Load() != 2 {
				t.Errorf("web=%t，失效 %d 次后旧响应覆盖新会话", web, resets)
			}
		}
	}
}

func TestSessionCacheSharesOnlyCurrentIdentity(t *testing.T) {
	fastTiming(t)
	for _, workers := range []int{1, 2, 8, 32} {
		synctest.Test(t, func(t *testing.T) {
			var hits atomic.Int32
			cache := NewSessionCache(time.Minute)
			for _, identity := range []string{"1", "2", "1"} {
				want := hits.Load() + 1
				body := `{"error":false,"token":"stub","userData":{"id":"` + identity + `"}}`
				transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
					hits.Add(1)
					return jsonResponse(200, body), nil
				})
				var group sync.WaitGroup
				for range workers {
					client := newTestClient(t, transport, map[string]string{"synthetic": identity})
					group.Go(func() {
						uid, err := cache.SelfUID(t.Context(), client)
						if err != nil || strconv.FormatInt(uid, 10) != identity {
							t.Error("身份切换后命中了旧缓存")
						}
					})
				}
				group.Wait()
				if hits.Load() != want {
					t.Fatalf("%d 个并发访问应当只发出一次同会话请求", workers)
				}
			}
		})
	}
}

func TestSessionCacheReturnsIndependentContext(t *testing.T) {
	fastTiming(t)
	cache := NewSessionCache(time.Minute)
	body := nextDataHTML(`{"api":{"token":"stub"},"test":{"ab":{"recaptcha_follow_user":true}}}`)
	c := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) { return jsonResponse(200, body), nil }), nil)
	for range 3 {
		web, err := cache.WebContext(t.Context(), c)
		flag := web.Recaptcha.FollowRequiresToken
		if err != nil || flag == nil || !*flag {
			t.Fatal("调用方改写了缓存中的可选字段")
		}
		*flag = false
	}
}
