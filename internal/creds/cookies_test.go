package creds

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func testCookieStore(store SecretStore, legacy legacyStore) *CookieStore {
	return newCookieStore(store, CookiesService, CookiesAccount, legacy)
}

func TestChunkPayload(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"短负载", `{"PHPSESSID":"abc"}`},
		{"恰好一片", strings.Repeat("x", shardLimit)},
		{"越过一片", strings.Repeat("x", shardLimit+1)},
		{"多字节", strings.Repeat("登录态测试", 600)},
		{"非 BMP", strings.Repeat("a😀", 1500)},
		{"空负载", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parts := chunkPayload(tt.input, shardLimit)
			if got := strings.Join(parts, ""); got != tt.input {
				t.Fatalf("拼接不等于原文（长度 %d != %d）", len(got), len(tt.input))
			}
			for i, part := range parts {
				if len(part) > shardLimit {
					t.Fatalf("第 %d 片长度 %d 超过上限 %d", i, len(part), shardLimit)
				}
				if !utf8.ValidString(part) {
					t.Fatalf("第 %d 片不是合法 UTF-8", i)
				}
			}
		})
	}

	parts := chunkPayload(strings.Repeat("x", shardLimit+1), shardLimit)
	if len(parts) != 2 {
		t.Fatalf("越过一片应拆成 2 片，实际 %d", len(parts))
	}
	if len(parts[0]) != shardLimit || len(parts[1]) != 1 {
		t.Fatalf("切片边界错误：%d / %d", len(parts[0]), len(parts[1]))
	}

	if got := chunkPayload(strings.Repeat("x", shardLimit), shardLimit); len(got) != 1 {
		t.Fatalf("恰好一片不应拆分，实际 %d 片", len(got))
	}
}

func TestShardHeaderRoundTrip(t *testing.T) {
	parsed, ok := parseShardHeader(marshalShardHeader(3))
	if !ok || parsed != 3 {
		t.Fatalf("头解析失败：%d %v", parsed, ok)
	}
	if got := string(marshalShardHeader(3)); got != `{"v":2,"parts":3}` {
		t.Fatalf("头格式不兼容：%s", got)
	}
	if parsed, ok := parseShardHeader([]byte(`{"v":2,"parts":0}`)); !ok || parsed != 0 {
		t.Fatalf("parts=0 应被认作分片头")
	}

	for _, payload := range []string{
		`{"v":2}`,
		`{"parts":3}`,
		`{"v":3,"parts":1}`,
		`{"v":2,"parts":-1}`,
		`{"v":"2","parts":1}`,
		`[]`,
		`not json`,
	} {
		if _, ok := parseShardHeader([]byte(payload)); ok {
			t.Fatalf("%s 不应被认作分片头", payload)
		}
	}
}

func TestSaveLoadClearRoundTrip(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	cookies := map[string]string{
		"PHPSESSID":    strings.Repeat("p", 4000),
		"x-csrf-token": "tok",
	}
	cs := testCookieStore(store, legacy)
	if err := cs.Save(cookies); err != nil {
		t.Fatalf("保存失败: %v", err)
	}

	base, ok := store.value(CookiesAccount)
	if !ok {
		t.Fatal("缺少主条目")
	}
	parts, ok := parseShardHeader([]byte(base))
	if !ok || parts != 2 {
		t.Fatalf("主条目应是 2 片头，实际 %q (ok=%v)", base, ok)
	}
	if len(store.keys()) != parts+1 {
		t.Fatalf("条目数应为 %d，实际 %v", parts+1, store.keys())
	}

	loaded, err := cs.Load()
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !reflect.DeepEqual(loaded, cookies) {
		t.Fatal("登录态往返不一致")
	}

	// 另一个实例从真实条目重新拼分片。
	again, err := testCookieStore(store, legacy).Load()
	if err != nil {
		t.Fatalf("第二次读取失败: %v", err)
	}
	if !reflect.DeepEqual(again, cookies) {
		t.Fatal("分片重组不一致")
	}

	if err := cs.Clear(); err != nil {
		t.Fatalf("清除失败: %v", err)
	}
	if len(store.keys()) != 0 {
		t.Fatalf("清除后仍有条目: %v", store.keys())
	}
	if loaded, err := cs.Load(); err != nil || loaded != nil {
		t.Fatalf("清除后应未登录: %v, %v", loaded, err)
	}
	if err := cs.Clear(); err != nil {
		t.Fatalf("重复清除应成功: %v", err)
	}
}

