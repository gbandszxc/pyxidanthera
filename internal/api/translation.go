package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pixiv-tool/internal/agent"
	"github.com/gbandszxc/pixiv-tool/internal/browse"
	"github.com/gbandszxc/pixiv-tool/internal/config"
	"github.com/gbandszxc/pixiv-tool/internal/contract"
	"github.com/gbandszxc/pixiv-tool/internal/filename"
	"github.com/gbandszxc/pixiv-tool/internal/llm"
	"github.com/gbandszxc/pixiv-tool/internal/store"
	"github.com/gbandszxc/pixiv-tool/internal/translate"
	"github.com/gbandszxc/pixiv-tool/internal/translation"
)

// errTranslationUnassembled 是依赖未注入时的统一返回；集成单元注入领域服务后
// 不再出现。
var errTranslationUnassembled = errors.New("pixiv-tool：翻译服务尚未装配")

// TranslationOption 配置翻译服务的可选依赖（领域服务、浏览 API、数据库等）。
type TranslationOption func(*Translation)

// WithTranslationService 注入领域翻译服务（已用 translation.WithSink 接好事件
// 出口，见 NewTranslationEventSink）。
func WithTranslationService(service *translation.TranslationService) TranslationOption {
	return func(s *Translation) { s.service = service }
}

// WithTranslationBrowseAPI 注入固定的浏览领域 API（系列译文整包导出取系列
// 目录用）；测试或复用共享实例时使用。登录态会变化时优先用
// WithTranslationBrowseProvider，避免持有旧 Cookie 的客户端。
func WithTranslationBrowseAPI(browseAPI *browse.API) TranslationOption {
	return func(s *Translation) { s.browseAPI = browseAPI }
}

// TranslationBrowseProvider 返回当前登录态下的浏览 API。生产实现应在每次调用
// 时读取最新 Cookie 重建客户端（与 Rust 每条命令 `build_browse_api` 一致）。
type TranslationBrowseProvider func() (*browse.API, error)

// WithTranslationBrowseProvider 注入按需构造的浏览 API；系列导出每次调用都会
// 重新取一次，登录 / 切号后不会使用过期客户端。
func WithTranslationBrowseProvider(provider TranslationBrowseProvider) TranslationOption {
	return func(s *Translation) { s.browseProvider = provider }
}

// WithTranslationCookies 注入登录态读取器：系列导出前做与 Rust
// `build_browse_api` 相同的登录守卫。
func WithTranslationCookies(loader CookieLoader) TranslationOption {
	return func(s *Translation) { s.cookies = loader }
}

// WithTranslationDB 注入 SQLite 数据库：译文导出文件名从 novels / 浏览历史
// 离线解析（Rust 命令层同源逻辑）。
func WithTranslationDB(db *store.DB) TranslationOption {
	return func(s *Translation) { s.db = db }
}

// WithTranslationKeyReader 注入翻译 API Key 读取器（探测命令的已保存 Key 兜底）；
// 默认走系统凭据库。测试必须注入固定 Key，禁止读写真实凭据。
func WithTranslationKeyReader(reader TranslationKeyReader) TranslationOption {
	return func(s *Translation) { s.keyReader = reader }
}

// WithTranslationHTTPDoer 注入探测命令的 HTTP 传输（默认系统代理 + 禁跟重定向）；
// 测试用假 Doer 离线验证请求形状与错误文案。
func WithTranslationHTTPDoer(doer llm.Doer) TranslationOption {
	return func(s *Translation) { s.httpClient = doer }
}

// TranslationKeyReader 读取已保存的翻译 API Key（*translation.CredentialProvider
// 直接满足）。
type TranslationKeyReader interface {
	// Read 返回 Key 与是否存在；错误文案不得包含 Key 原文。
	Read() (key string, found bool, err error)
}

// translationSeriesExporter 是系列导出的领域能力；生产为 *translation.TranslationService，
// 测试可注入固定结果（不联网）。
type translationSeriesExporter interface {
	ExportSeries(ctx context.Context, api *browse.API, seriesID int64, formats []string) (translation.SeriesExportOutcome, error)
}

// Translation 是整篇小说翻译的绑定服务。
//
// 依赖由集成单元通过选项注入；无参构造合法，全部方法返回「尚未装配」。
type Translation struct {
	service        *translation.TranslationService
	browseAPI      *browse.API
	browseProvider TranslationBrowseProvider
	cookies        CookieLoader
	db             *store.DB
	keyReader      TranslationKeyReader
	httpClient     llm.Doer

	// seriesExporter 是测试替换点；nil 时使用 service。
	seriesExporter translationSeriesExporter
}

