package pixiv

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// PIXIVSelfURL 是登录态探测的绝对地址。
	PIXIVSelfURL = "https://www.pixiv.net/ajax/user/self?lang=zh"
	// SELFPath 是同一端点的相对路径（browse 层复用）。
	SELFPath = "/ajax/user/self?lang=zh"
	// SessionTTL 是 uid 与主站 csrf 上下文缓存的默认有效期。
	SessionTTL = 30 * time.Minute
)

// UserInfo 是登录用户信息（字段与旧 Python 版一致，全字符串）。
type UserInfo struct {
	UserID     string `json:"user_id"`
	PixivID    string `json:"pixiv_id"`
	Name       string `json:"name"`
	ProfileImg string `json:"profile_img"`
}

// SessionProbe 是登录态探测结果。
type SessionProbe struct {
	CSRFToken  string
	IsLoggedIn bool
	User       *UserInfo
}

// ProbeKind 是登录态探测错误的分类。
type ProbeKind uint8

const (
	// ProbeInvalid：PHPSESSID 无效或已过期（401/403/非 200/无 userData.id）。
	ProbeInvalid ProbeKind = iota + 1
	// ProbeCsrf：登录态有效，但响应异常（非 JSON / 缺 csrf token）。
	ProbeCsrf
)

// ProbeError 是登录探测错误，Error() 即中文文案。
type ProbeError struct {
	Kind ProbeKind
	Msg  string
}

func (e *ProbeError) Error() string { return e.Msg }

// 分类哨兵。
var (
	ErrProbeInvalid = &ProbeError{Kind: ProbeInvalid}
	ErrProbeCsrf    = &ProbeError{Kind: ProbeCsrf}
)

func (e *ProbeError) Is(target error) bool {
	t, ok := target.(*ProbeError)
	return ok && e.Kind == t.Kind
}

// NormalizePHPSESSID 兼容纯值、`PHPSESSID=值` 与完整 Cookie 头三种形态。
func NormalizePHPSESSID(value string) (string, error) {
	text := strings.TrimSpace(value)
	if len(text) > 4096 {
		return "", probeFormatError()
	}
	candidate := text
	if strings.Contains(text, "PHPSESSID=") {
		found, ok := extractCookieValue(text)
		if !ok {
			return "", probeFormatError()
		}
		candidate = found
	}
	if candidate == "" {
		return "", &ProbeError{Kind: ProbeInvalid, Msg: "PHPSESSID 不能为空"}
	}
	if strings.ContainsAny(candidate, "\r\n;\x00") {
		return "", probeFormatError()
	}
	return candidate, nil
}

func probeFormatError() error {
	return &ProbeError{Kind: ProbeInvalid, Msg: "PHPSESSID 格式不正确"}
}

