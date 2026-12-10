package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
	saucenaodom "github.com/gbandszxc/pyxidanthera/internal/saucenao"
)

// errSaucenaoUnassembled 是领域服务未注入时的统一返回。
var errSaucenaoUnassembled = errors.New("Pyxidanthera：SauceNAO服务尚未装配")

// SaucenaoOption 配置 SauceNAO 服务的可选依赖。
type SaucenaoOption func(*Saucenao)

// WithSaucenaoService 注入以图识图领域服务（设置快照、数据库与 HTTP 客户端在
// 领域层装配）。
func WithSaucenaoService(service *saucenaodom.Service) SaucenaoOption {
	return func(s *Saucenao) { s.service = service }
}

// WithSaucenaoLocalImages 登记以图识图历史中的本地图片。
func WithSaucenaoLocalImages(allow func(string)) SaucenaoOption {
	return func(s *Saucenao) { s.allowImage = allow }
}

// Saucenao 是 SauceNAO 以图搜图与搜索历史的绑定服务。
type Saucenao struct {
	service    *saucenaodom.Service
	allowImage func(string)
}

// NewSaucenao 创建 SauceNAO 服务；选项由集成单元注入。
func NewSaucenao(opts ...SaucenaoOption) *Saucenao {
	s := &Saucenao{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Search 以图搜源；sourceType 决定 source 是 URL 还是本地路径，numres 可选。
// 成功路径的历史记录在领域层完成。
func (s *Saucenao) Search(ctx context.Context, sourceType string, source string, numres *int64) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errSaucenaoUnassembled
	}
	response, err := s.service.Search(ctx, sourceType, source, numres)
	if err != nil {
		return nil, err
	}
	return saucenaoJSON(response)
}

// HistoryList 返回最近的搜索历史（limit 可选，缺省 200）。
func (s *Saucenao) HistoryList(ctx context.Context, limit *uint32) ([]contract.SaucenaoSearchHistoryRow, error) {
	if s.service == nil {
		return nil, errSaucenaoUnassembled
	}
	items, err := s.service.HistoryList(ctx, limit)
	if err != nil {
		return nil, err
	}
	if s.allowImage != nil {
		for _, item := range items {
			if item.SourceType == "file" {
				s.allowImage(item.Source)
			}
		}
	}
	return items, nil
}

// HistoryDelete 删除单条搜索历史，返回 `{status,deleted}`。
func (s *Saucenao) HistoryDelete(ctx context.Context, id int64) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errSaucenaoUnassembled
	}
	deleted, err := s.service.HistoryDelete(ctx, id)
	if err != nil {
		return nil, err
	}
	return saucenaoJSON(saucenaoDeleted{Status: "success", Deleted: int64(deleted)})
}

// HistoryClear 清空搜索历史，返回 `{status,deleted}`。
func (s *Saucenao) HistoryClear(ctx context.Context) (json.RawMessage, error) {
	if s.service == nil {
		return nil, errSaucenaoUnassembled
	}
	deleted, err := s.service.HistoryClear(ctx)
	if err != nil {
		return nil, err
	}
	return saucenaoJSON(saucenaoDeleted{Status: "success", Deleted: int64(deleted)})
}

// saucenaoDeleted 是历史删除 / 清空的返回体（Rust `json!({status, deleted})`）。
type saucenaoDeleted struct {
	Status  string `json:"status"`
	Deleted int64  `json:"deleted"`
}

// saucenaoJSON 把领域返回体编成 json/v2 原文（snake_case，字段常驻不省略）。
func saucenaoJSON(value any) (json.RawMessage, error) {
	data, err := jsonv2.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("结果序列化失败: %w", err)
	}
	return json.RawMessage(data), nil
}