// NewTranslation 创建翻译服务；选项由集成单元注入。
func NewTranslation(opts ...TranslationOption) *Translation {
	s := &Translation{keyReader: translation.NewKeyringCredentials()}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// domain 返回领域服务；未注入时统一返回「尚未装配」。
func (s *Translation) domain() (*translation.TranslationService, error) {
	if s == nil || s.service == nil {
		return nil, errTranslationUnassembled
	}
	return s.service, nil
}

// Start 启动（或加入）整篇翻译；立即返回 Job 快照，后台任务继续执行。
func (s *Translation) Start(ctx context.Context, novel contract.NovelInput, force bool) (contract.StartResponse, error) {
	service, err := s.domain()
	if err != nil {
		return contract.StartResponse{}, err
	}
	snapshot, err := service.Start(ctx, novel, force)
	if err != nil {
		return contract.StartResponse{}, err
	}
	return contract.StartResponse{
		Job:                   snapshot,
		AlreadyTargetLanguage: snapshot.AlreadyTargetLanguage,
	}, nil
}

// Jobs 返回任务列表（内存索引 + 磁盘扫描，含重启后的 interrupted）。
func (s *Translation) Jobs(ctx context.Context) (contract.JobList, error) {
	service, err := s.domain()
	if err != nil {
		return contract.JobList{}, err
	}
	return service.Jobs(ctx), nil
}

// Status 返回单个任务状态快照。
func (s *Translation) Status(ctx context.Context, jobID string) (contract.TranslationJobSnapshot, error) {
	service, err := s.domain()
	if err != nil {
		return contract.TranslationJobSnapshot{}, err
	}
	return service.Snapshot(ctx, jobID)
}

// Result 返回阅读器结果：优先已完成 v2 Job，其次 v1 只读缓存（partial）；都没有时返回 null。
func (s *Translation) Result(ctx context.Context, novelID int64) (*contract.TranslationResult, error) {
	service, err := s.domain()
	if err != nil {
		return nil, err
	}
	return service.Result(ctx, novelID)
}

// Export 把最新已完成 v2 译文渲染为 txt / md 写入输出目录 novel/，返回写入的文件路径列表。
func (s *Translation) Export(ctx context.Context, novelID int64, formats []string) ([]string, error) {
	service, err := s.domain()
	if err != nil {
		return nil, err
	}
	return service.ExportTranslation(ctx, novelID, formats, s.exportNaming(ctx, novelID))
}

// exportNaming 离线解析导出命名（Rust `novel_translation_export` 命令层逻辑）：
// novels 表完整行 → 模板命名；browse_history 标题 → 现行命名；都没有 → nil。
// 数据库未装配或查询失败按「没有本地信息」处理（与 Rust `Option` 语义一致）。
func (s *Translation) exportNaming(ctx context.Context, novelID int64) *translation.TranslationExportNaming {
	if s.db == nil {
		return nil
	}
	if row, err := s.db.GetNovel(ctx, novelID); err == nil && row != nil {
		pageCount := int64(1)
		if row.PageCount != nil {
			pageCount = *row.PageCount
		}
		authorName := ""
		if row.AuthorName != nil {
			authorName = *row.AuthorName
		}
		return &translation.TranslationExportNaming{
			Meta: filename.ExportMeta{
				NovelID:     row.NovelID,
				Title:       row.Title,
				PageCount:   pageCount,
				SeriesOrder: row.SeriesOrder,
				UserName:    authorName,
				UserID:      row.AuthorID,
				SeriesID:    row.SeriesID,
			},
			Templated: true,
		}
	}
	if title, err := s.db.BrowseHistoryTitle(ctx, "novel", novelID); err == nil {
		return &translation.TranslationExportNaming{
			Meta: filename.ExportMeta{
				NovelID:   novelID,
				Title:     title,
				PageCount: 1,
			},
			Templated: false,
		}
	}
	return nil
}

// ExportSeries 联网取系列目录并校验全系列每话均有同语言已完成译文，按格式拼接整包写入
// novel/。成功返回路径数组；译文不完整时同样走成功通道，返回
// `{"error":{"code":"translation_incomplete","field":"seriesId","message":…}}`。
func (s *Translation) ExportSeries(ctx context.Context, seriesID int64, formats []string) (json.RawMessage, error) {
	service, err := s.domain()
	if err != nil {
		return nil, err
	}
	if err := s.checkSeriesLogin(); err != nil {
		return nil, err
	}
	exporter := s.seriesExporter
	if exporter == nil {
		exporter = service
	}
	browseAPI := s.browseAPI
	if s.browseProvider != nil {
		if browseAPI, err = s.browseProvider(); err != nil {
			return nil, err
		}
	}
	outcome, err := exporter.ExportSeries(ctx, browseAPI, seriesID, formats)
	if err != nil {
		return nil, err
	}
	return translationSeriesPayload(outcome)
}

// checkSeriesLogin 复刻 Rust `build_browse_api` 的登录守卫：未登录文案含「登录」
// 关键字，前端据此弹登录窗。未注入 Cookie 读取器时跳过（测试 / 离线装配）。
func (s *Translation) checkSeriesLogin() error {
	if s.cookies == nil {
		return nil
	}
	cookies, err := s.cookies.Load()
	if err != nil {
		return err
	}
	if cookies["PHPSESSID"] == "" {
		return errors.New(browse.NotLoggedIn)
	}
	return nil
}

// translationSeriesPayload 把系列导出结果映射为命令层载荷：
// 已写出 → 路径数组；不完整 → 结构化 `translation_incomplete`（field 逐字
// `seriesId`）。
func translationSeriesPayload(outcome translation.SeriesExportOutcome) (json.RawMessage, error) {
	if outcome.Kind == translation.SeriesExportIncomplete {
		payload := struct {
			Error struct {
				Code    string `json:"code"`
				Field   string `json:"field"`
				Message string `json:"message"`
			} `json:"error"`
		}{}
		payload.Error.Code = "translation_incomplete"
		payload.Error.Field = "seriesId"
		payload.Error.Message = outcome.Message
		raw, err := jsonv2.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("序列化系列导出结果失败：%w", err)
		}
		return json.RawMessage(raw), nil
	}
	paths := outcome.Paths
	if paths == nil {
		paths = []string{}
	}
	raw, err := jsonv2.Marshal(paths)
	if err != nil {
		return nil, fmt.Errorf("序列化系列导出路径失败：%w", err)
	}
	return json.RawMessage(raw), nil
}

