package auth

import (
	"context"
	"encoding/json/v2"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/Pyxidanthera/internal/contract"
	"github.com/gbandszxc/Pyxidanthera/internal/creds"
	"github.com/gbandszxc/Pyxidanthera/internal/paths"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

type fakeSecrets struct {
	mu     sync.Mutex
	values map[string]string
	err    error
}

func newFakeSecrets() *fakeSecrets {
	return &fakeSecrets{values: make(map[string]string)}
}

func (f *fakeSecrets) Get(key string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	value, ok := f.values[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return []byte(value), nil
}

func (f *fakeSecrets) Set(key string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.values[key] = string(value)
	return nil
}

func (f *fakeSecrets) Delete(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if _, ok := f.values[key]; !ok {
		return mygo.ErrSecretNotFound
	}
	delete(f.values, key)
	return nil
}

type fakeCache struct {
	mu         sync.Mutex
	invalidate int
}

func (f *fakeCache) Invalidate() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidate++
}

func (f *fakeCache) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.invalidate
}

func newTestService(t *testing.T) (*Service, *fakeSecrets, *fakeCache) {
	t.Helper()
	dir := t.TempDir()
	secrets := newFakeSecrets()
	cookies := creds.NewCookieStoreWith(secrets)
	accounts := creds.NewAccountManagerWith(dir, secrets)
	cache := &fakeCache{}
	service := New(
		WithPaths(paths.Paths{DataDir: dir, ConfigDir: dir}),
		WithCookies(cookies),
		WithAccounts(accounts),
		WithSessionCache(cache),
	)
	return service, secrets, cache
}

func TestLoginSavesCookiesEnrollsAndInvalidates(t *testing.T) {
	service, _, cache := newTestService(t)
	service.findBrowser = func() (string, bool) { return "chrome", true }
	service.browserLogin = func(context.Context, string, string) LoginResult {
		return LoginResult{
			Status: "success",
			Cookies: map[string]string{
				"PHPSESSID":    "session-1",
				"x-csrf-token": "csrf-1",
			},
			User: &pixiv.UserInfo{UserID: "100", PixivID: "pid", Name: "名", ProfileImg: "img"},
		}
	}

	response, err := service.Login(context.Background())
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if response.Status != "success" || response.Message != "登录成功" || response.User == nil {
		t.Fatalf("登录响应 = %+v", response)
	}
	if response.User.UserID != "100" || response.User.PixivID != "pid" {
		t.Fatalf("用户信息 = %+v", response.User)
	}
	cookies, err := service.cookies.Load()
	if err != nil || cookies["PHPSESSID"] != "session-1" || cookies["x-csrf-token"] != "csrf-1" {
		t.Fatalf("default 登录态 = %v, %v", cookies, err)
	}
	if active := service.accounts.Active(); active != "100" {
		t.Fatalf("激活账号 = %q，期望 100", active)
	}
	accountCookies, err := service.accounts.LoadCookies("100")
	if err != nil || accountCookies["PHPSESSID"] != "session-1" {
		t.Fatalf("账号条目 = %v, %v", accountCookies, err)
	}
	if cache.count() != 1 {
		t.Fatalf("会话缓存失效次数 = %d，期望 1", cache.count())
	}

	// 返回载荷不得包含任何 Cookie / token 原文。
	payload, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	for _, secretValue := range []string{"PHPSESSID", "session-1", "csrf-1"} {
		if strings.Contains(string(payload), secretValue) {
			t.Fatalf("登录响应泄露 %q: %s", secretValue, payload)
		}
	}
}

