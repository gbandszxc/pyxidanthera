package sync

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

func TestEndpointOverrideWinsOverSettings(t *testing.T) {
	settings := config.Default()
	settings.WebdavURL = "https://saved.example.com/dav"
	settings.WebdavUsername = "saved-user"

	over := &contract.SyncConfigOverride{
		WebdavURL:      new("http://draft.example.com/dav/"),
		WebdavUsername: new("draft-user"),
		WebdavPassword: new("draft-pass"),
	}
	// 解析路径仍会调用读取函数（密码覆盖后内部丢弃其返回值），但绝不应依赖它。
	readNoCredential := func(string) (string, bool, error) { return "", false, nil }

	endpoint, err := resolveEndpoint(settings, over, readNoCredential)
	if err != nil {
		t.Fatalf("草稿覆盖解析失败: %v", err)
	}
	if endpoint.baseURL != "http://draft.example.com/dav" {
		t.Fatalf("baseURL = %q", endpoint.baseURL)
	}
	if endpoint.username != "draft-user" || endpoint.password != "draft-pass" {
		t.Fatalf("凭据 = %q / %q", endpoint.username, endpoint.password)
	}

	// 全部缺省 → 用已保存值 + 凭据库
	endpoint, err = resolveEndpoint(settings, nil, func(account string) (string, bool, error) {
		if account != creds.WebDAVPasswordAccount {
			t.Fatalf("读取 account = %q", account)
		}
		return "pw", true, nil
	})
	if err != nil {
		t.Fatalf("缺省解析失败: %v", err)
	}
	if endpoint.baseURL != "https://saved.example.com/dav" || endpoint.password != "pw" {
		t.Fatalf("缺省端点 = %+v", endpoint)
	}
}

func TestEndpointErrors(t *testing.T) {
	noCredential := func(string) (string, bool, error) { return "", false, nil }

	// 地址缺失
	_, err := resolveEndpoint(config.Default(), nil, noCredential)
	mustCode(t, err, CodeConfigIncomplete)
	if err.Field == nil || *err.Field != "webdav_url" {
		t.Fatalf("field = %v", err.Field)
	}

	// 地址非法
	_, err = resolveEndpoint(config.Default(), &contract.SyncConfigOverride{
		WebdavURL: new("ftp://dav.example.com"),
	}, noCredential)
	mustCode(t, err, CodeURLInvalid)

	// 有用户名但凭据库无密码
	_, err = resolveEndpoint(config.Default(), &contract.SyncConfigOverride{
		WebdavURL:      new("https://dav.example.com"),
		WebdavUsername: new("alice"),
	}, noCredential)
	mustCode(t, err, CodeConfigIncomplete)
	if err.Field == nil || *err.Field != "webdav_password" {
		t.Fatalf("field = %v", err.Field)
	}

	// 匿名（无用户名）不要求密码
	if _, err := resolveEndpoint(config.Default(), &contract.SyncConfigOverride{
		WebdavURL: new("https://dav.example.com"),
	}, noCredential); err != nil {
		t.Fatalf("匿名端点不应失败: %v", err)
	}

	// 显式清除密码（空串）等同未配置
	_, err = resolveEndpoint(config.Default(), &contract.SyncConfigOverride{
		WebdavURL:      new("https://dav.example.com"),
		WebdavUsername: new("alice"),
		WebdavPassword: new(""),
	}, noCredential)
	mustCode(t, err, CodeConfigIncomplete)

	// 凭据库读取失败 → sync_internal（固定文案）
	_, err = resolveEndpoint(config.Default(), &contract.SyncConfigOverride{
		WebdavURL: new("https://dav.example.com"),
	}, func(string) (string, bool, error) {
		return "", false, errors.New("无法读取同步凭据，请检查系统凭据存储")
	})
	mustCode(t, err, CodeInternal)
	if err.Message != "无法读取同步凭据，请检查系统凭据存储" {
		t.Fatalf("message = %q", err.Message)
	}
}

