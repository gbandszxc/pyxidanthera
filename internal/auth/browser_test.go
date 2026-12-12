package auth

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

type fakeLiveness struct{ dead bool }

func (f fakeLiveness) exited() bool { return f.dead }

// cdpScript 是假浏览器：按调用顺序返回固定帧，并记录收到的请求。
type cdpScript struct {
	mu          sync.Mutex
	methods     []string
	setCookies  []any
	seedDeleted bool
	created     bool
	blankClosed bool
	accounts    int
}

func (s *cdpScript) record(method string, params map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.methods = append(s.methods, method)
	switch method {
	case "Storage.setCookies":
		if list, ok := params["cookies"].([]any); ok {
			s.setCookies = append(s.setCookies, list...)
		}
		s.seedDeleted = true
	case "Target.createTarget":
		s.created = true
	case "Target.closeTarget":
		s.blankClosed = true
	}
}

func (s *cdpScript) methodsSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.methods...)
}

func serveFakeBrowser(t *testing.T, script *cdpScript) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"webSocketDebuggerUrl":"ws://%s/devtools/browser/x"}`, r.Host)
	})
	mux.HandleFunc("/devtools/browser/x", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("websocket.Accept: %v", err)
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var request struct {
				ID     uint64         `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal(data, &request); err != nil {
				t.Errorf("解析 CDP 请求: %v", err)
				return
			}
			script.record(request.Method, request.Params)

			script.mu.Lock()
			var result any = map[string]any{}
			switch request.Method {
			case "Storage.getCookies":
				if !script.seedDeleted {
					// 旧 profile 里的历史会话 + 非 pixiv 域干扰项。
					result = map[string]any{"cookies": []any{
						map[string]any{"name": "PHPSESSID", "value": "old-secret", "domain": ".pixiv.net", "path": "/"},
						map[string]any{"name": "PHPSESSID", "value": "evil-secret", "domain": "evilpixiv.net", "path": "/"},
					}}
				} else {
					result = map[string]any{"cookies": []any{
						map[string]any{"name": "PHPSESSID", "value": "12345_abc", "domain": ".pixiv.net", "path": "/"},
						map[string]any{"name": "device_token", "value": "device", "domain": ".pixiv.net", "path": "/"},
						map[string]any{"name": "evil", "value": "x", "domain": "pixiv.net.evil.com", "path": "/"},
					}}
				}
			case "Target.createTarget":
				result = map[string]any{"targetId": "login-target"}
			case "Target.getTargets":
				if !script.blankClosed {
					result = map[string]any{"targetInfos": []any{
						map[string]any{"targetId": "blank", "type": "page", "url": "about:blank"},
					}}
				} else if script.accounts < 2 {
					script.accounts++
					result = map[string]any{"targetInfos": []any{
						map[string]any{"targetId": "login", "type": "page", "url": "https://accounts.pixiv.net/login"},
					}}
				} else {
					result = map[string]any{"targetInfos": []any{
						map[string]any{"targetId": "main", "type": "page", "url": "https://www.pixiv.net/"},
					}}
				}
			}
			script.mu.Unlock()

			if request.Method == "Target.getTargets" {
				// 先发一个事件通知帧（无 id），客户端必须跳过而不是当成应答。
				if err := conn.Write(ctx, websocket.MessageText, []byte(`{"method":"Target.targetInfoChanged","params":{}}`)); err != nil {
					return
				}
			}
			response, marshalErr := json.Marshal(map[string]any{"id": request.ID, "result": result})
			if marshalErr != nil {
				t.Errorf("编码 CDP 应答: %v", marshalErr)
				return
			}
			if err := conn.Write(ctx, websocket.MessageText, response); err != nil {
				return
			}
		}
	})
	return mux
}