func TestLoginTerminalShapes(t *testing.T) {
	service, _, _ := newTestService(t)
	service.findBrowser = func() (string, bool) { return "chrome", true }
	cases := []struct {
		name    string
		result  LoginResult
		status  string
		message string
	}{
		{"超时", LoginResult{Status: "timeout", Message: "登录超时（300s）"}, "timeout", "登录超时（300s）"},
		{"取消空文案", LoginResult{Status: "cancelled"}, "cancelled", "登录取消"},
		{"错误", LoginResult{Status: "error", Message: "启动浏览器进程失败: x"}, "error", "启动浏览器进程失败: x"},
		{"成功但无 Cookie", LoginResult{Status: "success"}, "error", "登录取消"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			service.browserLogin = func(context.Context, string, string) LoginResult { return c.result }
			response, err := service.Login(context.Background())
			if err != nil {
				t.Fatalf("Login: %v", err)
			}
			if response.Status != c.status || response.Message != c.message || response.User != nil {
				t.Fatalf("响应 = %+v，期望 status=%s message=%s", response, c.status, c.message)
			}
		})
	}
}

func TestLoginManualSavesProbeResult(t *testing.T) {
	service, _, cache := newTestService(t)
	var probed string
	service.probe = func(_ context.Context, phpsessid string) (*pixiv.SessionProbe, error) {
		probed = phpsessid
		return &pixiv.SessionProbe{
			CSRFToken:  "csrf-manual",
			IsLoggedIn: true,
			User:       &pixiv.UserInfo{UserID: "200", PixivID: "pid2", Name: "名2"},
		}, nil
	}
	response, err := service.LoginManual(context.Background(), " PHPSESSID=abc123; other=1 ")
	if err != nil {
		t.Fatalf("LoginManual: %v", err)
	}
	if probed != "abc123" {
		t.Fatalf("探测 PHPSESSID = %q，期望 abc123", probed)
	}
	if response.Status != "success" || response.Message != "Cookie 已保存" || response.User.UserID != "200" {
		t.Fatalf("响应 = %+v", response)
	}
	cookies, _ := service.cookies.Load()
	if cookies["PHPSESSID"] != "abc123" || cookies["x-csrf-token"] != "csrf-manual" {
		t.Fatalf("保存的登录态 = %v", cookies)
	}
	if service.accounts.Active() != "200" || cache.count() != 1 {
		t.Fatalf("active=%q invalidate=%d", service.accounts.Active(), cache.count())
	}
}

func TestLoginManualInvalidProbeIsError(t *testing.T) {
	service, _, _ := newTestService(t)
	service.probe = func(context.Context, string) (*pixiv.SessionProbe, error) {
		return nil, &pixiv.ProbeError{Kind: pixiv.ProbeInvalid, Msg: "PHPSESSID 无效或已过期"}
	}
	if _, err := service.LoginManual(context.Background(), "abc"); err == nil || err.Error() != "PHPSESSID 无效或已过期" {
		t.Fatalf("错误 = %v", err)
	}
}

func TestStatusClearsAuthFailure(t *testing.T) {
	service, _, cache := newTestService(t)
	mustEnroll(t, service, "100", map[string]string{"PHPSESSID": "stale"})
	if err := service.cookies.Save(map[string]string{"PHPSESSID": "stale"}); err != nil {
		t.Fatal(err)
	}
	service.statusProbe = func(context.Context, map[string]string) (any, *pixiv.Client, error) {
		return nil, nil, pixiv.ErrAuth
	}
	response, err := service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if response.IsLoggedIn {
		t.Fatal("401/403 应判定未登录")
	}
	if cookies, _ := service.cookies.Load(); len(cookies) != 0 {
		t.Fatalf("失效登录态应被清除，残留 %v", cookies)
	}
	if len(service.accounts.List()) != 0 || service.accounts.Active() != "" {
		t.Fatalf("失效账号应被移除: %v active=%q", service.accounts.List(), service.accounts.Active())
	}
	if cache.count() != 1 {
		t.Fatalf("会话缓存失效次数 = %d，期望 1", cache.count())
	}
}

