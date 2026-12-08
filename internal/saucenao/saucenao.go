// Package saucenao 实现 SauceNAO 以图识图客户端、响应规范化与搜索历史持久化。
//
// 行为以 Rust `src-tauri/src/saucenao.rs` + `commands/saucenao_cmds.rs` 为规格：
// 端点固定 `https://saucenao.com/search.php`（output_type=2 JSON），单请求 30s
// 超时、无重试、无 cookie（鉴权只走 query 上的 api_key），底层复用 Chrome147
// 指纹传输与系统代理。API Key 属用户凭据：只在内存中拼查询串，不写日志、
// 不进错误文案；网络错误文本先剥离查询串再展示。
//
// 命令层参数校验（来源类型 / 空来源 / numres 区间）也放在这里，绑定层只做转发，
// 保证领域内直接调用时错误文案与 Rust 命令层逐字一致。
package saucenao

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/gbandszxc/pixiv-tool/internal/config"
	"github.com/gbandszxc/pixiv-tool/internal/contract"
	"github.com/gbandszxc/pixiv-tool/internal/store"
)

// SearchEndpoint 是 SauceNAO JSON 搜索端点（GET / POST 共用）。
const SearchEndpoint = "https://saucenao.com/search.php"

// NumresDefault / NumresMax 是结果条数的缺省值与服务端取值上限（1–40）。
const (
	NumresDefault int64 = 16
	NumresMax     int64 = 40
)

// ErrNotConfigured 表示服务依赖未注入；集成装配后不会出现。
var ErrNotConfigured = errors.New("以图识图服务尚未装配")

// SettingsStore 是运行期设置视图。每次搜索都调用 Snapshot 读取当前 Key，
// 用户在设置页改 Key 后立即生效（与 Rust AppState 的 short lock 快照语义一致）。
type SettingsStore interface {
	// Snapshot 返回当前设置快照；调用方只读，不修改返回对象。
	Snapshot() *config.Settings
}

// 单条结果 / 配额 / 搜索返回体：字段名与 Rust serde 输出一致（snake_case），
// 缺失的可选字段输出 null，results 永远是数组（空时 []）。
type (
	// Result 是单条匹配结果。
	Result struct {
		// IndexID 是命中库编号（pixiv=5 / pixivhistorical=6）。
		IndexID int64 `json:"index_id"`
		// IndexName 是库名原样（形如 `Index #5: Pixiv Images - 4933944_s.jpg`）。
		IndexName string `json:"index_name"`
		// Similarity 是相似度（服务端给字符串，parseFloat 失败置 0）。
		Similarity float64 `json:"similarity"`
		// Thumbnail 是签名临时缩略图 URL（会过期，前端直连）。
		Thumbnail string `json:"thumbnail"`
		// IsPixiv 表示 index_id ∈ {5, 6}。
		IsPixiv bool `json:"is_pixiv"`
		// PixivID 是作品 id：data.pixiv_id → ext_urls 回退链；拿不到为 null。
		PixivID *int64 `json:"pixiv_id"`
		// MemberID 是作者 uid：data.member_id → ext_urls 回退链；拿不到为 null。
		MemberID *int64 `json:"member_id"`
		// MemberName / Title 缺失为 null。
		MemberName *string `json:"member_name"`
		Title      *string `json:"title"`
		// ExtURL 是外链（ext_urls[0]），缺失为 null。
		ExtURL *string `json:"ext_url"`
	}

	// Quota 是双窗口配额（short = 每 30 秒 / long = 每 24 小时；剩余量缺省 null）。
	Quota struct {
		ShortLimit     string `json:"short_limit"`
		LongLimit      string `json:"long_limit"`
		ShortRemaining *int64 `json:"short_remaining"`
		LongRemaining  *int64 `json:"long_remaining"`
	}

	// SearchResponse 是 Search 的 Ok 载荷；无顶层 header 时 Quota 为 nil（JSON null）。
	SearchResponse struct {
		Results []Result `json:"results"`
		Quota   *Quota   `json:"quota"`
	}
)

// Option 配置服务的可选依赖。
type Option func(*Service)

// WithSettings 注入运行期设置快照来源（搜索时读取 API Key）。
func WithSettings(settings SettingsStore) Option {
	return func(s *Service) {
		if settings != nil {
			s.settings = settings
		}
	}
}

// WithDB 注入数据库（记录 / 查询搜索历史）。
func WithDB(db *store.DB) Option {
	return func(s *Service) {
		if db != nil {
			s.db = db
		}
	}
}

// WithHTTPClient 替换底层 HTTP 客户端（测试注入或调用方自备指纹传输）。
// 默认客户端为 30s 总超时，注入客户端的超时由调用方负责。
func WithHTTPClient(client *http.Client) Option {
	return func(s *Service) {
		if client != nil {
			s.httpClient = client
		}
	}
}