// Confirm 提交用户对术语与风格的确认，解除 Job 的等待确认状态。
func (s *Translation) Confirm(ctx context.Context, jobID string, terms []contract.ConstraintTermEdit, style string) error {
	service, err := s.domain()
	if err != nil {
		return err
	}
	return service.Confirm(ctx, jobID, translation.ConstraintEdit{Terms: terms, Style: style})
}

// Pause 暂停运行中的 Job。
func (s *Translation) Pause(ctx context.Context, jobID string) error {
	service, err := s.domain()
	if err != nil {
		return err
	}
	return service.Pause(ctx, jobID)
}

// Resume 恢复已暂停 / 需要处理的 Job。
func (s *Translation) Resume(ctx context.Context, jobID string) error {
	service, err := s.domain()
	if err != nil {
		return err
	}
	return service.Resume(ctx, jobID)
}

// SkipChunks 跳过指定块（如内容政策被拒），不计入翻译 / 审查目标。
func (s *Translation) SkipChunks(ctx context.Context, jobID string, chunkIDs []string) error {
	service, err := s.domain()
	if err != nil {
		return err
	}
	return service.SkipChunks(ctx, jobID, chunkIDs)
}

// GrantBudget 追加手动模型调用预算，返回更新后的预算快照。
func (s *Translation) GrantBudget(ctx context.Context, jobID string, amount uint32) (contract.BudgetSnapshot, error) {
	service, err := s.domain()
	if err != nil {
		return contract.BudgetSnapshot{}, err
	}
	return service.GrantBudget(ctx, jobID, amount)
}

// Cancel 取消 Job（终态）。
func (s *Translation) Cancel(ctx context.Context, jobID string) error {
	service, err := s.domain()
	if err != nil {
		return err
	}
	return service.Cancel(ctx, jobID)
}

// Delete 删除 Job 及其产物目录。
func (s *Translation) Delete(ctx context.Context, jobID string) error {
	service, err := s.domain()
	if err != nil {
		return err
	}
	return service.Delete(ctx, jobID)
}

