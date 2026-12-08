// Package browse 实现 pixiv 浏览/搜索/排行榜等 ajax 端点的解析与请求编排。
//
// 行为以 Rust `src-tauri/src/pixiv/browse_api.rs` 为规格：端点路径、查询参数、
// 分页语义、字段级容错与错误文案必须逐字一致。响应结构最终经 IPC 原样返回
// 前端，因此所有落线结构体显式声明 snake_case 字段（少数契约字段为 camelCase），
// 可选字段用指针 + omitempty 对齐 serde 的 skip_serializing_if。
package browse

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gbandszxc/pixiv-tool/internal/pixiv"
)

// NotLoggedIn 是未登录错误文案；前端以「登录」关键字识别并弹登录窗，逐字保留。
const NotLoggedIn = "未登录或登录态已失效，请先登录"

// SessionTTL 是主站会话上下文与自身 uid 缓存的 TTL（Rust 两处均 30 分钟）。
const SessionTTL = 30 * time.Minute

// WatchlistMaxPages 是追更列表聚合页数上限（官方单页约 30 条，20 页已覆盖常规订阅）。
const WatchlistMaxPages int64 = 20

// 搜索/排行榜白名单（Rust 常量的 Go 对照；顺序与源码一致）。
var (
	// SearchOrders 是搜索排序方式白名单。
	SearchOrders = []string{"date_d", "date", "date_asc", "popular_d"}
	// SearchModes 是搜索过滤模式白名单。
	SearchModes = []string{"all", "safe", "r18"}
	// SearchSModes 是搜索匹配方式（标签检索）白名单。
	SearchSModes = []string{"s_tag_full", "s_tag", "s_tc"}
	// SearchTypes 是作品类型筛选白名单。
	SearchTypes = []string{"illust", "manga", "ugoira"}
	// UsersIRILevels 是「users入り」收藏数档位白名单（空串不合法）。
	UsersIRILevels = []string{"100", "500", "1000", "5000", "10000"}
	// RankingModesIllust 是插画/漫画/动图排行榜模式白名单（Premium 限定榜不在表内）。
	RankingModesIllust = []string{"daily", "weekly", "monthly", "rookie", "daily_r18", "weekly_r18"}
	// RankingModesNovel 是小说排行榜模式白名单。
	RankingModesNovel = []string{"daily", "weekly", "monthly", "male", "female", "daily_r18"}
)

// ErrNotConfigured 表示 API 尚未注入 pixiv 客户端；集成装配后不会出现。
var ErrNotConfigured = errors.New("浏览服务尚未装配")

// API 是 pixiv 浏览端点的领域实现；client 与 session 由集成单元注入。
type API struct {
	client  *pixiv.Client
	session *pixiv.SessionCache
}

// Option 配置 API 的可选依赖（主要是测试替换会话缓存）。
type Option func(*API)

// WithClient 替换 pixiv 客户端。
func WithClient(client *pixiv.Client) Option {
	return func(a *API) { a.client = client }
}

// WithSessionCache 替换会话身份缓存；传 nil 时回落默认 TTL 缓存。
func WithSessionCache(session *pixiv.SessionCache) Option {
	return func(a *API) { a.session = session }
}

// New 构造浏览 API。session 为 nil 时使用 30 分钟 TTL 的新缓存。
func New(client *pixiv.Client, session *pixiv.SessionCache, opts ...Option) *API {
	a := &API{client: client, session: session}
	for _, opt := range opts {
		opt(a)
	}
	if a.session == nil {
		a.session = pixiv.NewSessionCache(SessionTTL)
	}
	return a
}

// deps 返回已装配的客户端与会话缓存。
func (a *API) deps() (*pixiv.Client, *pixiv.SessionCache, error) {
	if a == nil || a.client == nil || a.session == nil {
		return nil, nil, ErrNotConfigured
	}
	return a.client, a.session, nil
}

// clientOrErr 返回客户端，未装配时为 ErrNotConfigured。
func (a *API) clientOrErr() (*pixiv.Client, error) {
	client, _, err := a.deps()
	return client, err
}

