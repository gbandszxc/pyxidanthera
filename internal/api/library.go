package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/crawl"
	"github.com/gbandszxc/Pyxidanthera/internal/filename"
	"github.com/gbandszxc/Pyxidanthera/internal/paths"
	"github.com/gbandszxc/Pyxidanthera/internal/pixiv"
	"github.com/gbandszxc/Pyxidanthera/internal/platform"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// errLibraryUnassembled 是依赖未注入时的统一返回。
var errLibraryUnassembled = errors.New("Pyxidanthera：文库服务尚未装配")

// notLoggedInMessage 是浏览类接口的登录守卫文案（前端以「登录」关键字识别并
// 弹登录窗），与 Rust `NOT_LOGGED_IN` 逐字一致。
const notLoggedInMessage = "未登录或登录态已失效，请先登录"

// LibraryOption 配置文库服务的可选依赖。
type LibraryOption func(*Library)

// WithLibraryDB 注入 SQLite 数据库。
func WithLibraryDB(db *store.DB) LibraryOption {
	return func(s *Library) { s.db = db }
}

// WithLibraryPaths 注入应用路径（output_dir 锚定根与 DataDir）。
func WithLibraryPaths(p paths.Paths) LibraryOption {
	return func(s *Library) { s.paths = p }
}

// WithLibraryCookies 注入登录态读取器（creds.CookieStore）。
func WithLibraryCookies(loader CookieLoader) LibraryOption {
	return func(s *Library) { s.cookies = loader }
}

// WithLibrarySettings 注入设置快照读取器。
func WithLibrarySettings(source SettingsSource) LibraryOption {
	return func(s *Library) { s.settings = source }
}

// WithLibraryReveal 注入「在文件管理器中定位文件」（测试替身；缺省用平台实现）。
func WithLibraryReveal(reveal func(path string) error) LibraryOption {
	return func(s *Library) {
		if reveal != nil {
			s.reveal = reveal
		}
	}
}

// WithLibraryOpenDir 注入「在文件管理器中打开目录」（测试替身；缺省用平台实现）。
func WithLibraryOpenDir(open func(dir string) error) LibraryOption {
	return func(s *Library) {
		if open != nil {
			s.openDir = open
		}
	}
}

// Library 是本地文库（小说 / 插画）的删除、打开与逐页保存绑定服务。
type Library struct {
	db       *store.DB
	paths    paths.Paths
	cookies  CookieLoader
	settings SettingsSource

	reveal  func(path string) error
	openDir func(dir string) error
}

// NewLibrary 创建文库服务；选项由集成单元注入。
func NewLibrary(opts ...LibraryOption) *Library {
	s := &Library{
		reveal:  platform.RevealInFileManager,
		openDir: platform.OpenDirInFileManager,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// NovelDelete 删除单本小说；deleteFile 同时删除已下载文件。
func (s *Library) NovelDelete(ctx context.Context, novelID int64, deleteFile bool) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	if _, err := s.db.GetNovel(ctx, novelID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return marshalLibrary(libraryErrorResponse{Error: "小说不存在"})
		}
		return nil, err
	}
	if _, err := s.db.DeleteNovels(ctx, []int64{novelID}, deleteFile); err != nil {
		return nil, err
	}
	return marshalLibrary(libraryStatusResponse{Status: "success"})
}

// NovelsBatchDelete 批量删除小说。
func (s *Library) NovelsBatchDelete(ctx context.Context, novelIDs []int64, deleteFile bool) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	if len(novelIDs) == 0 {
		return marshalLibrary(libraryErrorResponse{Error: "novel_ids 不能为空"})
	}
	deleted, err := s.db.DeleteNovels(ctx, novelIDs, deleteFile)
	if err != nil {
		return nil, err
	}
	return marshalLibrary(libraryDeletedResponse{Status: "success", Deleted: deleted})
}

// NovelsDeleteAll 删除全部小说。
func (s *Library) NovelsDeleteAll(ctx context.Context, deleteFile bool) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	deleted, err := s.db.DeleteAllNovels(ctx, deleteFile)
	if err != nil {
		return nil, err
	}
	return marshalLibrary(libraryDeletedResponse{Status: "success", Deleted: deleted})
}

