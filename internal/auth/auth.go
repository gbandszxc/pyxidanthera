// Package auth 承载登录 / 认证子系统：真实浏览器 CDP 登录、内嵌 webview
// 回退登录、reCAPTCHA token 铸造桥，以及 auth_status / auth_login* /
// auth_logout / auth_accounts_list / auth_account_switch 的领域逻辑。
//
// 安全边界：Cookie / PHPSESSID / reCAPTCHA token 只允许进系统凭据存储或随
// session 内存，绝不写入日志、错误文案、panic 信息或返回载荷。CDP 只连
// 127.0.0.1 的随机端口，拿到 Cookie 后立即 Browser.close。
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

// errUnassembled 是依赖未注入时的统一返回（MyGo 绑定层会转成中文 CallError）。
var errUnassembled = errors.New("Pyxidanthera：认证服务尚未装配")

// 启动期登录态验证的整体超时，对齐 Rust `AUTH_STATUS_TIMEOUT_SEC`（2s）。
var authStatusTimeout = 2 * time.Second

// 头像下载超时（秒）；登录态验证本身 2s 内完成，头像慢些无碍 UI。
var avatarDownloadTimeout = 5 * time.Second

// CacheInvalidator 是登录身份变化后必须清空的会话缓存（生产为 *pixiv.SessionCache）。
type CacheInvalidator interface {
	Invalidate()
}

// TaskLister 是读取任务列表的最小依赖（生产为 *store.DB），用于登出 / 切号
// 响应里的非终态任务提示。
type TaskLister interface {
	ListTasks(ctx context.Context, category string) ([]store.TaskRow, error)
}

// statusProber 是可注入的登录态探测：返回 userData 原始对象与用于头像下载的
// 客户端；error 由调用方按 PixivError.KindAuth 分类。
type statusProber func(ctx context.Context, cookies map[string]string) (any, *pixiv.Client, error)

// Service 是认证领域的领域服务；绑定层（internal/api）只做 DTO 转发。
type Service struct {
	paths    paths.Paths
	cookies  *creds.CookieStore
	accounts *creds.AccountManager
	cache    CacheInvalidator
	tasks    TaskLister

	findBrowser  func() (string, bool)
	browserLogin func(ctx context.Context, browserPath, profileDir string) LoginResult
	opener       windowOpener
	probe        sessionProber
	statusProbe  statusProber

	loginMu sync.Mutex
	mintMu  sync.Mutex
}

// Option 配置认证服务的依赖；集成单元在 main.go 装配时注入。
type Option func(*Service)

// WithPaths 注入应用数据 / 配置目录。
func WithPaths(p paths.Paths) Option { return func(s *Service) { s.paths = p } }

// WithCookies 注入 default 条目（当前激活账号的镜像）。
func WithCookies(store *creds.CookieStore) Option { return func(s *Service) { s.cookies = store } }

// WithAccounts 注入多账号索引与每账号凭据条目管理器。
func WithAccounts(manager *creds.AccountManager) Option {
	return func(s *Service) { s.accounts = manager }
}

// WithSessionCache 注入登录身份变化后需要失效的会话缓存。
func WithSessionCache(cache CacheInvalidator) Option { return func(s *Service) { s.cache = cache } }

// WithTaskLister 注入任务列表读取器（仅用于登出 / 切号的 warning）。
func WithTaskLister(lister TaskLister) Option { return func(s *Service) { s.tasks = lister } }

// New 创建认证服务；无参构造合法，方法在依赖未注入时返回「尚未装配」。
func New(opts ...Option) *Service {
	s := &Service{
		findBrowser: findLoginBrowser,
		opener:      mygoWindowOpener{},
		probe:       pixiv.FetchSessionProbe,
		statusProbe: defaultStatusProber,
	}
	for _, opt := range opts {
		opt(s)
	}
	s.browserLogin = func(ctx context.Context, browserPath, profileDir string) LoginResult {
		return openBrowserLogin(ctx, browserPath, profileDir, s.probe)
	}
	return s
}

func (s *Service) assembled() bool {
	return s != nil &&
		s.cookies != nil && s.accounts != nil && s.cache != nil &&
		s.paths.DataDir != "" && s.paths.ConfigDir != ""
}