func TestStatusKeepsCookiesOnOtherFailure(t *testing.T) {
	service, _, cache := newTestService(t)
	mustEnroll(t, service, "100", map[string]string{"PHPSESSID": "keep"})
	if err := service.cookies.Save(map[string]string{"PHPSESSID": "keep"}); err != nil {
		t.Fatal(err)
	}
	service.statusProbe = func(context.Context, map[string]string) (any, *pixiv.Client, error) {
		return nil, nil, &pixiv.PixivError{Kind: pixiv.KindNetwork, Detail: "boom"}
	}
	response, err := service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if response.IsLoggedIn {
		t.Fatal("网络失败应显示未登录")
	}
	if cookies, _ := service.cookies.Load(); cookies["PHPSESSID"] != "keep" {
		t.Fatalf("其它失败应保留 cookie，实际 %v", cookies)
	}
	if len(service.accounts.List()) != 1 || service.accounts.Active() != "100" {
		t.Fatalf("其它失败不应移除账号: %v", service.accounts.List())
	}
	if cache.count() != 0 {
		t.Fatalf("其它失败不应使会话缓存失效，实际 %d", cache.count())
	}
}

func TestStatusSuccessShapeAndEnrolls(t *testing.T) {
	service, _, _ := newTestService(t)
	if err := service.cookies.Save(map[string]string{"PHPSESSID": "ok", "x-csrf-token": "t"}); err != nil {
		t.Fatal(err)
	}
	service.statusProbe = func(context.Context, map[string]string) (any, *pixiv.Client, error) {
		return map[string]any{
			"id":         "300",
			"pixivId":    "pid3",
			"name":       "名3",
			"profileImg": "",
		}, nil, nil
	}
	response, err := service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !response.IsLoggedIn || *response.UserID != "300" || *response.PixivID != "pid3" {
		t.Fatalf("状态响应 = %+v", response)
	}
	if response.AvatarURL != nil {
		t.Fatal("无 profileImg 时不应有头像 URL")
	}
	// 首次校验（未登记过）应补建账号条目（旧单账号迁移语义）。
	if service.accounts.Active() != "300" {
		t.Fatalf("active = %q", service.accounts.Active())
	}
	cookies, err := service.accounts.LoadCookies("300")
	if err != nil || cookies["PHPSESSID"] != "ok" {
		t.Fatalf("补建账号条目 = %v, %v", cookies, err)
	}
}

func TestLogoutFallsBackToFirstRemainingAccount(t *testing.T) {
	service, _, cache := newTestService(t)
	mustEnroll(t, service, "100", map[string]string{"PHPSESSID": "cookie-100"})
	mustEnroll(t, service, "200", map[string]string{"PHPSESSID": "cookie-200"})
	if err := service.cookies.Save(map[string]string{"PHPSESSID": "cookie-200"}); err != nil {
		t.Fatal(err)
	}
	response, err := service.Logout(context.Background())
	if err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if response.Status != "success" || !response.FallbackApplied || response.Warning != nil {
		t.Fatalf("响应 = %+v", response)
	}
	cookies, _ := service.cookies.Load()
	if cookies["PHPSESSID"] != "cookie-100" {
		t.Fatalf("default 回退 = %v，期望 cookie-100", cookies)
	}
	if service.accounts.Active() != "100" {
		t.Fatalf("active = %q，期望回退到 100", service.accounts.Active())
	}
	if list := service.accounts.List(); len(list) != 1 || list[0].UserID != "100" {
		t.Fatalf("账号列表 = %v", list)
	}
	if cache.count() != 1 {
		t.Fatalf("会话缓存失效次数 = %d", cache.count())
	}
}

func TestLogoutWithoutFallback(t *testing.T) {
	service, _, cache := newTestService(t)
	mustEnroll(t, service, "100", map[string]string{"PHPSESSID": "cookie-100"})
	if err := service.cookies.Save(map[string]string{"PHPSESSID": "cookie-100"}); err != nil {
		t.Fatal(err)
	}
	response, err := service.Logout(context.Background())
	if err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if response.FallbackApplied {
		t.Fatalf("无剩余账号不应回退: %+v", response)
	}
	if cookies, _ := service.cookies.Load(); len(cookies) != 0 {
		t.Fatalf("default 应清空，残留 %v", cookies)
	}
	if len(service.accounts.List()) != 0 {
		t.Fatalf("账号列表应清空: %v", service.accounts.List())
	}
	if cache.count() != 1 {
		t.Fatalf("会话缓存失效次数 = %d", cache.count())
	}
}

