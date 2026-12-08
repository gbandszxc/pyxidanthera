package api

import (
	"context"
	"encoding/json"
	"errors"
)

// errAuthUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errAuthUnassembled = errors.New("pixiv-tool：认证服务尚未装配")

// AuthOption 配置认证服务的可选依赖（cookie 存储、账号索引、浏览器登录宿主等）。
type AuthOption func(*Auth)

// Auth 是认证与登录态管理的绑定服务；返回体为原样 JSON（`{is_logged_in}`、
// `{status,message,user}`、`{active,accounts}` 等），形状由实现单元构造。
type Auth struct{}

// NewAuth 创建认证服务；选项由集成单元注入。
func NewAuth(opts ...AuthOption) *Auth {
	s := &Auth{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Status 返回登录态（`{"is_logged_in":…}`；未登录为 `{is_logged_in:false}`）。
func (s *Auth) Status(ctx context.Context) (json.RawMessage, error) {
	return nil, errAuthUnassembled
}

// Login 打开真实浏览器或内嵌窗口完成登录，返回 `{status,message,user}`。
func (s *Auth) Login(ctx context.Context) (json.RawMessage, error) {
	return nil, errAuthUnassembled
}

// LoginManual 用 PHPSESSID 手工登录；无效 / 过期返回中文错误。
func (s *Auth) LoginManual(ctx context.Context, phpsessid string) (json.RawMessage, error) {
	return nil, errAuthUnassembled
}

// Logout 清除登录态；必要时回退账号并返回 `{status,fallback_applied,warning?}`。
func (s *Auth) Logout(ctx context.Context) (json.RawMessage, error) {
	return nil, errAuthUnassembled
}

// AccountsList 返回已登记账号与当前账号（`{active,accounts}`）。
func (s *Auth) AccountsList(ctx context.Context) (json.RawMessage, error) {
	return nil, errAuthUnassembled
}

// AccountSwitch 切换到指定账号：写入凭据、更新索引并失效会话缓存。
func (s *Auth) AccountSwitch(ctx context.Context, userID string) (json.RawMessage, error) {
	return nil, errAuthUnassembled
}
