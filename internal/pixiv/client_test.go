package pixiv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func emptyResponse(status int) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}
}

func newTestClient(t *testing.T, rt http.RoundTripper, cookies map[string]string) *Client {
	t.Helper()
	c, err := NewClient(cookies, WithHTTPClient(&http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}), WithBaseURL("https://pixiv.test"))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

// fastTiming 缩短限速/退避/暂停，避免单测等待真实秒数；测试串行执行，无数据竞争。
func fastTiming(t *testing.T) {
	t.Helper()
	oldInterval, oldTimeout, oldPause, oldBackoff := requestInterval, requestTimeout, pauseOn429, retryBackoff
	requestInterval = time.Millisecond
	requestTimeout = 200 * time.Millisecond
	pauseOn429 = 50 * time.Millisecond
	retryBackoff = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() {
		requestInterval, requestTimeout, pauseOn429, retryBackoff = oldInterval, oldTimeout, oldPause, oldBackoff
	})
}

func TestClassifyStatus(t *testing.T) {
	if err := classifyStatus(200); err != nil {
		t.Fatalf("200 应为成功: %v", err)
	}
	cases := []struct {
		status int
		kind   ErrorKind
		detail string
	}{
		{401, KindAuth, ""},
		{403, KindAuth, ""},
		{404, KindNotFound, ""},
		{429, KindRateLimit, ""},
		{500, KindServer, ""},
		{502, KindServer, ""},
		{503, KindServer, ""},
		{599, KindServer, ""},
		{400, KindClient, "HTTP 400"},
		{409, KindClient, "HTTP 409"},
		{201, KindClient, "HTTP 201"},
		{418, KindClient, "HTTP 418"},
	}
	for _, tc := range cases {
		err := classifyStatus(tc.status)
		pe, ok := err.(*PixivError)
		if !ok || pe.Kind != tc.kind || pe.Detail != tc.detail {
			t.Errorf("status %d → %#v, want kind=%v detail=%q", tc.status, err, tc.kind, tc.detail)
		}
	}
	if !IsBadRequest(&PixivError{Kind: KindClient, Detail: "HTTP 400"}) {
		t.Error("IsBadRequest 应识别 HTTP 400")
	}
	if IsBadRequest(&PixivError{Kind: KindClient, Detail: "HTTP 401"}) {
		t.Error("IsBadRequest 不应识别其它状态")
	}
}

func TestExtractAjaxBodyAndTruthiness(t *testing.T) {
	falsy := []any{nil, false, float64(0), "", []any{}, map[string]any{}}
	for _, v := range falsy {
		if jsonTruthy(v) {
			t.Errorf("%#v 应为假值", v)
		}
	}
	for _, v := range []any{true, float64(1), float64(-1), "x", []any{0}, map[string]any{"a": 1}} {
		if !jsonTruthy(v) {
			t.Errorf("%#v 应为真值", v)
		}
	}

	body, err := extractAjaxBody(map[string]any{"error": false, "message": "", "body": map[string]any{"id": float64(1)}})
	if err != nil {
		t.Fatalf("正常响应不应报错: %v", err)
	}
	if m, ok := body.(map[string]any); !ok || m["id"] != float64(1) {
		t.Errorf("body 提取错误: %#v", body)
	}
	if body, err := extractAjaxBody(map[string]any{"body": nil}); err != nil || body != nil {
		t.Errorf("body:null 应返回 nil,nil: %#v %v", body, err)
	}
	whole := map[string]any{"userData": map[string]any{}, "token": "t"}
	if body, err := extractAjaxBody(whole); err != nil || body.(map[string]any)["token"] != "t" {
		t.Errorf("无 body 键应原样返回整个对象: %#v %v", body, err)
	}
	_, err = extractAjaxBody(map[string]any{"error": true, "message": "限流"})
	if pe, ok := err.(*PixivError); !ok || pe.Detail != "API error: 限流" {
		t.Errorf("error:true → %#v", err)
	}
	for _, e := range []any{nil, "", float64(0), []any{}} {
		if _, err := extractAjaxBody(map[string]any{"error": e, "body": "ok"}); err != nil {
			t.Errorf("error=%#v 应为成功: %v", e, err)
		}
	}
	_, err = extractAjaxBody(map[string]any{"error": map[string]any{"code": float64(1)}})
	if pe, ok := err.(*PixivError); !ok || pe.Detail != "API error: " {
		t.Errorf("error 真值缺 message → %#v", err)
	}
}

