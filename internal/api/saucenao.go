package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gbandszxc/pixiv-tool/internal/contract"
)

// errSaucenaoUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errSaucenaoUnassembled = errors.New("pixiv-tool：SauceNAO服务尚未装配")

// SaucenaoOption 配置 SauceNAO 服务的可选依赖（设置、数据库、HTTP 客户端等）。
type SaucenaoOption func(*Saucenao)

// Saucenao 是 SauceNAO 以图搜图与搜索历史的绑定服务。
type Saucenao struct{}

// NewSaucenao 创建 SauceNAO 服务；选项由集成单元注入。
func NewSaucenao(opts ...SaucenaoOption) *Saucenao {
	s := &Saucenao{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Search 以图搜源；sourceType 决定 source 是 URL 还是本地路径，numres 可选。
func (s *Saucenao) Search(ctx context.Context, sourceType string, source string, numres *int64) (json.RawMessage, error) {
	return nil, errSaucenaoUnassembled
}

// HistoryList 返回最近的搜索历史（limit 可选）。
func (s *Saucenao) HistoryList(ctx context.Context, limit *uint32) ([]contract.SaucenaoSearchHistoryRow, error) {
	return nil, errSaucenaoUnassembled
}

// HistoryDelete 删除单条搜索历史。
func (s *Saucenao) HistoryDelete(ctx context.Context, id int64) (json.RawMessage, error) {
	return nil, errSaucenaoUnassembled
}

// HistoryClear 清空搜索历史。
func (s *Saucenao) HistoryClear(ctx context.Context) (json.RawMessage, error) {
	return nil, errSaucenaoUnassembled
}