// IllustrationDelete 删除单个插画作品。
func (s *Library) IllustrationDelete(ctx context.Context, artworkID int64, deleteFile bool) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	if _, err := s.db.GetIllustration(ctx, artworkID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return marshalLibrary(libraryErrorResponse{Error: "插画记录不存在"})
		}
		return nil, err
	}
	if _, err := s.db.DeleteIllustrations(ctx, []int64{artworkID}, deleteFile); err != nil {
		return nil, err
	}
	return marshalLibrary(libraryStatusResponse{Status: "success"})
}

// IllustrationsBatchDelete 批量删除插画作品。
func (s *Library) IllustrationsBatchDelete(ctx context.Context, artworkIDs []int64, deleteFile bool) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	if len(artworkIDs) == 0 {
		return marshalLibrary(libraryErrorResponse{Error: "illustration_ids 不能为空"})
	}
	deleted, err := s.db.DeleteIllustrations(ctx, artworkIDs, deleteFile)
	if err != nil {
		return nil, err
	}
	return marshalLibrary(libraryDeletedResponse{Status: "success", Deleted: deleted})
}

// IllustrationsDeleteAll 删除全部插画作品。
func (s *Library) IllustrationsDeleteAll(ctx context.Context, deleteFile bool) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	deleted, err := s.db.DeleteAllIllustrations(ctx, deleteFile)
	if err != nil {
		return nil, err
	}
	return marshalLibrary(libraryDeletedResponse{Status: "success", Deleted: deleted})
}

// OpenNovelFile 在系统文件管理器中定位小说文件。
//
// kind ∈ {txt, md, epub} 可选：缺省 / txt / md 走「txt 优先 md 兜底」链
// （epub 不插队）；epub 仅读 novels.epub_path，缺失或文件不存在 →
// `{"error":"文件不存在"}`，不开下载目录兜底。
func (s *Library) OpenNovelFile(ctx context.Context, novelID int64, kind *string) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	novel, err := s.db.GetNovel(ctx, novelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return marshalLibrary(libraryErrorResponse{Error: "小说不存在"})
		}
		return nil, err
	}
	settings := s.settingsSnapshot()
	baseOutputDir := paths.AnchorOutputDir(settings.OutputDir, s.paths.DataDir)
	novelDir := filepath.Join(baseOutputDir, "novel")

	if kind != nil && *kind == "epub" {
		recorded := ""
		if novel.EpubPath != nil {
			recorded = *novel.EpubPath
		}
		var candidate string
		if recorded != "" && fileExists(recorded) {
			candidate = recorded
		} else if name := fileNameOf(recorded); name != "" {
			// 记录路径被移走时，按当前 novel 目录下的同名文件兜底。
			fallback := filepath.Join(novelDir, name)
			if fileExists(fallback) {
				candidate = fallback
			}
		}
		if candidate == "" {
			return marshalLibrary(libraryErrorResponse{Error: "文件不存在"})
		}
		if err := s.reveal(candidate); err != nil {
			return marshalLibrary(libraryErrorResponse{Error: err.Error()})
		}
		return marshalLibrary(libraryStatusResponse{Status: "success"})
	}

	// 缺省 / txt / md（未知 kind 宽容回落默认链）：txt 优先 md 兜底。
	candidates := []string{stringValue(novel.TxtPath), stringValue(novel.MdPath)}

	// 1. 优先尝试定位已有文件。
	for _, path := range candidates {
		if path != "" && fileExists(path) {
			if err := s.reveal(path); err == nil {
				return marshalLibrary(libraryStatusResponse{Status: "success"})
			}
		}
	}
	// 2. 检查当前 novel 目录下是否存在同名文件。
	for _, path := range candidates {
		name := fileNameOf(path)
		if name == "" {
			continue
		}
		candidate := filepath.Join(novelDir, name)
		if fileExists(candidate) && s.reveal(candidate) == nil {
			return marshalLibrary(libraryStatusResponse{Status: "success"})
		}
	}
	// 3. 文件不存在（被移动走或删除）：始终打开用户配置的下载目录。
	targetDir := novelDir
	if !fileExists(novelDir) {
		_ = os.MkdirAll(novelDir, 0o755)
		if !fileExists(novelDir) {
			_ = os.MkdirAll(baseOutputDir, 0o755)
			targetDir = baseOutputDir
		}
	}
	if err := s.openDir(targetDir); err != nil {
		return marshalLibrary(libraryErrorResponse{Error: err.Error()})
	}
	return marshalLibrary(libraryStatusResponse{Status: "success"})
}

