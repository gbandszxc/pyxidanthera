// Package app 承载 MyGo 宿主层：日志、主窗口、自定义协议、应用菜单、关闭 /
// 退出确认、系统通知与首帧主题。绑定服务（internal/api）与领域包都不依赖本包；
// 装配与注入全部在 main.go 完成。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pixiv-tool/internal/config"
	"github.com/gbandszxc/pixiv-tool/internal/imgproxy"
	"github.com/gbandszxc/pixiv-tool/internal/settings"
	"github.com/gbandszxc/pixiv-tool/internal/translation"
	"github.com/gbandszxc/pixiv-tool/internal/ugoira"
	"github.com/gbandszxc/pixiv-tool/internal/update"
)

// Config 是宿主层的装配依赖；全部由 main.go 按依赖顺序构造后注入。
type Config struct {
	// Settings 是设置服务（菜单语言、首帧主题读取快照）。
	Settings *settings.Service
	// Translation 用于启动恢复与维护清理门。
	Translation *translation.TranslationService
	// ImageProxy 提供 pixiv-img / pixiv-avatar / pixiv-download 协议。
	ImageProxy *imgproxy.ImageProxy
	// Ugoira 提供 pixiv-ugoira 协议。
	Ugoira *ugoira.Ugoira
	// Update 是「检查更新」菜单动作的领域服务。
	Update *update.Service
	// FlushLogs 在维护动作与退出前刷新日志文件。
	FlushLogs func()
	// ConfirmExit 向主窗口发 `app:confirm-exit`（由 main 绑定 api.AppConfirmExit）。
	ConfirmExit func(*mygo.Window)
}

// Host 持有主窗口与宿主级生命周期。
type Host struct {
	cfg    Config
	window atomic.Pointer[mygo.Window]
	// allowQuit 在用户确认退出 / 更新重启后置位，放行窗口关闭与退出流程。
	allowQuit atomic.Bool
}

// New 创建宿主；依赖在 Install 与窗口创建前注入。
func New(cfg Config) *Host {
	return &Host{cfg: cfg}
}

// Install 注册使用主窗口之前必须就位的能力：四个自定义协议、窗口控制绑定、
// 首帧主题、退出拦截与应用菜单。必须在 App.Run 之前调用。
func (h *Host) Install() error {
	if err := h.registerProtocols(); err != nil {
		return err
	}
	// 前端 useLayoutMode 依赖 currentWindow.isMaximized() 等窗口控制方法。
	mygo.BindWindowControls()
	h.applyInitialTheme()
	h.installThemeListener()
	h.installQuitHook()
	h.installMenu()
	return nil
}

// registerProtocols 注册四个自定义协议；scheme 名与 URL 形态沿用既有约定，
// 前端无需改动。必须在创建使用它们的窗口之前完成。
func (h *Host) registerProtocols() error {
	if h.cfg.ImageProxy == nil {
		return errors.New("图片协议处理器未装配")
	}
	if h.cfg.Ugoira == nil {
		return errors.New("动图协议处理器未装配")
	}
	handlers := []struct {
		scheme  string
		handler http.Handler
	}{
		{"pixiv-img", h.cfg.ImageProxy},
		{"pixiv-avatar", h.cfg.ImageProxy.AvatarHandler()},
		{"pixiv-download", h.mainWindowOnly(h.cfg.ImageProxy.DownloadHandler())},
		{"pixiv-ugoira", h.cfg.Ugoira.FrameHandler()},
	}
	for _, entry := range handlers {
		if err := mygo.Protocol.Handle(entry.scheme, entry.handler); err != nil {
			return fmt.Errorf("注册自定义协议 %s 失败: %w", entry.scheme, err)
		}
	}
	return nil
}

