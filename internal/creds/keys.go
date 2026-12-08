package creds

import "errors"

// 与 Rust sync/keys.rs 一致的条目布局。
const (
	SyncService = "pixiv-tool.sync"

	WebDAVPasswordAccount = "webdav-password"
	SyncPassphraseAccount = "sync-passphrase"

	// DefaultSyncPassphrase 是未设置自定义口令时派生加密密钥的内置默认值
	// （ADR 0049）。保护强度是混淆级：可防托管方/偶然拿到文件的人直接看到明文，
	// 不对抗拥有应用二进制的人。
	DefaultSyncPassphrase = "pixiv-tool:default-sync-passphrase:v1"

	TranslationService = "pixiv-tool"

	TranslationAPIKeyAccount = "novel-translation-api-key"
)

// SyncKeys 存取同步凭据（service pixiv-tool.sync）。写入空串 = 删除条目；
// 错误文案不含凭据原文。
type SyncKeys struct {
	store  SecretStore
	legacy legacyStore
}

// NewSyncKeys 使用 mygo.Secrets 的 pixiv-tool.sync service。
func NewSyncKeys() *SyncKeys { return NewSyncKeysWith(newMyGoStore(SyncService)) }

// NewSyncKeysWith 使用注入的 SecretStore（必须已绑定 pixiv-tool.sync）；
// 不访问旧 keyring 布局（迁移只在默认构造函数下启用）。
func NewSyncKeysWith(store SecretStore) *SyncKeys {
	return &SyncKeys{store: store, legacy: noLegacy{}}
}

// Read 读取条目；found=false 表示从未存储过。凭据库不可用等错误使用固定
// 中文文案（不携带底层错误，避免任何意外泄露）。
func (k *SyncKeys) Read(account string) (value string, found bool, err error) {
	value, found, err = readKeyString(k.store, k.legacy, SyncService, account)
	if err != nil {
		return "", false, errors.New("无法读取同步凭据，请检查系统凭据存储")
	}
	return value, found, nil
}

// Write 写入条目；空串 = 删除（不存在视为已清）。
func (k *SyncKeys) Write(account, value string) error {
	if value == "" {
		if err := k.store.Delete(account); err != nil && !isNotFound(err) {
			// 即使删除失败也尝试清理旧布局，避免旧值日后被迁移回来。
			cleanupLegacyString(k.legacy, SyncService, account)
			return errors.New("无法清除同步凭据")
		}
	} else if err := k.store.Set(account, []byte(value)); err != nil {
		return errors.New("无法保存同步凭据")
	}
	cleanupLegacyString(k.legacy, SyncService, account)
	return nil
}

// TranslationKey 存取翻译 API Key（service pixiv-tool，account
// novel-translation-api-key）。语义与同步凭据一致：空串写入 = 删除。
type TranslationKey struct {
	store  SecretStore
	legacy legacyStore
}

// NewTranslationKey 使用 mygo.Secrets 的 pixiv-tool service。
func NewTranslationKey() *TranslationKey {
	return NewTranslationKeyWith(newMyGoStore(TranslationService))
}

// NewTranslationKeyWith 使用注入的 SecretStore（必须已绑定 pixiv-tool）；
// 不访问旧 keyring 布局（迁移只在默认构造函数下启用）。
func NewTranslationKeyWith(store SecretStore) *TranslationKey {
	return &TranslationKey{store: store, legacy: noLegacy{}}
}

// Read 返回已配置的 Key 与是否存在。错误文案固定，不回显原文。
func (k *TranslationKey) Read() (key string, found bool, err error) {
	key, found, err = readKeyString(k.store, k.legacy, TranslationService, TranslationAPIKeyAccount)
	if err != nil {
		return "", false, errors.New("无法读取翻译 API Key，请检查系统凭据存储")
	}
	return key, found, nil
}

// Write 保存 Key；空串 = 删除。
func (k *TranslationKey) Write(key string) error {
	if key == "" {
		if err := k.store.Delete(TranslationAPIKeyAccount); err != nil && !isNotFound(err) {
			cleanupLegacyString(k.legacy, TranslationService, TranslationAPIKeyAccount)
			return errors.New("无法清除翻译 API Key")
		}
	} else if err := k.store.Set(TranslationAPIKeyAccount, []byte(key)); err != nil {
		return errors.New("无法保存翻译 API Key")
	}
	cleanupLegacyString(k.legacy, TranslationService, TranslationAPIKeyAccount)
	return nil
}