// OpenIllustrationFolder 在文件管理器中打开插画所在目录（saved_paths[0] 优先）。
func (s *Library) OpenIllustrationFolder(ctx context.Context, artworkID int64) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	illustration, err := s.db.GetIllustration(ctx, artworkID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return marshalLibrary(libraryErrorResponse{Error: "插画记录不存在"})
		}
		return nil, err
	}
	settings := s.settingsSnapshot()
	baseOutputDir := paths.AnchorOutputDir(settings.OutputDir, s.paths.DataDir)
	illustDir := filepath.Join(baseOutputDir, "pic")

	// 坏 JSON / 空数组都视为没有已保存文件。
	savedPaths := parseStringArray(illustration.SavedPaths)

	// 1. 优先尝试在 saved_paths 中定位实际存在的文件。
	for _, path := range savedPaths {
		if path != "" && fileExists(path) {
			if err := s.reveal(path); err == nil {
				return marshalLibrary(libraryStatusResponse{Status: "success"})
			}
		}
	}
	// 2. 检查当前设置的输出目录 pic 下是否存在同名文件。
	for _, path := range savedPaths {
		name := fileNameOf(path)
		if path == "" || name == "" {
			continue
		}
		candidate := filepath.Join(illustDir, name)
		if fileExists(candidate) && s.reveal(candidate) == nil {
			return marshalLibrary(libraryStatusResponse{Status: "success"})
		}
	}
	// 3. 文件不存在：始终打开用户配置的下载目录。
	targetDir := illustDir
	if !fileExists(illustDir) {
		_ = os.MkdirAll(illustDir, 0o755)
		if !fileExists(illustDir) {
			_ = os.MkdirAll(baseOutputDir, 0o755)
			targetDir = baseOutputDir
		}
	}
	if err := s.openDir(targetDir); err != nil {
		return marshalLibrary(libraryErrorResponse{Error: err.Error()})
	}
	return marshalLibrary(libraryStatusResponse{Status: "success"})
}

// IllustSavedPages 返回作品已保存的页码（0 起，升序）与是否 ugoira。
// 无记录 → `{"pages":[],"ugoira":false}`。
func (s *Library) IllustSavedPages(ctx context.Context, artworkID int64) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	illustration, err := s.db.GetIllustration(ctx, artworkID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return marshalLibrary(savedPagesResponse{Pages: []int64{}, Ugoira: false})
		}
		return nil, err
	}
	pages := parseInt64Array(illustration.SavedPages)
	if pages == nil {
		pages = []int64{}
	}
	return marshalLibrary(savedPagesResponse{Pages: pages, Ugoira: illustration.IllustType == ugoiraType})
}

// ugoiraType 是 pixiv 动图的 illustType（crawl 包的常量不导出，这里重复值）。
const ugoiraType int64 = 2

// IllustSavePage 保存作品指定页（0 起）；与抓取任务共用落盘 / 历史 upsert 路径。
func (s *Library) IllustSavePage(ctx context.Context, artworkID int64, page int64) (json.RawMessage, error) {
	if s.db == nil {
		return nil, errLibraryUnassembled
	}
	if artworkID <= 0 {
		return nil, errors.New("插画 ID 必须为正整数")
	}
	if page < 0 {
		return nil, errors.New("页码必须是非负整数")
	}
	api, err := s.buildBrowseAPI()
	if err != nil {
		return nil, err
	}
	settings := s.settingsSnapshot()
	baseDir := filepath.Join(paths.AnchorOutputDir(settings.OutputDir, s.paths.DataDir), "pic")
	saved, err := crawl.SaveIllustPage(ctx, s.db, api, artworkID, int(page), baseDir, settings.IllustFilenameTemplate)
	if err != nil {
		return nil, err
	}
	return marshalLibrary(savedIllustPageResponse{
		Status:       "success",
		ArtworkID:    saved.ArtworkID,
		Page:         saved.Page,
		Title:        saved.Title,
		Path:         saved.Path,
		AlreadySaved: saved.AlreadySaved,
		Ugoira:       saved.Ugoira,
	})
}