func extractCookieValue(text string) (string, bool) {
	for _, pair := range strings.Split(text, ";") {
		pair = strings.TrimSpace(pair)
		name, value, ok := strings.Cut(pair, "=")
		if ok && strings.TrimSpace(name) == "PHPSESSID" {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

func valueToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return formatJSONNumber(x)
	default:
		return ""
	}
}

// ParseSelfResponse 把 /ajax/user/self 的扁平响应分类为 SessionProbe。
func ParseSelfResponse(status int, body any) (*SessionProbe, error) {
	return parseSelfResponse(status, body, true)
}

// parseSelfResponse 区分「响应体不是合法 JSON」（parsed=false → Csrf）与
// 「合法 JSON 但缺 userData.id」（→ Invalid）。
func parseSelfResponse(status int, body any, parsed bool) (*SessionProbe, error) {
	if status == 401 || status == 403 {
		return nil, &ProbeError{Kind: ProbeInvalid, Msg: "PHPSESSID 无效或已过期"}
	}
	if status != 200 {
		return nil, &ProbeError{Kind: ProbeInvalid, Msg: "Pixiv 登录态校验失败：HTTP " + strconv.Itoa(status)}
	}
	if !parsed {
		return nil, &ProbeError{Kind: ProbeCsrf, Msg: "Pixiv 登录态响应不是有效 JSON"}
	}
	obj, _ := body.(map[string]any)
	userData, ok := obj["userData"]
	userObj, isObj := userData.(map[string]any)
	if !ok || !isObj {
		return nil, &ProbeError{Kind: ProbeInvalid, Msg: "PHPSESSID 无效或已过期"}
	}
	// 匿名 self 同样返回 200 + token，只有 userData.id 能证明登录态有效。
	rawID, hasID := userObj["id"]
	if !hasID || !jsonTruthy(rawID) {
		return nil, &ProbeError{Kind: ProbeInvalid, Msg: "PHPSESSID 无效或已过期"}
	}
	token, ok := obj["token"].(string)
	if !ok || token == "" {
		return nil, &ProbeError{Kind: ProbeCsrf, Msg: "登录态有效，但 Pixiv 响应缺少 csrf token"}
	}
	profileImg := ""
	if s, ok := userObj["profileImg"].(string); ok && s != "" {
		profileImg = s
	} else if s, ok := userObj["profileImgBig"].(string); ok && s != "" {
		profileImg = s
	}
	return &SessionProbe{
		CSRFToken:  token,
		IsLoggedIn: true,
		User: &UserInfo{
			UserID:     valueToString(rawID),
			PixivID:    valueToString(userObj["pixivId"]),
			Name:       asStrOr(userObj["name"], ""),
			ProfileImg: profileImg,
		},
	}, nil
}

// FetchSessionProbe 用 /ajax/user/self 一次完成 Session、token 与用户信息校验。
// 探测请求走同一指纹客户端（裸 UA 是强风控信号）。
func FetchSessionProbe(ctx context.Context, phpsessid string) (*SessionProbe, error) {
	sid, err := NormalizePHPSESSID(phpsessid)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(map[string]string{"PHPSESSID": sid})
	if err != nil {
		return nil, &ProbeError{Kind: ProbeInvalid, Msg: "创建 HTTP 客户端失败: " + err.Error()}
	}
	status, body, parsed, err := client.GetJSONProbe(ctx, SELFPath)
	if err != nil {
		var pe *PixivError
		if isPixivError(err, &pe) && pe.Kind == KindNetwork {
			return nil, &ProbeError{Kind: ProbeInvalid, Msg: "Pixiv 登录态校验失败：" + err.Error()}
		}
		return nil, &ProbeError{Kind: ProbeInvalid, Msg: err.Error()}
	}
	return parseSelfResponse(status, body, parsed)
}

func isPixivError(err error, target **PixivError) bool {
	return errors.As(err, target)
}

// ----------------------------------------------------------------------
// 主站 __NEXT_DATA__ 解析（csrf token 与关注人机验证配置）
// ----------------------------------------------------------------------

// ParseNextDataPreloadedState 从主站 HTML 解析
// props.pageProps.serverSerializedPreloadedState。该字段实测是 JSON 字符串
// （需二次解析），也兼容直接下发对象的历史形态。
func ParseNextDataPreloadedState(html string) (any, bool) {
	const marker = `id="__NEXT_DATA__"`
	idx := strings.Index(html, marker)
	if idx < 0 {
		return nil, false
	}
	after := html[idx+len(marker):]
	gt := strings.IndexByte(after, '>')
	if gt < 0 {
		return nil, false
	}
	script := after[gt+1:]
	end := strings.Index(script, "</script>")
	if end < 0 {
		return nil, false
	}
	script = strings.TrimSpace(script[:end])
	root, err := decodeJSON([]byte(script))
	if err != nil {
		return nil, false
	}
	raw, ok := pathValue(root, "props", "pageProps", "serverSerializedPreloadedState")
	if !ok {
		return nil, false
	}
	if s, isString := raw.(string); isString {
		state, err := decodeJSON([]byte(s))
		if err != nil {
			return nil, false
		}
		return state, true
	}
	return raw, true
}

// ParseNextDataToken 从主站 HTML 解析会话 csrf token。
func ParseNextDataToken(html string) (string, bool) {
	state, ok := ParseNextDataPreloadedState(html)
	if !ok {
		return "", false
	}
	raw, ok := pathValue(state, "api", "token")
	if !ok {
		return "", false
	}
	token, ok := raw.(string)
	if !ok || token == "" {
		return "", false
	}
	return token, true
}

// RecaptchaPageConfig 是关注人机验证配置（ADR 0055）。
type RecaptchaPageConfig struct {
	SiteKey string
	// FollowRequiresToken 对应 test.ab.recaptcha_follow_user；nil 表示页面未下发。
	FollowRequiresToken *bool
}

// Mintable 表示具备铸造条件（site key 已解析）。
func (c RecaptchaPageConfig) Mintable() bool { return c.SiteKey != "" }

// ParseRecaptchaPageConfig 从主站 HTML 解析关注人机验证配置。
func ParseRecaptchaPageConfig(html string) RecaptchaPageConfig {
	state, ok := ParseNextDataPreloadedState(html)
	if !ok {
		return RecaptchaPageConfig{}
	}
	var config RecaptchaPageConfig
	if raw, ok := pathValue(state, "misc", "grecaptcha", "recaptchaEnterpriseScoreSiteKey"); ok {
		if s, ok := raw.(string); ok && s != "" {
			config.SiteKey = s
		}
	}
	if raw, ok := pathValue(state, "test", "ab", "recaptcha_follow_user"); ok {
		if b, ok := raw.(bool); ok {
			config.FollowRequiresToken = &b
		}
	}
	return config
}

// WebSessionContext 是主站首页一次抓取得到的会话上下文。
type WebSessionContext struct {
	CSRFToken string
	Recaptcha RecaptchaPageConfig
}

// FetchWebSessionContext GET 主站首页并解析 __NEXT_DATA__；token 值不得入日志。
func FetchWebSessionContext(ctx context.Context, client *Client) (WebSessionContext, error) {
	rawURL := client.BaseURL()
	html, err := runGated(ctx, client, MaxRetries, func(ctx context.Context) (string, error) {
		resp, err := client.sendAjax(ctx, rawURL)
		if err != nil {
			return "", err
		}
		data, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return "", networkErr(readErr, rawURL)
		}
		return string(data), nil
	})
	if err != nil {
		return WebSessionContext{}, err
	}
	token, ok := ParseNextDataToken(html)
	if !ok {
		return WebSessionContext{}, &PixivError{Kind: KindClient, Detail: "无法获取会话令牌，请重新登录"}
	}
	slog.Debug("已抓取主站 __NEXT_DATA__", "bytes", len(html))
	return WebSessionContext{CSRFToken: token, Recaptcha: ParseRecaptchaPageConfig(html)}, nil
}