// webSessionContext 取主站会话上下文（csrf token + 人机验证配置，30 分钟缓存）。
func (a *API) webSessionContext(ctx context.Context) (pixiv.WebSessionContext, error) {
	client, session, err := a.deps()
	if err != nil {
		return pixiv.WebSessionContext{}, err
	}
	return session.WebContext(ctx, client)
}

// webCSRFToken 取主站 csrf token（街/关注/收藏写路径共用）。
func (a *API) webCSRFToken(ctx context.Context) (string, error) {
	web, err := a.webSessionContext(ctx)
	if err != nil {
		return "", err
	}
	return web.CSRFToken, nil
}

// selfUserID 取当前登录用户 uid（缓存命中直接返回，否则探测 /ajax/user/self）。
func (a *API) selfUserID(ctx context.Context) (int64, error) {
	client, session, err := a.deps()
	if err != nil {
		return 0, err
	}
	return session.SelfUID(ctx, client)
}

// InvalidateSessionCaches 清空会话身份缓存（uid + 主站 csrf 上下文）。
// login / logout / 切换账号成功后必须调用，避免按旧账号取数。
func (a *API) InvalidateSessionCaches() {
	if a != nil && a.session != nil {
		a.session.Invalidate()
	}
}

// isAuthOrClient 判定 Rust `PixivError::Auth | PixivError::Client(_)` 的自愈面。
func isAuthOrClient(err error) bool {
	var pe *pixiv.PixivError
	return errors.As(err, &pe) && (pe.Kind == pixiv.KindAuth || pe.Kind == pixiv.KindClient)
}

// clientError 构造 KindClient 业务错误（文案与 Rust PixivError::Client 一致）。
func clientError(format string, args ...any) error {
	return &pixiv.PixivError{Kind: pixiv.KindClient, Detail: fmt.Sprintf(format, args...)}
}

// ----------------------------------------------------------------------
// 契约结构体（与 Rust 手写 Serialize 逐字段对照）
// ----------------------------------------------------------------------

// BrowseWorkItem 是作品卡片/详情条目（列表字段与详情扩展字段的并集）。
// 列表解析只填列表字段；详情解析额外填 description/width/... 等扩展字段。
type BrowseWorkItem struct {
	ID         int64   `json:"id"`
	Kind       string  `json:"kind"` // "illust" | "manga" | "ugoira" | "novel"
	Title      string  `json:"title"`
	AuthorID   int64   `json:"author_id"`
	AuthorName string  `json:"author_name"`
	ProfileImg *string `json:"profile_img,omitempty"`
	// Cover 是 pximg URL 原样返回，前端经 pixiv-img 代理显示。
	Cover      *string  `json:"cover,omitempty"`
	PageCount  int64    `json:"page_count"`
	XRestrict  *int64   `json:"x_restrict,omitempty"` // 0 无 | 1 R-18 | 2 R-18G
	Tags       []string `json:"tags,omitempty"`
	CreateDate *string  `json:"create_date,omitempty"`
	// TextLength 是 novel 字数（textCount/characterCount）。
	TextLength  *int64  `json:"text_length,omitempty"`
	SeriesID    *int64  `json:"series_id,omitempty"`
	SeriesTitle *string `json:"series_title,omitempty"`
	// Rank 仅排行榜使用。
	Rank *int64 `json:"rank,omitempty"`

	// ---- 详情扩展字段 ----
	// Description 在 illust 为 illustComment、novel 为 description（HTML）。
	Description   *string `json:"description,omitempty"`
	Width         *int64  `json:"width,omitempty"`
	Height        *int64  `json:"height,omitempty"`
	ViewCount     *int64  `json:"view_count,omitempty"`
	LikeCount     *int64  `json:"like_count,omitempty"`
	BookmarkCount *int64  `json:"bookmark_count,omitempty"`
	// Bookmarked 表示 bookmarkData 非空即已收藏。
	Bookmarked *bool `json:"bookmarked,omitempty"`
	// ReadingTime 是 novel 阅读时长（秒）。
	ReadingTime *int64 `json:"reading_time,omitempty"`

	// ---- 收藏列表项扩展（契约 v3.1，wire 名为 camelCase）----
	// BookmarkID 是当前查看者的 bookmarkData.id，统一字符串化。
	BookmarkID       *string `json:"bookmarkId,omitempty"`
	BookmarkRestrict *int64  `json:"bookmarkRestrict,omitempty"`
}

