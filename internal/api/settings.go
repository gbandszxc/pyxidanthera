package api

import (
	"context"
	"encoding/json"
	"errors"
)

// errSettingsUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errSettingsUnassembled = errors.New("pixiv-tool：设置服务尚未装配")

// SettingsOption 配置设置服务的可选依赖（设置表、路径、凭据库等）。
type SettingsOption func(*Settings)

// Settings 是设置读写的绑定服务。
type Settings struct{}

// NewSettings 创建设置服务；选项由集成单元注入。
func NewSettings(opts ...SettingsOption) *Settings {
	s := &Settings{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Get 返回全部设置字段，并附带 translation_key_configured /
// translation_key_error / webdav_configured / sync_passphrase_configured 等派生标志。
func (s *Settings) Get(ctx context.Context) (json.RawMessage, error) {
	return nil, errSettingsUnassembled
}

// Save 以 partial JSON 更新设置（只更新出现的键）；webdavPassword / syncPassphrase
// 是独立凭据写入参数：省略 = 保持，空串 = 删除。校验 / 保存失败返回结构化错误
// `{code, field, message}`（实现单元返回 *ipcerr.Error）。
func (s *Settings) Save(ctx context.Context, settings json.RawMessage, webdavPassword *string, syncPassphrase *string) (json.RawMessage, error) {
	return nil, errSettingsUnassembled
}
