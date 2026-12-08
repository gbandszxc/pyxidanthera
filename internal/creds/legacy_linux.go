//go:build linux

package creds

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/egoist/mygo"
)

// legacyCommandTimeout 防止无响应的 Secret Service 卡住启动迁移。
const legacyCommandTimeout = 3 * time.Second

// keyring 3.6.3 的 linux-native-sync-persistent 后端经 Secret Service 存储，
// 属性为 service / username / target（另含 application=rust-keyring，
// secret_service.rs:243-248）；mygo.Secrets 用 service / account。旧条目只能
// 通过 secret-tool 按 service+username 查（只读；工具缺失就跳过迁移）。
func legacyRead(service, account string) (string, error) {
	tool, err := exec.LookPath("secret-tool")
	if err != nil {
		// 工具缺失时跳过迁移，按「旧布局没有条目」处理。
		return "", mygo.ErrSecretNotFound
	}
	ctx, cancel := context.WithTimeout(context.Background(), legacyCommandTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, tool, "lookup", "service", service, "username", account).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", mygo.ErrSecretNotFound
		}
		// 不把命令输出拼进错误：lookup 的 stdout 可能就是凭据原文。
		return "", fmt.Errorf("secret-tool lookup 失败: %w", err)
	}
	return string(out), nil
}

func legacyDelete(service, account string) error {
	tool, err := exec.LookPath("secret-tool")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), legacyCommandTimeout)
	defer cancel()
	err = exec.CommandContext(ctx, tool, "clear", "service", service, "username", account).Run()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return mygo.ErrSecretNotFound
		}
		return fmt.Errorf("secret-tool clear 失败: %w", err)
	}
	return nil
}