// BrowseList 是通用列表返回。
type BrowseList struct {
	Items      []BrowseWorkItem `json:"items"`
	Total      *int64           `json:"total,omitempty"`
	NextPage   *int64           `json:"next_page,omitempty"`
	IsLastPage *bool            `json:"is_last_page,omitempty"`
	// LastPage 是 search 专用：最后一页页码（pixiv 上限 1000）。
	LastPage *int64 `json:"last_page,omitempty"`
}

// WorkCounts 是作品三项计数（搜索页本页排序用）。
type WorkCounts struct {
	LikeCount     *int64 `json:"like_count,omitempty"`
	BookmarkCount *int64 `json:"bookmark_count,omitempty"`
	ViewCount     *int64 `json:"view_count,omitempty"`
}

// WorkCountsResult 是 browse_work_counts 的顶层返回体：id 字符串 → 计数。
type WorkCountsResult struct {
	Counts map[string]WorkCounts `json:"counts"`
}

// TrendingTag 是频道页热门标签。
type TrendingTag struct {
	Name           string  `json:"name"`
	TranslatedName *string `json:"translated_name,omitempty"`
	Count          *int64  `json:"count,omitempty"`
}

// BrowseChannelSection 是频道页「按标签推荐」板块。
type BrowseChannelSection struct {
	Tag   string           `json:"tag"`
	Items []BrowseWorkItem `json:"items"`
}

// BrowseChannel 是频道页（/ajax/top/illust|manga|novel）组装结果。
type BrowseChannel struct {
	Follow       BrowseList             `json:"follow"`
	Recommend    BrowseList             `json:"recommend"`
	Ranking      BrowseList             `json:"ranking"`
	NewPost      BrowseList             `json:"new_post"`
	TagSections  []BrowseChannelSection `json:"tag_sections"`
	TrendingTags []TrendingTag          `json:"trending_tags"`
	RankingDate  *string                `json:"ranking_date,omitempty"`
}

// BrowseWatchlistItem 是追更列表条目（用户订阅的系列）。
type BrowseWatchlistItem struct {
	ID         int64   `json:"id"`
	Kind       string  `json:"kind"` // "manga" | "novel"
	Title      string  `json:"title"`
	UserID     int64   `json:"user_id"`
	UserName   string  `json:"user_name"`
	UserAvatar *string `json:"user_avatar,omitempty"`
	Cover      *string `json:"cover,omitempty"`
	// XRestrict 是最新话的 R-18 标记。
	XRestrict *int64 `json:"x_restrict,omitempty"`
	// Total 是已发布话数。
	Total      int64   `json:"total"`
	UpdateDate *string `json:"update_date,omitempty"`
	// LatestWorkID 是最新话作品 id（「读最新话」直达）。
	LatestWorkID *int64 `json:"latest_work_id,omitempty"`
}

// BrowseWatchlist 是追更列表（后端按 max_page 聚合至多 20 页）。
type BrowseWatchlist struct {
	Kind    string                `json:"kind"`
	Total   int64                 `json:"total"`
	MaxPage int64                 `json:"max_page"`
	Items   []BrowseWatchlistItem `json:"items"`
}

// BrowseRanking 是排行榜返回（{ items, date, prev_date, next_date, next_page }）。
// 注意 Rust 这四个可选字段没有 skip 属性，Go 同样不加 omitempty：None → null。
type BrowseRanking struct {
	Items    []BrowseWorkItem `json:"items"`
	Date     *string          `json:"date"`
	PrevDate *string          `json:"prev_date"`
	NextDate *string          `json:"next_date"`
	NextPage *int64           `json:"next_page"`
}

// BrowseIllustPage 是插画详情页对象（每页 URL 档位）。
type BrowseIllustPage struct {
	Small    *string `json:"small,omitempty"`
	Medium   *string `json:"medium,omitempty"`
	Original string  `json:"original"`
	Width    *int64  `json:"width,omitempty"`
	Height   *int64  `json:"height,omitempty"`
}

