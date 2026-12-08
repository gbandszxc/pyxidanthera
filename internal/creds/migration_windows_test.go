//go:build windows

package creds

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
	"unsafe"

	"github.com/egoist/mygo"
	"golang.org/x/sys/windows"
)

var testCredWriteW = legacyAdvapi32.NewProc("CredWriteW")

// writeLegacyBlob 按 keyring 3.6.3 windows-native 的写法直接写旧布局：
// target "{user}.{service}"、UserName=user、CredentialBlob=UTF-16LE（无结尾）。
func writeLegacyBlob(t *testing.T, account, service, password string) {
	t.Helper()
	target16, err := windows.UTF16PtrFromString(legacyTarget(service, account))
	if err != nil {
		t.Fatalf("旧 target 编码失败: %v", err)
	}
	user16, err := windows.UTF16PtrFromString(account)
	if err != nil {
		t.Fatalf("旧用户名编码失败: %v", err)
	}
	units := utf16.Encode([]rune(password))
	blob := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(blob[i*2:], u)
	}
	var blobPtr *byte
	if len(blob) > 0 {
		blobPtr = &blob[0]
	}
	cred := legacyCredential{
		Type:               legacyCredTypeGeneric,
		TargetName:         target16,
		Persist:            3, // CRED_PERSIST_ENTERPRISE
		UserName:           user16,
		CredentialBlobSize: uint32(len(blob)),
		CredentialBlob:     blobPtr,
	}
	r, _, callErr := testCredWriteW.Call(uintptr(unsafe.Pointer(&cred)), 0)
	runtime.KeepAlive(target16)
	runtime.KeepAlive(user16)
	runtime.KeepAlive(blob)
	runtime.KeepAlive(&cred)
	if r == 0 {
		t.Fatalf("写入旧凭据失败: %v", callErr)
	}
}

// redirectLegacyServices 把旧布局读取/删除按 service 重定向到随机测试 service。
// 未登记的服务一律返回「不存在」：即便测试逻辑出错，也绝不会读写用户真实条目。
func redirectLegacyServices(t *testing.T, remap map[string]string) {
	t.Helper()
	stubLegacy(t,
		func(service, account string) (string, error) {
			target, ok := remap[service]
			if !ok {
				return "", mygo.ErrSecretNotFound
			}
			return legacyRead(target, account)
		},
		func(service, account string) error {
			target, ok := remap[service]
			if !ok {
				return nil
			}
			return legacyDelete(target, account)
		},
	)
}

func testCredService(t *testing.T, suffix string) string {
	t.Helper()
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatalf("生成测试 service 失败: %v", err)
	}
	return "pixiv-tool-test-" + hex.EncodeToString(id[:]) + "." + suffix
}

func TestWindowsLegacyKeyringMigration(t *testing.T) {
	enableLegacyAccess(t)
	service := testCredService(t, "cookies")
	store := newMyGoStore(service)
	payload := `{"PHPSESSID":"` + strings.Repeat("p", 4000) + `","x-csrf-token":"tok","device_token":"测试😀"}`
	// 旧 Rust 分片按 1200 个 UTF-16 单元切（ASCII 即 1200 字节）；
	// 新 Go 布局按 2400 字节切，迁移后分片数会变。
	oldParts := chunkPayload(payload, 1200)
	newPartsWant := chunkPayload(payload, shardLimit)
	if len(oldParts) < 2 || len(newPartsWant) < 2 {
		t.Fatalf("测试载荷应至少两片: 旧 %d / 新 %d", len(oldParts), len(newPartsWant))
	}

	// 无论测试成功与否，清理本次专用 service 的新旧条目；绝不触碰真实条目。
	t.Cleanup(func() {
		_ = legacyDelete(service, CookiesAccount)
		for i := range oldParts {
			_ = legacyDelete(service, partAccount(CookiesAccount, i+1))
		}
		_ = store.Delete(CookiesAccount)
		for i := range newPartsWant {
			_ = store.Delete(partAccount(CookiesAccount, i+1))
		}
	})

	if _, err := store.Get(CookiesAccount); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("测试 service 已存在新布局条目或凭据库不可用: %v", err)
	}

	// 与 Rust 保存顺序一致：分片先写，头最后写（头是提交点）。
	for i, part := range oldParts {
		writeLegacyBlob(t, partAccount(CookiesAccount, i+1), service, part)
	}
	writeLegacyBlob(t, CookiesAccount, service, string(marshalShardHeader(len(oldParts))))

	cs := newCookieStore(store, service, CookiesAccount, platformLegacy{})
	loaded, err := cs.Load()
	if err != nil {
		t.Fatalf("迁移读取失败: %v", err)
	}
	if loaded["PHPSESSID"] != strings.Repeat("p", 4000) || loaded["x-csrf-token"] != "tok" ||
		loaded["device_token"] != "测试😀" {
		t.Fatal("迁移后 Cookie 内容不一致")
	}

	// 新布局必须可被 mygo.Secrets 读到，且保持分片。
	base, err := store.Get(CookiesAccount)
	if err != nil {
		t.Fatalf("读取新布局主条目失败: %v", err)
	}
	newParts, ok := parseShardHeader(base)
	if !ok || newParts != len(newPartsWant) {
		t.Fatalf("新布局分片头不符: %q (ok=%v)", base, ok)
	}
	for i, part := range newPartsWant {
		if got, err := store.Get(partAccount(CookiesAccount, i+1)); err != nil || string(got) != part {
			t.Fatalf("新布局第 %d 片不符: %v", i+1, err)
		}
	}

	// 旧条目已删除。
	if _, err := legacyRead(service, CookiesAccount); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("旧主条目未删除: %v", err)
	}
	for i := range oldParts {
		if _, err := legacyRead(service, partAccount(CookiesAccount, i+1)); !errors.Is(err, mygo.ErrSecretNotFound) {
			t.Fatalf("旧分片 %d 未删除: %v", i+1, err)
		}
	}

	// 再次迁移为空操作：新实例直接读新布局。
	again, err := newCookieStore(store, service, CookiesAccount, platformLegacy{}).Load()
	if err != nil {
		t.Fatalf("再次读取失败: %v", err)
	}
	if !reflect.DeepEqual(again, loaded) {
		t.Fatal("迁移后再次读取不一致")
	}

	if err := cs.Clear(); err != nil {
		t.Fatalf("清除失败: %v", err)
	}
	if _, err := store.Get(CookiesAccount); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("清除后主条目仍在: %v", err)
	}
	for i := range newPartsWant {
		if _, err := store.Get(partAccount(CookiesAccount, i+1)); !errors.Is(err, mygo.ErrSecretNotFound) {
			t.Fatalf("清除后分片 %d 仍在: %v", i+1, err)
		}
	}
}

