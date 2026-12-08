package creds

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/egoist/mygo"
)

// readLegacyPayload 按旧 keyring 布局读取一个可能分片的条目（Cookie 专用）。
// 旧布局的分片头与分片是彼此独立的 keyring 条目，必须按旧的 target 规则逐个读取。
func readLegacyPayload(ls legacyStore, service, account string) (payload string, parts int, err error) {
	stored, err := ls.read(service, account)
	if err != nil {
		return "", 0, err
	}
	n, ok := parseShardHeader([]byte(stored))
	if !ok {
		return stored, 0, nil
	}
	var b strings.Builder
	for i := 1; i <= n; i++ {
		part, err := ls.read(service, partAccount(account, i))
		if err != nil {
			return "", 0, fmt.Errorf("旧凭据分片 %d 不可读: %w", i, err)
		}
		b.WriteString(part)
	}
	return b.String(), n, nil
}

// readKeyString 从新布局读取单值凭据；新条目不存在时尝试旧布局，成功则写新删旧。
// 迁移失败只记一条不含凭据原文的日志，并返回「未配置」。
func readKeyString(store SecretStore, ls legacyStore, service, account string) (string, bool, error) {
	raw, err := store.Get(account)
	if err == nil {
		return string(raw), true, nil
	}
	if !errors.Is(err, mygo.ErrSecretNotFound) {
		return "", false, err
	}
	value, err := ls.read(service, account)
	if err != nil {
		if !errors.Is(err, mygo.ErrSecretNotFound) {
			slog.Warn("旧系统凭据迁移失败，按未配置处理", "service", service, "account", account, "err", err)
		}
		return "", false, nil
	}
	if err := store.Set(account, []byte(value)); err != nil {
		slog.Warn("旧系统凭据迁移失败，按未配置处理", "service", service, "account", account, "err", err)
		return "", false, nil
	}
	if err := ls.delete(service, account); err != nil && !errors.Is(err, mygo.ErrSecretNotFound) {
		slog.Warn("旧系统凭据已迁移，但删除旧条目失败", "service", service, "account", account, "err", err)
	}
	return value, true, nil
}

// cleanupLegacyString 在写入或删除新条目后清掉旧布局里的同名单值条目，
// 防止旧数据在后续「新条目不存在」时被重新迁移回来。
func cleanupLegacyString(ls legacyStore, service, account string) {
	if err := ls.delete(service, account); err != nil && !errors.Is(err, mygo.ErrSecretNotFound) {
		slog.Warn("清理旧系统凭据失败", "service", service, "account", account, "err", err)
	}
}