func withShortCDPTiming(t *testing.T) {
	t.Helper()
	old := struct {
		rounds      int
		poll        time.Duration
		pollTimeout time.Duration
		callTimeout time.Duration
		loginPoll   time.Duration
		loginTotal  time.Duration
	}{cdpPollRounds, cdpPollInterval, cdpPollTimeout, cdpCallTimeout, loginPollInterval, loginTimeout}
	cdpPollRounds = 5
	cdpPollInterval = time.Millisecond
	cdpPollTimeout = 200 * time.Millisecond
	cdpCallTimeout = time.Second
	loginPollInterval = time.Millisecond
	loginTimeout = 2 * time.Second
	t.Cleanup(func() {
		cdpPollRounds, cdpPollInterval, cdpPollTimeout = old.rounds, old.poll, old.pollTimeout
		cdpCallTimeout, loginPollInterval, loginTimeout = old.callTimeout, old.loginPoll, old.loginTotal
	})
}

// runFakeBrowserSession 执行「连接假浏览器 → 清旧会话并打开登录页 → 轮询到
// PHPSESSID → 探测成功 → Browser.close」的完整 CDP 序列。
func runFakeBrowserSession(t *testing.T, script *cdpScript, serverURL string, probe sessionProber) LoginResult {
	t.Helper()
	parsed, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("解析假浏览器地址: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("解析假浏览器端口: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL, err := waitForCDP(ctx, port)
	if err != nil {
		t.Fatalf("waitForCDP: %v", err)
	}
	client, err := dialCDP(ctx, wsURL)
	if err != nil {
		t.Fatalf("dialCDP: %v", err)
	}
	if err := ensureFreshLoginPage(ctx, client); err != nil {
		client.close()
		t.Fatalf("ensureFreshLoginPage: %v", err)
	}
	result, err := loginLoop(ctx, client, fakeLiveness{}, probe)
	client.close() // Browser.close + 关 WebSocket（与生产 finally 一致）
	if err != nil {
		t.Fatalf("loginLoop: %v", err)
	}
	return result
}

func TestBrowserLoginCDPSequence(t *testing.T) {
	withShortCDPTiming(t)
	script := &cdpScript{}
	server := httptest.NewServer(serveFakeBrowser(t, script))
	defer server.Close()

	probeCalls := 0
	probe := func(_ context.Context, phpsessid string) (*pixiv.SessionProbe, error) {
		probeCalls++
		if phpsessid != "12345_abc" {
			t.Fatalf("探测 PHPSESSID = %q", phpsessid)
		}
		return &pixiv.SessionProbe{
			CSRFToken: "csrf-test-token",
			User:      &pixiv.UserInfo{UserID: "777", Name: "用户"},
		}, nil
	}
	result := runFakeBrowserSession(t, script, server.URL, probe)

	if result.Status != "success" || result.User == nil || result.User.UserID != "777" {
		t.Fatalf("登录结果 = %+v", result)
	}
	if result.Cookies["PHPSESSID"] != "12345_abc" || result.Cookies["x-csrf-token"] != "csrf-test-token" {
		t.Fatalf("Cookie = %+v", result.Cookies)
	}
	if _, leaked := result.Cookies["evil"]; leaked {
		t.Fatalf("非 pixiv 域 Cookie 不应进入会话: %+v", result.Cookies)
	}
	if probeCalls != 1 {
		t.Fatalf("探测次数 = %d，期望 1", probeCalls)
	}

	// 消息序列：先定向清旧会话，再由 CDP 打开登录页，最后 Browser.close。
	methods := script.methodsSnapshot()
	wantPrefix := []string{"Storage.getCookies", "Storage.setCookies", "Target.createTarget", "Target.getTargets", "Target.closeTarget"}
	if len(methods) < len(wantPrefix) {
		t.Fatalf("CDP 方法序列过短: %v", methods)
	}
	for i, method := range wantPrefix {
		if methods[i] != method {
			t.Fatalf("第 %d 个方法 = %q，期望 %q（完整序列 %v）", i, methods[i], method, methods)
		}
	}
	if methods[len(methods)-1] != "Browser.close" {
		t.Fatalf("最后应 Browser.close，实际序列 %v", methods)
	}
	targetCalls := 0
	for _, method := range methods {
		if method == "Target.getTargets" {
			targetCalls++
		}
	}
	if targetCalls < 4 {
		t.Fatalf("登录页阶段应轮询主站，Target.getTargets 次数 = %d", targetCalls)
	}

	// 过期覆盖删除：value 必须为空，且保留原 (name,domain,path) 身份。
	script.mu.Lock()
	defer script.mu.Unlock()
	if len(script.setCookies) != 1 {
		t.Fatalf("旧会话清理条数 = %d，期望 1（仅 pixiv 域 PHPSESSID）", len(script.setCookies))
	}
	entry, ok := script.setCookies[0].(map[string]any)
	if !ok {
		t.Fatalf("setCookies 条目形状 = %#v", script.setCookies[0])
	}
	if value, _ := entry["value"].(string); value != "" {
		t.Fatalf("过期覆盖的 value 应为空，实际 %q（Cookie 值不得回传）", value)
	}
	if entry["domain"] != ".pixiv.net" || entry["path"] != "/" {
		t.Fatalf("过期覆盖身份 = %#v", entry)
	}
}

// TestLoginEndToEndWithFakeCDP 用同一份假浏览器跑完 Service.Login：CDP 序列
// 成功后 Cookie 必须落到 default 镜像与账号条目，并触发会话缓存失效。
func TestLoginEndToEndWithFakeCDP(t *testing.T) {
	t.Setenv("PIXIV_TOOL_FORCE_WEBVIEW_LOGIN", "")
	withShortCDPTiming(t)
	for _, invalid := range []int{0, 1, 4} {
		t.Run(fmt.Sprintf("无效会话轮数%d", invalid), func(t *testing.T) {
			checkBrowserLogin(t, invalid)
		})
	}
}

func checkBrowserLogin(t *testing.T, invalid int) {
	t.Helper()
	probes := 0
	script := &cdpScript{}
	server := httptest.NewServer(serveFakeBrowser(t, script))
	defer server.Close()

	service, _, cache := newTestService(t)
	service.findBrowser = func() (string, bool) { return "fake-browser", true }
	service.browserLogin = func(context.Context, string, string) LoginResult {
		return runFakeBrowserSession(t, script, server.URL, func(_ context.Context, phpsessid string) (*pixiv.SessionProbe, error) {
			probes++
			if phpsessid != "12345_abc" || service.accounts.Active() != "" || cache.count() != 0 {
				t.Fatal("清除旧会话或验证前的账号状态错误")
			}
			if probes <= invalid {
				return nil, &pixiv.ProbeError{Kind: pixiv.ProbeInvalid}
			}
			return &pixiv.SessionProbe{
				CSRFToken: "csrf-test-token",
				User:      &pixiv.UserInfo{UserID: "777", Name: "用户"},
			}, nil
		})
	}

	response, err := service.Login(context.Background())
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if probes != invalid+1 || response.Status != "success" || response.User == nil || response.User.UserID != "777" {
		t.Fatalf("探测 %d 次，登录终态 %s", probes, response.Status)
	}
	cookies, err := service.cookies.Load()
	if err != nil || cookies["PHPSESSID"] != "12345_abc" || cookies["x-csrf-token"] != "csrf-test-token" {
		t.Fatal("验证通过后默认登录态不匹配")
	}
	if service.accounts.Active() != "777" || cache.count() != 1 {
		t.Fatalf("active=%q invalidate=%d", service.accounts.Active(), cache.count())
	}
	methods := script.methodsSnapshot()
	if len(methods) == 0 || methods[len(methods)-1] != "Browser.close" {
		t.Fatalf("拿到 Cookie 后必须以 Browser.close 结束: %v", methods)
	}
}
