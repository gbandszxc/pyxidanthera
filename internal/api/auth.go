package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"

	authdom "github.com/gbandszxc/Pyxidanthera/internal/auth"
)

// errAuthUnassembled 是依赖未注入时的统一返回；集成单元通过 WithAuthService 装配。
var errAuthUnassembled = errors.New("Pyxidanthera：认证服务尚未装配")

// AuthOption 配置认证服务。
type AuthOption func(*Auth)

// WithAuthService 注入认证领域服务（浏览器 / webview 登录、账号与凭据装配在领域层）。
func WithAuthService(service *authdom.Service) AuthOption {
	return func(s *Auth) { s.service = service }
}

// Auth 是认证与登录态管理的绑定服务；返回体为原样 JSON（`{is_logged_in}`、
// `{status,message,user}`、`{active,accounts}` 等）。
type Auth struct {
	service *authdom.Service
}

// NewAuth 创建认证服务；选项由集成单元注入。
func NewAuth(opts ...AuthOption) *Auth {
	s := &Auth{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// marshaled 把领域 DTO 编成 json/v2 原文（字段名大小写敏感、snake_case）。
func (s *Auth) marshaled(value any) (json.RawMessage, error) {
	data, err := jsonv2.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("认证响应序列化失败: %w", err)
	}
	return json.RawMessage(data), nil
}

// Status 查询登录态（`{"is_logged_in":…}`；未登录为 `{is_logged_in:false}`）。
func (s *Auth) Status(ctx context.Context) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errAuthUnassembled
	}
	response, err := s.service.Status(ctx)
	if err != nil {
		return nil, err
	}
	return s.marshaled(response)
}

// Login 打开真实浏览器或内嵌窗口完成登录，返回 `{status,message,user}`。
func (s *Auth) Login(ctx context.Context) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errAuthUnassembled
	}
	response, err := s.service.Login(ctx)
	if err != nil {
		return nil, err
	}
	return s.marshaled(response)
}

// LoginManual 用 PHPSESSID 手工登录；无效 / 过期返回中文错误。
func (s *Auth) LoginManual(ctx context.Context, phpsessid string) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errAuthUnassembled
	}
	response, err := s.service.LoginManual(ctx, phpsessid)
	if err != nil {
		return nil, err
	}
	return s.marshaled(response)
}

// Logout 清除登录态；必要时回退账号并返回 `{status,fallback_applied,warning?}`。
func (s *Auth) Logout(ctx context.Context) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errAuthUnassembled
	}
	response, err := s.service.Logout(ctx)
	if err != nil {
		return nil, err
	}
	return s.marshaled(response)
}

// AccountsList 返回已登记账号与当前账号（`{active,accounts}`）。
func (s *Auth) AccountsList(ctx context.Context) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errAuthUnassembled
	}
	response, err := s.service.AccountsList(ctx)
	if err != nil {
		return nil, err
	}
	return s.marshaled(response)
}

// AccountSwitch 切换到指定账号：写入凭据、更新索引并失效会话缓存。
func (s *Auth) AccountSwitch(ctx context.Context, userID string) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errAuthUnassembled
	}
	response, err := s.service.AccountSwitch(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.marshaled(response)
}
