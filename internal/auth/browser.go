// browser.go 用真实 Chromium 系浏览器完成 Pixiv 登录并通过 CDP 读取 Cookie。
//
// 行为逐条对齐 Rust `auth/browser_login.rs`：
//   - 浏览器查找顺序与启动参数不变；只绑定 127.0.0.1 的随机空闲端口；
//   - 连上 CDP 后先定向清除 pixiv 域 PHPSESSID（保留 device_token 等设备态），
//     再由 CDP 打开登录页，保证登录窗「必然以未登录态打开」；
//   - 主循环 ≤300s、每轮 0.5s；页面跳回 pixiv 主站后才探测 Session；
//   - finally：Browser.close → 等 3s → 未退则 kill。
//
// Cookie 值不得写入日志或错误文案；日志只出现端口 / 状态 / 计数。
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

// 登录流程常量（与 Rust 一致）。
const (
	// LoginURL 是统一登录页。
	LoginURL = "https://accounts.pixiv.net/login"
	// LoginTimeoutSeconds 是浏览器 / webview 登录的总超时（秒）。
	LoginTimeoutSeconds = 300
	// LoginPollInterval 是每轮探测间隔。
	LoginPollInterval = 500 * time.Millisecond
)

// 以下时序在生产即常量；声明为变量供离线测试缩短（不并发修改）。
var (
	loginTimeout      = LoginTimeoutSeconds * time.Second
	loginPollInterval = LoginPollInterval
	shutdownGrace     = 3 * time.Second
)

// sessionProber 是登录态探测函数的可注入形态（测试替换为离线桩）。
type sessionProber func(ctx context.Context, phpsessid string) (*pixiv.SessionProbe, error)

// LoginResult 是浏览器 / webview 登录的统一结果（status 与旧 Python 版一致）。
type LoginResult struct {
	// Status 是 "success" | "cancelled" | "timeout" | "error"。
	Status string
	// Cookies 仅 success：完整 pixiv.net Cookie（含 PHPSESSID 与补入的 x-csrf-token）。
	Cookies map[string]string
	// User 仅 success：探测到的用户信息。
	User *pixiv.UserInfo
	// Message 是 timeout / error 时的说明。
	Message string
}

func terminalLogin(status, message string) LoginResult {
	return LoginResult{Status: status, Message: message}
}

// findLoginBrowser 返回首个已安装的 Chromium 系浏览器可执行文件。
func findLoginBrowser() (string, bool) {
	return findBrowserIn(browserCandidates(runtime.GOOS, os.Getenv), isRegularFile)
}

