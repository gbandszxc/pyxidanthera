package creds

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testAccount(userID string) AccountInfo {
	return AccountInfo{
		UserID:     userID,
		PixivID:    "pid_" + userID,
		Name:       "用户" + userID,
		ProfileImg: "https://i.pximg.net/" + userID + ".jpg",
		SavedAt:    0,
	}
}

func TestEntryNameRules(t *testing.T) {
	valid := []struct{ in, want string }{
		{"28640", "u-28640"},
		{" a-b_1 ", "u-a-b_1"},
		{"　 28640 　", "u-28640"}, // 全角空格按 Unicode 空白 trim
		{strings.Repeat("x", 64), "u-" + strings.Repeat("x", 64)},
	}
	for _, tt := range valid {
		got, ok := entryName(tt.in)
		if !ok || got != tt.want {
			t.Fatalf("entryName(%q) = %q,%v，期望 %q", tt.in, got, ok, tt.want)
		}
	}
	for _, in := range []string{"", "   ", "../evil", "id with space", "id/1", "id.1", "é", strings.Repeat("x", 65)} {
		if got, ok := entryName(in); ok {
			t.Fatalf("entryName(%q) 不应通过: %q", in, got)
		}
	}
}

func TestAccountInfoFromUser(t *testing.T) {
	parsed, ok := AccountInfoFromUser(map[string]any{
		"user_id":     "28640",
		"pixiv_id":    "pid",
		"name":        "名",
		"profile_img": "https://i.pximg.net/a.jpg",
		"extra":       1,
	})
	if !ok {
		t.Fatal("合法用户信息应解析成功")
	}
	if parsed.UserID != "28640" || parsed.PixivID != "pid" || parsed.Name != "名" ||
		parsed.ProfileImg != "https://i.pximg.net/a.jpg" || parsed.AvatarFile != "" {
		t.Fatalf("字段不符: %+v", parsed)
	}
	if parsed.SavedAt == 0 {
		t.Fatal("应记录当前时间")
	}

	for _, user := range []map[string]any{
		{},
		{"name": "x"},
		{"user_id": ""},
		{"user_id": 123},
	} {
		if _, ok := AccountInfoFromUser(user); ok {
			t.Fatalf("应拒绝用户信息: %v", user)
		}
	}
}

func TestAccountInfoJSONRequiresUserID(t *testing.T) {
	var info AccountInfo
	if err := json.Unmarshal([]byte(`{"name":"x"}`), &info); err == nil {
		t.Fatal("缺 user_id 应报错")
	}
	if err := json.Unmarshal([]byte(`{"user_id":"7","name":"x"}`), &info); err != nil {
		t.Fatalf("合法 JSON 解析失败: %v", err)
	}
	if info.UserID != "7" || info.Name != "x" || info.SavedAt != 0 {
		t.Fatalf("字段不符: %+v", info)
	}
}