// defaultStatusProber 用当前 Cookie 建指纹客户端并请求 /ajax/user/self。
func defaultStatusProber(ctx context.Context, cookies map[string]string) (any, *pixiv.Client, error) {
	client, err := pixiv.NewClient(cookies)
	if err != nil {
		return nil, nil, err
	}
	userData, _, err := pixiv.NewAPI(client).GetUserSelf(ctx)
	return userData, client, err
}

// Status 查询当前登录态（等价旧 GET /api/auth/status）。
//
// 校验整体 2s 超时；401/403 清本地 Cookie、移除失效账号并使会话缓存失效；
// 其他失败保留 Cookie 仅记日志，UI 显示未登录。
func (s *Service) Status(ctx context.Context) (contract.AuthStatusResponse, error) {
	if !s.assembled() {
		return contract.AuthStatusResponse{}, errUnassembled
	}
	cookies, err := s.cookies.Load()
	if err != nil {
		slog.Warn("读取登录态失败", "err", err)
		return contract.AuthStatusResponse{}, nil
	}
	if len(cookies) == 0 {
		return contract.AuthStatusResponse{}, nil
	}

	attemptCtx, cancel := context.WithTimeout(ctx, authStatusTimeout)
	defer cancel()
	type attempt struct {
		userData any
		client   *pixiv.Client
		err      error
	}
	channel := make(chan attempt, 1)
	go func() {
		userData, client, err := s.statusProbe(attemptCtx, cookies)
		channel <- attempt{userData: userData, client: client, err: err}
	}()

	// 结果已就绪时优先采用，避免与到期的 attemptCtx 随机竞争。
	select {
	case result := <-channel:
		return s.applyStatusAttempt(ctx, result.userData, result.client, result.err, cookies)
	default:
	}
	select {
	case result := <-channel:
		return s.applyStatusAttempt(ctx, result.userData, result.client, result.err, cookies)
	case <-ctx.Done():
		return contract.AuthStatusResponse{}, ctx.Err()
	case <-attemptCtx.Done():
		if ctx.Err() != nil {
			return contract.AuthStatusResponse{}, ctx.Err()
		}
		slog.Warn("登录态验证超时（2s），按未登录处理（保留 cookie）")
		return contract.AuthStatusResponse{}, nil
	}
}

func (s *Service) applyStatusAttempt(ctx context.Context, userData any, client *pixiv.Client, probeErr error, cookies map[string]string) (contract.AuthStatusResponse, error) {
	if probeErr != nil {
		var pixivErr *pixiv.PixivError
		if errors.As(probeErr, &pixivErr) && pixivErr.Kind == pixiv.KindAuth {
			// 登录态确定失效：清 default 镜像并从账号列表移除该账号（含其条目）。
			active := s.accounts.Active()
			if err := s.cookies.Clear(); err != nil {
				slog.Warn("清除失效登录态失败", "err", err)
			}
			if active != "" {
				if err := s.accounts.Remove(active); err != nil {
					slog.Warn("移除失效账号失败", "err", err)
				}
			}
			s.cache.Invalidate()
			return contract.AuthStatusResponse{}, nil
		}
		slog.Warn("登录态验证失败（保留 cookie）", "err", probeErr)
		return contract.AuthStatusResponse{}, nil
	}

	body := authStatusBody(userData)
	avatarFile := ""
	if body.IsLoggedIn && body.ProfileImg != nil && *body.ProfileImg != "" && client != nil {
		if file, ok := s.ensureAvatarFile(ctx, client, *body.ProfileImg); ok {
			avatarFile = file
			url := avatarSchemeURL(runtime.GOOS, file)
			body.AvatarURL = &url
			slog.Info("头像缓存命中", "url", url)
		}
	}
	// 多账号：校验成功即登记 / 刷新当前账号（旧单账号数据由此补建账号条目）。
	if body.IsLoggedIn {
		s.enrollAccount(userFromStatus(body), cookies, avatarFile, false)
	}
	return body, nil
}