// BrowseUgoira 是 ugoira 动图元数据（合成预览 zip + 帧序列）。
type BrowseUgoira struct {
	Src    string              `json:"src"`
	Frames []BrowseUgoiraFrame `json:"frames"`
}

// BrowseUgoiraFrame 是 ugoira 单帧文件与延迟。
type BrowseUgoiraFrame struct {
	File  string `json:"file"`
	Delay int64  `json:"delay"`
}

// BrowseSeriesRef 是所属系列（illust 详情 / novel 详情通用）。
type BrowseSeriesRef struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Order  int64  `json:"order"`
	NextID *int64 `json:"next_id,omitempty"`
}

// BrowseBookmarkState 是详情体 bookmarkData 的收藏态（契约 v3.1）。
type BrowseBookmarkState struct {
	BookmarkID string `json:"bookmarkId"`
	Restrict   int64  `json:"restrict"` // 0 公开 | 1 非公开
}

// BrowseIllustDetail 是插画/漫画/动图详情（顶层 detail_kind: "illust"）。
// Ugoira/Series 在 Rust 无 skip 属性：nil 序列化为 null。
type BrowseIllustDetail struct {
	DetailKind    string               `json:"detail_kind"`
	Item          BrowseWorkItem       `json:"item"`
	Pages         []BrowseIllustPage   `json:"pages"`
	Ugoira        *BrowseUgoira        `json:"ugoira"`
	Series        *BrowseSeriesRef     `json:"series"`
	BookmarkState *BrowseBookmarkState `json:"bookmarkState,omitempty"`
}

// BrowseNovelDetail 是小说详情（顶层 detail_kind: "novel"）。
type BrowseNovelDetail struct {
	DetailKind     string               `json:"detail_kind"`
	Item           BrowseWorkItem       `json:"item"`
	Content        string               `json:"content"`
	EmbeddedImages map[string]string    `json:"embedded_images"`
	Series         *BrowseSeriesRef     `json:"series"`
	BookmarkState  *BrowseBookmarkState `json:"bookmarkState,omitempty"`
}

// BrowseUserProfile 是作者信息（/ajax/user/{id}?full=1）。
type BrowseUserProfile struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	PixivID        string  `json:"pixiv_id"`
	ProfileImg     string  `json:"profile_img"`
	CommentHTML    *string `json:"comment_html,omitempty"`
	Background     *string `json:"background,omitempty"`
	FollowingCount *int64  `json:"following_count,omitempty"`
	MypixivCount   *int64  `json:"mypixiv_count,omitempty"`
	IsFollowed     *bool   `json:"is_followed,omitempty"`
}

// BrowseSeriesContent 是小说系列内容条目。
type BrowseSeriesContent struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	SeriesOrder int64  `json:"series_order"`
	TextLength  *int64 `json:"text_length,omitempty"`
	// UpdateDate 是 uploadTimestamp 原样字符串化。
	UpdateDate *string `json:"update_date,omitempty"`
	XRestrict  *int64  `json:"x_restrict,omitempty"`
}

// BrowseUserItem 是用户搜索条目（GET /ajax/search/users）。
// Works 恒序列化（空数组 = 无投稿），前端模板按必有字段读取。
type BrowseUserItem struct {
	ID         int64            `json:"id"`
	Name       string           `json:"name"`
	PixivID    string           `json:"pixiv_id"`
	Avatar     string           `json:"avatar"`
	Comment    *string          `json:"comment,omitempty"`
	IsFollowed *bool            `json:"is_followed,omitempty"`
	Works      []BrowseWorkItem `json:"works"`
}

// BrowseUserSearch 是用户搜索返回（每页固定 10 人）。
type BrowseUserSearch struct {
	Items      []BrowseUserItem `json:"items"`
	Total      *int64           `json:"total,omitempty"`
	NextPage   *int64           `json:"next_page,omitempty"`
	IsLastPage *bool            `json:"is_last_page,omitempty"`
}

