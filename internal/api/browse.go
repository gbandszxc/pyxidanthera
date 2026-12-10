package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	authdom "github.com/gbandszxc/Pyxidanthera/internal/auth"
	"github.com/gbandszxc/Pyxidanthera/internal/browse"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
	"github.com/gbandszxc/Pyxidanthera/internal/ugoira"
)

// errBrowseUnassembled 是依赖未注入时的统一返回；集成单元注入 Cookie 读取器、
// 会话缓存与动图帧管线后不再出现。
var errBrowseUnassembled = errors.New("Pyxidanthera：浏览服务尚未装配")

// BrowseTokenMinter 铸造关注用 reCAPTCHA score token（生产为 *auth.Service）。
// 抽象成接口是为了让关注编排可以在没有 WebView 的测试里离线验证。
type BrowseTokenMinter interface {
	// MintFollowToken 铸造一枚 token；siteKey 为空表示页面未下发 site key，
	// 此时必然失败（调用方按 Rust 语义统一回退为人机验证引导文案）。
	MintFollowToken(ctx context.Context, siteKey string) (string, error)
}

// BrowseDomainAPI 是绑定层用到的领域 API 子集；生产为 *browse.API，测试可替换。
// 参数顺序与 internal/browse 完全一致，绑定层只做校验与登录守卫，不改写语义。
type BrowseDomainAPI interface {
	HomeFeed(ctx context.Context) (json.RawMessage, error)
	Channel(ctx context.Context, kind string, mode *string) (json.RawMessage, error)
	Watchlist(ctx context.Context, kind string) (json.RawMessage, error)
	Discover(ctx context.Context) (json.RawMessage, error)
	FollowLatest(ctx context.Context, kind, mode string, page int64) (json.RawMessage, error)
	Search(ctx context.Context, kind, word string, order, mode, sMode, searchType *string, page int64, usersIRI *string) (json.RawMessage, error)
	UserSearch(ctx context.Context, word string, sMode *string, creatorOnly bool, page int64) (json.RawMessage, error)
	WorkCounts(ctx context.Context, kind string, ids []int64) (json.RawMessage, error)
	Ranking(ctx context.Context, kind, mode string, page int64, date *string) (json.RawMessage, error)
	WorkDetailIllust(ctx context.Context, id int64) (json.RawMessage, error)
	WorkDetailNovel(ctx context.Context, id int64) (json.RawMessage, error)
	Related(ctx context.Context, kind string, id int64, limit *int64) (json.RawMessage, error)
	UserProfile(ctx context.Context, id int64) (json.RawMessage, error)
	FollowRecaptchaConfig(ctx context.Context) (pixiv.RecaptchaPageConfig, error)
	SetUserFollow(ctx context.Context, id int64, followed bool, restrict int64, recaptchaToken *string) (json.RawMessage, error)
	UserWorks(ctx context.Context, id int64, kind string, page int64, order *string) (json.RawMessage, error)
	NovelSeries(ctx context.Context, id int64, lastOrder *int64) (json.RawMessage, error)
	IllustSeries(ctx context.Context, id int64, page int64) (json.RawMessage, error)
	WorkComments(ctx context.Context, kind string, id, offset int64) (json.RawMessage, error)
	CommentReplies(ctx context.Context, kind, commentID string, page int64) (json.RawMessage, error)
	PostComment(ctx context.Context, kind string, id, authorID int64, comment string, parentID *string) (json.RawMessage, error)
	PostStampComment(ctx context.Context, kind string, id, authorID int64, stampID string, parentID *string) (json.RawMessage, error)
	BookmarkList(ctx context.Context, kind, rest string, tag *string, offset int64, limit *int64, userID *int64) (json.RawMessage, error)
	BookmarkTags(ctx context.Context, kind string) (json.RawMessage, error)
	BookmarkAdd(ctx context.Context, kind string, id, restrict int64, tags []string) (json.RawMessage, error)
	BookmarkRemove(ctx context.Context, kind string, id int64, bookmarkID string) (json.RawMessage, error)
}