// Login 打开真实浏览器或内嵌 webview 完成登录，成功后立即保存凭据并失效缓存。
func (s *Service) Login(ctx context.Context) (contract.AuthLoginResponse, error) {
	if !s.assembled() {
		return contract.AuthLoginResponse{}, errUnassembled
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()

	var result LoginResult
	if forceWebviewLogin(os.Getenv) {
		slog.Info("PIXIV_TOOL_FORCE_WEBVIEW_LOGIN=1，强制使用内嵌 webview 登录")
		result = s.webviewLogin(ctx)
	} else if browserPath, ok := s.findBrowser(); ok {
		result = s.browserLogin(ctx, browserPath, s.paths.LoginBrowserProfileDir())
	} else {
		slog.Info("未找到可用浏览器，回退内嵌 webview 登录")
		result = s.webviewLogin(ctx)
	}

	if result.Status != "success" {
		// cancelled → 「登录取消」；timeout / error 透传流程文案。
		message := result.Message
		if message == "" {
			message = "登录取消"
		}
		return contract.AuthLoginResponse{Status: result.Status, Message: message}, nil
	}
	if len(result.Cookies) == 0 {
		slog.Warn("登录返回 success 但缺少 cookie")
		return contract.AuthLoginResponse{Status: "error", Message: "登录取消"}, nil
	}
	if err := s.cookies.Save(result.Cookies); err != nil {
		return contract.AuthLoginResponse{}, err
	}
	user := contractUser(result.User)
	// 多账号：新登录账号登记并激活（头像缓存由随后前端的 auth_status 补）。
	s.enrollAccount(user, result.Cookies, "", true)
	s.cache.Invalidate()
	return contract.AuthLoginResponse{Status: "success", Message: "登录成功", User: &user}, nil
}

// LoginManual 用 PHPSESSID 手工登录：规范化 → 探测验证 → 保存 → 登记账号 → 失效缓存。
// 无效 / 过期返回中文错误（线上 reject 路径）。
func (s *Service) LoginManual(ctx context.Context, phpsessid string) (contract.AuthLoginManualResponse, error) {
	if !s.assembled() {
		return contract.AuthLoginManualResponse{}, errUnassembled
	}
	php, err := pixiv.NormalizePHPSESSID(phpsessid)
	if err != nil {
		return contract.AuthLoginManualResponse{}, err
	}
	probed, err := s.probe(ctx, php)
	if err != nil {
		return contract.AuthLoginManualResponse{}, err
	}
	cookies := map[string]string{
		"PHPSESSID":    php,
		"x-csrf-token": probed.CSRFToken,
	}
	if err := s.cookies.Save(cookies); err != nil {
		return contract.AuthLoginManualResponse{}, err
	}
	user := contractUser(probed.User)
	s.enrollAccount(user, cookies, "", true)
	s.cache.Invalidate()
	return contract.AuthLoginManualResponse{Status: "success", Message: "Cookie 已保存", User: user}, nil
}

// Logout 退出当前账号：清 default 镜像 + 移除该账号；有剩余账号时自动激活首个。
// 回退任一步失败只记日志按纯登出返回（此时后端真实状态就是未登录）。
func (s *Service) Logout(ctx context.Context) (contract.AuthLogoutResponse, error) {
	if !s.assembled() {
		return contract.AuthLogoutResponse{}, errUnassembled
	}
	active := s.accounts.Active()
	accounts := s.accounts.List()
	fallback := fallbackAccountID(accounts, active)
	// 清除失败不影响响应（条目不存在视为已清空；其余失败仅记日志）。
	if err := s.cookies.Clear(); err != nil {
		slog.Warn("清除登录态失败", "err", err)
	}
	if active != "" {
		if err := s.accounts.Remove(active); err != nil {
			slog.Warn("移除已退出账号失败", "err", err)
		}
	}

	fallbackApplied := false
	if fallback != "" {
		cookies, err := s.accounts.LoadCookies(fallback)
		switch {
		case err != nil:
			// 可能是暂时性不可读（坏 JSON / keyring 故障），保留条目供后续重试。
			slog.Warn("读取回退账号凭据失败，按纯登出处理", "err", err)
		case cookies == nil || cookies["PHPSESSID"] == "":
			// 凭据从未存过或缺 PHPSESSID：条目确定无法切换，移出列表。
			slog.Warn("回退账号凭据缺失，已从列表移除", "account", fallback)
			if err := s.accounts.Remove(fallback); err != nil {
				slog.Warn("移除缺失凭据的回退账号失败", "err", err)
			}
		default:
			if err := s.cookies.Save(cookies); err != nil {
				slog.Warn("回退账号写入 default 失败，按纯登出处理", "err", err)
			} else if err := s.accounts.SetActive(fallback); err != nil {
				slog.Warn("回退账号激活失败，按纯登出处理", "err", err)
			} else {
				fallbackApplied = true
			}
		}
	}
	// 登录身份已变（无论是否回退成功），会话缓存一并失效。
	s.cache.Invalidate()

	body := contract.AuthLogoutResponse{Status: "success", FallbackApplied: fallbackApplied}
	body.Warning = s.runningTaskWarning(ctx)
	return body, nil
}

// AccountsList 返回已保存账号列表（含当前激活标记与本地头像协议 URL）。
func (s *Service) AccountsList(ctx context.Context) (contract.AuthAccountsResponse, error) {
	if !s.assembled() {
		return contract.AuthAccountsResponse{}, errUnassembled
	}
	var active *string
	if current := s.accounts.Active(); current != "" {
		active = &current
	}
	accounts := s.accounts.List()
	out := make([]contract.AuthAccount, 0, len(accounts))
	for _, account := range accounts {
		item := contract.AuthAccount{
			UserID:     account.UserID,
			PixivID:    account.PixivID,
			Name:       account.Name,
			ProfileImg: account.ProfileImg,
			AvatarFile: account.AvatarFile,
			SavedAt:    account.SavedAt,
		}
		if account.AvatarFile != "" {
			url := avatarSchemeURL(runtime.GOOS, account.AvatarFile)
			item.AvatarURL = &url
		}
		out = append(out, item)
	}
	return contract.AuthAccountsResponse{Active: active, Accounts: out}, nil
}

// AccountSwitch 切换当前账号：目标凭据写入 default → 激活索引 → 失效会话缓存。
func (s *Service) AccountSwitch(ctx context.Context, userID string) (contract.AuthSwitchResponse, error) {
	if !s.assembled() {
		return contract.AuthSwitchResponse{}, errUnassembled
	}
	registered := false
	for _, account := range s.accounts.List() {
		if account.UserID == userID {
			registered = true
			break
		}
	}
	if !registered {
		return contract.AuthSwitchResponse{}, errors.New("账号未登记，无法切换登录态")
	}

	target, err := s.accounts.LoadCookies(userID)
	if err != nil {
		return contract.AuthSwitchResponse{}, err
	}
	if target == nil || target["PHPSESSID"] == "" {
		return contract.AuthSwitchResponse{}, errors.New("该账号的登录态不存在或已失效，请重新登录")
	}
	if err := s.cookies.Save(target); err != nil {
		return contract.AuthSwitchResponse{}, err
	}
	if err := s.accounts.SetActive(userID); err != nil {
		return contract.AuthSwitchResponse{}, err
	}
	s.cache.Invalidate()
	slog.Info("已切换当前账号")

	body := contract.AuthSwitchResponse{Status: "success"}
	body.Warning = s.runningTaskWarning(ctx)
	return body, nil
}

// MintFollowToken 铸造关注用 reCAPTCHA score token（ADR 0055）。
// siteKey 来自登录态主页 __NEXT_DATA__；缺失即无法铸造。错误文案可交给
// 关注命令映射为人机验证引导文案。
func (s *Service) MintFollowToken(ctx context.Context, siteKey string) (string, error) {
	return mintFollowToken(ctx, s, siteKey)
}

// webviewLogin 走内嵌 webview 回退路径（无 Chromium / 强制钩子）。
func (s *Service) webviewLogin(ctx context.Context) LoginResult {
	return openWebviewLogin(ctx, s.opener, s.probe)
}

func contractUser(user *pixiv.UserInfo) contract.AuthUser {
	if user == nil {
		return contract.AuthUser{}
	}
	return contract.AuthUser{
		UserID:     user.UserID,
		PixivID:    user.PixivID,
		Name:       user.Name,
		ProfileImg: user.ProfileImg,
	}
}

func userFromStatus(body contract.AuthStatusResponse) contract.AuthUser {
	value := func(ptr *string) string {
		if ptr == nil {
			return ""
		}
		return *ptr
	}
	return contract.AuthUser{
		UserID:     value(body.UserID),
		PixivID:    value(body.PixivID),
		Name:       value(body.Name),
		ProfileImg: value(body.ProfileImg),
	}
}

// authStatusBody 是 /ajax/user/self 的 userData → auth_status 响应体（纯函数）。
// userData 空 → 未登录；profileImg 空则兜底 profileImgBig（对齐 Python 字段语义）。
func authStatusBody(userData any) contract.AuthStatusResponse {
	fields, ok := userData.(map[string]any)
	if !ok || len(fields) == 0 {
		slog.Warn("登录态验证响应缺少 userData")
		return contract.AuthStatusResponse{}
	}
	profileImg, _ := fields["profileImg"].(string)
	if profileImg == "" {
		profileImg, _ = fields["profileImgBig"].(string)
	}
	userID := jsonValueToString(fields["id"])
	pixivID, _ := fields["pixivId"].(string)
	name, _ := fields["name"].(string)
	return contract.AuthStatusResponse{
		IsLoggedIn: true,
		UserID:     &userID,
		PixivID:    &pixivID,
		Name:       &name,
		ProfileImg: &profileImg,
	}
}

// jsonValueToString 复刻 Rust value_to_string：字符串原样、数字转文本、其余空串。
func jsonValueToString(value any) string {
	switch x := value.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return ""
	}
}

