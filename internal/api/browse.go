package api

import (
	"context"
	"encoding/json"
	"errors"
)

// errBrowseUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errBrowseUnassembled = errors.New("pixiv-tool：浏览服务尚未装配")

// BrowseOption 配置浏览服务的可选依赖（pixiv 客户端、cookie 存储、设置等）。
type BrowseOption func(*Browse)

// Browse 是 pixiv 浏览端点的绑定服务；全部方法返回原样 JSON，业务失败时返回中文错误
// （未登录文案含「登录」关键字，前端据此识别）。
type Browse struct{}

// NewBrowse 创建浏览服务；选项由集成单元注入。
func NewBrowse(opts ...BrowseOption) *Browse {
	s := &Browse{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// HomeFeed 返回首页推荐流。
func (s *Browse) HomeFeed(ctx context.Context) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// Channel 返回频道排行（kind, 可选 mode）。
func (s *Browse) Channel(ctx context.Context, kind string, mode *string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// Watchlist 返回关注的作者新作（kind）。
func (s *Browse) Watchlist(ctx context.Context, kind string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// Discover 返回发现页内容。
func (s *Browse) Discover(ctx context.Context) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// FollowLatest 返回关注作者的最新作品（kind, mode, page 从 1 起）。
func (s *Browse) FollowLatest(ctx context.Context, kind string, mode string, page int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// Search 返回搜索结果；order / mode / sMode / searchType / usersIRI 可选。
func (s *Browse) Search(ctx context.Context, kind string, word string, order *string, mode *string, sMode *string, searchType *string, page int64, usersIRI *string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// UserSearch 搜索用户；creatorOnly 仅 kind=user 有语义。
func (s *Browse) UserSearch(ctx context.Context, word string, sMode *string, creatorOnly *bool, page int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// WorkCounts 批量返回作品计数（收藏数 / 浏览数等）。
func (s *Browse) WorkCounts(ctx context.Context, kind string, ids []int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// Ranking 返回排行榜（kind, mode, page, 可选 date）。
func (s *Browse) Ranking(ctx context.Context, kind string, mode string, page int64, date *string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// WorkDetail 返回作品详情。
func (s *Browse) WorkDetail(ctx context.Context, kind string, id int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// Related 返回相关作品；limit 可选。
func (s *Browse) Related(ctx context.Context, kind string, id int64, limit *int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// UserProfile 返回作者信息。
func (s *Browse) UserProfile(ctx context.Context, id int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// UserFollow 关注 / 取消关注作者（followed=true 为关注）。
func (s *Browse) UserFollow(ctx context.Context, id int64, followed bool) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// UserWorks 返回作者作品列表（id, kind, page, 可选 order）。
func (s *Browse) UserWorks(ctx context.Context, id int64, kind string, page int64, order *string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// NovelSeries 返回小说系列目录（游标 lastOrder 分页，每批 30）。
func (s *Browse) NovelSeries(ctx context.Context, id int64, lastOrder *int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// IllustSeries 返回插画系列（id, page）。
func (s *Browse) IllustSeries(ctx context.Context, id int64, page int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// WorkComments 返回作品评论（kind, id, offset）。
func (s *Browse) WorkComments(ctx context.Context, kind string, id int64, offset int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// CommentReplies 返回评论回复列表（page 从 1 起，无 limit）。
func (s *Browse) CommentReplies(ctx context.Context, kind string, commentID string, page int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// CommentAdd 发表评论 / 回复 / 官方表情贴图；comment 与 stampID 二选一，
// parentID 给出即回复该评论，authorID 是作品作者的用户 id。
func (s *Browse) CommentAdd(ctx context.Context, kind string, id int64, authorID int64, comment *string, stampID *string, parentID *string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// BookmarkList 返回收藏列表（支持 tag 筛选、公开 / 私密与 offset 分页；userID 缺省为本人）。
func (s *Browse) BookmarkList(ctx context.Context, kind string, rest string, tag *string, offset int64, limit *int64, userID *int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// BookmarkTags 返回收藏标签（public / private 两组 {name,count}）。
func (s *Browse) BookmarkTags(ctx context.Context, kind string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// BookmarkAdd 添加收藏（restrict: 0=公开 / 1=非公开），返回 `{bookmarkId}`。
func (s *Browse) BookmarkAdd(ctx context.Context, kind string, id int64, restrict int64, tags []string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// BookmarkRemove 取消收藏，bookmarkID 为添加时返回的原值。
func (s *Browse) BookmarkRemove(ctx context.Context, kind string, id int64, bookmarkID string) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}

// UgoiraFrames 读取动图帧序列（缓存优先，未命中则下载 zip 解包）。
func (s *Browse) UgoiraFrames(ctx context.Context, artworkID int64) (json.RawMessage, error) {
	return nil, errBrowseUnassembled
}
