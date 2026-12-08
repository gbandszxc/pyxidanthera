package creds

import (
	"errors"

	"github.com/egoist/mygo"
)

// legacyStore 是 keyring 3.6.3 旧布局的只读入口。delete 只用于迁移成功后的
// 清理；清理失败不影响新布局的可用性。
type legacyStore interface {
	read(service, account string) (string, error)
	delete(service, account string) error
}

// noLegacy 供注入式构造函数使用：明确不接触旧 keyring 布局，避免测试或
// 自定义后端在用户真机上误读/误删真实凭据。
type noLegacy struct{}

func (noLegacy) read(service, account string) (string, error) {
	return "", mygo.ErrSecretNotFound
}

func (noLegacy) delete(service, account string) error { return nil }

// platformLegacy 把旧布局访问交给各平台实现（见 legacy_*.go）。
type platformLegacy struct{}

func (platformLegacy) read(service, account string) (string, error) {
	return legacyRead(service, account)
}

func (platformLegacy) delete(service, account string) error {
	return legacyDelete(service, account)
}

// isNotFound 统一判断两个实现（mygo 后端与旧布局读取）的「条目不存在」。
func isNotFound(err error) bool { return errors.Is(err, mygo.ErrSecretNotFound) }
