package auth

import (
	"context"
	"encoding/json/v2"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

func TestExtractPixivCookies(t *testing.T) {
	cookies := []sessionCookie{
		{Name: "PHPSESSID", Value: "12345_abc", Domain: ".pixiv.net"},
		{Name: "device_token", Value: "abc", Domain: ".www.pixiv.net"},
		// 前导多点也剥
		{Name: "multi_dot", Value: "v", Domain: "..pixiv.net"},
		// 非 pixiv 域 / 伪装域
		{Name: "evil", Value: "v", Domain: "pixiv.net.evil.com"},
		{Name: "PHPSESSID", Value: "foreign-session", Domain: "evilpixiv.net"},
		{Name: "google", Value: "v", Domain: ".google.com"},
		// 空值 / 空 name 过滤
		{Name: "empty_value", Value: "", Domain: ".pixiv.net"},
		{Name: "", Value: "v", Domain: ".pixiv.net"},
		// 缺字段容错
		{Name: "no_domain", Value: "v"},
		{Domain: ".pixiv.net"},
	}
	got := extractPixivCookies(cookies)
	if len(got) != 3 {
		t.Fatalf("提取数量 = %d (%v)，期望 3", len(got), got)
	}
	if got["PHPSESSID"] != "12345_abc" || got["device_token"] != "abc" || got["multi_dot"] != "v" {
		t.Fatalf("提取内容错误: %v", got)
	}
	for _, name := range []string{"evil", "google", "empty_value", "foreign-session", "no_domain"} {
		if _, exists := got[name]; exists {
			t.Fatalf("不应包含 %q: %v", name, got)
		}
	}
	if len(extractPixivCookies(nil)) != 0 {
		t.Fatal("空输入应返回空 map")
	}
	if len(extractPixivCookies([]sessionCookie{{}})) != 0 {
		t.Fatal("全空条目应被拒绝")
	}
}

func TestPixivSessionCookieKeys(t *testing.T) {
	cookies := []sessionCookie{
		{Name: "PHPSESSID", Value: "s1", Domain: ".pixiv.net", Path: "/"},
		// host-only 变体与缺 path（视为 /）
		{Name: "PHPSESSID", Value: "s2", Domain: "www.pixiv.net"},
		{Name: "PHPSESSID", Value: "s3", Domain: "..pixiv.net", Path: "/sub"},
		// 非 pixiv 域
		{Name: "PHPSESSID", Value: "x", Domain: "pixiv.net.evil.com", Path: "/"},
		{Name: "PHPSESSID", Value: "foreign-session", Domain: "evilpixiv.net", Path: "/"},
		// pixiv 域但不是会话 cookie（设备态保留，不清）
		{Name: "device_token", Value: "d", Domain: ".pixiv.net", Path: "/"},
		// 缺 domain / 空 name 容错
		{Name: "PHPSESSID", Value: "v"},
		{Name: "", Value: "v", Domain: ".pixiv.net", Path: "/"},
	}
	want := []cookieKey{
		{Name: "PHPSESSID", Domain: ".pixiv.net", Path: "/"},
		{Name: "PHPSESSID", Domain: "www.pixiv.net", Path: "/"},
		{Name: "PHPSESSID", Domain: "..pixiv.net", Path: "/sub"},
	}
	// 任意子集只清除其中属于 pixiv 的会话，保持域名、路径和输入顺序。
	for mask := range 1 << len(cookies) {
		var selected []sessionCookie
		var expected []cookieKey
		for i, cookie := range cookies {
			if mask&(1<<i) == 0 {
				continue
			}
			selected = append(selected, cookie)
			if i < len(want) {
				expected = append(expected, want[i])
			}
		}
		if got := pixivSessionCookieKeys(selected); !slices.Equal(got, expected) {
			t.Fatalf("输入组合 %08b，清理目标数 %d，期望 %d，或目标身份不匹配", mask, len(got), len(expected))
		}
	}
	if len(pixivSessionCookieKeys(nil)) != 0 {
		t.Fatal("空输入应返回空列表")
	}
}

func TestHasPixivMainTarget(t *testing.T) {
	if !hasPixivMainTarget([]cdpTargetInfo{
		{Type: "page", URL: "https://www.pixiv.net/"},
		{Type: "page", URL: "https://pixiv.net/artworks"},
	}) {
		t.Fatal("pixiv 主站页面应命中")
	}
	if !hasPixivMainTarget([]cdpTargetInfo{{Type: "page", URL: "https://www.pixiv.net:443/"}}) {
		t.Fatal("带端口主机应命中")
	}
	if !hasPixivMainTarget([]cdpTargetInfo{{Type: "page", URL: "HTTPS://WWW.PIXIV.NET/"}}) {
		t.Fatal("大写主机应命中")
	}
	cases := []cdpTargetInfo{
		{Type: "page", URL: "https://accounts.pixiv.net/login"}, // 登录页不算
		{Type: "page", URL: "https://pixiv.net.evil.com/"},      // 伪装域
		{Type: "iframe", URL: "https://www.pixiv.net/"},         // 非 page
		{Type: "background_page", URL: "chrome-extension://x"},
		{Type: "page"},
	}
	for _, target := range cases {
		if hasPixivMainTarget([]cdpTargetInfo{target}) {
			t.Fatalf("不应命中: %#v", target)
		}
	}
	if hasPixivMainTarget(nil) {
		t.Fatal("空列表不应命中")
	}
}

func TestURLHost(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"https://www.pixiv.net/", "www.pixiv.net", true},
		{"https://pixiv.net", "pixiv.net", true},
		{"http://127.0.0.1:9222/json", "127.0.0.1", true},
		{"HTTPS://WWW.PIXIV.NET/Path", "www.pixiv.net", true},
		{"about:blank", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := urlHost(c.raw)
		if got != c.want || ok != c.ok {
			t.Fatalf("urlHost(%q) = (%q,%v)，期望 (%q,%v)", c.raw, got, ok, c.want, c.ok)
		}
	}
}