// findBrowserIn 从候选路径（顺序即优先级）中返回首个存在的文件。
func findBrowserIn(candidates []string, isFile func(string) bool) (string, bool) {
	for _, candidate := range candidates {
		if isFile(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// browserCandidates 返回分平台候选列表（对齐 Rust `browser_candidates`）。
func browserCandidates(goos string, getenv func(string) string) []string {
	switch goos {
	case "darwin":
		return []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	case "windows":
		var candidates []string
		for _, name := range []string{"PROGRAMFILES", "PROGRAMFILES(X86)", "LOCALAPPDATA"} {
			root := getenv(name)
			if root == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe"),
			)
		}
		return candidates
	default:
		var candidates []string
		pathVar := getenv("PATH")
		for _, name := range []string{"google-chrome", "microsoft-edge", "chromium", "chromium-browser"} {
			if found, ok := whichInPath(name, pathVar, isRegularFile); ok {
				candidates = append(candidates, found)
			}
		}
		return candidates
	}
}

// whichInPath 是极简 which：扫 PATH 找可执行文件（等价 Rust / Python 的常用路径语义）。
func whichInPath(name, pathVar string, isFile func(string) bool) (string, bool) {
	for _, dir := range strings.Split(pathVar, ":") {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if isFile(candidate) {
			return candidate, true
		}
	}
	return "", false
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// openBrowserLogin 在调用方已找到浏览器时执行登录；浏览器路径为空时返回
// 与 Rust `open_browser_login` 相同的引导文案（Service 不会走到此分支）。
func openBrowserLogin(ctx context.Context, browserPath, profileDir string, probe sessionProber) LoginResult {
	if browserPath == "" {
		return terminalLogin("error", "未找到 Chrome、Edge 或 Chromium，请使用手动 Cookie 登录")
	}
	result, err := runBrowserLogin(ctx, browserPath, profileDir, probe)
	if err != nil {
		// 错误链只含流程原因，不含任何 Cookie 值。
		slog.Warn("真实浏览器登录失败", "err", err)
		return terminalLogin("error", err.Error())
	}
	return result
}

// runBrowserLogin 是主流程（不含浏览器查找）；任何错误都会先完成浏览器清理。
func runBrowserLogin(ctx context.Context, browserPath, profileDir string, probe sessionProber) (LoginResult, error) {
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return LoginResult{}, fmt.Errorf("创建浏览器 profile 目录失败: %w", err)
	}
	port, err := freePort()
	if err != nil {
		return LoginResult{}, fmt.Errorf("获取空闲端口失败: %w", err)
	}
	process, err := startBrowser(browserPath, profileDir, port)
	if err != nil {
		return LoginResult{}, err
	}
	defer process.shutdown()

	wsURL, err := waitForCDP(ctx, port)
	if err != nil {
		return LoginResult{}, err
	}
	cdp, err := dialCDP(ctx, wsURL)
	if err != nil {
		return LoginResult{}, fmt.Errorf("连接 CDP WebSocket 失败: %w", err)
	}
	// defer 顺序：先 Browser.close，再进程兜底 kill（LIFO）。
	defer cdp.close()

	if err := ensureFreshLoginPage(ctx, cdp); err != nil {
		// 失败仅记日志不阻塞：退化为旧行为（已登录 profile 可能秒关）。
		slog.Warn("重置浏览器登录态失败（可能回到已登录账号）", "err", err)
	}

	return loginLoop(ctx, cdp, process, probe)
}

// browserProcess 是浏览器子进程的轻量句柄：Wait 在独立 goroutine 中完成，
// 避免 shutdown 阻塞主流程或产生僵尸进程。
type browserProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func startBrowser(browserPath, profileDir string, port int) (*browserProcess, error) {
	cmd := exec.Command(browserPath,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir="+profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--app=about:blank",
	)
	// stdout/stderr 丢弃，避免管道写满死锁（Rust 用 Stdio::null）。
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动浏览器进程失败: %w", err)
	}
	process := &browserProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(process.done)
	}()
	return process, nil
}

// exited 报告浏览器是否已被用户关闭 / 自行退出。
func (p *browserProcess) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// shutdown 先等 3s 让 Browser.close 生效，仍未退出则 kill 并回收。
func (p *browserProcess) shutdown() {
	if p.exited() {
		return
	}
	timer := time.NewTimer(shutdownGrace)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

// freePort 绑定 127.0.0.1:0 后立刻释放（与 Rust / Python 相同的微小竞态）。
func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port, nil
}

// ensureFreshLoginPage 保证登录页以未登录态打开：清 pixiv 会话 Cookie →
// CDP 打开登录页 → 关掉 about:blank 启动页。顺序不可换（ADR 0011）。
func ensureFreshLoginPage(ctx context.Context, cdp *cdpClient) error {
	cleared, err := clearPixivSession(ctx, cdp)
	if err != nil {
		return err
	}
	if cleared > 0 {
		// 只报条数，不涉及任何 Cookie 值。
		slog.Info("已清除登录 profile 旧会话（PHPSESSID）", "count", cleared)
	}
	if _, err := cdp.call(ctx, "Target.createTarget", map[string]any{"url": LoginURL}); err != nil {
		return err
	}

	var targets struct {
		TargetInfos []cdpTargetInfo `json:"targetInfos"`
	}
	if err := cdp.callInto(ctx, "Target.getTargets", map[string]any{}, &targets); err != nil {
		return err
	}
	for _, info := range targets.TargetInfos {
		if info.Type != "page" || info.URL != "about:blank" || info.TargetID == "" {
			continue
		}
		// 失败仅忽略：多留一个空白页不致命。
		_, _ = cdp.call(ctx, "Target.closeTarget", map[string]any{"targetId": info.TargetID})
	}
	return nil
}