func TestReadRustAccountsIndexShape(t *testing.T) {
	dir := t.TempDir()
	index := `{
  "active": "2",
  "accounts": [
    {
      "user_id": "1",
      "pixiv_id": "p1",
      "name": "甲",
      "profile_img": "https://i.pximg.net/1.jpg",
      "avatar_file": "avatar-1.jpg",
      "saved_at": 100
    },
    {
      "user_id": "2",
      "pixiv_id": "p2",
      "name": "乙",
      "profile_img": "",
      "avatar_file": "",
      "saved_at": 200
    }
  ]
}
`
	if err := os.WriteFile(filepath.Join(dir, AccountsFileName), []byte(index), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := NewAccountManagerWith(dir, newFakeStore())
	if got := mgr.Active(); got != "2" {
		t.Fatalf("active = %q", got)
	}
	list := mgr.List()
	if len(list) != 2 || list[0].UserID != "1" || list[1].UserID != "2" ||
		list[0].AvatarFile != "avatar-1.jpg" || list[0].SavedAt != 100 {
		t.Fatalf("账号列表不符: %+v", list)
	}
}

func TestAccountsLifecycle(t *testing.T) {
	dir := t.TempDir()
	store := newFakeStore()
	mgr := NewAccountManagerWith(dir, store)
	secret := "super-secret-cookie-value"
	cookies := map[string]string{"PHPSESSID": secret}

	if err := mgr.Enroll(testAccount("a1"), cookies); err != nil {
		t.Fatalf("登记 a1 失败: %v", err)
	}
	if err := mgr.Enroll(testAccount("b2"), cookies); err != nil {
		t.Fatalf("登记 b2 失败: %v", err)
	}
	updated := testAccount("a1")
	updated.AvatarFile = "a_50.jpg"
	updated.Name = "改名"
	if err := mgr.Enroll(updated, cookies); err != nil {
		t.Fatalf("更新 a1 失败: %v", err)
	}

	list := mgr.List()
	if len(list) != 2 || list[0].UserID != "a1" || list[1].UserID != "b2" {
		t.Fatalf("登记顺序不符: %+v", list)
	}
	if list[0].AvatarFile != "a_50.jpg" || list[0].Name != "改名" {
		t.Fatalf("就地刷新失败: %+v", list[0])
	}
	if got := mgr.Active(); got != "a1" {
		t.Fatalf("active = %q", got)
	}

	// 索引只落元信息，凭据原文绝不进 accounts.json。
	raw, err := os.ReadFile(filepath.Join(dir, AccountsFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("accounts.json 泄露了 Cookie")
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("accounts.json 不是合法 JSON: %v", err)
	}
	if _, ok := decoded["active"]; !ok {
		t.Fatal("accounts.json 缺少 active")
	}
	if _, ok := decoded["accounts"]; !ok {
		t.Fatal("accounts.json 缺少 accounts")
	}

	if err := mgr.SetActive("b2"); err != nil {
		t.Fatalf("切换 b2 失败: %v", err)
	}
	if got := mgr.Active(); got != "b2" {
		t.Fatalf("active = %q", got)
	}
	if err := mgr.SetActive("404"); err == nil || err.Error() != "账号未登记: 404" {
		t.Fatalf("未登记账号错误不符: %v", err)
	}

	if err := mgr.Enroll(testAccount("../evil"), cookies); err == nil {
		t.Fatal("非法 ID 应拒绝登记")
	}
	if len(mgr.List()) != 2 {
		t.Fatal("非法登记不应改动索引")
	}

	loaded, err := mgr.LoadCookies("a1")
	if err != nil || !reflect.DeepEqual(loaded, cookies) {
		t.Fatalf("读取 a1 凭据失败: %v, %v", loaded, err)
	}
	if err := mgr.Remove("b2"); err != nil {
		t.Fatalf("移除 b2 失败: %v", err)
	}
	if got := mgr.Active(); got != "" {
		t.Fatalf("移除激活账号后 active = %q", got)
	}
	if loaded, err := mgr.LoadCookies("b2"); err != nil || loaded != nil {
		t.Fatalf("移除后应无凭据: %v, %v", loaded, err)
	}
	if list := mgr.List(); len(list) != 1 || list[0].UserID != "a1" {
		t.Fatalf("其余账号不应受影响: %+v", list)
	}
}

func TestAccountsUpsertWithoutCookies(t *testing.T) {
	dir := t.TempDir()
	mgr := NewAccountManagerWith(dir, newFakeStore())
	if err := mgr.Upsert(testAccount("1")); err != nil {
		t.Fatalf("upsert 失败: %v", err)
	}
	if got := mgr.Active(); got != "1" {
		t.Fatalf("active = %q", got)
	}
	if _, err := mgr.LoadCookies("1"); err != nil {
		t.Fatalf("未存凭据不应报错: %v", err)
	}
	if err := mgr.Upsert(testAccount("bad id")); err == nil {
		t.Fatal("非法 ID 应拒绝 upsert")
	}
}

func TestSetActivePointer(t *testing.T) {
	dir := t.TempDir()
	mgr := NewAccountManagerWith(dir, newFakeStore())
	if err := mgr.SetActivePointer("not-registered"); err != nil {
		t.Fatalf("直接设置指针失败: %v", err)
	}
	if got := mgr.Active(); got != "not-registered" {
		t.Fatalf("active = %q", got)
	}
	if err := mgr.SetActivePointer(""); err != nil {
		t.Fatalf("清空指针失败: %v", err)
	}
	if got := mgr.Active(); got != "" {
		t.Fatalf("清空后 active = %q", got)
	}
}

func TestCorruptIndexBackedUpOnce(t *testing.T) {
	dir := t.TempDir()
	mgr := NewAccountManagerWith(dir, newFakeStore())
	path := filepath.Join(dir, AccountsFileName)
	if err := os.WriteFile(path, []byte("{ not json !!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if list := mgr.List(); len(list) != 0 {
		t.Fatalf("损坏索引应按空处理: %+v", list)
	}
	if got := mgr.Active(); got != "" {
		t.Fatalf("损坏索引 active = %q", got)
	}
	backups := 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), AccountsFileName+".corrupt-") {
			backups++
		}
	}
	if backups != 1 {
		t.Fatalf("应恰好有一个损坏备份，实际 %d", backups)
	}
	// 原文件已移走，再次读取不会再产生备份。
	if got := mgr.Active(); got != "" {
		t.Fatalf("active = %q", got)
	}
	entries, err = os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	again := 0
	for _, entry := range entries {
		if strings.Contains(entry.Name(), AccountsFileName+".corrupt-") {
			again++
		}
	}
	if again != 1 {
		t.Fatalf("不应重复产生备份，实际 %d", again)
	}
}

