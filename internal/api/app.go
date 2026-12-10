package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/egoist/mygo"
)

// AppOption 配置宿主应用服务的可选依赖（窗口、对话框、系统打开等）。
type AppOption func(*App)

// WithAppVersionSource 注入版本来源（生产为 ldflags / MyGo 打包版本）。
func WithAppVersionSource(source func() string) AppOption {
	return func(s *App) {
		if source != nil {
			s.version = source
		}
	}
}

// WithAppWindowSource 注入主窗口来源：对话框与主题操作的父窗口。
func WithAppWindowSource(window func() *mygo.Window) AppOption {
	return func(s *App) {
		if window != nil {
			s.window = window
		}
	}
}

// WithAppOpener 注入打开外链的宿主能力（测试替身；缺省用 mygo.Shell）。
func WithAppOpener(opener func(string) error) AppOption {
	return func(s *App) {
		if opener != nil {
			s.opener = opener
		}
	}
}

// WithAppDirectoryPicker 注入目录选择器（测试替身；缺省用 mygo.Dialog）。
func WithAppDirectoryPicker(picker func(*string) (string, error)) AppOption {
	return func(s *App) {
		if picker != nil {
			s.pickDirectory = picker
		}
	}
}

// WithAppImagePicker 注入图片文件选择器（测试替身；缺省用 mygo.Dialog）。
func WithAppImagePicker(picker func() (string, error)) AppOption {
	return func(s *App) {
		if picker != nil {
			s.pickImage = picker
		}
	}
}

// WithAppLocalImages 登记用户从原生对话框选中的本地图片。
func WithAppLocalImages(allow func(string)) AppOption {
	return func(s *App) { s.allowImage = allow }
}

// WithAppThemeSetter 注入主题设置（测试替身；缺省用 mygo.Theme）。
func WithAppThemeSetter(setter func(string) error) AppOption {
	return func(s *App) {
		if setter != nil {
			s.setTheme = setter
		}
	}
}

// WithAppExit 注入退出动作（测试替身；缺省用 mygo.App.Exit）。
func WithAppExit(exit func()) AppOption {
	return func(s *App) {
		if exit != nil {
			s.exit = exit
		}
	}
}

// App 收敛前端直接调用的宿主能力（版本、外链、目录 / 图片选择、主题、退出）。
// 页面不允许直接调用 mygo 宿主 API，一律走这里。
type App struct {
	version       func() string
	window        func() *mygo.Window
	opener        func(string) error
	pickDirectory func(*string) (string, error)
	pickImage     func() (string, error)
	allowImage    func(string)
	setTheme      func(string) error
	exit          func()
}

// NewApp 创建应用服务；选项由集成单元注入。
func NewApp(opts ...AppOption) *App {
	s := &App{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Exit 退出应用（成功退出确认后调用）。装配层注入的退出动作负责刷新日志并
// 绕过关闭 / 退出拦截，避免与确认流程互相等待。
func (s *App) Exit(ctx context.Context) error {
	if s.exit != nil {
		s.exit()
		return nil
	}
	mygo.App.Exit(0)
	return nil
}

// Version 返回应用版本（不是 MyGo 运行时版本）。
func (s *App) Version(ctx context.Context) (string, error) {
	if s.version != nil {
		return s.version(), nil
	}
	return mygo.App.Version(), nil
}

// OpenExternal 用系统默认程序打开外链；仅允许 http/https 且禁止用户信息，
// 非法 URL 返回中文错误。
func (s *App) OpenExternal(ctx context.Context, rawURL string) error {
	if err := validateExternalURL(rawURL); err != nil {
		return err
	}
	if s.opener != nil {
		return s.opener(rawURL)
	}
	return mygo.Shell.OpenExternal(rawURL)
}

// PickDirectory 打开目录选择对话框；取消返回空串。
func (s *App) PickDirectory(ctx context.Context, defaultPath *string) (string, error) {
	if s.pickDirectory != nil {
		return s.pickDirectory(defaultPath)
	}
	options := mygo.OpenDialogOptions{
		Parent:    s.parentWindow(),
		Directory: true,
	}
	if defaultPath != nil {
		options.DefaultPath = *defaultPath
	}
	paths, err := mygo.Dialog.Open(options)
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

// PickImageFile 打开图片文件选择对话框（png/jpg/jpeg/gif/webp）；取消返回空串。
func (s *App) PickImageFile(ctx context.Context) (string, error) {
	if s.pickImage != nil {
		path, err := s.pickImage()
		if err == nil && path != "" && s.allowImage != nil {
			s.allowImage(path)
		}
		return path, err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: s.parentWindow(),
		Filters: []mygo.FileFilter{{
			Name:       "图片",
			Extensions: []string{"png", "jpg", "jpeg", "gif", "webp"},
		}},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	if s.allowImage != nil {
		s.allowImage(paths[0])
	}
	return paths[0], nil
}

// SetTheme 设置窗口主题：light / dark / auto。
func (s *App) SetTheme(ctx context.Context, source string) error {
	var theme mygo.ThemeSource
	switch source {
	case "light":
		theme = mygo.ThemeLight
	case "dark":
		theme = mygo.ThemeDark
	case "auto":
		theme = mygo.ThemeSystem
	default:
		return fmt.Errorf("不支持的主题: %q（仅支持 light / dark / auto）", source)
	}
	if s.setTheme != nil {
		return s.setTheme(source)
	}
	mygo.Theme.SetSource(theme)
	return nil
}

// parentWindow 返回对话框父窗口；未创建时为 nil（独立对话框）。
func (s *App) parentWindow() *mygo.Window {
	if s.window == nil {
		return nil
	}
	return s.window()
}

// validateExternalURL 校验外链：仅 http/https、必须有主机名、不得携带用户信息，
// 且不接受首尾空白与控制字符。
func validateExternalURL(rawURL string) error {
	if rawURL == "" || strings.TrimSpace(rawURL) != rawURL {
		return errors.New("链接格式无效")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("链接格式无效")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return errors.New("仅支持打开 http/https 链接")
	}
	if parsed.User != nil {
		return errors.New("链接不能包含账号或密码")
	}
	if parsed.Host == "" {
		return errors.New("链接缺少主机名")
	}
	return nil
}