// clearPixivSession 通过「同名过期覆盖」删除 pixiv 域 PHPSESSID，保留设备态。
// 返回清理条数。
func clearPixivSession(ctx context.Context, cdp *cdpClient) (int, error) {
	var cookies struct {
		Cookies []sessionCookie `json:"cookies"`
	}
	if err := cdp.callInto(ctx, "Storage.getCookies", map[string]any{}, &cookies); err != nil {
		return 0, err
	}
	keys := pixivSessionCookieKeys(cookies.Cookies)
	for _, key := range keys {
		params := map[string]any{"cookies": []any{map[string]any{
			"name":    key.Name,
			"value":   "",
			"domain":  key.Domain,
			"path":    key.Path,
			"secure":  true,
			"expires": 0,
		}}}
		if _, err := cdp.call(ctx, "Storage.setCookies", params); err != nil {
			return 0, err
		}
	}
	return len(keys), nil
}

// browserLiveness 只暴露主循环需要的存活判断；测试用 fake。
type browserLiveness interface {
	exited() bool
}

// loginLoop 是 CDP 轮询主循环（连接由调用方建立并在 finally 关闭）。
func loginLoop(ctx context.Context, cdp *cdpClient, process browserLiveness, probe sessionProber) (LoginResult, error) {
	deadline := time.Now().Add(loginTimeout)
	for {
		if time.Now().After(deadline) {
			return terminalLogin("timeout", fmt.Sprintf("登录超时（%ds）", int(loginTimeout/time.Second))), nil
		}
		if err := ctx.Err(); err != nil {
			return LoginResult{}, err
		}
		// 浏览器被用户直接关闭 → cancelled。
		if process.exited() {
			return terminalLogin("cancelled", ""), nil
		}

		var targets struct {
			TargetInfos []cdpTargetInfo `json:"targetInfos"`
		}
		if err := cdp.callInto(ctx, "Target.getTargets", map[string]any{}, &targets); err != nil {
			return LoginResult{}, err
		}
		// 还停在 accounts.pixiv.net（登录页 / 验证码）时不发探测请求。
		if !hasPixivMainTarget(targets.TargetInfos) {
			if !sleepCtx(ctx, loginPollInterval) {
				return LoginResult{}, ctx.Err()
			}
			continue
		}

		result, err := probeLoginRound(ctx, cdp, probe)
		if err != nil {
			return LoginResult{}, err
		}
		if result != nil {
			return *result, nil
		}
		if !sleepCtx(ctx, loginPollInterval) {
			return LoginResult{}, ctx.Err()
		}
	}
}

// probeLoginRound 做一轮 Cookie 抓取 + Session 探测；nil 表示继续轮询。
func probeLoginRound(ctx context.Context, cdp *cdpClient, probe sessionProber) (*LoginResult, error) {
	var cookies struct {
		Cookies []sessionCookie `json:"cookies"`
	}
	if err := cdp.callInto(ctx, "Storage.getCookies", map[string]any{}, &cookies); err != nil {
		return nil, err
	}
	pixivCookies := extractPixivCookies(cookies.Cookies)
	phpsessid := pixivCookies["PHPSESSID"]
	if phpsessid == "" {
		return nil, nil
	}
	probed, err := probe(ctx, phpsessid)
	if err != nil {
		var probeErr *pixiv.ProbeError
		if errors.As(err, &probeErr) && probeErr.Kind == pixiv.ProbeCsrf {
			slog.Warn("登录态有效但获取 csrf token 异常，继续轮询", "err", err)
		}
		// Invalid / 其他：登录跳转尚未生效是正常情况，静默进入下一轮。
		return nil, nil
	}
	pixivCookies["x-csrf-token"] = probed.CSRFToken
	return &LoginResult{
		Status:  "success",
		Cookies: pixivCookies,
		User:    probed.User,
		Message: "",
	}, nil
}

// sleepCtx 等待 d，ctx 取消时提前返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
