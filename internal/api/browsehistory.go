package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gbandszxc/pixiv-tool/internal/contract"
)

// errBrowseHistoryUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errBrowseHistoryUnassembled = errors.New("pixiv-tool：浏览历史服务尚未装配")

// BrowseHistoryOption 配置浏览历史服务的可选依赖（数据库等）。
type BrowseHistoryOption func(*BrowseHistory)

// BrowseHistory 是浏览历史与搜索历史的绑定服务。
type BrowseHistory struct{}

// NewBrowseHistory 创建浏览历史服务；选项由集成单元注入。
func NewBrowseHistory(opts ...BrowseHistoryOption) *BrowseHistory {
	s := &BrowseHistory{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Record 记录一次浏览访问。
func (s *BrowseHistory) Record(ctx context.Context, kind string, workID int64, title string, authorID int64, authorName string, cover *string, pageCount int64, xRestrict int64) (json.RawMessage, error) {
	return nil, errBrowseHistoryUnassembled
}

// List 分页返回浏览历史；kind 可选。
func (s *BrowseHistory) List(ctx context.Context, page uint32, pageSize uint32, kind *string) (json.RawMessage, error) {
	return nil, errBrowseHistoryUnassembled
}

// Clear 清空浏览历史。
func (s *BrowseHistory) Clear(ctx context.Context) (json.RawMessage, error) {
	return nil, errBrowseHistoryUnassembled
}

// SearchList 返回最近的浏览搜索历史（limit 可选）。
func (s *BrowseHistory) SearchList(ctx context.Context, limit *uint32) ([]contract.BrowseSearchHistoryRow, error) {
	return nil, errBrowseHistoryUnassembled
}

// SearchDelete 删除单条浏览搜索历史。
func (s *BrowseHistory) SearchDelete(ctx context.Context, id int64) (json.RawMessage, error) {
	return nil, errBrowseHistoryUnassembled
}

// SearchClear 清空浏览搜索历史。
func (s *BrowseHistory) SearchClear(ctx context.Context) (json.RawMessage, error) {
	return nil, errBrowseHistoryUnassembled
}