// Preview 返回单块原文 / 译文对照（只读）。
func (s *Translation) Preview(ctx context.Context, jobID string, chunkID string) (contract.ChunkPreview, error) {
	service, err := s.domain()
	if err != nil {
		return contract.ChunkPreview{}, err
	}
	return service.Preview(ctx, jobID, chunkID)
}

// Constraints 返回约束浮层的只读视图（不产生副作用，也不阻塞运行中的 Job）。
func (s *Translation) Constraints(ctx context.Context, jobID string) (contract.ConstraintsView, error) {
	service, err := s.domain()
	if err != nil {
		return contract.ConstraintsView{}, err
	}
	return service.Constraints(ctx, jobID)
}

// Issues 返回全部单块审查问题的汇总。
func (s *Translation) Issues(ctx context.Context, jobID string) (contract.IssuesView, error) {
	service, err := s.domain()
	if err != nil {
		return contract.IssuesView{}, err
	}
	return service.Issues(ctx, jobID)
}

// SetDiagnostic 打开 / 关闭会话级详细诊断，返回当前开关状态。
func (s *Translation) SetDiagnostic(ctx context.Context, enabled bool) (bool, error) {
	service, err := s.domain()
	if err != nil {
		return false, err
	}
	return service.SetDiagnostic(enabled), nil
}

// DiagnosticStatus 返回会话级详细诊断开关状态。
func (s *Translation) DiagnosticStatus(ctx context.Context) (bool, error) {
	service, err := s.domain()
	if err != nil {
		return false, err
	}
	return service.Diagnostic(), nil
}

// translationDiagnosticsPayload 是维护页「翻译」分类的诊断快照形状（不含正文，
// by_state 与 Rust BTreeMap 同语义）。
type translationDiagnosticsPayload struct {
	Generation uint64            `json:"generation"`
	Active     int               `json:"active"`
	Jobs       int               `json:"jobs"`
	ByState    map[string]uint32 `json:"by_state"`
}

// Diagnostics 返回诊断快照（Job 索引 / 世代 / 活跃任务等 JSON）。
func (s *Translation) Diagnostics(ctx context.Context) (json.RawMessage, error) {
	service, err := s.domain()
	if err != nil {
		return nil, err
	}
	list := service.Jobs(ctx)
	byState := make(map[string]uint32, len(list.Jobs))
	for _, job := range list.Jobs {
		byState[string(job.State)]++
	}
	generation := uint64(0)
	if ref := service.Generation(); ref != nil {
		generation = ref.Get()
	}
	raw, err := jsonv2.Marshal(translationDiagnosticsPayload{
		Generation: generation,
		Active:     service.ActiveJobs(),
		Jobs:       len(list.Jobs),
		ByState:    byState,
	})
	if err != nil {
		return nil, fmt.Errorf("序列化翻译诊断信息失败：%w", err)
	}
	return json.RawMessage(raw), nil
}

// Get 读取 v1 只读译文缓存（bible + pages）。
//
// 输入校验与 Rust `pages(&novel)` 同规则；没有缓存时返回空书（bible 空、
// pages 空对象），损坏文件按「无缓存」处理——内部 translate 兼容层以
// ReadLatestBook 容错读取最新可读版本。
func (s *Translation) Get(ctx context.Context, novel contract.NovelInput) (contract.TranslationBook, error) {
	service, err := s.domain()
	if err != nil {
		return contract.TranslationBook{}, err
	}
	if err := validateLegacyNovelInput(novel); err != nil {
		return contract.TranslationBook{}, err
	}
	book, found, err := translate.ReadLatestBook(service.Paths().DataDir, novel.NovelID)
	if err != nil {
		return contract.TranslationBook{}, err
	}
	if !found {
		return emptyTranslationBook(), nil
	}
	return book.ToContractBook(), nil
}

// validateLegacyNovelInput 复刻 Rust `pages(&novel)` 的上限校验（逐字错误文案）。
func validateLegacyNovelInput(novel contract.NovelInput) error {
	if novel.NovelID <= 0 ||
		len(novel.Content) > 8_000_000 ||
		len(novel.Title) > 4096 ||
		len(novel.Description) > 65_536 ||
		len(novel.Tags) > 100 {
		return errors.New("小说翻译输入无效或过大")
	}
	for _, tag := range novel.Tags {
		if len(tag) > 1024 {
			return errors.New("小说翻译输入无效或过大")
		}
	}
	return nil
}