// buildBrowseAPI 构造浏览 / 保存用 API：登录守卫（PHPSESSID 非空）+ 指纹客户端。
func (s *Library) buildBrowseAPI() (*pixiv.API, error) {
	if s.cookies == nil {
		return nil, errors.New(notLoggedInMessage)
	}
	cookies, err := s.cookies.Load()
	if err != nil {
		slog.Warn("读取登录态失败", "error", err)
		return nil, errors.New(notLoggedInMessage)
	}
	if len(cookies) == 0 || strings.TrimSpace(cookies["PHPSESSID"]) == "" {
		return nil, errors.New(notLoggedInMessage)
	}
	client, err := pixiv.NewClient(cookies)
	if err != nil {
		// 前缀已由 pixiv.NewClient 提供（Rust build_browse_api 只加一次）。
		return nil, err
	}
	return pixiv.NewAPI(client), nil
}

// settingsSnapshot 返回设置快照；未注入时从配置目录读取（测试 / 未装配场景）。
func (s *Library) settingsSnapshot() config.Settings {
	if s.settings != nil {
		return s.settings()
	}
	if s.paths.ConfigDir == "" {
		return *config.Default()
	}
	return *config.Load(s.paths.ConfigDir, config.WithTemplateValidator(func(template string, kind config.TemplateKind) error {
		return filename.ValidateTemplate(template, filename.TemplateKind(kind))
	}))
}

// fileNameOf 对齐 Rust `Path::file_name`：空串 / 末尾分隔符 / "." / ".." / 根
// → 空串；否则取最后一段。
func fileNameOf(path string) string {
	trimmed := strings.TrimRight(path, "/\\")
	if trimmed == "" {
		return ""
	}
	if trimmed == "." || trimmed == ".." {
		return ""
	}
	if idx := strings.LastIndexAny(trimmed, "/\\"); idx >= 0 {
		name := trimmed[idx+1:]
		if name == "." || name == ".." {
			return ""
		}
		return name
	}
	return trimmed
}

// stringValue 把可空字符串指针解引用为空串。
func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// fileExists 对齐 Rust `Path::exists`：任何 stat 失败都视为不存在。
func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// parseStringArray 解析 JSON 字符串数组；坏 JSON → nil。
func parseStringArray(raw string) []string {
	if raw == "" {
		return nil
	}
	var values []string
	if err := jsonv2.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

// parseInt64Array 解析 JSON 整数数组；坏 JSON → nil。
func parseInt64Array(raw string) []int64 {
	if raw == "" {
		return nil
	}
	var values []int64
	if err := jsonv2.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

// libraryStatusResponse 是仅含状态的成功回执。
type libraryStatusResponse struct {
	Status string `json:"status"`
}

// libraryDeletedResponse 是带删除条数的成功回执。
type libraryDeletedResponse struct {
	Status  string `json:"status"`
	Deleted int    `json:"deleted"`
}

// libraryErrorResponse 是业务错误回执（200 + {"error":...}）。
type libraryErrorResponse struct {
	Error string `json:"error"`
}

// savedPagesResponse 是 illust_saved_pages 的返回形状。
type savedPagesResponse struct {
	Pages  []int64 `json:"pages"`
	Ugoira bool    `json:"ugoira"`
}

// savedIllustPageResponse 是 illust_save_page 的返回形状。
type savedIllustPageResponse struct {
	Status       string `json:"status"`
	ArtworkID    int64  `json:"artwork_id"`
	Page         int64  `json:"page"`
	Title        string `json:"title"`
	Path         string `json:"path"`
	AlreadySaved bool   `json:"already_saved"`
	Ugoira       bool   `json:"ugoira"`
}

// marshalLibrary 把回执编码为 json/v2 原文（字段名 snake_case、大小写敏感）。
func marshalLibrary(value any) (json.RawMessage, error) {
	raw, err := jsonv2.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}
