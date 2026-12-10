// webview.go 是内嵌 webview 登录回退路径与 MyGo 窗口薄适配层。
//
// 行为对齐 Rust `auth/webview_login.rs`：
//   - 打开 960×720 登录窗加载 accounts.pixiv.net/login；
//   - 每 500ms 轮询页面 URL，跳回 pixiv 主站后才读 session 的全部 Cookie
//     （含 HttpOnly）并探测 Session；
//   - 必须在销毁窗口前读完 Cookie（Windows 临时会话随最后一个 webview 消失）；
//   - 用户关窗 → cancelled，总超时 → timeout。
//
// MyGo 的 WebView2 数据目录是进程级，单窗口隔离改用 Ephemeral Session，
// 等价替代 Rust 的「每次登录前整目录重置」（ADR 0011）。
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
)

// 登录窗口尺寸对齐规格 960×720。
const (
	loginWindowTitle  = "Pixiv 登录"
	loginWindowWidth  = 960
	loginWindowHeight = 720
)

// windowSpec 是创建认证专用窗口的参数；真实实现见 mygoWindowOpener。
//
// 认证窗口一律「可见」：MyGo 的 Hidden 窗永不 Show，其页面计时器受
// BackgroundThrottling 节流（macOS 还可能整页挂起），reCAPTCHA 铸造脚本
// 全靠 setTimeout 轮询，隐藏窗会直接超时（ADR 0055 已把隐藏窗列为弃选）。
//
// DisableFocus 用于 reCAPTCHA 铸造窗：小窗可见但不抢用户焦点（对齐 Rust
// `.focused(false).center()`）；登录窗需要用户输入，保持抢焦点。
type windowSpec struct {
	Title         string
	URL           string
	Width         int
	Height        int
	DisableFocus  bool
	PreloadScript string
}

// windowHandle 抽象登录 / 铸造窗口，便于离线测试登录循环（fake 窗口）。
type windowHandle interface {
	// PageURL 返回当前页面 URL（"https://…"）；窗口销毁瞬间可能为空串。
	PageURL() string
	// IsDestroyed 报告窗口是否已销毁。
	IsDestroyed() bool
	// Destroy 立即销毁窗口（不触发 OnClose）。
	Destroy()
	// OnClosed 注册窗口销毁回调（用户关窗 / 流程关窗都会触发）。
	OnClosed(func())
	// OnWillNavigate 注册导航拦截：返回 false 即取消本次导航。
	OnWillNavigate(func(url string) bool)
	// SessionCookies 读取该窗口 session 的全部 Cookie（含 HttpOnly）。
	SessionCookies() ([]sessionCookie, error)
}

// windowOpener 创建认证专用窗口；测试注入 fake。
type windowOpener interface {
	Open(ctx context.Context, spec windowSpec) (windowHandle, error)
}

// mygoWindowOpener 是真实实现：每次打开一个干净的内存 session。
type mygoWindowOpener struct{}

// Open 创建窗口并把 Ephemeral Session 挂到页面上；Untrusted 确保第三方页面
// 不能调用任何绑定方法（事件也只允许 EmitPage）。
func (mygoWindowOpener) Open(ctx context.Context, spec windowSpec) (windowHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	session := mygo.NewEphemeralSession()
	window, err := createAuthWindow(spec, session)
	if err != nil {
		return nil, err
	}
	if window == nil || window.IsDestroyed() {
		return nil, fmt.Errorf("认证窗口未创建")
	}
	return &mygoWindowHandle{window: window, session: session}, nil
}

// createAuthWindow 捕获 MyGo 建窗 panic（平台失败 / 事件循环已停止），
// 转为普通错误，避免把 panic 抛给 IPC 层。
func createAuthWindow(spec windowSpec, session *mygo.Session) (window *mygo.Window, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			window = nil
			err = fmt.Errorf("窗口创建失败: %v", recovered)
		}
	}()
	return mygo.NewWindow(windowOptionsFor(spec, session)), nil
}

// windowOptionsFor 把 windowSpec 转成 MyGo 建窗选项（纯函数，可离线断言）。
//
// 不设 X/Y 时 MyGo 自动居中（platformOptions 的 X==0&&Y==0 → Center）；
// 关键约束：
//   - 永不用 Hidden：隐藏窗永不 Show，页面计时器被节流，铸造脚本会超时；
//   - BackgroundThrottling 关闭：窗口被遮挡 / 失焦时脚本照常按原速运行。
func windowOptionsFor(spec windowSpec, session *mygo.Session) mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:        spec.Title,
		URL:          spec.URL,
		Width:        spec.Width,
		Height:       spec.Height,
		DisableFocus: spec.DisableFocus,
		Page: mygo.PageOptions{
			Session:              session,
			Untrusted:            true,
			PreloadScript:        spec.PreloadScript,
			BackgroundThrottling: mygo.ThrottlingOff,
		},
	}
}