// emptyTranslationBook 返回 Rust `TranslationBook::default()` 的线上形状：
// terms 与 pages 都是空集合而不是 null。
func emptyTranslationBook() contract.TranslationBook {
	return contract.TranslationBook{
		Bible: contract.StoryBible{Terms: []contract.Term{}},
		Pages: map[uint32][]contract.TranslatedLine{},
	}
}

// Models 用设置草稿探测翻译服务，返回可用模型列表。
func (s *Translation) Models(ctx context.Context, probe contract.TranslationProbe) ([]string, error) {
	if _, err := s.domain(); err != nil {
		return nil, err
	}
	format, _, key, err := s.prepareProbe(probe)
	if err != nil {
		return nil, err
	}
	modelsURL, err := translationModelsEndpoint(probe.APIURL, format)
	if err != nil {
		return nil, err
	}
	// 与 Rust 一致：获取模型列表固定 30 秒超时，与设置里的翻译超时无关。
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, errors.New("翻译 API URL 无效")
	}
	applyTranslationProbeAuth(request, format, key, modelsURL)
	response, err := s.doer().Do(request)
	if err != nil {
		return nil, errors.New("无法获取模型列表，请检查 URL 和网络，或手动填写模型 ID")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf(
			"翻译服务返回 HTTP %d：%s；部分服务不提供 /models 列表，可手动填写模型 ID",
			response.StatusCode, translationHTTPStatusHint(response.StatusCode),
		)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, translationMaxTextBytes+1))
	if err != nil {
		return nil, errors.New("读取翻译响应失败")
	}
	if len(raw) > translationMaxTextBytes {
		return nil, errors.New("翻译响应过大")
	}
	var root any
	if err := jsonv2.Unmarshal(raw, &root); err != nil {
		return nil, errors.New("翻译服务返回格式无效")
	}
	return parseTranslationModels(root)
}

// Test 用设置草稿检测翻译接口是否可用；失败返回中文错误。
func (s *Translation) Test(ctx context.Context, probe contract.TranslationProbe) error {
	if _, err := s.domain(); err != nil {
		return err
	}
	timeout := translationProbeTimeout(probe.TimeoutSeconds)
	format, extra, key, err := s.prepareProbe(probe)
	if err != nil {
		return err
	}
	if strings.TrimSpace(probe.Model) == "" {
		return errors.New("请先填写或选择模型 ID")
	}
	endpoint, err := llm.CompletionEndpoint(probe.APIURL, format)
	if err != nil {
		return err
	}
	client, err := llm.New(llm.Options{
		Format:      format,
		Endpoint:    endpoint,
		Model:       probe.Model,
		APIKey:      key,
		Timeout:     time.Duration(timeout) * time.Second,
		IdleTimeout: time.Duration(timeout) * time.Second,
		Session:     llm.SessionID(translationProbeSessionSeed),
		HTTPClient:  s.doer(),
	})
	if err != nil {
		return err
	}

	// 提示词与用户输入逐字对照 Rust `translation_test`；`json!("…").to_string()`
	// 会把用户文本包成带引号的 JSON 字符串，故这里同样保留首尾引号。
	const systemPrompt = `这是连接检测。仅返回 JSON 对象 {"ok":true}，不输出其他文字。`
	userText := `"请确认服务可用。"`
	defaults := llm.RequestDefaults(extra, format, len([]rune(systemPrompt))+len([]rune(userText)))
	storeFalse := false
	request := llm.Request{
		System:           systemPrompt,
		Messages:         []llm.Message{{Role: llm.RoleUser, Text: userText}},
		MaxTokens:        defaults.MaxTokens,
		AdditionalParams: defaults.AdditionalParams,
	}
	if format != llm.FormatAnthropic {
		// Rust request_body 对 Chat / Responses 显式下发 store:false。
		request.Store = &storeFalse
	}
	stream, err := client.Stream(ctx, request)
	if err != nil {
		return translationProbeError(err, timeout)
	}
	defer stream.Close()

	var text strings.Builder
	var usage llm.Usage
	hasUsage := false
	done := false
	for {
		event, nextErr := stream.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return translationProbeError(nextErr, timeout)
		}
		switch event.Kind {
		case llm.EventTextDelta:
			if text.Len()+len(event.Text) > translationMaxTextBytes {
				return errors.New("翻译响应过大")
			}
			text.WriteString(event.Text)
		case llm.EventUsage:
			usage = event.Usage
			hasUsage = true
		case llm.EventDone:
			done = true
		}
	}
	if !done {
		return errors.New("翻译响应流中断（长请求可能被网络切断），请重试本页翻译")
	}
	if hasUsage {
		slog.Info("连接检测 token 用量",
			"input", usage.Input, "output", usage.Output, "total", usage.Input+usage.Output)
	}
	result, err := parseTranslationModelJSON(text.String())
	if err != nil {
		return err
	}
	object, _ := result.(map[string]any)
	if ok, _ := object["ok"].(bool); !ok {
		return errors.New("服务已响应，但未返回预期 JSON，请调整高级配置或更换模型")
	}
	return nil
}

