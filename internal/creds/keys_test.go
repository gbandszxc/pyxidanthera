package creds

import (
	"errors"
	"strings"
	"testing"
)

func testSyncKeys(store SecretStore, legacy legacyStore) *SyncKeys {
	return &SyncKeys{store: store, legacy: legacy}
}

func testTranslationKey(store SecretStore, legacy legacyStore) *TranslationKey {
	return &TranslationKey{store: store, legacy: legacy}
}

func TestSyncKeysRoundTrip(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	keys := testSyncKeys(store, legacy)

	if value, found, err := keys.Read(WebDAVPasswordAccount); err != nil || found || value != "" {
		t.Fatalf("未配置应返回空: %q %v %v", value, found, err)
	}
	if err := keys.Write(WebDAVPasswordAccount, "s3cret password"); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	value, found, err := keys.Read(WebDAVPasswordAccount)
	if err != nil || !found || value != "s3cret password" {
		t.Fatalf("读取不符: %q %v %v", value, found, err)
	}
	if err := keys.Write(WebDAVPasswordAccount, ""); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if value, found, err := keys.Read(WebDAVPasswordAccount); err != nil || found || value != "" {
		t.Fatalf("删除后仍有值: %q %v %v", value, found, err)
	}

	if err := keys.Write(SyncPassphraseAccount, "口令"); err != nil {
		t.Fatalf("写入口令失败: %v", err)
	}
	if value, found, err := keys.Read(SyncPassphraseAccount); err != nil || !found || value != "口令" {
		t.Fatalf("口令读取不符: %q %v %v", value, found, err)
	}
}

func TestSyncKeysMigratesLegacy(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	legacy.set(SyncService, WebDAVPasswordAccount, "old-password")
	keys := testSyncKeys(store, legacy)

	value, found, err := keys.Read(WebDAVPasswordAccount)
	if err != nil || !found || value != "old-password" {
		t.Fatalf("旧条目迁移失败: %q %v %v", value, found, err)
	}
	if got, ok := store.value(WebDAVPasswordAccount); !ok || got != "old-password" {
		t.Fatal("旧值未写入新布局")
	}
	if _, ok := legacy.value(SyncService, WebDAVPasswordAccount); ok {
		t.Fatal("旧条目未删除")
	}

	reads := legacy.readCount(SyncService, WebDAVPasswordAccount)
	if _, _, err := keys.Read(WebDAVPasswordAccount); err != nil {
		t.Fatalf("迁移后读取失败: %v", err)
	}
	if got := legacy.readCount(SyncService, WebDAVPasswordAccount); got != reads {
		t.Fatalf("新条目存在时不应再读旧布局: %d -> %d", reads, got)
	}
}

func TestSyncKeysMigrationFailureIsUnconfigured(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	legacy.readErr = errors.New("凭据库不可用")
	keys := testSyncKeys(store, legacy)

	value, found, err := keys.Read(WebDAVPasswordAccount)
	if err != nil || found || value != "" {
		t.Fatalf("迁移失败应按未配置处理: %q %v %v", value, found, err)
	}
	if _, ok := store.value(WebDAVPasswordAccount); ok {
		t.Fatal("迁移失败不应写入新布局")
	}
}

func TestSyncKeysReadErrorUsesSafeMessage(t *testing.T) {
	store := newFakeStore()
	store.getErr = errors.New("原始错误含线索")
	keys := testSyncKeys(store, newFakeLegacy())
	if _, _, err := keys.Read(WebDAVPasswordAccount); err == nil ||
		err.Error() != "无法读取同步凭据，请检查系统凭据存储" {
		t.Fatalf("错误文案不符: %v", err)
	}
}

func TestSyncKeysWriteCleansLegacy(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	legacy.set(SyncService, WebDAVPasswordAccount, "old")
	keys := testSyncKeys(store, legacy)
	if err := keys.Write(WebDAVPasswordAccount, "new"); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if _, ok := legacy.value(SyncService, WebDAVPasswordAccount); ok {
		t.Fatal("写入后旧条目仍在")
	}
}

func TestTranslationKeyRoundTripAndMigration(t *testing.T) {
	store := newFakeStore()
	legacy := newFakeLegacy()
	legacy.set(TranslationService, TranslationAPIKeyAccount, "old-key")
	keys := testTranslationKey(store, legacy)

	key, found, err := keys.Read()
	if err != nil || !found || key != "old-key" {
		t.Fatalf("旧 Key 迁移失败: %q %v %v", key, found, err)
	}
	if _, ok := legacy.value(TranslationService, TranslationAPIKeyAccount); ok {
		t.Fatal("旧 Key 未删除")
	}

	if err := keys.Write("new-key"); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	key, found, err = keys.Read()
	if err != nil || !found || key != "new-key" {
		t.Fatalf("读取不符: %q %v %v", key, found, err)
	}
	if err := keys.Write(""); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, found, err := keys.Read(); err != nil || found {
		t.Fatalf("删除后仍有 Key: %v %v", found, err)
	}
}

func TestTranslationKeyErrorsUseSafeMessage(t *testing.T) {
	store := newFakeStore()
	keys := testTranslationKey(store, newFakeLegacy())
	store.setErr = errors.New("原始错误")
	if err := keys.Write("key"); err == nil || err.Error() != "无法保存翻译 API Key" {
		t.Fatalf("保存错误文案不符: %v", err)
	}
	store.setErr = nil
	store.deleteErr = errors.New("原始错误")
	if err := keys.Write(""); err == nil || err.Error() != "无法清除翻译 API Key" {
		t.Fatalf("清除错误文案不符: %v", err)
	}
}

func TestDefaultSyncPassphraseIsUsable(t *testing.T) {
	if DefaultSyncPassphrase == "" {
		t.Fatal("默认口令不能为空")
	}
	if strings.ContainsFunc(DefaultSyncPassphrase, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		t.Fatal("默认口令不能含控制字符")
	}
}
