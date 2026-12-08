//go:build !windows && !darwin && !linux

package creds

import "github.com/egoist/mygo"

// 其它平台没有 Rust 版对应的 keyring 后端，旧布局无从谈起。
func legacyRead(service, account string) (string, error) {
	return "", mygo.ErrSecretNotFound
}

func legacyDelete(service, account string) error { return nil }
