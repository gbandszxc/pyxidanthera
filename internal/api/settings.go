package api

import (
	"context"
	"encoding/json"
	"errors"

	settingsdom "github.com/gbandszxc/Pyxidanthera/internal/settings"
)

// errSettingsUnassembled 是依赖未注入时的统一返回；集成单元用 WithSettingsService 装配。
var errSettingsUnassembled = errors.New("Pyxidanthera：设置服务尚未装配")

// SettingsOption 配置设置服务的可选依赖（设置表、路径、凭据库等）。
type SettingsOption func(*Settings)

// WithSettingsService 注入设置领域服务（补丁校验、保存编排与变更监听在领域层）。
func WithSettingsService(service *settingsdom.Service) SettingsOption {
	return func(s *Settings) { s.service = service }
}

// Settings 是设置读写的绑定服务。
type Settings struct {
	service *settingsdom.Service
}

// NewSettings 创建设置服务；选项由集成单元注入。
func NewSettings(opts ...SettingsOption) *Settings {
	s := &Settings{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Get 返回全部设置字段，并附带 translation_key_configured /
// translation_key_error / webdav_password_configured / sync_passphrase_configured 等派生标志。
func (s *Settings) Get(ctx context.Context) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errSettingsUnassembled
	}
	return s.service.Get(ctx)
}

// Preferences 返回设置快照，无需读取系统凭据库。
func (s *Settings) Preferences() (json.RawMessage, error) {
	if s.service == nil {
		return nil, errSettingsUnassembled
	}
	return s.service.Preferences()
}

// Save 以 partial JSON 更新设置（只更新出现的键）；webdavPassword / syncPassphrase
// 是独立凭据写入参数：省略 = 保持，空串 = 删除。校验 / 保存失败返回结构化错误
// `{code, field, message}`（ADR 0044）。
func (s *Settings) Save(ctx context.Context, settings json.RawMessage, webdavPassword *string, syncPassphrase *string) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errSettingsUnassembled
	}
	if err := s.service.Save(ctx, settings, webdavPassword, syncPassphrase); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"status":"success"}`), nil
}