// translationProbeSessionSeed 是探测请求的固定会话种子（与 Rust 相同）。
const translationProbeSessionSeed = "pixiv-tool-probe"

// translationMaxTextBytes 是单次模型响应正文上限（与 Rust 相同，4 MB）。
const translationMaxTextBytes = 4_000_000

// doer 返回探测用 HTTP 传输：默认系统代理、禁跟重定向。
func (s *Translation) doer() llm.Doer {
	if s.httpClient != nil {
		return s.httpClient
	}
	return llm.DefaultDoer()
}

// prepareProbe 校验设置草稿并读取 API Key（与 Rust `probe_client` 同序）：
// 协议 → API URL → 模型 ID → 高级 JSON → Key。
func (s *Translation) prepareProbe(probe contract.TranslationProbe) (llm.Format, map[string]any, string, error) {
	format, err := llm.ResolveFormat(probe.Format)
	if err != nil {
		return "", nil, "", err
	}
	if _, err := llm.CompletionEndpoint(probe.APIURL, format); err != nil {
		return "", nil, "", err
	}
	if len(probe.Model) > 256 || translationHasControlRune(probe.Model) {
		return "", nil, "", errors.New("翻译模型 ID 无效")
	}
	extraValue, err := translationProbeExtra(probe.Extra)
	if err != nil {
		return "", nil, "", err
	}
	if err := llm.ValidateExtra(extraValue, format); err != nil {
		return "", nil, "", err
	}
	extra, _ := extraValue.(map[string]any)
	if extra == nil {
		extra = map[string]any{}
	}
	key, err := s.probeAPIKey(probe.APIKey)
	if err != nil {
		return "", nil, "", err
	}
	return format, extra, key, nil
}

// translationProbeExtra 解析草稿高级 JSON；缺省按空对象（Rust serde default）。
func translationProbeExtra(raw json.RawMessage) (any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var value any
	if err := jsonv2.Unmarshal(raw, &value); err != nil {
		return nil, errors.New("翻译高级 JSON 必须是对象")
	}
	return value, nil
}

// probeAPIKey 取草稿里的 Key（去空白）；草稿未提供时读已保存凭据。
func (s *Translation) probeAPIKey(draft *string) (string, error) {
	var key string
	if draft != nil {
		key = strings.TrimSpace(*draft)
	} else {
		if s.keyReader == nil {
			return "", errors.New("请先配置翻译 API Key")
		}
		stored, found, err := s.keyReader.Read()
		if err != nil {
			return "", err
		}
		if found {
			key = stored
		}
	}
	if key == "" {
		return "", errors.New("请先配置翻译 API Key")
	}
	if len(key) > 8192 || translationHasControlRune(key) {
		return "", errors.New("翻译 API Key 格式无效")
	}
	return key, nil
}

// translationProbeTimeout 把草稿超时收敛到合法区间：0 视为设置页默认值。
func translationProbeTimeout(seconds int64) int64 {
	if seconds == 0 {
		seconds = config.DefaultTranslationTimeoutSeconds
	}
	if seconds < config.TranslationTimeoutMinSeconds {
		seconds = config.TranslationTimeoutMinSeconds
	}
	if seconds > config.TranslationTimeoutMaxSeconds {
		seconds = config.TranslationTimeoutMaxSeconds
	}
	return seconds
}