// mygoWindowHandle 把 *mygo.Window 适配成 windowHandle。
type mygoWindowHandle struct {
	window  *mygo.Window
	session *mygo.Session
}

func (h *mygoWindowHandle) PageURL() string    { return h.window.Page().URL() }
func (h *mygoWindowHandle) IsDestroyed() bool  { return h.window.IsDestroyed() }
func (h *mygoWindowHandle) Destroy()           { h.window.Destroy() }
func (h *mygoWindowHandle) OnClosed(fn func()) { h.window.OnClosed(fn) }
func (h *mygoWindowHandle) OnWillNavigate(fn func(string) bool) {
	h.window.Page().OnWillNavigate(func(event *mygo.NavigateEvent) {
		if !fn(event.URL) {
			event.PreventDefault()
		}
	})
}

// SessionCookies 读取全量 Cookie 快照后本地过滤（Rust 刻意不用 cookies_for_url，
// 避免部分平台的精确域名匹配漏掉 ".pixiv.net" 的域级 Cookie）。
func (h *mygoWindowHandle) SessionCookies() ([]sessionCookie, error) {
	list, err := h.session.Cookies.List(mygo.CookieFilter{})
	if err != nil {
		return nil, err
	}
	cookies := make([]sessionCookie, 0, len(list))
	for _, cookie := range list {
		cookies = append(cookies, sessionCookie{
			Name:   cookie.Name,
			Value:  cookie.Value,
			Domain: cookie.Domain,
			Path:   cookie.Path,
		})
	}
	return cookies, nil
}

// openWebviewLogin 打开隔离的内嵌登录窗并等待登录完成；终态后统一销毁窗口。
func openWebviewLogin(ctx context.Context, opener windowOpener, probe sessionProber) LoginResult {
	result, err := runWebviewLogin(ctx, opener, probe)
	if err != nil {
		// 错误链只含流程原因，不含任何 Cookie 值。
		slog.Warn("内嵌 webview 登录失败", "err", err)
		return terminalLogin("error", err.Error())
	}
	return result
}

func runWebviewLogin(ctx context.Context, opener windowOpener, probe sessionProber) (LoginResult, error) {
	handle, err := opener.Open(ctx, windowSpec{
		Title:  loginWindowTitle,
		URL:    LoginURL,
		Width:  loginWindowWidth,
		Height: loginWindowHeight,
	})
	if err != nil {
		return LoginResult{}, fmt.Errorf("创建登录窗口失败: %w", err)
	}
	// finally：无论成功 / 取消 / 超时都销毁窗口。
	defer handle.Destroy()

	closed := make(chan struct{}, 1)
	handle.OnClosed(func() {
		select {
		case closed <- struct{}{}:
		default:
		}
	})
	handle.OnWillNavigate(func(url string) bool { return allowPixivNavigation(url) })

	deadline := time.Now().Add(loginTimeout)
	for {
		if time.Now().After(deadline) {
			return terminalLogin("timeout", fmt.Sprintf("登录超时（%ds）", int(loginTimeout/time.Second))), nil
		}
		select {
		case <-ctx.Done():
			return LoginResult{}, ctx.Err()
		case <-closed:
			return terminalLogin("cancelled", ""), nil
		default:
		}
		// 用户直接关闭登录窗 → cancelled（OnClosed 之外的双保险）。
		if handle.IsDestroyed() {
			return terminalLogin("cancelled", ""), nil
		}

		// 还停在 accounts.pixiv.net（登录页 / 验证码）时不读 Cookie、不发探测请求。
		host, ok := urlHost(handle.PageURL())
		if ok && isPixivMainHost(host) {
			cookies, err := handle.SessionCookies()
			if err == nil {
				pixivCookies := extractPixivCookies(cookies)
				if phpsessid := pixivCookies["PHPSESSID"]; phpsessid != "" {
					probed, probeErr := probe(ctx, phpsessid)
					if probeErr == nil {
						pixivCookies["x-csrf-token"] = probed.CSRFToken
						return LoginResult{
							Status:  "success",
							Cookies: pixivCookies,
							User:    probed.User,
						}, nil
					}
					var probeError *pixiv.ProbeError
					if !errors.As(probeErr, &probeError) || probeError.Kind != pixiv.ProbeInvalid {
						slog.Warn("登录态探测失败，继续轮询", "err", probeErr)
					}
					// Invalid：登录跳转尚未生效是正常情况，静默进入下一轮。
				}
			}
		}

		if !sleepCtx(ctx, loginPollInterval) {
			if ctx.Err() != nil {
				return LoginResult{}, ctx.Err()
			}
			return terminalLogin("timeout", fmt.Sprintf("登录超时（%ds）", int(loginTimeout/time.Second))), nil
		}
	}
}