// 编译期保证领域实现与铸造器签名未漂移。
var (
	_ BrowseDomainAPI   = (*browse.API)(nil)
	_ BrowseTokenMinter = (*authdom.Service)(nil)
)

// BrowseOption 配置浏览服务的可选依赖（pixiv 客户端、cookie 存储、设置等）。
type BrowseOption func(*Browse)

// WithBrowseCookies 注入登录态读取器（creds.CookieStore）。
func WithBrowseCookies(loader CookieLoader) BrowseOption {
	return func(s *Browse) { s.cookies = loader }
}

// WithBrowseSession 注入会话身份缓存（当前 uid + 主站 csrf 上下文，30 分钟
// TTL）。必须与认证服务共享同一实例：登录 / 切号 / 登出后由认证服务清空，
// 否则收藏列表与写操作会沿用到旧账号的 uid / token 直到 TTL 过期。
func WithBrowseSession(session *pixiv.SessionCache) BrowseOption {
	return func(s *Browse) {
		if session != nil {
			s.session = session
		}
	}
}

// WithBrowseUgoira 注入动图帧管线（缓存根通常为 `<data>/cache/img`）。
func WithBrowseUgoira(pipeline *ugoira.Ugoira) BrowseOption {
	return func(s *Browse) {
		if pipeline != nil {
			s.ugoira = pipeline
		}
	}
}

// WithBrowseDB 注入 SQLite 数据库；第一页搜索成功后据此记录浏览搜索历史。
func WithBrowseDB(db *store.DB) BrowseOption {
	return func(s *Browse) { s.db = db }
}

// WithBrowseTokenMinter 注入关注用 reCAPTCHA token 铸造器（生产为 *auth.Service）。
func WithBrowseTokenMinter(minter BrowseTokenMinter) BrowseOption {
	return func(s *Browse) { s.minter = minter }
}

// WithBrowseAPI 注入固定的领域 API（测试或复用单个实例的特殊装配）。即使注入，
// 每个方法仍先做登录守卫；生产装配通常不注入——服务按当前 Cookie 每次构造
// 客户端，避免切换账号后沿用携带旧 Cookie 的客户端（与 Rust 命令层一致）。
func WithBrowseAPI(domainAPI BrowseDomainAPI) BrowseOption {
	return func(s *Browse) {
		if domainAPI != nil {
			s.api = domainAPI
		}
	}
}

// Browse 是 pixiv 浏览端点的绑定服务；全部方法返回原样 JSON，业务失败时返回中文错误
// （未登录文案含「登录」关键字，前端据此识别）。
//
// 每个方法对应 Rust `browse_api_cmds.rs` 的一个命令：先做参数粗校验（未登录也能
// 先暴露参数错误），再做登录守卫（PHPSESSID 非空，否则逐字透传
// `browse.NotLoggedIn`），最后委托领域包。
type Browse struct {
	cookies CookieLoader
	session *pixiv.SessionCache
	ugoira  *ugoira.Ugoira
	db      *store.DB
	minter  BrowseTokenMinter
	// api 是可选的固定领域 API（测试 / 特殊装配）；nil 时按当前 Cookie 构造。
	api BrowseDomainAPI
}