// BrowseComment 是单条评论（roots 根评论 / replies 回复通用）。
type BrowseComment struct {
	ID              string  `json:"id"`
	UserID          int64   `json:"user_id"`
	UserName        string  `json:"user_name"`
	ProfileImg      *string `json:"profile_img,omitempty"`
	Content         *string `json:"content,omitempty"`
	StampURL        *string `json:"stamp_url,omitempty"`
	Date            *string `json:"date,omitempty"`
	HasReplies      *bool   `json:"has_replies,omitempty"`
	ReplyToUserName *string `json:"reply_to_user_name,omitempty"`
}

// BrowseComments 是评论列表（roots / replies 通用）。
type BrowseComments struct {
	Comments []BrowseComment `json:"comments"`
	Next     *int64          `json:"next,omitempty"`
	Disabled *bool           `json:"disabled,omitempty"`
}

// PublishedComment 是发表评论 / 回复评论的响应。
type PublishedComment struct {
	CommentID string  `json:"comment_id"`
	UserID    int64   `json:"user_id"`
	UserName  string  `json:"user_name"`
	ParentID  *string `json:"parent_id,omitempty"`
	StampID   *string `json:"stamp_id,omitempty"`
}

// BrowseSeriesDetail 是小说系列详情 + 一批内容（游标分页）。
type BrowseSeriesDetail struct {
	ID            int64                 `json:"id"`
	Title         string                `json:"title"`
	UserID        int64                 `json:"user_id"`
	UserName      string                `json:"user_name"`
	Caption       *string               `json:"caption,omitempty"`
	Cover         *string               `json:"cover,omitempty"`
	Total         int64                 `json:"total"`
	IsConcluded   *bool                 `json:"is_concluded,omitempty"`
	Contents      []BrowseSeriesContent `json:"contents"`
	NextLastOrder *int64                `json:"next_last_order"`
}

// BrowseIllustSeriesEntry 是插画/漫画系列分集条目。
type BrowseIllustSeriesEntry struct {
	ID          int64   `json:"id"`
	Kind        string  `json:"kind"`
	Title       string  `json:"title"`
	Cover       string  `json:"cover"`
	PageCount   *int64  `json:"page_count,omitempty"`
	XRestrict   *int64  `json:"x_restrict,omitempty"`
	UpdateDate  *string `json:"update_date,omitempty"`
	SeriesOrder int64   `json:"series_order"`
	AIType      *int64  `json:"ai_type,omitempty"`
}

// BrowseIllustSeriesDetail 是插画/漫画系列目录（每页恒 12 条）。
type BrowseIllustSeriesDetail struct {
	ID          int64                     `json:"id"`
	Title       string                    `json:"title"`
	UserID      int64                     `json:"user_id"`
	UserName    string                    `json:"user_name"`
	UserAvatar  *string                   `json:"user_avatar,omitempty"`
	Caption     *string                   `json:"caption,omitempty"`
	Cover       *string                   `json:"cover,omitempty"`
	Total       int64                     `json:"total"`
	IsConcluded bool                      `json:"is_concluded"`
	IsWatched   *bool                     `json:"is_watched,omitempty"`
	UpdateDate  *string                   `json:"update_date,omitempty"`
	Contents    []BrowseIllustSeriesEntry `json:"contents"`
	Page        int64                     `json:"page"`
	TotalPages  int64                     `json:"total_pages"`
	NextPage    *int64                    `json:"next_page"`
}

// BrowseBookmarkList 是收藏列表（契约 v3.1：{ items, total, next }）。
type BrowseBookmarkList struct {
	Items []BrowseWorkItem `json:"items"`
	Total *int64           `json:"total,omitempty"`
	Next  *int64           `json:"next,omitempty"`
}

// BrowseBookmarkTag 是单个收藏标签（空名 = 「未分类」聚合标签）。
type BrowseBookmarkTag struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// BrowseBookmarkTags 是收藏标签分组（一次请求返回 public/private 两组）。
type BrowseBookmarkTags struct {
	Public  []BrowseBookmarkTag `json:"public"`
	Private []BrowseBookmarkTag `json:"private"`
}
