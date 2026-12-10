package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"

	"github.com/gbandszxc/pyxidanthera/internal/store"
)

// errHistoryUnassembled 是依赖未注入时的统一返回。
var errHistoryUnassembled = errors.New("Pyxidanthera：历史服务尚未装配")

// HistoryOption 配置历史服务的可选依赖。
type HistoryOption func(*History)

// WithHistoryDB 注入 SQLite 数据库。
func WithHistoryDB(db *store.DB) HistoryOption {
	return func(s *History) { s.db = db }
}

// WithHistoryLocalImages 登记本页下载记录中的封面。
func WithHistoryLocalImages(allow func(string)) HistoryOption {
	return func(s *History) { s.allowImage = allow }
}

// History 是浏览 / 下载历史查询的绑定服务。
type History struct {
	db         *store.DB
	allowImage func(string)
}

// NewHistory 创建历史服务；选项由集成单元注入。
func NewHistory(opts ...HistoryOption) *History {
	s := &History{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// historyListResponse 是 history_list 的返回形状（Rust json! 顺序）。
type historyListResponse struct {
	Items    []store.HistoryRow `json:"items"`
	Total    int64              `json:"total"`
	Page     int64              `json:"page"`
	PageSize int64              `json:"page_size"`
}

// List 返回历史列表（`{items,total,page,page_size}`）；keyword 可选。
//
// category 只接受 all / novel / illustration，未知分类由 store 层返回
// 「未知历史分类: x」（Rust 同文案），绑定层据此 reject。
func (s *History) List(ctx context.Context, category string, page int64, pageSize int64, keyword *string) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errHistoryUnassembled
	}
	kw := ""
	if keyword != nil {
		kw = *keyword
	}
	items, total, err := s.db.ListHistory(ctx, category, page, pageSize, kw)
	if err != nil {
		return nil, err
	}
	if s.allowImage != nil {
		for _, item := range items {
			if item.CoverPath != nil {
				s.allowImage(*item.CoverPath)
			}
		}
	}
	raw, err := jsonv2.Marshal(historyListResponse{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}