// ----------------------------------------------------------------------
// 会话身份缓存（当前 uid + 主站 csrf 上下文，30 分钟 TTL）
// ----------------------------------------------------------------------

// SessionCache 缓存「当前登录身份」的 uid 与主站会话上下文。登录 / 切号 /
// 登出后必须调用 Invalidate，否则收藏/标签会按旧账号取数。
type SessionCache struct {
	mu  sync.Mutex
	ttl time.Duration
	uid *sessionEntry[int64]
	web *sessionEntry[WebSessionContext]
}

// 同一来源和登录态只共享一个在途探测。摘要只留在内存，不记录或持久化。
type sessionEntry[T any] struct {
	origin  string
	key     [sha256.Size]byte
	ready   chan struct{}
	cancel  context.CancelFunc
	waiters int
	until   time.Time
	value   T
	err     error
}

func NewSessionCache(ttl time.Duration) *SessionCache {
	return &SessionCache{ttl: ttl}
}

func sessionRead[T any](ctx context.Context, s *SessionCache, c *Client, slot **sessionEntry[T], fetch func(context.Context, *Client) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if s.ttl <= 0 {
		return fetch(ctx, c)
	}
	key := sha256.Sum256([]byte(c.cookieHeader))
	s.mu.Lock()
	entry := *slot
	if entry == nil || entry.origin != c.baseURL || entry.key != key || (!entry.until.IsZero() && !time.Now().Before(entry.until)) {
		// 每位调用者独立等待，最后一位取消时才中断底层请求。
		request, cancel := context.WithCancel(context.WithoutCancel(ctx))
		entry = &sessionEntry[T]{origin: c.baseURL, key: key, ready: make(chan struct{}), cancel: cancel}
		*slot = entry
		go func() {
			defer cancel()
			value, err := fetch(request, c)
			s.mu.Lock()
			defer s.mu.Unlock()
			// 只完成自己持有的条目。失效后即使旧请求更晚返回，也不能覆盖新条目。
			entry.value, entry.err = value, err
			entry.until = time.Now().Add(s.ttl)
			entry.cancel = nil
			if err != nil && *slot == entry {
				*slot = nil
			}
			close(entry.ready)
		}()
	} else if entry.cancel == nil {
		s.mu.Unlock()
		return entry.value, nil
	}
	entry.waiters++
	s.mu.Unlock()
	select {
	case <-entry.ready:
		return entry.value, entry.err
	case <-ctx.Done():
		s.mu.Lock()
		entry.waiters--
		if entry.waiters == 0 && entry.cancel != nil {
			if *slot == entry {
				*slot = nil
			}
			entry.cancel()
		}
		s.mu.Unlock()
		return zero, ctx.Err()
	}
}

// SelfUID 返回当前登录用户 uid，缓存未命中时探测 /ajax/user/self。
func (s *SessionCache) SelfUID(ctx context.Context, client *Client) (int64, error) {
	return sessionRead(ctx, s, client, &s.uid, fetchSelfUID)
}

func fetchSelfUID(ctx context.Context, client *Client) (int64, error) {
	body, err := client.GetJSON(ctx, SELFPath)
	if err != nil {
		return 0, err
	}
	probe, err := ParseSelfResponse(200, body)
	if err != nil {
		var pe *ProbeError
		if errors.As(err, &pe) && pe.Kind == ProbeInvalid {
			return 0, ErrAuth
		}
		return 0, &PixivError{Kind: KindClient, Detail: err.Error()}
	}
	if probe.User == nil {
		return 0, ErrAuth
	}
	uid, err := strconv.ParseInt(probe.User.UserID, 10, 64)
	if err != nil {
		return 0, &PixivError{Kind: KindClient, Detail: "自 uid 解析失败"}
	}
	return uid, nil
}

// WebContext 返回主站会话上下文的独立快照。
func (s *SessionCache) WebContext(ctx context.Context, client *Client) (WebSessionContext, error) {
	web, err := sessionRead(ctx, s, client, &s.web, FetchWebSessionContext)
	if flag := web.Recaptcha.FollowRequiresToken; flag != nil {
		web.Recaptcha.FollowRequiresToken = new(*flag)
	}
	return web, err
}

// Invalidate 让下次查询独立探测。已经在等待的调用者仍可收到对应会话的响应。
func (s *SessionCache) Invalidate() {
	s.mu.Lock()
	s.uid = nil
	s.web = nil
	s.mu.Unlock()
}