func TestMissingIndexIsEmpty(t *testing.T) {
	mgr := NewAccountManagerWith(t.TempDir(), newFakeStore())
	if list := mgr.List(); list != nil {
		t.Fatalf("缺失索引应返回空列表: %+v", list)
	}
	if got := mgr.Active(); got != "" {
		t.Fatalf("缺失索引 active = %q", got)
	}
}

func TestAccountCookiesShardedRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := newFakeStore()
	mgr := NewAccountManagerWith(dir, store)
	cookies := map[string]string{"PHPSESSID": strings.Repeat("x", 4000)}
	if err := mgr.Enroll(testAccount("100"), cookies); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	base, ok := store.value("u-100")
	if !ok {
		t.Fatal("缺少 u-100 主条目")
	}
	if parts, ok := parseShardHeader([]byte(base)); !ok || parts < 2 {
		t.Fatalf("账号凭据应分片: %q (ok=%v)", base, ok)
	}
	loaded, err := mgr.LoadCookies("100")
	if err != nil || !reflect.DeepEqual(loaded, cookies) {
		t.Fatalf("账号凭据往返失败: %v, %v", loaded, err)
	}
	if err := mgr.Remove("100"); err != nil {
		t.Fatalf("移除失败: %v", err)
	}
	if len(store.keys()) != 0 {
		t.Fatalf("移除后仍残留凭据: %v", store.keys())
	}
}

func TestRemoveScrubsLegacyEntries(t *testing.T) {
	service := "pixiv-tool.cookies-test"
	dir := t.TempDir()
	legacy := newFakeLegacy()
	legacy.set(service, "u-7", `{"PHPSESSID":"old"}`)
	store := newFakeStore()
	mgr := NewAccountManagerWith(dir, store)
	// 通过包内构造函数把同一 fake 凭据库用于该账号条目，验证旧布局被清理。
	mgr.stores["u-7"] = newCookieStore(store, service, "u-7", legacy)
	if err := mgr.Enroll(testAccount("7"), map[string]string{"PHPSESSID": "new"}); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, ok := legacy.value(service, "u-7"); ok {
		t.Fatal("保存后旧账号凭据仍在")
	}
}

func TestInvalidUserIDCredentialErrors(t *testing.T) {
	mgr := NewAccountManagerWith(t.TempDir(), newFakeStore())
	if _, err := mgr.LoadCookies("../evil"); err == nil || err.Error() != "账号 ID 非法，无法读取登录态" {
		t.Fatalf("读取错误文案不符: %v", err)
	}
	if err := mgr.StoreCookies("../evil", nil); err == nil || err.Error() != "账号 ID 非法，无法保存登录态" {
		t.Fatalf("保存错误文案不符: %v", err)
	}
}