// enrollAccount 登记账号进多账号管理（凭据归档到 u-<user_id> + 索引 upsert + 激活）。
// 失败只记日志不向调用方传播：default 镜像已写成功，索引可由后续校验补建档。
func (s *Service) enrollAccount(user contract.AuthUser, cookies map[string]string, avatarFile string, persistCredentials bool) {
	if user.UserID == "" {
		slog.Warn("登录响应缺少用户信息，跳过多账号登记")
		return
	}
	info := creds.AccountInfo{
		UserID:     user.UserID,
		PixivID:    user.PixivID,
		Name:       user.Name,
		ProfileImg: user.ProfileImg,
		AvatarFile: avatarFile,
		SavedAt:    time.Now().Unix(),
	}
	known := false
	for _, account := range s.accounts.List() {
		if account.UserID == user.UserID {
			known = true
			break
		}
	}
	var err error
	if shouldPersistCredentials(persistCredentials, known) {
		err = s.accounts.Enroll(info, cookies)
	} else {
		err = s.accounts.Upsert(info)
	}
	if err != nil {
		slog.Warn("登记账号失败", "err", err)
	}
}

// shouldPersistCredentials：显式登录总写账号条目；auth_status 只刷新元信息，
// 但旧单账号数据首次校验时（未登记过）需补建条目完成迁移。
func shouldPersistCredentials(explicitLogin, knownAccount bool) bool {
	return explicitLogin || !knownAccount
}

// fallbackAccountID 返回列表中第一个不是 removed 的账号；无剩余返回空串。
func fallbackAccountID(accounts []creds.AccountInfo, removed string) string {
	for _, account := range accounts {
		if account.UserID != removed {
			return account.UserID
		}
	}
	return ""
}

// runningTaskWarning 在存在非终态抓取任务时返回提示文案；查询失败视为无提示。
func (s *Service) runningTaskWarning(ctx context.Context) *string {
	if s.tasks == nil {
		return nil
	}
	rows, err := s.tasks.ListTasks(ctx, "")
	if err != nil {
		return nil
	}
	running := 0
	for _, row := range rows {
		if !store.IsTerminalTaskStatus(row.Status) {
			running++
		}
	}
	if running == 0 {
		return nil
	}
	message := fmt.Sprintf("有 %d 个进行中的抓取任务仍按其创建时的账号执行", running)
	return &message
}

// forceWebviewLogin 是测试钩子：PIXIV_TOOL_FORCE_WEBVIEW_LOGIN=1 时跳过浏览器探测。
func forceWebviewLogin(getenv func(string) string) bool {
	return getenv("PIXIV_TOOL_FORCE_WEBVIEW_LOGIN") == "1"
}