func (h *Host) mainWindowOnly(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		window := h.Window()
		if window == nil || mygo.CallerPage(r.Context()) != window.Page() {
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
}

// applyInitialTheme 在首帧渲染前写入显式主题；auto 保持跟随系统（与 Rust
// setup 期的 set_theme 语义一致）。
func (h *Host) applyInitialTheme() {
	snapshot := h.settingsSnapshot()
	if snapshot == nil {
		return
	}
	h.applyTheme(snapshot.Theme)
}

// applyTheme 把设置里的主题键映射为 MyGo 外观来源；auto / 未知值跟随系统。
func (h *Host) applyTheme(theme string) {
	switch theme {
	case "dark":
		mygo.Theme.SetSource(mygo.ThemeDark)
	case "light":
		mygo.Theme.SetSource(mygo.ThemeLight)
	default:
		mygo.Theme.SetSource(mygo.ThemeSystem)
	}
}

// installThemeListener 在设置保存成功后同步原生主题。前端改主题时会额外调用
// App.SetTheme 做即时预览；这里兜住「保存了主题但未调 SetTheme」（如设置经同步
// 恢复）的路径，保证原生窗口与页面偏好一致。
func (h *Host) installThemeListener() {
	if h.cfg.Settings == nil {
		return
	}
	h.cfg.Settings.RegisterListener("host-theme", nil, func(_ context.Context, _, next *config.Settings) error {
		if next != nil {
			h.applyTheme(next.Theme)
		}
		return nil
	})
}

// installQuitHook 拦截退出请求并转发给前端确认框；会话结束（关机 / 注销）
// 不可取消，直接放行。
func (h *Host) installQuitHook() {
	mygo.App.OnBeforeQuit(func(event *mygo.QuitEvent) {
		if event.SessionEnding || h.allowQuit.Load() || h.Window() == nil {
			return
		}
		event.PreventDefault()
		h.RequestExit()
	})
	// 退出被其他窗口或系统取消时恢复确认流程，下次关闭仍需确认。
	mygo.App.OnQuitCanceled(func() {
		h.allowQuit.Store(false)
	})
}

// CreateMainWindow 创建主窗口并安装关闭确认与页面标题保护。
// 必须在 App.WhenReady 回调中调用；返回的窗口用于事件目标注入。
func (h *Host) CreateMainWindow() *mygo.Window {
	options := mygo.WindowOptions{
		Title:     "Pixiv Tool",
		Width:     1200,
		Height:    800,
		MinWidth:  960,
		MinHeight: 640,
		URL:       "/",
		// Rust 在 Windows 上隐藏菜单栏、Alt 唤起；MyGo 的 AutoHideMenuBar 同语义。
		AutoHideMenuBar: runtime.GOOS == "windows",
	}
	window := mygo.NewWindow(options)
	window.OnFileDrop(func(event *mygo.FileDropEvent) {
		for _, path := range event.Paths {
			h.cfg.ImageProxy.AllowLocalImage(path)
		}
	})
	if page := window.Page(); page != nil {
		// 页面 <title> 是 pixiv-tool；窗口标题固定为产品名。
		page.OnPageTitleUpdated(func(event *mygo.TitleEvent) {
			event.PreventDefault()
		})
	}
	window.OnClose(func(event *mygo.CloseEvent) {
		if h.allowQuit.Load() {
			return
		}
		event.PreventDefault()
		h.RequestExit()
	})
	window.OnClosed(func() {
		h.window.CompareAndSwap(window, nil)
	})
	h.window.Store(window)
	slog.Info("主窗口已创建", "title", "Pixiv Tool")
	return window
}

// Window 返回主窗口；未创建或已销毁时为 nil。
func (h *Host) Window() *mygo.Window {
	if h == nil {
		return nil
	}
	return h.window.Load()
}

// RequestExit 向主窗口发送退出确认事件。前端取消时窗口保持打开，下次关闭再发。
func (h *Host) RequestExit() {
	if h == nil || h.allowQuit.Load() {
		return
	}
	window := h.Window()
	if window == nil || h.cfg.ConfirmExit == nil {
		return
	}
	h.cfg.ConfirmExit(window)
}

// Exit 执行用户确认后的退出：写日志、刷新落盘并立即结束进程（不再次触发
// 关闭 / 退出拦截，避免与确认流程互相等待）。
func (h *Host) Exit() {
	if h == nil {
		return
	}
	h.allowQuit.Store(true)
	slog.Info("应用退出（用户确认）")
	h.flushLogs()
	mygo.App.Exit(0)
}

// Relaunch 供更新安装后重启应用：放行退出拦截、刷新日志后重启。
func (h *Host) Relaunch() {
	if h == nil {
		return
	}
	h.allowQuit.Store(true)
	h.flushLogs()
	mygo.App.Relaunch()
}

// StartRecovery 在绑定与主窗口就绪后恢复未结束的翻译任务（标记为 interrupted，
// 不自动请求模型）。磁盘扫描在后台执行，不阻塞首帧。
func (h *Host) StartRecovery(ctx context.Context) {
	if h == nil || h.cfg.Translation == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		recovered, err := h.cfg.Translation.RecoverInterrupted(ctx)
		if err != nil {
			slog.Warn("翻译任务恢复失败", "err", err)
			return
		}
		if len(recovered) > 0 {
			slog.Info("翻译任务恢复：未结束任务已标记为 interrupted", "count", len(recovered))
		}
	}()
}