func TestMaskURL(t *testing.T) {
	cases := map[string]string{
		"https://x/y?a=1":      "https://x/y",
		"https://x/y#frag":     "https://x/y",
		"https://x/y?a=1#frag": "https://x/y",
		"https://x/y":          "https://x/y",
	}
	for in, want := range cases {
		if got := maskURL(in); got != want {
			t.Errorf("maskURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNetworkErrSanitizes(t *testing.T) {
	err := networkErr(errors.New("boom https://x?secret=1"), "https://x/y?token=abc#frag")
	msg := err.Error()
	if !strings.Contains(msg, "网络错误: 请求或响应读取失败: https://x/y") {
		t.Errorf("脱敏后的文案不符: %s", msg)
	}
	if strings.Contains(msg, "secret") || strings.Contains(msg, "token") || strings.Contains(msg, "frag") {
		t.Errorf("底层错误或查询串泄露: %s", msg)
	}
	err = networkErr(context.DeadlineExceeded, "https://x/y")
	if !strings.Contains(err.Error(), "请求超时") {
		t.Errorf("超时应映射为「请求超时」: %s", err.Error())
	}
}

func TestCookieSplitAndHeaderSafety(t *testing.T) {
	cookies := map[string]string{
		"PHPSESSID":    "12345_abc",
		"x-csrf-token": "tok",
		"device_token": "dv",
		"bad\r\nname":  "v",
		"bad_value":    "has\nnewline",
		"empty":        "",
	}
	c, err := NewClient(cookies, WithHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return emptyResponse(200), nil
	})}), WithBaseURL("https://pixiv.test"))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if got := c.defaultHeaders.Get("x-csrf-token"); got != "tok" {
		t.Errorf("x-csrf-token = %q", got)
	}
	if got := c.cookieHeader; got != "PHPSESSID=12345_abc; device_token=dv" {
		t.Errorf("cookieHeader = %q", got)
	}
	if strings.Contains(c.cookieHeader, "csrf") || strings.Contains(c.cookieHeader, "bad") || strings.Contains(c.cookieHeader, "empty") {
		t.Errorf("Cookie 头含不应出现的条目: %q", c.cookieHeader)
	}
	if got := c.defaultHeaders.Get("user-agent"); got != UserAgent {
		t.Errorf("UA = %q", got)
	}
	if got := c.defaultHeaders.Get("accept-language"); got != AcceptLanguage {
		t.Errorf("Accept-Language = %q", got)
	}
	if got := c.defaultHeaders.Get("referer"); got != Referer {
		t.Errorf("Referer = %q", got)
	}

	noCookies, _ := NewClient(nil, WithHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return emptyResponse(200), nil
	})}), WithBaseURL("https://pixiv.test"))
	if noCookies.cookieHeader != "" || noCookies.defaultHeaders.Get("x-csrf-token") != "" {
		t.Errorf("无 cookie 时不应有 Cookie/csrf: %q %q", noCookies.cookieHeader, noCookies.defaultHeaders.Get("x-csrf-token"))
	}
}

func TestRunGatedRetriesThenSucceeds(t *testing.T) {
	fastTiming(t)
	var hits atomic.Int32
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
		n := hits.Add(1)
		if n < 3 {
			return emptyResponse(500), nil
		}
		return jsonResponse(200, `{"error":false,"body":{"ok":true}}`), nil
	})
	c := newTestClient(t, rt, nil)
	body, err := c.GetJSON(context.Background(), "/x")
	if err != nil {
		t.Fatalf("GetJSON: %v", err)
	}
	if m, ok := body.(map[string]any); !ok || m["ok"] != true {
		t.Fatalf("body = %#v", body)
	}
	if hits.Load() != 3 {
		t.Fatalf("尝试次数 = %d, want 3", hits.Load())
	}
}

func TestRunGatedAbortAndExhaustion(t *testing.T) {
	fastTiming(t)
	for _, tc := range []struct {
		name   string
		status int
		want   int32
		check  func(error) bool
	}{
		{"auth 不重试", 403, 1, func(err error) bool { return errors.Is(err, ErrAuth) }},
		{"notfound 不重试", 404, 1, func(err error) bool { return errors.Is(err, ErrNotFound) }},
		{"5xx 重试耗尽", 500, MaxRetries, func(err error) bool { return errors.Is(err, ErrServer) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			c := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
				hits.Add(1)
				return emptyResponse(tc.status), nil
			}), nil)
			_, err := c.GetJSON(context.Background(), "/x")
			if err == nil || !tc.check(err) {
				t.Fatalf("错误分类不符: %v", err)
			}
			if hits.Load() != tc.want {
				t.Fatalf("尝试次数 = %d, want %d", hits.Load(), tc.want)
			}
		})
	}
}