// WithEndpoint 替换搜索端点（仅测试 / 离线调试使用，生产必须保持官方端点）。
func WithEndpoint(endpoint string) Option {
	return func(s *Service) {
		if endpoint != "" {
			s.endpoint = endpoint
		}
	}
}

// Service 是以图识图领域服务；settings 与 db 由集成单元注入。
type Service struct {
	settings   SettingsStore
	db         *store.DB
	httpClient *http.Client
	endpoint   string

	clientOnce sync.Once
	clientErr  error
}

// New 创建服务；未注入的依赖在方法内按「尚未装配」处理。
func New(opts ...Option) *Service {
	s := &Service{endpoint: SearchEndpoint}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Search 以图识图：sourceType="url" 走 GET `url=`；"file" 走 POST multipart。
// 成功搜索后同步记录一条历史（同 source 覆写置顶）；记录失败只降级打日志。
func (s *Service) Search(ctx context.Context, sourceType string, source string, numres *int64) (*SearchResponse, error) {
	if s == nil {
		return nil, ErrNotConfigured
	}
	// 参数粗校验在前：未配置 key 也先暴露参数错误（与 Rust 命令层顺序一致）。
	if err := validateSearchArgs(sourceType, source, numres); err != nil {
		return nil, err
	}
	apiKey, err := s.apiKey()
	if err != nil {
		return nil, err
	}
	// 命令层已校验区间，clamp 只作直接调用方的防御兜底（Rust 同语义）。
	count := NumresDefault
	if numres != nil {
		count = *numres
	}
	if count < 1 {
		count = 1
	}
	if count > NumresMax {
		count = NumresMax
	}

	client, err := s.client()
	if err != nil {
		return nil, err
	}
	status, body, err := s.perform(ctx, client, sourceType, source, count, apiKey)
	if err != nil {
		return nil, err
	}
	response, err := parseResponse(status, body)
	if err != nil {
		return nil, err
	}
	s.recordHistory(ctx, sourceType, source, len(response.Results))
	return response, nil
}

// HistoryList 返回最新在前的搜索历史；limit 缺省 200（即表内全量），上限同值。
func (s *Service) HistoryList(ctx context.Context, limit *uint32) ([]contract.SaucenaoSearchHistoryRow, error) {
	if s == nil || s.db == nil {
		return nil, ErrNotConfigured
	}
	lim := int64(store.SaucenaoSearchHistoryKeep)
	if limit != nil {
		lim = int64(*limit)
	}
	rows, err := s.db.ListSaucenaoSearchHistory(ctx, lim)
	if err != nil {
		return nil, err
	}
	out := make([]contract.SaucenaoSearchHistoryRow, len(rows))
	for i, row := range rows {
		out[i] = contract.SaucenaoSearchHistoryRow{
			ID:          row.ID,
			SourceType:  row.SourceType,
			Source:      row.Source,
			Label:       row.Label,
			ResultCount: row.ResultCount,
			SearchedAt:  row.SearchedAt,
		}
	}
	return out, nil
}

// HistoryDelete 删除单条搜索历史并返回实际删除条数（0 = id 不存在，幂等）。
func (s *Service) HistoryDelete(ctx context.Context, id int64) (int, error) {
	if s == nil || s.db == nil {
		return 0, ErrNotConfigured
	}
	return s.db.DeleteSaucenaoSearchHistory(ctx, id)
}

// HistoryClear 清空搜索历史并返回清除条数。
func (s *Service) HistoryClear(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, ErrNotConfigured
	}
	return s.db.ClearSaucenaoSearchHistory(ctx)
}

// apiKey 读取并 trim 当前 API Key；空 Key 给设置引导文案（不输出 key 原文）。
func (s *Service) apiKey() (string, error) {
	if s.settings == nil {
		return "", ErrNotConfigured
	}
	var snapshot *config.Settings
	if current := s.settings.Snapshot(); current != nil {
		snapshot = current
	}
	if snapshot == nil {
		// Rust 设置锁读取失败回落 default settings（Key 为空）。
		return "", errors.New("未配置 SauceNAO API Key，请在设置中填写")
	}
	key := strings.TrimSpace(snapshot.SaucenaoAPIKey)
	if key == "" {
		return "", errors.New("未配置 SauceNAO API Key，请在设置中填写")
	}
	return key, nil
}

// validateSearchArgs 复刻 Rust 命令层校验（错误文案逐字一致）。
func validateSearchArgs(sourceType, source string, numres *int64) error {
	if sourceType != "file" && sourceType != "url" {
		return fmt.Errorf("不支持的来源类型: %s（仅 file|url）", sourceType)
	}
	if strings.TrimSpace(source) == "" {
		return errors.New("图片来源不能为空")
	}
	if numres != nil && (*numres < 1 || *numres > NumresMax) {
		return errors.New("numres 必须在 1~40 之间")
	}
	return nil
}