// TestWindowsLegacyKeysMigrationViaPublicConstructors 经公开构造函数验证
// WebDAV 密码、同步口令与翻译 API Key 的旧布局迁移。旧布局读取被重定向到
// 随机测试 service，真实 pixiv-tool* 条目一概不碰。
func TestWindowsLegacyKeysMigrationViaPublicConstructors(t *testing.T) {
	enableLegacyAccess(t)
	syncService := testCredService(t, "sync")
	translationService := testCredService(t, "translation")
	redirectLegacyServices(t, map[string]string{
		SyncService:        syncService,
		TranslationService: translationService,
	})

	syncStore := newMyGoStore(syncService)
	translationStore := newMyGoStore(translationService)
	// 2000 字节：按 Rust 的 1200 单元上限会拆成 2 片，按新布局 2400 字节仍是单条。
	shared := "共享-口令😀-" + strings.Repeat("p", 1980)
	oldSyncParts := chunkPayload(shared, 1200)
	oldTranslationParts := chunkPayload(shared+"-key", 1200)
	if len(oldSyncParts) != 2 || len(oldTranslationParts) != 2 {
		t.Fatalf("测试载荷应拆成 2 片: %d / %d", len(oldSyncParts), len(oldTranslationParts))
	}
	if len(shared) > 2560 {
		t.Fatalf("旧条目超过 mygo MaxSecretSize: %d", len(shared))
	}

	t.Cleanup(func() {
		for _, service := range []string{syncService, translationService} {
			for _, account := range []string{WebDAVPasswordAccount, SyncPassphraseAccount, TranslationAPIKeyAccount} {
				_ = legacyDelete(service, account)
				for i := 1; i <= 3; i++ {
					_ = legacyDelete(service, partAccount(account, i))
				}
			}
		}
		for _, account := range []string{WebDAVPasswordAccount, SyncPassphraseAccount} {
			_ = syncStore.Delete(account)
		}
		_ = translationStore.Delete(TranslationAPIKeyAccount)
	})

	// 预置旧头 + 分片（与 Rust 一致：分片先写、头最后写）。
	oldParts := map[string][]string{
		WebDAVPasswordAccount: oldSyncParts,
		SyncPassphraseAccount: oldSyncParts,
	}
	for account, parts := range oldParts {
		for i, part := range parts {
			writeLegacyBlob(t, partAccount(account, i+1), syncService, part)
		}
		writeLegacyBlob(t, account, syncService, string(marshalShardHeader(len(parts))))
	}
	for i, part := range oldTranslationParts {
		writeLegacyBlob(t, partAccount(TranslationAPIKeyAccount, i+1), translationService, part)
	}
	writeLegacyBlob(t, TranslationAPIKeyAccount, translationService, string(marshalShardHeader(len(oldTranslationParts))))

	keys := NewSyncKeysWith(syncStore)
	for _, account := range []string{WebDAVPasswordAccount, SyncPassphraseAccount} {
		value, found, err := keys.Read(account)
		if err != nil || !found || value != shared {
			t.Fatalf("公开构造函数未迁移 %s: found=%v err=%v", account, found, err)
		}
		if got, err := syncStore.Get(account); err != nil || string(got) != shared {
			t.Fatalf("新布局未写入 %s: %v", account, err)
		}
		for i := range oldParts[account] {
			if _, err := legacyRead(syncService, partAccount(account, i+1)); !errors.Is(err, mygo.ErrSecretNotFound) {
				t.Fatalf("%s 旧分片 %d 未删除: %v", account, i+1, err)
			}
		}
		if _, err := legacyRead(syncService, account); !errors.Is(err, mygo.ErrSecretNotFound) {
			t.Fatalf("%s 旧主条目未删除: %v", account, err)
		}
	}

	translation := NewTranslationKeyWith(translationStore)
	key, found, err := translation.Read()
	if err != nil || !found || key != shared+"-key" {
		t.Fatalf("公开构造函数未迁移翻译 Key: found=%v err=%v", found, err)
	}
	if got, err := translationStore.Get(TranslationAPIKeyAccount); err != nil || string(got) != shared+"-key" {
		t.Fatalf("新布局未写入翻译 Key: %v", err)
	}
	if _, err := legacyRead(translationService, TranslationAPIKeyAccount); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("翻译 Key 旧主条目未删除: %v", err)
	}
	for i := range oldTranslationParts {
		if _, err := legacyRead(translationService, partAccount(TranslationAPIKeyAccount, i+1)); !errors.Is(err, mygo.ErrSecretNotFound) {
			t.Fatalf("翻译 Key 旧分片 %d 未删除: %v", i+1, err)
		}
	}
}