func Test429PausesQueueThenRecovers(t *testing.T) {
	for _, n := range []int{1, Concurrency, 2*Concurrency + 1} {
		for _, extend := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				var hits atomic.Int32
				c := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
					if hits.Add(1) == 1 {
						return emptyResponse(429), nil
					}
					return jsonResponse(200, `{"error":false,"body":{}}`), nil
				}), nil)
				deadline := time.Now().Add(PauseOn429)
				if _, err := c.GetJSON(t.Context(), "/x"); !errors.Is(err, ErrRateLimit) || hits.Load() != 1 || !c.pause.paused() {
					t.Fatalf("429 应暂停且不重试，错误 %v，请求 %d 次", err, hits.Load())
				}
				results := make(chan error, n)
				for range n {
					go func() {
						_, err := c.GetJSON(t.Context(), "/next")
						results <- err
					}()
				}
				synctest.Wait()
				if extend {
					time.Sleep(PauseOn429 / 2)
					c.triggerGlobalPause()
					deadline = time.Now().Add(PauseOn429)
				}
				time.Sleep(time.Until(deadline) - time.Nanosecond)
				synctest.Wait()
				if hits.Load() != 1 || !c.pause.paused() {
					t.Fatalf("截止前错误放行，等待 %d，延长 %v，请求 %d 次", n, extend, hits.Load())
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				if c.pause.paused() || int(hits.Load()) != 1+min(n, Concurrency) {
					t.Fatalf("截止时未按并发上限放行，等待 %d，请求 %d 次", n, hits.Load())
				}
				for range n {
					if err := <-results; err != nil {
						t.Fatal(err)
					}
				}
				if int(hits.Load()) != n+1 {
					t.Fatalf("期望 %d 次请求，实际 %d 次", n+1, hits.Load())
				}
			})
		}
	}
}

func TestPostFormOnceDoesNotRetry(t *testing.T) {
	fastTiming(t)
	var onceHits, formHits atomic.Int32
	rtOnce := roundTripFunc(func(*http.Request) (*http.Response, error) {
		onceHits.Add(1)
		return emptyResponse(400), nil
	})
	cOnce := newTestClient(t, rtOnce, nil)
	_, err := cOnce.PostFormOnce(context.Background(), "/follow", nil, "a=1")
	if !IsBadRequest(err) {
		t.Fatalf("应透传 HTTP 400: %v", err)
	}
	if onceHits.Load() != 1 {
		t.Fatalf("once 请求尝试次数 = %d, want 1", onceHits.Load())
	}

	cForm := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		formHits.Add(1)
		return emptyResponse(400), nil
	}), nil)
	_, _ = cForm.PostForm(context.Background(), "/follow", nil, "a=1")
	if formHits.Load() != MaxRetries {
		t.Fatalf("可重试表单尝试次数 = %d, want %d", formHits.Load(), MaxRetries)
	}
}

func TestDownloadDoesNotForwardCredentials(t *testing.T) {
	fastTiming(t)
	var got *http.Request
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		got = req
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("IMG"))}, nil
	})
	c := newTestClient(t, rt, map[string]string{"PHPSESSID": "sess", "x-csrf-token": "tok"})
	data, err := c.DownloadBytes(context.Background(), "https://i.pximg.net/img/x.jpg")
	if err != nil {
		t.Fatalf("DownloadBytes: %v", err)
	}
	if string(data) != "IMG" {
		t.Fatalf("data = %q", data)
	}
	if got.Header.Get("Cookie") != "" || got.Header.Get("X-Csrf-Token") != "" {
		t.Errorf("下载请求泄露凭据: %+v", got.Header)
	}
	if got.Header.Get("Referer") != Referer {
		t.Errorf("下载 Referer = %q", got.Header.Get("Referer"))
	}
	if got.Header.Get("Sec-Ch-Ua") != "" {
		t.Errorf("下载请求不应注入浏览器默认头: %q", got.Header.Get("Sec-Ch-Ua"))
	}
}

