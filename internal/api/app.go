package api

import (
	"context"
	"errors"
)

// errAppUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errAppUnassembled = errors.New("pixiv-tool：应用服务尚未装配")

// AppOption 配置宿主应用服务的可选依赖（窗口、对话框、系统打开等）。
type AppOption func(*App)

// App 收敛前端原本直接调用的 Tauri 宿主能力（版本、外链、目录 / 图片选择、主题、退出）。
// 页面不允许直接调用 mygo 宿主 API，一律走这里。
type App struct{}

// NewApp 创建应用服务；选项由集成单元注入。
func NewApp(opts ...AppOption) *App {
	s := &App{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Exit 退出应用（成功退出确认后调用）。
func (s *App) Exit(ctx context.Context) error {
	return errAppUnassembled
}

// Version 返回应用版本（不是 MyGo 运行时版本）。
func (s *App) Version(ctx context.Context) (string, error) {
	return "", errAppUnassembled
}

// OpenExternal 用系统默认程序打开外链；仅允许 http/https 且禁止 userinfo，
// 非法 URL 返回中文错误。
func (s *App) OpenExternal(ctx context.Context, url string) error {
	return errAppUnassembled
}

// PickDirectory 打开目录选择对话框；取消返回空串。
func (s *App) PickDirectory(ctx context.Context, defaultPath *string) (string, error) {
	return "", errAppUnassembled
}

// PickImageFile 打开图片文件选择对话框（png/jpg/jpeg/gif/webp）；取消返回空串。
func (s *App) PickImageFile(ctx context.Context) (string, error) {
	return "", errAppUnassembled
}

// SetTheme 设置窗口主题：light / dark / auto。
func (s *App) SetTheme(ctx context.Context, source string) error {
	return errAppUnassembled
}
