package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"

	"github.com/gbandszxc/Pyxidanthera/internal/contract"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// errBrowseHistoryUnassembled 是依赖未注入时的统一返回；集成单元用 WithBrowseHistoryDB 装配。
var errBrowseHistoryUnassembled = errors.New("Pyxidanthera：浏览历史服务尚未装配")

// BrowseHistoryOption 配置浏览历史服务的可选依赖（数据库）。
type BrowseHistoryOption func(*BrowseHistory)

// WithBrowseHistoryDB 注入 SQLite 数据库（浏览访问历史与搜索历史同一实例）。
func WithBrowseHistoryDB(db *store.DB) BrowseHistoryOption {
	return func(s *BrowseHistory) { s.db = db }
}

// BrowseHistory 是浏览历史与搜索历史的绑定服务。
type BrowseHistory struct {
	db *store.DB
}

// NewBrowseHistory 创建浏览历史服务；选项由集成单元注入。
func NewBrowseHistory(opts ...BrowseHistoryOption) *BrowseHistory {
	s := &BrowseHistory{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// browseHistoryListResponse 是 browse_history_list 的返回形状（Rust json! 顺序）。
type browseHistoryListResponse struct {
	Items    []store.BrowseHistoryRow `json:"items"`
	Total    int64                    `json:"total"`
	Page     uint32                   `json:"page"`
	PageSize uint32                   `json:"page_size"`
}

// browseHistoryStatusResponse 是仅含状态的成功回执。
type browseHistoryStatusResponse struct {
	Status string `json:"status"`
}

// browseHistoryDeletedResponse 是带删除条数的成功回执。
type browseHistoryDeletedResponse struct {
	Status  string `json:"status"`
	Deleted int    `json:"deleted"`
}

// Record 记录一次浏览访问（同 kind+work_id 覆写并按新访问时间置顶）。
func (s *BrowseHistory) Record(ctx context.Context, kind string, workID int64, title string, authorID int64, authorName string, cover *string, pageCount int64, xRestrict int64) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errBrowseHistoryUnassembled
	}
	err := s.db.RecordBrowseHistory(ctx, &store.BrowseHistoryEntry{
		Kind:       kind,
		WorkID:     workID,
		Title:      title,
		AuthorID:   authorID,
		AuthorName: authorName,
		Cover:      cover,
		PageCount:  pageCount,
		XRestrict:  xRestrict,
		VisitedAt:  store.NowISO(),
	})
	if err != nil {
		return nil, err
	}
	return marshalBrowseHistory(browseHistoryStatusResponse{Status: "success"})
}

// List 分页返回浏览历史（页码从 1 起）；kind 省略 = 全部，否则 illust / manga / novel。
func (s *BrowseHistory) List(ctx context.Context, page uint32, pageSize uint32, kind *string) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errBrowseHistoryUnassembled
	}
	items, total, err := s.db.ListBrowseHistory(ctx, int64(page), int64(pageSize), kind)
	if err != nil {
		return nil, err
	}
	return marshalBrowseHistory(browseHistoryListResponse{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	})
}

// Clear 清空浏览历史，返回删除条数。
func (s *BrowseHistory) Clear(ctx context.Context) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errBrowseHistoryUnassembled
	}
	deleted, err := s.db.ClearBrowseHistory(ctx)
	if err != nil {
		return nil, err
	}
	return marshalBrowseHistory(browseHistoryDeletedResponse{Status: "success", Deleted: deleted})
}

// SearchList 返回最近的浏览搜索历史（最新在前）；limit 省略 = 表内保留上限 200。
func (s *BrowseHistory) SearchList(ctx context.Context, limit *uint32) ([]contract.BrowseSearchHistoryRow, error) {
	if s.db == nil {
		return nil, errBrowseHistoryUnassembled
	}
	effective := int64(store.BrowseSearchHistoryKeep)
	if limit != nil {
		effective = int64(*limit)
	}
	rows, err := s.db.ListBrowseSearchHistory(ctx, effective)
	if err != nil {
		return nil, err
	}
	// 空结果返回非 nil 空切片：Rust Vec 序列化为 [] 而不是 null。
	out := make([]contract.BrowseSearchHistoryRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, contract.BrowseSearchHistoryRow{
			ID:          row.ID,
			Word:        row.Word,
			Kind:        row.Kind,
			Order:       row.Order,
			Mode:        row.Mode,
			SMode:       row.SMode,
			UsersIRI:    row.UsersIRI,
			CreatorOnly: row.CreatorOnly,
			SearchedAt:  row.SearchedAt,
		})
	}
	return out, nil
}

// SearchDelete 删除单条浏览搜索历史，返回删除条数（0 = id 不存在，幂等）。
func (s *BrowseHistory) SearchDelete(ctx context.Context, id int64) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errBrowseHistoryUnassembled
	}
	deleted, err := s.db.DeleteBrowseSearchHistory(ctx, id)
	if err != nil {
		return nil, err
	}
	return marshalBrowseHistory(browseHistoryDeletedResponse{Status: "success", Deleted: deleted})
}

// SearchClear 清空浏览搜索历史，返回清除条数。
func (s *BrowseHistory) SearchClear(ctx context.Context) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errBrowseHistoryUnassembled
	}
	deleted, err := s.db.ClearBrowseSearchHistory(ctx)
	if err != nil {
		return nil, err
	}
	return marshalBrowseHistory(browseHistoryDeletedResponse{Status: "success", Deleted: deleted})
}

// marshalBrowseHistory 把回执编码为 json/v2 原文（字段名 snake_case、大小写敏感）。
func marshalBrowseHistory(value any) (json.RawMessage, error) {
	data, err := jsonv2.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data), nil
}