func TestDownloadWhitelist(t *testing.T) {
	fastTiming(t)
	allowed := []string{
		"https://i.pximg.net/img/x.jpg",
		"https://i-cf.pximg.net/a?x=1",
		"https://foo.pximg.net:443/a",
	}
	blocked := []string{
		"http://i.pximg.net/a",
		"https://evilpximg.net/a",
		"https://pximg.net/a",
		"https://i.pximg.net.evil.com/a",
		"https://user:pass@i.pximg.net/a",
		"https://i.pximg.net:8443/a",
		"https://i.pximg.net/a\\b",
		"https://i.pximg.net/a b",
		"",
	}
	for _, u := range allowed {
		if !IsAllowedPximgURL(u) {
			t.Errorf("应放行: %s", u)
		}
	}
	for _, u := range blocked {
		if IsAllowedPximgURL(u) {
			t.Errorf("应拒绝: %s", u)
		}
	}
	var hits atomic.Int32
	c := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		hits.Add(1)
		return emptyResponse(200), nil
	}), nil)
	_, err := c.DownloadBytes(context.Background(), "http://127.0.0.1/private?secret=1")
	if pe, ok := err.(*PixivError); !ok || pe.Kind != KindClient {
		t.Fatalf("白名单外应为 Client 错误: %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("错误文案泄露查询串: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("白名单外不应发请求，命中 %d", hits.Load())
	}
}

func TestGetJSONProbeKeepsStatus(t *testing.T) {
	fastTiming(t)
	c := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return emptyResponse(500), nil
	}), nil)
	status, body, parsed, err := c.GetJSONProbe(context.Background(), "/ajax/user/self?lang=zh")
	if err != nil {
		t.Fatalf("探测不应把 5xx 当网络错误: %v", err)
	}
	if status != 500 || body != nil || parsed {
		t.Fatalf("status=%d body=%#v parsed=%v", status, body, parsed)
	}
}

func TestNewRequestCarriesAjaxCookie(t *testing.T) {
	fastTiming(t)
	var got *http.Request
	c := newTestClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		got = req
		return jsonResponse(200, `{"error":false,"body":{}}`), nil
	}), map[string]string{"PHPSESSID": "sess", "x-csrf-token": "tok"})
	if _, err := c.GetJSON(context.Background(), "/ajax/illust/1"); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}
	if got.Header.Get("Cookie") != "PHPSESSID=sess" {
		t.Errorf("ajax Cookie = %q", got.Header.Get("Cookie"))
	}
	if got.Header.Get("X-Csrf-Token") != "tok" {
		t.Errorf("ajax csrf = %q", got.Header.Get("X-Csrf-Token"))
	}
	if got.URL.Path != "/ajax/illust/1" {
		t.Errorf("path = %q", got.URL.Path)
	}
}

func TestAntiRiskConstants(t *testing.T) {
	if Concurrency != 2 {
		t.Errorf("Concurrency = %d, want 2", Concurrency)
	}
	if RequestInterval != 400*time.Millisecond {
		t.Errorf("RequestInterval = %v, want 400ms", RequestInterval)
	}
	if RequestTimeout != 15*time.Second {
		t.Errorf("RequestTimeout = %v, want 15s", RequestTimeout)
	}
	if MaxRetries != 3 {
		t.Errorf("MaxRetries = %d, want 3", MaxRetries)
	}
	if PauseOn429 != 60*time.Second {
		t.Errorf("PauseOn429 = %v, want 60s", PauseOn429)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if len(RetryBackoff) != len(want) {
		t.Fatalf("RetryBackoff = %v, want %v", RetryBackoff, want)
	}
	for i := range want {
		if RetryBackoff[i] != want[i] {
			t.Errorf("RetryBackoff[%d] = %v, want %v", i, RetryBackoff[i], want[i])
		}
	}
}

func TestPostFormAcceptsRedirectAndEmptyDownload(t *testing.T) {
	fastTiming(t)
	c := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Status: "302 Found", Header: http.Header{"Location": {"/final"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	}), nil)
	text, err := c.PostForm(context.Background(), "/novel/bookmark_setting.php", nil, "tt=tok")
	if err != nil || text != "" {
		t.Fatalf("302 表单应视为成功: %q %v", text, err)
	}

	emptyDownload := newTestClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	}), nil)
	_, err = emptyDownload.DownloadBytes(context.Background(), "https://i.pximg.net/empty.jpg")
	if pe, ok := err.(*PixivError); !ok || pe.Kind != KindClient || pe.Detail != "响应无内容: https://i.pximg.net/empty.jpg" {
		t.Fatalf("空 body 错误不符: %v", err)
	}
}