// Notify 发送系统通知；平台不支持或用户拒绝授权时只记调试日志，不影响业务。
func (h *Host) Notify(title, body string) {
	if title == "" && body == "" {
		return
	}
	if !mygo.NotificationsSupported() {
		return
	}
	notification := mygo.NewNotification(mygo.NotificationOptions{Title: title, Body: body})
	if err := notification.Show(); err != nil {
		slog.Debug("发送系统通知失败", "err", err)
	}
}

// settingsSnapshot 返回当前设置副本。
func (h *Host) settingsSnapshot() *config.Settings {
	if h == nil || h.cfg.Settings == nil {
		return nil
	}
	return h.cfg.Settings.Snapshot()
}

// flushLogs 刷新日志文件（未注入时为无动作）。
func (h *Host) flushLogs() {
	if h != nil && h.cfg.FlushLogs != nil {
		h.cfg.FlushLogs()
	}
}

// installMenu 安装原生应用菜单：App 菜单含设置 / 检查更新 / 退出，Edit 菜单
// 保留撤销 / 重做 / 剪切 / 复制 / 粘贴 / 全选（WebView 文本编辑依赖）。
func (h *Host) installMenu() {
	text := menuTextFor(h.settingsLanguage())
	appMenu := mygo.NewMenu([]*mygo.MenuItem{
		{
			Label: "Pixiv Tool",
			Submenu: []*mygo.MenuItem{
				{ID: "app-settings", Label: text.settings, Click: func(*mygo.MenuItem, *mygo.Window) {
					h.openSettings()
				}},
				{ID: "app-check-update", Label: text.checkUpdate, Click: func(*mygo.MenuItem, *mygo.Window) {
					h.checkUpdate()
				}},
				mygo.Separator(),
				{ID: "app-quit", Label: text.quit, Accelerator: "CmdOrCtrl+Q", Click: func(*mygo.MenuItem, *mygo.Window) {
					h.RequestExit()
				}},
			},
		},
		{
			Label: text.edit,
			Submenu: []*mygo.MenuItem{
				{Role: mygo.RoleUndo},
				{Role: mygo.RoleRedo},
				mygo.Separator(),
				{Role: mygo.RoleCut},
				{Role: mygo.RoleCopy},
				{Role: mygo.RolePaste},
				{Role: mygo.RoleSelectAll},
			},
		},
	})
	mygo.App.SetMenu(appMenu)
}

// openSettings 通过前端已有的 `pixiv-tool:open-settings` 事件打开设置弹窗。
func (h *Host) openSettings() {
	window := h.Window()
	if window == nil {
		return
	}
	page := window.Page()
	if page == nil {
		return
	}
	if _, err := page.Eval(`window.dispatchEvent(new CustomEvent("pixiv-tool:open-settings"))`); err != nil {
		slog.Debug("派发打开设置事件失败", "err", err)
	}
}

// checkUpdate 在后台检查更新并显示结果；窗口不在前台时另发系统通知。
func (h *Host) checkUpdate() {
	if h.cfg.Update == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		info, err := h.cfg.Update.Check(ctx)
		text := menuTextFor(h.settingsLanguage())
		if err != nil {
			h.showMessage(text.updateTitle, fmt.Sprintf(text.updateFailed, err.Error()))
			return
		}
		if info.LatestVersion == "" || info.LatestVersion == info.CurrentVersion {
			h.showMessage(text.updateTitle, fmt.Sprintf(text.updateLatest, info.CurrentVersion))
			return
		}
		body := fmt.Sprintf(text.updateAvailable, info.LatestVersion, info.CurrentVersion)
		if window := h.Window(); window != nil && !window.IsFocused() {
			h.Notify(text.updateTitle, body)
		}
		h.showMessage(text.updateTitle, body)
	}()
}

// showMessage 显示原生信息对话框（父窗口为主窗口，未就绪时为独立对话框）。
func (h *Host) showMessage(title, message string) {
	if _, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:  h.Window(),
		Type:    mygo.MessageInfo,
		Title:   title,
		Message: message,
	}); err != nil {
		slog.Debug("显示消息对话框失败", "err", err)
	}
}

// settingsLanguage 返回界面语言代码；未装配时按中文。
func (h *Host) settingsLanguage() string {
	if settings := h.settingsSnapshot(); settings != nil && settings.Language != "" {
		return settings.Language
	}
	return "zh-CN"
}