// NewBrowse 创建浏览服务；选项由集成单元注入。未注入 Cookie 读取器时各方法
// 返回「浏览服务尚未装配」。
func NewBrowse(opts ...BrowseOption) *Browse {
	s := &Browse{session: pixiv.NewSessionCache(pixiv.SessionTTL)}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// checkLogin 执行登录守卫：读取凭据存储并确认 PHPSESSID 非空。
// 读取失败原样透传（Rust 同样用 `?` 返回凭据存储的中文错误），未登录返回
// browse.NotLoggedIn——该文案含「登录」关键字，前端据此弹登录窗，逐字保留。
func (s *Browse) checkLogin() (map[string]string, error) {
	if s.cookies == nil {
		return nil, errBrowseUnassembled
	}
	cookies, err := s.cookies.Load()
	if err != nil {
		return nil, err
	}
	if cookies["PHPSESSID"] == "" {
		return nil, errors.New(browse.NotLoggedIn)
	}
	return cookies, nil
}

// browseAPI 先做登录守卫，再返回领域 API：固定 API 直接复用，否则用当前
// Cookie 构造指纹客户端（与 Rust 每条命令 build_browse_api 的行为一致）。
func (s *Browse) browseAPI() (BrowseDomainAPI, error) {
	cookies, err := s.checkLogin()
	if err != nil {
		return nil, err
	}
	if s.api != nil {
		return s.api, nil
	}
	client, err := pixiv.NewClient(cookies)
	if err != nil {
		return nil, err
	}
	return browse.New(client, s.session), nil
}

// recordSearchHistory 尽力记录一次浏览搜索；失败只降级打日志，不阻断已成功的
// 搜索结果（Rust 同策略）。数据库未装配时跳过。
func (s *Browse) recordSearchHistory(ctx context.Context, entry *store.BrowseSearchHistoryEntry) {
	if s.db == nil {
		slog.Debug("浏览搜索历史数据库未装配，跳过记录")
		return
	}
	if err := s.db.RecordBrowseSearchHistory(ctx, entry); err != nil {
		slog.Warn("记录浏览搜索历史失败", "error", err)
	}
}

// HomeFeed 返回首页推荐流。
func (s *Browse) HomeFeed(ctx context.Context) (json.RawMessage, error) {
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.HomeFeed(ctx)
}

// Channel 返回频道排行（kind, 可选 mode）。
func (s *Browse) Channel(ctx context.Context, kind string, mode *string) (json.RawMessage, error) {
	if err := validateBrowseChannelKind(kind); err != nil {
		return nil, err
	}
	if mode != nil && *mode != "all" && *mode != "r18" {
		return nil, fmt.Errorf("不支持的频道模式: %s", *mode)
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.Channel(ctx, kind, mode)
}

// Watchlist 返回关注的作者新作（kind）。
func (s *Browse) Watchlist(ctx context.Context, kind string) (json.RawMessage, error) {
	if kind != "manga" && kind != "novel" {
		return nil, fmt.Errorf("不支持的追更类型: %s", kind)
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.Watchlist(ctx, kind)
}

// Discover 返回发现页内容。
func (s *Browse) Discover(ctx context.Context) (json.RawMessage, error) {
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.Discover(ctx)
}

// FollowLatest 返回关注作者的最新作品（kind, mode, page 从 1 起）。
func (s *Browse) FollowLatest(ctx context.Context, kind string, mode string, page int64) (json.RawMessage, error) {
	if err := validateBrowseFeed(kind, mode); err != nil {
		return nil, err
	}
	if err := validateBrowsePage(page); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.FollowLatest(ctx, kind, mode, page)
}

// Search 返回搜索结果；order / mode / sMode / searchType / usersIRI 可选。
// 第一页成功时自动记录浏览搜索历史（翻页与补取计数不记录）。
func (s *Browse) Search(ctx context.Context, kind string, word string, order *string, mode *string, sMode *string, searchType *string, page int64, usersIRI *string) (json.RawMessage, error) {
	if err := validateBrowseSearch(kind, word, mode); err != nil {
		return nil, err
	}
	if err := validateBrowsePage(page); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	result, err := api.Search(ctx, kind, word, order, mode, sMode, searchType, page, usersIRI)
	if page == 1 && err == nil {
		s.recordSearchHistory(ctx, &store.BrowseSearchHistoryEntry{
			Word:        strings.TrimSpace(word),
			Kind:        kind,
			Order:       browseStringOrEmpty(order),
			Mode:        browseStringOrEmpty(mode),
			SMode:       browseStringOrEmpty(sMode),
			UsersIRI:    browseStringOrEmpty(usersIRI),
			CreatorOnly: true,
			SearchedAt:  store.NowISO(),
		})
	}
	return result, err
}

// UserSearch 搜索用户；creatorOnly 仅 kind=user 有语义（缺省 true）。
// 第一页成功时记录搜索历史（kind=user，s_mode 缺省 s_usr）。
func (s *Browse) UserSearch(ctx context.Context, word string, sMode *string, creatorOnly *bool, page int64) (json.RawMessage, error) {
	if strings.TrimSpace(word) == "" {
		return nil, errors.New("搜索词不能为空")
	}
	if err := validateBrowsePage(page); err != nil {
		return nil, err
	}
	onlyCreators := true
	if creatorOnly != nil {
		onlyCreators = *creatorOnly
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	result, err := api.UserSearch(ctx, word, sMode, onlyCreators, page)
	if page == 1 && err == nil {
		recordedMode := "s_usr"
		if sMode != nil {
			recordedMode = *sMode
		}
		s.recordSearchHistory(ctx, &store.BrowseSearchHistoryEntry{
			Word:        strings.TrimSpace(word),
			Kind:        "user",
			SMode:       recordedMode,
			CreatorOnly: onlyCreators,
			SearchedAt:  store.NowISO(),
		})
	}
	return result, err
}

// WorkCounts 批量返回作品计数（收藏数 / 浏览数等）。
func (s *Browse) WorkCounts(ctx context.Context, kind string, ids []int64) (json.RawMessage, error) {
	if err := validateBrowseWorkCounts(kind, ids); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.WorkCounts(ctx, kind, ids)
}

// Ranking 返回排行榜（kind, mode, page, 可选 date）。
func (s *Browse) Ranking(ctx context.Context, kind string, mode string, page int64, date *string) (json.RawMessage, error) {
	if err := validateBrowseRanking(kind, mode, date); err != nil {
		return nil, err
	}
	if err := validateBrowsePage(page); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.Ranking(ctx, kind, mode, page, date)
}

// WorkDetail 返回作品详情。
func (s *Browse) WorkDetail(ctx context.Context, kind string, id int64) (json.RawMessage, error) {
	if err := validateBrowseWorkKind(kind); err != nil {
		return nil, err
	}
	if err := validateBrowseID(id, "作品"); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	if kind == "novel" {
		return api.WorkDetailNovel(ctx, id)
	}
	return api.WorkDetailIllust(ctx, id)
}

// Related 返回相关作品；limit 可选。
func (s *Browse) Related(ctx context.Context, kind string, id int64, limit *int64) (json.RawMessage, error) {
	if err := validateBrowseWorkKind(kind); err != nil {
		return nil, err
	}
	if err := validateBrowseID(id, "作品"); err != nil {
		return nil, err
	}
	if limit != nil && (*limit < 1 || *limit > 30) {
		return nil, errors.New("limit 必须在 1~30 之间")
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.Related(ctx, kind, id, limit)
}

// UserProfile 返回作者信息。
func (s *Browse) UserProfile(ctx context.Context, id int64) (json.RawMessage, error) {
	if err := validateBrowseID(id, "用户"); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.UserProfile(ctx, id)
}

// UserFollow 关注 / 取消关注作者（followed=true 为关注）。
//
// 关注编排对齐 ADR 0055：取消关注不涉及人机验证；关注时先取人机验证配置
// （失败不阻塞），配置要求 / 测试钩子强制时先铸 token 携带直发；否则先不带
// token 发送，400 时铸 token 重试一次；仍 400（或铸 token 失败）统一回退为
// 引导浏览器手动关注的文案。
func (s *Browse) UserFollow(ctx context.Context, id int64, followed bool) (json.RawMessage, error) {
	if err := validateBrowseID(id, "用户"); err != nil {
		return nil, err
	}
	if !followed {
		api, err := s.browseAPI()
		if err != nil {
			return nil, err
		}
		return api.SetUserFollow(ctx, id, false, 0, nil)
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	// 人机验证配置随 csrf 上下文缓存，不额外发请求；flag 缺失 / 获取失败不阻塞
	// 关注，由 400 回退兜底。
	recaptcha, err := api.FollowRecaptchaConfig(ctx)
	if err != nil {
		recaptcha = pixiv.RecaptchaPageConfig{}
	}
	if forceRecaptchaMint() || (recaptcha.FollowRequiresToken != nil && *recaptcha.FollowRequiresToken) {
		token, mintErr := s.mintFollowToken(ctx, recaptcha.SiteKey)
		if mintErr != nil {
			return nil, browse.UserFollowRecaptchaGuidanceError()
		}
		return mapFollowResult(api.SetUserFollow(ctx, id, true, 0, &token))
	}
	value, err := api.SetUserFollow(ctx, id, true, 0, nil)
	if err == nil {
		return value, nil
	}
	// 400 = pixiv 对该账号关注强制人机验证（ADR 0055）：铸 token 后重试一次。
	if !pixiv.IsBadRequest(err) {
		return nil, err
	}
	token, mintErr := s.mintFollowToken(ctx, recaptcha.SiteKey)
	if mintErr != nil {
		return nil, browse.UserFollowRecaptchaGuidanceError()
	}
	return mapFollowResult(api.SetUserFollow(ctx, id, true, 0, &token))
}

// mintFollowToken 调用注入的铸造器；未装配时按铸造失败处理（引导文案）。
func (s *Browse) mintFollowToken(ctx context.Context, siteKey string) (string, error) {
	if s.minter == nil {
		return "", errors.New("浏览服务未注入人机验证铸造器")
	}
	return s.minter.MintFollowToken(ctx, siteKey)
}

// mapFollowResult 是带 token 关注请求的终态映射：仍 400 → 人机验证引导文案，
// 其它错误原样透传（Rust 中文 Display）。
func mapFollowResult(value json.RawMessage, err error) (json.RawMessage, error) {
	if err == nil {
		return value, nil
	}
	if pixiv.IsBadRequest(err) {
		return nil, browse.UserFollowRecaptchaGuidanceError()
	}
	return nil, err
}

// forceRecaptchaMint 是测试钩子：PIXIV_TOOL_FORCE_RECAPTCHA_MINT=1 时关注跳过
// 首次直发、直接铸 token 携带发送（对齐 Rust，验证铸造链路）。
func forceRecaptchaMint() bool {
	return os.Getenv("PIXIV_TOOL_FORCE_RECAPTCHA_MINT") == "1"
}

// UserWorks 返回作者作品列表（id, kind, page, 可选 order）。
func (s *Browse) UserWorks(ctx context.Context, id int64, kind string, page int64, order *string) (json.RawMessage, error) {
	if err := validateBrowseID(id, "用户"); err != nil {
		return nil, err
	}
	if kind != "illust" && kind != "manga" && kind != "novel" {
		return nil, fmt.Errorf("不支持的作品类型: %s", kind)
	}
	if err := validateBrowsePage(page); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.UserWorks(ctx, id, kind, page, order)
}

// NovelSeries 返回小说系列目录（游标 lastOrder 分页，每批 30）。
func (s *Browse) NovelSeries(ctx context.Context, id int64, lastOrder *int64) (json.RawMessage, error) {
	if err := validateBrowseID(id, "系列"); err != nil {
		return nil, err
	}
	if lastOrder != nil && *lastOrder < 0 {
		return nil, errors.New("last_order 不能为负数")
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.NovelSeries(ctx, id, lastOrder)
}

// IllustSeries 返回插画系列（id, page）。
func (s *Browse) IllustSeries(ctx context.Context, id int64, page int64) (json.RawMessage, error) {
	if err := validateBrowseID(id, "系列"); err != nil {
		return nil, err
	}
	if err := validateBrowsePage(page); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.IllustSeries(ctx, id, page)
}

// WorkComments 返回作品评论（kind, id, offset）。
func (s *Browse) WorkComments(ctx context.Context, kind string, id int64, offset int64) (json.RawMessage, error) {
	if err := validateBrowseCommentKind(kind); err != nil {
		return nil, err
	}
	if err := validateBrowseID(id, "作品"); err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, errors.New("offset 不能为负数")
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.WorkComments(ctx, kind, id, offset)
}

// CommentReplies 返回评论回复列表（page 从 1 起，无 limit）。
func (s *Browse) CommentReplies(ctx context.Context, kind string, commentID string, page int64) (json.RawMessage, error) {
	if err := validateBrowseCommentKind(kind); err != nil {
		return nil, err
	}
	if strings.TrimSpace(commentID) == "" {
		return nil, errors.New("评论 ID 不能为空")
	}
	if err := validateBrowsePage(page); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.CommentReplies(ctx, kind, commentID, page)
}

// CommentAdd 发表评论 / 回复 / 官方表情贴图；comment 与 stampID 二选一，
// parentID 给出即回复该评论，authorID 是作品作者的用户 id。
func (s *Browse) CommentAdd(ctx context.Context, kind string, id int64, authorID int64, comment *string, stampID *string, parentID *string) (json.RawMessage, error) {
	if err := validateBrowseCommentKind(kind); err != nil {
		return nil, err
	}
	if err := validateBrowseID(id, "作品"); err != nil {
		return nil, err
	}
	if err := validateBrowseID(authorID, "作者"); err != nil {
		return nil, err
	}
	body, err := validateBrowseCommentBody(comment, stampID)
	if err != nil {
		return nil, err
	}
	if parentID != nil && strings.TrimSpace(*parentID) == "" {
		return nil, errors.New("回复目标评论 ID 不能为空")
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	if body.Text != nil {
		return api.PostComment(ctx, kind, id, authorID, *body.Text, parentID)
	}
	return api.PostStampComment(ctx, kind, id, authorID, *body.Stamp, parentID)
}

// BookmarkList 返回收藏列表（支持 tag 筛选、公开 / 私密与 offset 分页；userID 缺省为本人）。
func (s *Browse) BookmarkList(ctx context.Context, kind string, rest string, tag *string, offset int64, limit *int64, userID *int64) (json.RawMessage, error) {
	if err := validateBrowseBookmarkKind(kind); err != nil {
		return nil, err
	}
	if rest != "show" && rest != "hide" {
		return nil, fmt.Errorf("不支持的可见范围: %s", rest)
	}
	if offset < 0 {
		return nil, errors.New("offset 不能为负数")
	}
	if limit != nil && (*limit < 1 || *limit > 100) {
		return nil, errors.New("limit 必须在 1~100 之间")
	}
	if userID != nil {
		if err := validateBrowseID(*userID, "用户"); err != nil {
			return nil, err
		}
		if rest != "show" {
			return nil, errors.New("他人收藏仅支持 rest=show（私密收藏仅本人可见）")
		}
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.BookmarkList(ctx, kind, rest, tag, offset, limit, userID)
}

// BookmarkTags 返回收藏标签（public / private 两组 {name,count}）。
func (s *Browse) BookmarkTags(ctx context.Context, kind string) (json.RawMessage, error) {
	if err := validateBrowseBookmarkKind(kind); err != nil {
		return nil, err
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.BookmarkTags(ctx, kind)
}

// BookmarkAdd 添加收藏（restrict: 0=公开 / 1=非公开），返回 `{bookmarkId}`。
func (s *Browse) BookmarkAdd(ctx context.Context, kind string, id int64, restrict int64, tags []string) (json.RawMessage, error) {
	if err := validateBrowseBookmarkKind(kind); err != nil {
		return nil, err
	}
	if err := validateBrowseID(id, "作品"); err != nil {
		return nil, err
	}
	if restrict != 0 && restrict != 1 {
		return nil, fmt.Errorf("restrict 只能是 0（公开）或 1（非公开）: %d", restrict)
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.BookmarkAdd(ctx, kind, id, restrict, tags)
}

// BookmarkRemove 取消收藏，bookmarkID 为添加时返回的原值。
func (s *Browse) BookmarkRemove(ctx context.Context, kind string, id int64, bookmarkID string) (json.RawMessage, error) {
	if err := validateBrowseBookmarkKind(kind); err != nil {
		return nil, err
	}
	if err := validateBrowseID(id, "作品"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(bookmarkID) == "" {
		return nil, errors.New("收藏 ID 不能为空")
	}
	api, err := s.browseAPI()
	if err != nil {
		return nil, err
	}
	return api.BookmarkRemove(ctx, kind, id, bookmarkID)
}

// UgoiraFrames 读取动图帧序列（缓存优先，未命中则下载 zip 解包）。
// 返回 `{"frames":[{src,delay}],"width":null,"height":null}`：帧图尺寸由前端按
// naturalWidth 读取，后端不解码图片；src 为 `pixiv-ugoira` 协议 URL。
func (s *Browse) UgoiraFrames(ctx context.Context, artworkID int64) (json.RawMessage, error) {
	if artworkID <= 0 {
		return nil, errors.New("作品 ID 必须为正整数")
	}
	cookies, err := s.checkLogin()
	if err != nil {
		return nil, err
	}
	if s.ugoira == nil {
		return nil, errBrowseUnassembled
	}
	client, err := pixiv.NewClient(cookies)
	if err != nil {
		return nil, err
	}
	frames, err := s.ugoira.Fetch(ctx, client, artworkID)
	if err != nil {
		return nil, err
	}
	data, err := jsonv2.Marshal(frames.Playback())
	if err != nil {
		return nil, fmt.Errorf("动图帧序列序列化失败: %w", err)
	}
	return json.RawMessage(data), nil
}

// ----------------------------------------------------------------------
// 参数粗校验（纯函数；领域层白名单为权威，此处保证未登录也先给参数错误，
// 文案逐字照搬 Rust browse_api_cmds.rs）
// ----------------------------------------------------------------------

// validateBrowsePage 校验页码从 1 开始.
func validateBrowsePage(page int64) error {
	if page < 1 {
		return errors.New("页码必须从 1 开始")
	}
	return nil
}

// validateBrowseID 校验 pixiv id 为正整数（0 / 负数在命令层拒绝）。
func validateBrowseID(id int64, what string) error {
	if id <= 0 {
		return fmt.Errorf("%s ID 必须为正整数", what)
	}
	return nil
}

// validateBrowseChannelKind 校验频道 kind（兼容 pixiv 端命名的 illustration）。
func validateBrowseChannelKind(kind string) error {
	switch kind {
	case "illust", "illustration", "manga", "novel":
		return nil
	}
	return fmt.Errorf("不支持的频道类型: %s", kind)
}

// validateBrowseFeed 校验关注动态 kind / mode 白名单。
func validateBrowseFeed(kind, mode string) error {
	if kind != "illust" && kind != "novel" {
		return fmt.Errorf("不支持的类型: %s（仅 illust|novel）", kind)
	}
	if !slices.Contains(browse.SearchModes, mode) {
		return fmt.Errorf("不支持的过滤模式: %s", mode)
	}
	return nil
}

// validateBrowseSearch 校验搜索 kind / word / mode（其余过滤器交由领域层）。
func validateBrowseSearch(kind, word string, mode *string) error {
	if strings.TrimSpace(word) == "" {
		return errors.New("搜索词不能为空")
	}
	switch kind {
	case "illust", "manga", "ugoira", "novel":
	default:
		return fmt.Errorf("不支持的搜索类型: %s", kind)
	}
	if mode != nil && !slices.Contains(browse.SearchModes, *mode) {
		return fmt.Errorf("不支持的过滤模式: %s", *mode)
	}
	return nil
}

// validateBrowseWorkCounts 校验计数批量的 kind / ids（上限 60 = 一个接口页）。
func validateBrowseWorkCounts(kind string, ids []int64) error {
	switch kind {
	case "illust", "manga", "ugoira", "novel":
	default:
		return fmt.Errorf("不支持的搜索类型: %s", kind)
	}
	if len(ids) == 0 {
		return errors.New("作品 ID 列表不能为空")
	}
	if len(ids) > 60 {
		return fmt.Errorf("单次最多查询 60 个作品（收到 %d）", len(ids))
	}
	for _, id := range ids {
		if id <= 0 {
			return errors.New("作品 ID 必须为正整数")
		}
	}
	return nil
}

// validateBrowseRanking 校验排行榜 kind / mode / date 白名单。
func validateBrowseRanking(kind, mode string, date *string) error {
	var modes []string
	switch kind {
	case "illust", "manga", "ugoira":
		modes = browse.RankingModesIllust
	case "novel":
		modes = browse.RankingModesNovel
	default:
		return fmt.Errorf("不支持的排行榜类型: %s", kind)
	}
	if !slices.Contains(modes, mode) {
		return fmt.Errorf("不支持的排行榜模式: %s", mode)
	}
	if date != nil {
		if len(*date) != 8 || !browseASCIIDigits(*date) {
			return fmt.Errorf("date 格式应为 yyyymmdd: %s", *date)
		}
	}
	return nil
}

// validateBrowseWorkKind 校验详情 / 相关推荐的 kind（ugoira 复用 illust 详情端点）。
func validateBrowseWorkKind(kind string) error {
	switch kind {
	case "illust", "manga", "ugoira", "novel":
		return nil
	}
	return fmt.Errorf("不支持的作品类型: %s", kind)
}

// validateBrowseCommentKind 校验评论 kind（manga 走 illusts 评论端点）。
func validateBrowseCommentKind(kind string) error {
	switch kind {
	case "illust", "manga", "novel":
		return nil
	}
	return fmt.Errorf("不支持的作品类型: %s", kind)
}

// validateBrowseBookmarkKind 校验收藏 kind（契约只分 illust|novel）。
func validateBrowseBookmarkKind(kind string) error {
	if kind != "illust" && kind != "novel" {
		return fmt.Errorf("不支持的收藏类型: %s", kind)
	}
	return nil
}

// browseCommentBody 是评论正文二选一的结果（已 trim）。
type browseCommentBody struct {
	Text  *string
	Stamp *string
}

// validateBrowseCommentBody 校验评论正文：`comment` 与 `stampID` 有且仅有一个；
// 文本 trim 后非空且不超过 140 字（官方评论框 maxlength=140），贴图 id 为
// 官方数字 id。
func validateBrowseCommentBody(comment, stampID *string) (browseCommentBody, error) {
	text := comment
	if text != nil {
		trimmed := strings.TrimSpace(*text)
		text = &trimmed
	}
	stamp := stampID
	if stamp != nil {
		trimmed := strings.TrimSpace(*stamp)
		stamp = &trimmed
	}
	switch {
	case text != nil && stamp == nil:
		if *text == "" {
			return browseCommentBody{}, errors.New("评论内容不能为空")
		}
		if utf8.RuneCountInString(*text) > browse.CommentMaxChars {
			return browseCommentBody{}, fmt.Errorf("评论内容不能超过 %d 字", browse.CommentMaxChars)
		}
		return browseCommentBody{Text: text}, nil
	case text == nil && stamp != nil:
		if !browseASCIIDigits(*stamp) {
			return browseCommentBody{}, errors.New("表情贴图 ID 无效")
		}
		return browseCommentBody{Stamp: stamp}, nil
	case text != nil && stamp != nil:
		return browseCommentBody{}, errors.New("评论内容与表情贴图只能二选一")
	default:
		return browseCommentBody{}, errors.New("评论内容不能为空")
	}
}

// browseASCIIDigits 判定字符串非空且只含 ASCII 数字。
func browseASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// browseStringOrEmpty 取可空字符串的值，nil 视为空串（搜索历史落库用）。
func browseStringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