func TestPassphraseResolution(t *testing.T) {
	noCredential := func(string) (string, bool, error) { return "", false, nil }

	for _, value := range []string{"12345678", "短"} {
		passphrase, err := resolvePassphrase(&contract.SyncConfigOverride{SyncPassphrase: new(value)}, noCredential)
		if err != nil || passphrase != value {
			t.Fatalf("草稿口令 %q = %q, %v", value, passphrase, err)
		}
	}

	// 未设置 / 显式清除（空串或空白）→ 内置默认口令（ADR 0049）
	for _, over := range []*contract.SyncConfigOverride{
		nil,
		{SyncPassphrase: new("   ")},
		{SyncPassphrase: new("")},
	} {
		passphrase, err := resolvePassphrase(over, noCredential)
		if err != nil || passphrase != creds.DefaultSyncPassphrase {
			t.Fatalf("空口令解析 = %q, %v", passphrase, err)
		}
	}

	// 未覆盖时读凭据库
	passphrase, err := resolvePassphrase(nil, func(account string) (string, bool, error) {
		if account != creds.SyncPassphraseAccount {
			t.Fatalf("读取 account = %q", account)
		}
		return "from-keyring-1234", true, nil
	})
	if err != nil || passphrase != "from-keyring-1234" {
		t.Fatalf("凭据库口令 = %q, %v", passphrase, err)
	}

	// 读取失败 → sync_internal
	if _, err := resolvePassphrase(nil, func(string) (string, bool, error) {
		return "", false, errors.New("无法读取同步凭据，请检查系统凭据存储")
	}); err == nil || err.Code != CodeInternal {
		t.Fatalf("凭据读取失败 = %v", err)
	}
}

func TestImportAccountsActiveRules(t *testing.T) {
	secrets := newMemSecrets()
	accounts := creds.NewAccountManagerWith(t.TempDir(), secrets)
	cookies := creds.NewCookieStoreWith(secrets)
	invalidated := 0
	service := NewService(
		WithAccounts(accounts),
		WithCookieStore(cookies),
		WithSessionInvalidator(func() { invalidated++ }),
	)

	// 首次：本地无 active → 采用云端 active，并写 default 镜像。
	payload := &AccountsPayload{
		Active: new("111"),
		Items:  []AccountItem{testAccountItem("111", "s1"), testAccountItem("222", "s2")},
	}
	imported, activeChanged, authChanged, err := service.importAccounts(payload)
	if err != nil {
		t.Fatalf("首次导入失败: %v", err)
	}
	if imported != 2 || !activeChanged || !authChanged {
		t.Fatalf("首次导入 = %d/%v/%v", imported, activeChanged, authChanged)
	}
	if accounts.Active() != "111" || len(accounts.List()) != 2 {
		t.Fatalf("active=%q list=%d", accounts.Active(), len(accounts.List()))
	}
	assertDefaultPHPSESSID(t, cookies, "s1")
	if invalidated != 1 {
		t.Fatalf("会话缓存失效次数 = %d", invalidated)
	}

	// 本地已有 active：保持不变；云端 active == 本地时刷新 default。
	if err := accounts.SetActive("222"); err != nil {
		t.Fatalf("切换本地 active 失败: %v", err)
	}
	payload = &AccountsPayload{
		Active: new("222"),
		Items:  []AccountItem{testAccountItem("111", "s1-new"), testAccountItem("222", "s2-new")},
	}
	_, activeChanged, authChanged, err = service.importAccounts(payload)
	if err != nil {
		t.Fatalf("第二次导入失败: %v", err)
	}
	if activeChanged || !authChanged {
		t.Fatalf("第二次导入 = %v/%v", activeChanged, authChanged)
	}
	if accounts.Active() != "222" {
		t.Fatalf("本地 active 被改动: %q", accounts.Active())
	}
	assertDefaultPHPSESSID(t, cookies, "s2-new")
	if invalidated != 2 {
		t.Fatalf("会话缓存失效次数 = %d", invalidated)
	}

	// 本地 active 与云端 active 不同：不切换、不刷新 default，但仍导入账户。
	payload = &AccountsPayload{
		Active: new("111"),
		Items:  []AccountItem{testAccountItem("111", "s1-newer"), testAccountItem("222", "s2-newer")},
	}
	_, activeChanged, authChanged, err = service.importAccounts(payload)
	if err != nil {
		t.Fatalf("第三次导入失败: %v", err)
	}
	if activeChanged || !authChanged {
		t.Fatalf("第三次导入 = %v/%v", activeChanged, authChanged)
	}
	if accounts.Active() != "222" {
		t.Fatalf("本地 active 被改动: %q", accounts.Active())
	}
	assertDefaultPHPSESSID(t, cookies, "s2-new")
	if invalidated != 3 {
		t.Fatalf("会话缓存失效次数 = %d", invalidated)
	}

	// 本地 active 不在导入集合：保持不变。
	if err := accounts.SetActivePointer("999"); err != nil {
		t.Fatalf("设置本地 active 失败: %v", err)
	}
	payload = &AccountsPayload{Active: new("111"), Items: []AccountItem{testAccountItem("111", "x"), testAccountItem("222", "y")}}
	_, activeChanged, authChanged, err = service.importAccounts(payload)
	if err != nil || activeChanged || !authChanged {
		t.Fatalf("第四次导入 = %v/%v/%v", activeChanged, authChanged, err)
	}
	if accounts.Active() != "999" {
		t.Fatalf("本地 active 被改动: %q", accounts.Active())
	}

	// 本地无 active 且云端 active 不在导入集合：保持没有 active（不擅自挑一个）。
	if err := accounts.SetActivePointer(""); err != nil {
		t.Fatalf("清空 active 失败: %v", err)
	}
	payload = &AccountsPayload{Active: new("999"), Items: []AccountItem{testAccountItem("111", "z")}}
	_, activeChanged, authChanged, err = service.importAccounts(payload)
	if err != nil || activeChanged || !authChanged {
		t.Fatalf("第五次导入 = %v/%v/%v", activeChanged, authChanged, err)
	}
	if accounts.Active() != "" {
		t.Fatalf("不应擅自挑 active: %q", accounts.Active())
	}
}