func TestSaveNilMapLoadsAsLoggedOut(t *testing.T) {
	store := newFakeStore()
	cs := testCookieStore(store, newFakeLegacy())
	if err := cs.Save(nil); err != nil {
		t.Fatalf("保存空登录态失败: %v", err)
	}
	if value, _ := store.value(CookiesAccount); value != "{}" {
		t.Fatalf("空 map 应序列化为 {}，实际 %q", value)
	}
	loaded, err := cs.Load()
	if err != nil || loaded != nil {
		t.Fatalf("空 map 应视为未登录: %v, %v", loaded, err)
	}
}

func TestCorruptPayloads(t *testing.T) {
	store := newFakeStore()
	cs := testCookieStore(store, newFakeLegacy())

	if err := store.Set(CookiesAccount, []byte(`{ not json !!!`)); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Load(); err == nil || err.Error() != "系统凭据存储中的登录态已损坏，请重新登录" {
		t.Fatalf("坏 JSON 文案不符: %v", err)
	}

	if err := store.Set(CookiesAccount, []byte(`[1,2,3]`)); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Load(); err == nil || err.Error() != "系统凭据存储中的登录态格式无效，请重新登录" {
		t.Fatalf("非对象文案不符: %v", err)
	}

	// 分片头存在但分片缺失：损坏，不退回旧布局。
	if err := store.Set(CookiesAccount, marshalShardHeader(2)); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(partAccount(CookiesAccount, 1), []byte(`{"PHPSESSID":"a"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Load(); err == nil || err.Error() != "系统凭据存储中的登录态已损坏，请重新登录" {
		t.Fatalf("缺分片文案不符: %v", err)
	}
}

func TestNonStringCookieValueBecomesEmpty(t *testing.T) {
	store := newFakeStore()
	cs := testCookieStore(store, newFakeLegacy())
	if err := store.Set(CookiesAccount, []byte(`{"PHPSESSID":123,"device_token":"dv"}`)); err != nil {
		t.Fatal(err)
	}
	loaded, err := cs.Load()
	if err != nil {
		t.Fatalf("非字符串值不应报错: %v", err)
	}
	want := map[string]string{"PHPSESSID": "", "device_token": "dv"}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("非字符串值应退化为空串: %v", loaded)
	}
}

func TestLoadErrorIsNotCached(t *testing.T) {
	store := newFakeStore()
	cs := testCookieStore(store, newFakeLegacy())
	store.getErr = errors.New("系统凭据库拒绝访问")
	if _, err := cs.Load(); err == nil || !strings.Contains(err.Error(), "读取登录态失败") {
		t.Fatalf("读取错误文案不符: %v", err)
	}
	store.getErr = nil
	if err := store.Set(CookiesAccount, []byte(`{"PHPSESSID":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	loaded, err := cs.Load()
	if err != nil || loaded["PHPSESSID"] != "ok" {
		t.Fatalf("失败不应写缓存，重试应成功: %v, %v", loaded, err)
	}
}

func TestMigrationFromLegacyShardedLayout(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	service := "pixiv-tool-test.cookies"

	payload := `{"PHPSESSID":"` + strings.Repeat("p", 4000) + `","x-csrf-token":"tok"}`
	oldParts := chunkPayload(payload, shardLimit)
	legacy.set(service, CookiesAccount, string(marshalShardHeader(len(oldParts))))
	for i, part := range oldParts {
		legacy.set(service, partAccount(CookiesAccount, i+1), part)
	}

	cs := newCookieStore(store, service, CookiesAccount, legacy)
	loaded, err := cs.Load()
	if err != nil {
		t.Fatalf("迁移读取失败: %v", err)
	}
	if loaded["PHPSESSID"] != strings.Repeat("p", 4000) || loaded["x-csrf-token"] != "tok" {
		t.Fatal("迁移后 Cookie 不一致")
	}

	// 新布局：分片头 + 分片，内容与旧布局一致。
	base, ok := store.value(CookiesAccount)
	if !ok {
		t.Fatal("迁移后缺少新主条目")
	}
	if parts, ok := parseShardHeader([]byte(base)); !ok || parts != len(oldParts) {
		t.Fatalf("迁移后分片头不符: %q (ok=%v)", base, ok)
	}
	for i, part := range oldParts {
		if got, ok := store.value(partAccount(CookiesAccount, i+1)); !ok || got != part {
			t.Fatalf("新布局第 %d 片不一致", i+1)
		}
	}

	// 旧条目（含分片）已删除。
	if _, ok := legacy.value(service, CookiesAccount); ok {
		t.Fatal("旧主条目未删除")
	}
	for i := range oldParts {
		if _, ok := legacy.value(service, partAccount(CookiesAccount, i+1)); ok {
			t.Fatalf("旧分片 %d 未删除", i+1)
		}
	}

	before := legacy.readCount(service, CookiesAccount)
	cs2 := newCookieStore(store, service, CookiesAccount, legacy)
	again, err := cs2.Load()
	if err != nil {
		t.Fatalf("迁移后第二次读取失败: %v", err)
	}
	if !reflect.DeepEqual(again, loaded) {
		t.Fatal("迁移后第二次读取不一致")
	}
	if got := legacy.readCount(service, CookiesAccount); got != before {
		t.Fatalf("新条目存在时不应再读旧布局: %d -> %d", before, got)
	}
}

func TestMigrationFromLegacySingleEntry(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	service := "pixiv-tool-test"
	legacy.set(service, CookiesAccount, `{"PHPSESSID":"abc"}`)

	loaded, err := newCookieStore(store, service, CookiesAccount, legacy).Load()
	if err != nil || loaded["PHPSESSID"] != "abc" {
		t.Fatalf("v1 单条旧登录态迁移失败: %v, %v", loaded, err)
	}
	if got, ok := store.value(CookiesAccount); !ok || got != `{"PHPSESSID":"abc"}` {
		t.Fatalf("v1 旧条目应按原文写入新布局: %q (ok=%v)", got, ok)
	}
	if _, ok := legacy.value(service, CookiesAccount); ok {
		t.Fatal("v1 旧条目未删除")
	}
}

func TestMigrationCorruptLegacyLoggedOutAndCached(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	service := "pixiv-tool-test"
	legacy.set(service, CookiesAccount, "not-json")

	cs := newCookieStore(store, service, CookiesAccount, legacy)
	loaded, err := cs.Load()
	if err != nil || loaded != nil {
		t.Fatalf("迁移失败应按未登录处理: %v, %v", loaded, err)
	}
	if _, ok := store.value(CookiesAccount); ok {
		t.Fatal("损坏的旧条目不应写入新布局")
	}
	reads := legacy.readCount(service, CookiesAccount)
	if _, err := cs.Load(); err != nil {
		t.Fatalf("第二次读取失败: %v", err)
	}
	if got := legacy.readCount(service, CookiesAccount); got != reads {
		t.Fatalf("迁移失败结果应缓存，不应反复读旧布局: %d -> %d", reads, got)
	}
}

func TestMigrationMissingLegacyShardLoggedOut(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	service := "pixiv-tool-test"
	legacy.set(service, CookiesAccount, string(marshalShardHeader(2)))
	legacy.set(service, partAccount(CookiesAccount, 1), `{"PHPSESSID":"a"}`)

	loaded, err := newCookieStore(store, service, CookiesAccount, legacy).Load()
	if err != nil || loaded != nil {
		t.Fatalf("旧分片缺失应按未登录处理: %v, %v", loaded, err)
	}
	if _, ok := store.value(CookiesAccount); ok {
		t.Fatal("旧分片缺失不应写入新布局")
	}
}

func TestSaveAndClearRemoveLegacyRemnants(t *testing.T) {
	service := "pixiv-tool-test"
	oldParts := chunkPayload(`{"PHPSESSID":"old"}`, shardLimit)

	t.Run("保存清理旧条目", func(t *testing.T) {
		store := newFakeStore()
		legacy := newFakeLegacy()
		legacy.set(service, CookiesAccount, string(marshalShardHeader(len(oldParts))))
		for i, part := range oldParts {
			legacy.set(service, partAccount(CookiesAccount, i+1), part)
		}
		cs := newCookieStore(store, service, CookiesAccount, legacy)
		if err := cs.Save(map[string]string{"PHPSESSID": "new"}); err != nil {
			t.Fatalf("保存失败: %v", err)
		}
		if _, ok := legacy.value(service, CookiesAccount); ok {
			t.Fatal("保存后旧主条目仍在")
		}
		for i := range oldParts {
			if _, ok := legacy.value(service, partAccount(CookiesAccount, i+1)); ok {
				t.Fatalf("保存后旧分片 %d 仍在", i+1)
			}
		}
	})

	t.Run("清除清理旧条目", func(t *testing.T) {
		store := newFakeStore()
		legacy := newFakeLegacy()
		legacy.set(service, CookiesAccount, `{"PHPSESSID":"old"}`)
		cs := newCookieStore(store, service, CookiesAccount, legacy)
		if err := cs.Clear(); err != nil {
			t.Fatalf("清除失败: %v", err)
		}
		if _, ok := legacy.value(service, CookiesAccount); ok {
			t.Fatal("清除后旧主条目仍在")
		}
	})
}