func TestLogoutIncludesRunningTaskWarning(t *testing.T) {
	service, _, _ := newTestService(t)
	service.tasks = fakeTaskLister{rows: []store.TaskRow{{Status: "running"}, {Status: "done"}}}
	response, err := service.Logout(context.Background())
	if err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if response.Warning == nil || !strings.Contains(*response.Warning, "1") {
		t.Fatalf("warning = %v", response.Warning)
	}
}

func TestAccountsListIncludesAvatarURL(t *testing.T) {
	service, _, _ := newTestService(t)
	if err := service.accounts.Enroll(creds.AccountInfo{
		UserID: "100", PixivID: "p1", Name: "n1", AvatarFile: "100.jpg", SavedAt: 11,
	}, map[string]string{"PHPSESSID": "c1"}); err != nil {
		t.Fatal(err)
	}
	if err := service.accounts.Upsert(creds.AccountInfo{UserID: "200", PixivID: "p2", Name: "n2", SavedAt: 22}); err != nil {
		t.Fatal(err)
	}
	response, err := service.AccountsList(context.Background())
	if err != nil {
		t.Fatalf("AccountsList: %v", err)
	}
	if response.Active == nil || *response.Active != "200" || len(response.Accounts) != 2 {
		t.Fatalf("响应 = %+v", response)
	}
	items := map[string]contract.AuthAccount{}
	for _, item := range response.Accounts {
		items[item.UserID] = item
	}
	if items["100"].AvatarURL == nil || *items["100"].AvatarURL != avatarSchemeURL(runtime.GOOS, "100.jpg") {
		t.Fatalf("100 头像 URL = %v", items["100"].AvatarURL)
	}
	if items["200"].AvatarURL != nil {
		t.Fatalf("无头像缓存不应有 avatar_url: %v", items["200"].AvatarURL)
	}
}

func TestAccountSwitch(t *testing.T) {
	service, _, cache := newTestService(t)
	mustEnroll(t, service, "100", map[string]string{"PHPSESSID": "cookie-100"})
	mustEnroll(t, service, "200", map[string]string{"PHPSESSID": "cookie-200"})
	if err := service.cookies.Save(map[string]string{"PHPSESSID": "cookie-200"}); err != nil {
		t.Fatal(err)
	}
	response, err := service.AccountSwitch(context.Background(), "100")
	if err != nil {
		t.Fatalf("AccountSwitch: %v", err)
	}
	if response.Status != "success" || service.accounts.Active() != "100" {
		t.Fatalf("响应 = %+v active=%q", response, service.accounts.Active())
	}
	cookies, _ := service.cookies.Load()
	if cookies["PHPSESSID"] != "cookie-100" {
		t.Fatalf("default 登录态 = %v", cookies)
	}
	if cache.count() != 1 {
		t.Fatalf("会话缓存失效次数 = %d", cache.count())
	}

	if _, err := service.AccountSwitch(context.Background(), "999"); err == nil ||
		err.Error() != "账号未登记，无法切换登录态" {
		t.Fatalf("未登记账号错误 = %v", err)
	}
	if err := service.accounts.Upsert(creds.AccountInfo{UserID: "300"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AccountSwitch(context.Background(), "300"); err == nil ||
		err.Error() != "该账号的登录态不存在或已失效，请重新登录" {
		t.Fatalf("缺凭据账号错误 = %v", err)
	}
}

func mustEnroll(t *testing.T, service *Service, userID string, cookies map[string]string) {
	t.Helper()
	if err := service.accounts.Enroll(creds.AccountInfo{UserID: userID, SavedAt: 1}, cookies); err != nil {
		t.Fatalf("登记账号 %s: %v", userID, err)
	}
}