// testAccountItem 构造带 PHPSESSID 的账户载荷条目。
func testAccountItem(userID, sessionID string) AccountItem {
	return AccountItem{
		UserID:  userID,
		Info:    creds.AccountInfo{UserID: userID, Name: "user-" + userID},
		Cookies: map[string]string{"PHPSESSID": sessionID, "x-csrf-token": "csrf"},
	}
}

// assertDefaultPHPSESSID 断言默认条目镜像的 PHPSESSID。
func assertDefaultPHPSESSID(t *testing.T, cookies *creds.CookieStore, want string) {
	t.Helper()
	loaded, err := cookies.Load()
	if err != nil {
		t.Fatalf("读取默认登录态失败: %v", err)
	}
	if loaded["PHPSESSID"] != want {
		t.Fatalf("default PHPSESSID = %q, want %q", loaded["PHPSESSID"], want)
	}
}

// fakeDAVStore 是内存 WebDAV 服务：MKCOL 201、PUT 保存、HEAD/GET 读回。
type fakeDAVStore struct {
	mu           sync.Mutex
	object       []byte
	lastModified string
}

func (f *fakeDAVStore) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/dav", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "MKCOL" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/dav/"+RemoteFileName, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.object = body
			f.lastModified = "Tue, 03 Nov 2026 10:00:00 GMT"
			w.WriteHeader(http.StatusCreated)
		case http.MethodHead:
			if f.object == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Last-Modified", f.lastModified)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			if f.object == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(f.object)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	return mux
}

// 连接探测不受上传与下载范围的约束，也不能改写已存在的备份。
func TestConnectionIndependentOfSyncScope(t *testing.T) {
	ts := newTestService(t)
	const stamp = "Tue, 03 Nov 2026 10:00:00 GMT"
	for _, exists := range []bool{false, true} {
		fake := &fakeDAVStore{}
		if exists {
			fake.object, fake.lastModified = []byte("original"), stamp
		}
		handler := fake.handler()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "MKCOL" && r.Method != http.MethodHead {
				t.Errorf("连接探测意外发送了 %s", r.Method)
			}
			handler.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		for mask := range 8 {
			ts.settings.mutate(func(settings *config.Settings) {
				settings.WebdavURL = server.URL + "/dav"
				settings.SyncScopeHistory = mask&1 != 0
				settings.SyncScopeAuth = mask&2 != 0
				settings.SyncScopeSaucenao = mask&4 != 0
			})
			out, err := ts.service.TestConnection(t.Context(), nil)
			if err != nil || out.HTTPStatus != http.StatusCreated || (out.BackupTime != nil) != exists || (exists && *out.BackupTime != stamp) {
				t.Fatalf("范围 %03b，有备份 %t，连接探测结果异常，错误 %v", mask, exists, err)
			}
		}
	}
}

