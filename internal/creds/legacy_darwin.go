//go:build darwin

package creds

import "github.com/egoist/mygo"

// keyring 3.6.3 的 apple-native 后端与 mygo.Secrets 使用同一套登录钥匙串
// 属性：kSecAttrService（keyring 文档里的 _name_，macos.rs:13-15）与
// kSecAttrAccount。service/account 不变，因此旧条目对新布局天然可读，
// 不需要迁移；此处的旧布局入口恒为「不存在」。
func legacyRead(service, account string) (string, error) {
	return "", mygo.ErrSecretNotFound
}

func legacyDelete(service, account string) error { return nil }