func TestIsPixivMainHostAndNavigationAllow(t *testing.T) {
	if !isPixivMainHost("pixiv.net") || !isPixivMainHost("www.pixiv.net") {
		t.Fatal("pixiv 主站 host 应命中")
	}
	for _, host := range []string{"accounts.pixiv.net", "pixiv.net.evil.com", ""} {
		if isPixivMainHost(host) {
			t.Fatalf("不应命中 host %q", host)
		}
	}
	if !allowPixivNavigation("https://accounts.pixiv.net/login") ||
		!allowPixivNavigation("https://www.pixiv.net/artworks") {
		t.Fatal("pixiv 登录跳转应放行")
	}
	for _, raw := range []string{"https://evil.com/", "http://www.pixiv.net/", "pixivtool-recaptcha://done?t=x", "not a url"} {
		if allowPixivNavigation(raw) {
			t.Fatalf("不应放行 %q", raw)
		}
	}
}

func TestBrowserCandidatesAndFinder(t *testing.T) {
	env := map[string]string{
		"PROGRAMFILES":      `C:\Program Files`,
		"PROGRAMFILES(X86)": `C:\Program Files (x86)`,
		"LOCALAPPDATA":      `C:\Users\u\AppData\Local`,
	}
	getenv := func(key string) string { return env[key] }
	got := browserCandidates("windows", getenv)
	want := []string{
		filepath.Join(env["PROGRAMFILES"], "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(env["PROGRAMFILES"], "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(env["PROGRAMFILES(X86)"], "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(env["PROGRAMFILES(X86)"], "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(env["LOCALAPPDATA"], "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(env["LOCALAPPDATA"], "Microsoft", "Edge", "Application", "msedge.exe"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Windows 候选顺序 = %#v，期望 %#v", got, want)
	}

	darwin := browserCandidates("darwin", func(string) string { return "" })
	if len(darwin) != 3 || darwin[0] != "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" {
		t.Fatalf("macOS 候选列表错误: %#v", darwin)
	}

	// 注入存在性：首个存在的候选胜出。
	exists := func(path string) bool { return path == want[1] || path == want[4] }
	if found, ok := findBrowserIn(want, exists); !ok || found != want[1] {
		t.Fatalf("findBrowserIn = (%q,%v)，期望 %q", found, ok, want[1])
	}
	if _, ok := findBrowserIn(want, func(string) bool { return false }); ok {
		t.Fatal("无候选存在时应返回 false")
	}
}

func TestAvatarFilename(t *testing.T) {
	if name, ok := avatarFilename("https://i.pximg.net/user-profile/img/2024/01/01/12345_abcdef_50.jpg"); !ok || name != "12345_abcdef_50.jpg" {
		t.Fatalf("头像文件名 = (%q,%v)", name, ok)
	}
	for _, raw := range []string{"https://x/..%2Fevil", "https://x/", "https://x/a b.jpg", "https://x/a.jpg?x=1"} {
		if _, ok := avatarFilename(raw); ok {
			t.Fatalf("非法头像 URL 应拒绝: %q", raw)
		}
	}
}

func TestAvatarSchemeURL(t *testing.T) {
	if got := avatarSchemeURL("windows", "a_50.jpg"); got != "http://pixiv-avatar.localhost/a_50.jpg" {
		t.Fatalf("Windows 头像 URL = %q", got)
	}
	for _, goos := range []string{"darwin", "linux"} {
		if got := avatarSchemeURL(goos, "a_50.jpg"); got != "pixiv-avatar://localhost/a_50.jpg" {
			t.Fatalf("%s 头像 URL = %q", goos, got)
		}
	}
	// 本机平台形态断言（迁移自 auth_cmds.rs:605-607）。
	want := "pixiv-avatar://localhost/a_50.jpg"
	if runtime.GOOS == "windows" {
		want = "http://pixiv-avatar.localhost/a_50.jpg"
	}
	if got := avatarSchemeURL(runtime.GOOS, "a_50.jpg"); got != want {
		t.Fatalf("本机平台头像 URL = %q，期望 %q", got, want)
	}
}

func TestAuthStatusBody(t *testing.T) {
	userData := map[string]any{
		"id":            "28640",
		"pixivId":       "pixiv_id_x",
		"name":          "用户名",
		"profileImg":    "https://i.pximg.net/user-profile/img.png",
		"profileImgBig": "https://i.pximg.net/user-profile-big/img.png",
	}
	body := authStatusBody(userData)
	if !body.IsLoggedIn {
		t.Fatal("非空 userData 应判定已登录")
	}
	assertPtr := func(name string, ptr *string, want string) {
		t.Helper()
		if ptr == nil || *ptr != want {
			t.Fatalf("%s = %v，期望 %q", name, ptr, want)
		}
	}
	assertPtr("user_id", body.UserID, "28640")
	assertPtr("pixiv_id", body.PixivID, "pixiv_id_x")
	assertPtr("name", body.Name, "用户名")
	assertPtr("profile_img", body.ProfileImg, "https://i.pximg.net/user-profile/img.png")

	// 数字 id 转字符串；profileImg 空则兜底 profileImgBig。
	fallback := authStatusBody(map[string]any{
		"id":            float64(123),
		"profileImg":    "",
		"profileImgBig": "https://i.pximg.net/big.png",
	})
	assertPtr("数字 user_id", fallback.UserID, "123")
	assertPtr("兜底 profile_img", fallback.ProfileImg, "https://i.pximg.net/big.png")

	for _, empty := range []any{map[string]any{}, nil, "x", []any{}, float64(1)} {
		if authStatusBody(empty).IsLoggedIn {
			t.Fatalf("userData=%v 应判定未登录", empty)
		}
	}
}

func TestAuthStatusJSONShape(t *testing.T) {
	loggedOut, err := json.Marshal(contract.AuthStatusResponse{})
	if err != nil {
		t.Fatal(err)
	}
	if string(loggedOut) != `{"is_logged_in":false}` {
		t.Fatalf("未登录形状 = %s", loggedOut)
	}

	userID, pixivID, name, img := "1", "pid", "n", ""
	loggedIn, err := json.Marshal(contract.AuthStatusResponse{
		IsLoggedIn: true,
		UserID:     &userID,
		PixivID:    &pixivID,
		Name:       &name,
		ProfileImg: &img,
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(loggedIn, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"is_logged_in", "user_id", "pixiv_id", "name", "profile_img"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("成功形状缺少 %q: %s", key, loggedIn)
		}
	}
	if _, ok := decoded["avatar_url"]; ok {
		t.Fatalf("无头像缓存时不应出现 avatar_url: %s", loggedIn)
	}
}

func TestFallbackAccountID(t *testing.T) {
	account := func(id string) creds.AccountInfo { return creds.AccountInfo{UserID: id} }
	accounts := []creds.AccountInfo{account("100"), account("200")}
	if got := fallbackAccountID(accounts, "200"); got != "100" {
		t.Fatalf("回退 = %q，期望 100", got)
	}
	if got := fallbackAccountID(accounts, "100"); got != "200" {
		t.Fatalf("回退 = %q，期望 200", got)
	}
	if got := fallbackAccountID(nil, "100"); got != "" {
		t.Fatalf("空列表回退 = %q，期望空", got)
	}
}

func TestShouldPersistCredentials(t *testing.T) {
	if !shouldPersistCredentials(false, false) {
		t.Fatal("首次 status 校验应补建账号条目")
	}
	if shouldPersistCredentials(false, true) {
		t.Fatal("已登记账号的 status 校验不应重写凭据")
	}
	if !shouldPersistCredentials(true, true) {
		t.Fatal("显式登录应重写凭据")
	}
}

func TestForceWebviewLogin(t *testing.T) {
	env := func(key string) string {
		if key == "PIXIV_TOOL_FORCE_WEBVIEW_LOGIN" {
			return "1"
		}
		return ""
	}
	if !forceWebviewLogin(env) {
		t.Fatal("PIXIV_TOOL_FORCE_WEBVIEW_LOGIN=1 应强制 webview")
	}
	if forceWebviewLogin(func(string) string { return "0" }) {
		t.Fatal("非 1 不应强制 webview")
	}
}

func TestRunningTaskWarning(t *testing.T) {
	service := &Service{}
	if warning := service.runningTaskWarning(context.Background()); warning != nil {
		t.Fatalf("未注入任务列表时应无提示: %q", *warning)
	}

	service.tasks = fakeTaskLister{rows: []store.TaskRow{
		{Status: "running"}, {Status: "paused"}, {Status: "done"}, {Status: "canceled"},
	}}
	warning := service.runningTaskWarning(context.Background())
	if warning == nil || *warning != "有 2 个进行中的抓取任务仍按其创建时的账号执行" {
		t.Fatalf("提示 = %v，期望含 2 个非终态任务", warning)
	}

	service.tasks = fakeTaskLister{rows: []store.TaskRow{{Status: "done"}}}
	if warning := service.runningTaskWarning(context.Background()); warning != nil {
		t.Fatalf("全终态任务不应有提示: %q", *warning)
	}
	service.tasks = fakeTaskLister{err: context.Canceled}
	if warning := service.runningTaskWarning(context.Background()); warning != nil {
		t.Fatal("任务查询失败应按无提示处理")
	}
}

type fakeTaskLister struct {
	rows []store.TaskRow
	err  error
}

func (f fakeTaskLister) ListTasks(context.Context, string) ([]store.TaskRow, error) {
	return f.rows, f.err
}