// 端到端：测试连接 → 上传 → 清空本地 → 下载恢复，浏览历史条数与内容复原。
func TestTestConnectionUploadDownloadRestoresHistory(t *testing.T) {
	ctx := context.Background()
	ts := newTestService(t)
	fake := &fakeDAVStore{}
	server := httptest.NewServer(fake.handler())
	defer server.Close()

	ts.settings.mutate(func(settings *config.Settings) {
		settings.WebdavURL = server.URL + "/dav"
		settings.SaucenaoAPIKey = "local-key"
	})

	localRows := []store.BrowseHistoryEntry{
		{
			Kind: "illust", WorkID: 101, Title: "插画标题", AuthorID: 1, AuthorName: "作者A",
			PageCount: 2, XRestrict: 0, VisitedAt: "2026-01-02T00:00:00.000000Z",
		},
		{
			Kind: "novel", WorkID: 202, Title: "小说标题", AuthorID: 2, AuthorName: "作者B",
			PageCount: 1, XRestrict: 1, VisitedAt: "2026-01-03T00:00:00.000000Z",
		},
	}
	for i := range localRows {
		if err := ts.db.RecordBrowseHistory(ctx, &localRows[i]); err != nil {
			t.Fatalf("写入本地历史失败: %v", err)
		}
	}

	// ① 测试连接：MKCOL 201，暂无备份
	outcome, err := ts.service.TestConnection(ctx, nil)
	if err != nil {
		t.Fatalf("测试连接失败: %v", err)
	}
	if outcome.HTTPStatus != http.StatusCreated || outcome.BackupTime != nil {
		t.Fatalf("测试连接结果 = %+v", outcome)
	}

	// ② 上传历史 + API Key
	upload, err := ts.service.Upload(ctx, []string{"history", "saucenao"}, nil)
	if err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	if upload.HistoryCount != 2 || upload.AccountCount != 0 || !upload.SaucenaoIncluded || upload.Bytes == 0 {
		t.Fatalf("上传摘要 = %+v", upload)
	}

	// 云端包应能用内置默认口令解密（未设置自定义口令）。
	fake.mu.Lock()
	uploaded := append([]byte(nil), fake.object...)
	lastModified := fake.lastModified
	fake.mu.Unlock()
	plaintext, decryptErr := Decrypt(creds.DefaultSyncPassphrase, uploaded)
	if decryptErr != nil {
		t.Fatalf("云端包解密失败: %v", decryptErr)
	}
	parsed, parseErr := ParsePayload(plaintext)
	if parseErr != nil || parsed.History == nil || len(*parsed.History) != 2 || parsed.SaucenaoAPIKey == nil || *parsed.SaucenaoAPIKey != "local-key" {
		t.Fatalf("云端载荷 = %+v, %v", parsed, parseErr)
	}

	// ③ 再测连接 → 回显云端备份时间
	outcome, err = ts.service.TestConnection(ctx, nil)
	if err != nil {
		t.Fatalf("二次测试连接失败: %v", err)
	}
	if outcome.BackupTime == nil || *outcome.BackupTime != lastModified {
		t.Fatalf("备份时间 = %v", outcome.BackupTime)
	}

	// ④ 清空本地历史与 Key
	if deleted, clearErr := ts.db.ClearBrowseHistory(ctx); clearErr != nil || deleted != 2 {
		t.Fatalf("清空历史 = %d, %v", deleted, clearErr)
	}
	ts.settings.mutate(func(settings *config.Settings) { settings.SaucenaoAPIKey = "" })

	// ⑤ 下载恢复
	download, err := ts.service.Download(ctx, []string{"history", "saucenao"}, nil)
	if err != nil {
		t.Fatalf("下载恢复失败: %v", err)
	}
	if download.HistoryImported != 2 || !download.SaucenaoRestored {
		t.Fatalf("下载摘要 = %+v", download)
	}
	if got := ts.settings.Snapshot().SaucenaoAPIKey; got != "local-key" {
		t.Fatalf("恢复后 API Key = %q", got)
	}

	rows, total := mustListCount(t, ts.db)
	if total != 2 {
		t.Fatalf("恢复后历史条数 = %d", total)
	}
	if rows[0].WorkID != 202 || rows[0].Kind != "novel" || rows[0].VisitedAt != localRows[1].VisitedAt {
		t.Fatalf("恢复行 0 = %+v", rows[0])
	}
	if rows[1].WorkID != 101 || rows[1].Kind != "illust" || rows[1].VisitedAt != localRows[0].VisitedAt {
		t.Fatalf("恢复行 1 = %+v", rows[1])
	}
}