// translationModelsEndpoint 由完成端点推导 `/models`（Rust `models_url`）：
// 剥掉当前协议的端点后缀，再拼 `/models`。
func translationModelsEndpoint(baseURL string, format llm.Format) (string, error) {
	endpoint, err := llm.CompletionEndpoint(baseURL, format)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", errors.New("翻译 API URL 无效")
	}
	suffix := format.EndpointSuffix()
	if suffix == "" || !strings.HasSuffix(parsed.Path, suffix) {
		return "", errors.New("翻译 API URL 无效")
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, suffix) + "/models"
	parsed.RawPath = ""
	return parsed.String(), nil
}

// applyTranslationProbeAuth 按协议设置鉴权头（Rust `authorized`），opencode 系
// 网关额外带稳定会话标识。
func applyTranslationProbeAuth(request *http.Request, format llm.Format, key, endpoint string) {
	if format == llm.FormatAnthropic {
		request.Header.Set("x-api-key", key)
		request.Header.Set("anthropic-version", llm.AnthropicVersion)
	} else {
		request.Header.Set("authorization", "Bearer "+key)
	}
	if name, value, ok := llm.SessionHeaderFor(endpoint, llm.SessionID(translationProbeSessionSeed)); ok {
		request.Header.Set(name, value)
	}
}

// parseTranslationModels 解析 `/models` 响应（Rust `parse_models`）：data 必须是
// 数组、至多 2000 项；id 过滤后排序去重，空列表报错。
func parseTranslationModels(root any) ([]string, error) {
	object, _ := root.(map[string]any)
	data, ok := object["data"].([]any)
	if !ok {
		return nil, errors.New("服务未返回兼容的模型列表，可手动填写模型 ID")
	}
	if len(data) > 2000 {
		return nil, errors.New("模型列表超过 2000 项，请手动填写模型 ID")
	}
	models := make([]string, 0, len(data))
	for _, item := range data {
		entry, _ := item.(map[string]any)
		id, ok := entry["id"].(string)
		if !ok || strings.TrimSpace(id) == "" || len(id) > 256 || translationHasControlRune(id) {
			continue
		}
		models = append(models, id)
	}
	sort.Strings(models)
	models = slices.Compact(models)
	if len(models) == 0 {
		return nil, errors.New("服务未返回可选模型，可手动填写模型 ID")
	}
	return models, nil
}

// parseTranslationModelJSON 解析模型输出：去掉可选 ``` 围栏后要求合法 JSON
// （Rust `parse_model_json`）。
func parseTranslationModelJSON(text string) (any, error) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "```") {
		index := strings.Index(trimmed, "\n")
		if index < 0 {
			return nil, errors.New("模型 JSON 代码块不完整")
		}
		tail, ok := strings.CutSuffix(trimmed[index+1:], "```")
		if !ok {
			return nil, errors.New("模型 JSON 代码块不完整")
		}
		trimmed = strings.TrimSpace(tail)
	}
	var value any
	if err := jsonv2.Unmarshal([]byte(trimmed), &value); err != nil {
		return nil, errors.New("模型未返回合法 JSON，请重试或更换模型")
	}
	return value, nil
}

// translationProbeError 把模型客户端错误映射为 Rust v1 探测命令的中文文案。
func translationProbeError(err error, timeoutSeconds int64) error {
	var apiErr *llm.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Kind {
		case llm.ErrorHTTP:
			return fmt.Errorf("翻译服务返回 HTTP %d：%s", apiErr.Status, translationHTTPStatusHint(apiErr.Status))
		case llm.ErrorStream:
			if apiErr.Code == "1301" {
				return errors.New("翻译服务因内容审核拒绝本页（错误码 1301），未保存本次译文")
			}
			return errors.New("模型请求失败，请检查模型 ID 与高级 JSON 后重试")
		case llm.ErrorProtocol:
			return errors.New("模型未返回合法 JSON，请重试或更换模型")
		}
	}
	if translationIsTimeout(err) {
		return fmt.Errorf("翻译请求超时（%d 秒），可降低思考深度或调大设置里的翻译超时", timeoutSeconds)
	}
	if errors.Is(err, llm.ErrStreamTruncated) {
		return errors.New("翻译响应流中断（长请求可能被网络切断），请重试本页翻译")
	}
	if errors.As(err, &apiErr) {
		return fmt.Errorf("无法连接翻译服务（%s），请检查 URL 与网络/代理设置", translationTransportHint(err))
	}
	return err
}

// translationIsTimeout 判定超时：ctx 截止或底层 net 错误超时。
func translationIsTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr interface{ Timeout() bool }
	return errors.As(err, &netErr) && netErr.Timeout()
}

