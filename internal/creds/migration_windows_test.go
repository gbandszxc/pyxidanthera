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

func testCredService(t *testing.T) string {
	t.Helper()
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatalf("生成测试 service 失败: %v", err)
	}
	return "pixiv-tool-test-" + hex.EncodeToString(id[:]) + ".cookies"
}

func TestWindowsLegacyKeyringMigration(t *testing.T) {
	service := testCredService(t)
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
