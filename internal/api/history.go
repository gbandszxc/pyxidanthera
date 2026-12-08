package api

import (
	"context"
	"encoding/json"
	"errors"
)

// errHistoryUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errHistoryUnassembled = errors.New("pixiv-tool：历史服务尚未装配")

// HistoryOption 配置历史服务的可选依赖（数据库等）。
type HistoryOption func(*History)

// History 是浏览 / 下载历史查询的绑定服务。
type History struct{}

// NewHistory 创建历史服务；选项由集成单元注入。
func NewHistory(opts ...HistoryOption) *History {
	s := &History{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// List 返回历史列表（`{items,total,page,page_size}`）；keyword 可选。
func (s *History) List(ctx context.Context, category string, page int64, pageSize int64, keyword *string) (json.RawMessage, error) {
	return nil, errHistoryUnassembled
}