// translationTransportHint 把连接失败归类为可排查的成因（Rust `transport_hint`）。
func translationTransportHint(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "no such host"), strings.Contains(text, "dns"):
		return "域名解析失败"
	case strings.Contains(text, "proxy"):
		return "代理连接失败"
	case strings.Contains(text, "connection reset"), strings.Contains(text, "reset by peer"):
		return "连接被重置"
	case strings.Contains(text, "tls"), strings.Contains(text, "x509"),
		strings.Contains(text, "certificate"), strings.Contains(text, "handshake"):
		return "TLS 握手失败"
	case strings.Contains(text, "connection refused"), strings.Contains(text, "connect"):
		return "无法建立连接"
	default:
		return "连接失败"
	}
}

// translationHTTPStatusHint 是状态码 → 排查方向（Rust `http_status_hint`）。
func translationHTTPStatusHint(status int) string {
	switch {
	case status == 401 || status == 403:
		return "请检查 API Key 是否有效"
	case status == 404:
		return "请检查 API URL 与模型 ID"
	case status == 429:
		return "请求过于频繁或额度不足，请稍后重试"
	case status >= 400 && status <= 499:
		return "请检查模型 ID、高级 JSON 与请求参数"
	default:
		return "服务端暂时不可用，请稍后重试"
	}
}

// translationHasControlRune 报告字符串是否含控制字符（Rust `char::is_control`）。
func translationHasControlRune(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// TranslationEventSink 把领域层的 Job 事件适配到主窗口的 `translation:job`
// 事件，并按设置实时开关接系统通知（ADR 0046）。
//
// 只 Emit 到主窗口，禁止 Broadcast：登录窗 / reCAPTCHA 窗加载第三方页面，
// 广播会把翻译预览泄露给第三方页面 JS。主窗口在 App.WhenReady 之后才存在，
// 因此窗口通过 provider 延迟解析，事件先于窗口创建时静默丢弃。
type TranslationEventSink struct {
	window   func() *mygo.Window
	settings translation.SettingsProvider
	// deliver / notify 是测试替换点；nil 时分别走主窗口 Emit 与系统通知。
	deliver func(contract.JobEvent) error
	notify  func(agent.SystemNotification)
}

// NewTranslationEventSink 创建翻译事件出口；window 返回主窗口（可为 nil），
// settings 用于实时读取 notifications_enabled（*settings.Service 直接满足）。
func NewTranslationEventSink(window func() *mygo.Window, settings translation.SettingsProvider) *TranslationEventSink {
	return &TranslationEventSink{window: window, settings: settings}
}

// 编译期接口断言：事件出口必须满足领域层的事件接口。
var _ agent.EventSink = (*TranslationEventSink)(nil)

// Emit 实现 agent.EventSink：只发给注入的主窗口，窗口未就绪时丢弃。
func (s *TranslationEventSink) Emit(event contract.JobEvent) {
	if s == nil {
		return
	}
	if s.deliver != nil {
		_ = s.deliver(event)
		return
	}
	if s.window == nil {
		return
	}
	if window := s.window(); window != nil {
		// 前端未监听 / 窗口已关闭不算错误，静默丢弃（与任务事件同策略）。
		_ = JobEvent.Emit(window, event)
	}
}

// Log 实现 agent.EventSink：按统一格式写结构化日志（不含正文与凭据）。
func (s *TranslationEventSink) Log(level slog.Level, scope agent.JobScope, role agent.Role, phase agent.Phase, chunk string, event string, fields []slog.Attr) {
	slog.Log(context.Background(), level, agent.LogLine(scope, role, phase, chunk, event, fields))
}

// Notify 实现系统通知：开关实时读设置，关闭时直接丢弃。
func (s *TranslationEventSink) Notify(notification agent.SystemNotification) {
	if s == nil {
		return
	}
	if s.settings != nil {
		if snapshot := s.settings.Snapshot(); snapshot != nil && !snapshot.NotificationsEnabled {
			return
		}
	}
	if s.notify != nil {
		s.notify(notification)
		return
	}
	if s.window == nil || s.window() == nil {
		return
	}
	if notification.Title == "" && notification.Body == "" {
		return
	}
	desktop := mygo.NewNotification(mygo.NotificationOptions{
		Title: notification.Title,
		Body:  notification.Body,
	})
	if err := desktop.Show(); err != nil {
		slog.Warn("发送翻译系统通知失败", "error", err)
	}
}
