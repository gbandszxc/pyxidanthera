// Package config 管理 `config/settings.json` 的加载、归一、校验与持久化。
//
// 行为逐条照搬 Rust `src-tauri/src/settings.rs`：snake_case 键、默认值、缺键回落、
// 损坏文件备份重建、旧值迁移、加载期归一与保存期校验的错误码/文案。用户现有
// settings.json 必须原样可用，因此字段名、嵌套形状与默认值都不得自行改名。
//
// 与凭据的边界：登录 cookie / API Key / 密码只进系统凭据存储，绝不写入
// settings.json（`saucenao_api_key` 是 Rust 既有的配置文件字段，沿用位置但不进日志）。
package config

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/gbandszxc/pixiv-tool/internal/paths"
)

// SettingsFileName 是配置文件在 config 目录下的文件名。
const SettingsFileName = "settings.json"

// Settings 是应用配置。JSON 键为 snake_case，与旧 Python 版逐字段兼容。
//
// 字段顺序与 Rust 结构体一致；序列化时不使用 omitempty（Rust 总是输出全部键，
// `backend_port` 为 null、`translation_models` 为 []）。
type Settings struct {
	// OutputDir 是输出目录（绝对路径或锚定 data_dir 的相对路径）。
	OutputDir string `json:"output_dir"`
	// OutputFormats 是启用的导出格式（"txt" / "markdown"）。
	OutputFormats []string `json:"output_formats"`
	// Language 是界面语言（"zh-CN" / "en-US" / "ja-JP"）。
	Language string `json:"language"`
	// Theme 是主题（"auto" / "light" / "dark"）。
	Theme string `json:"theme"`
	// ThemeColor 是 Material 3 色板（见 ThemeColors）。
	ThemeColor string `json:"theme_color"`
	// StartupPage 是应用启动页（见 StartupPages）。
	StartupPage string `json:"startup_page"`
	// BackendPort 是旧 Python 后端端口，仅保留字段兼容旧配置文件。
	BackendPort *int64 `json:"backend_port"`
	// MaxWaitSeconds 是任务最大等待时间（秒）：运行超过该时长自动标记失败，不含暂停时间。
	MaxWaitSeconds int64 `json:"max_wait_seconds"`
	// ShowR18 是全局 R-18 展示开关：关闭后列表隐藏 x_restrict >= 1 的作品。
	ShowR18 bool `json:"show_r18"`
	// ThumbQualityGrid 是列表/网格封面档位（见 ThumbGridTiers）。
	ThumbQualityGrid string `json:"thumb_quality_grid"`
	// ThumbQualityDetail 是详情页主图档位（见 ThumbDetailTiers）。
	ThumbQualityDetail string `json:"thumb_quality_detail"`
	// ThumbQualityFullscreen 是全屏浮层档位（见 ThumbFullscreenTiers）。
	ThumbQualityFullscreen string `json:"thumb_quality_fullscreen"`
	// ImageCacheMaxMib 是图片磁盘缓存上限（MiB），合法区间见 ImageCacheMinMiB~ImageCacheMaxMiB。
	ImageCacheMaxMib int64 `json:"image_cache_max_mib"`
	// DetailImageScale 是详情页图片宽度占比，合法区间见 DetailImageScaleMin~DetailImageScaleMax。
	DetailImageScale float64 `json:"detail_image_scale"`
	// NovelFontScale 是小说正文字号缩放，合法区间 [0.75, 2.0]。
	NovelFontScale float64 `json:"novel_font_scale"`
	// NovelBgColor 是小说阅读背景色语义键（空串 = 跟随主题，见 NovelBgColors）。
	NovelBgColor string `json:"novel_bg_color"`
	// IllustFilenameTemplate 是插画（多页）下载文件名模板。
	IllustFilenameTemplate string `json:"illust_filename_template"`
	// NovelFilenameTemplate 是小说（单篇）下载文件名模板。
	NovelFilenameTemplate string `json:"novel_filename_template"`
	// NovelSeriesFilenameTemplate 是系列各话下载文件名模板。
	NovelSeriesFilenameTemplate string `json:"novel_series_filename_template"`
	// SaucenaoAPIKey 是以图识图 API Key；属用户凭据，任何日志不得输出该值。
	SaucenaoAPIKey string `json:"saucenao_api_key"`
	// TranslationAPIURL 是翻译接口地址（启动时另行校验 HTTPS/无凭据）。
	TranslationAPIURL string `json:"translation_api_url"`
	// TranslationAPIFormat 是翻译接口协议（见 TranslationAPIFormats）。
	TranslationAPIFormat string `json:"translation_api_format"`
	// TranslationModel 是翻译模型名。
	TranslationModel string `json:"translation_model"`
	// TranslationModels 是缓存的可用模型列表。
	TranslationModels []string `json:"translation_models"`
	// TranslationTargetLanguage 是翻译目标语言（空串 = 跟随界面语言）。
	TranslationTargetLanguage string `json:"translation_target_language"`
	// TranslationTimeoutSeconds 是单请求超时（秒），合法区间见 TranslationTimeoutMinSeconds~Max。
	TranslationTimeoutSeconds int64 `json:"translation_timeout_seconds"`
	// TranslationStreamIdleSeconds 是流间空闲看门狗（秒），合法区间见 StreamIdleMinSeconds~Max。
	TranslationStreamIdleSeconds int64 `json:"translation_stream_idle_seconds"`
	// TranslationExtra 是模型请求体扩展（不含凭据或应用保留字段）。
	TranslationExtra jsontext.Value `json:"translation_extra"`
	// TranslationAgentGlobalConcurrency 是全局模型请求并发的自适应上限（1~16）。
	TranslationAgentGlobalConcurrency int64 `json:"translation_agent_global_concurrency"`
	// TranslationAgentNovelConcurrency 是单小说子任务并发（1~16）。
	TranslationAgentNovelConcurrency int64 `json:"translation_agent_novel_concurrency"`
	// TranslationAgentActiveNovels 是同时活跃小说数（1~8）。
	TranslationAgentActiveNovels int64 `json:"translation_agent_active_novels"`
	// TranslationAgentAdaptiveConcurrency 表示全局并发是否自适应收敛（默认 true）。
	TranslationAgentAdaptiveConcurrency bool `json:"translation_agent_adaptive_concurrency"`
	// TranslationAgentRetryLimit 是自动网络重试次数（不含首次，0~5）。
	TranslationAgentRetryLimit int64 `json:"translation_agent_retry_limit"`
	// TranslationAgentBackoffBaseMS 是自动退避基础延迟（毫秒，500~30000）。
	TranslationAgentBackoffBaseMS int64 `json:"translation_agent_backoff_base_ms"`
	// TranslationAgentBackoffMaxSeconds 是自动退避上限（秒，10~600）。
	TranslationAgentBackoffMaxSeconds int64 `json:"translation_agent_backoff_max_seconds"`
	// TranslationAgentReworkRounds 是质检返工轮数（0~5）。
	TranslationAgentReworkRounds int64 `json:"translation_agent_rework_rounds"`
	// TranslationAgentSplitDepth 是超限细分深度（0~5）。
	TranslationAgentSplitDepth int64 `json:"translation_agent_split_depth"`
	// TranslationAgentToolCorrections 是工具参数/结构纠正次数（0~3）。
	TranslationAgentToolCorrections int64 `json:"translation_agent_tool_corrections"`
	// TranslationAgentMaxTurns 是单子任务模型轮次（4~128）。
	TranslationAgentMaxTurns int64 `json:"translation_agent_max_turns"`
	// TranslationAgentStallLimit 是主 Agent 无进展上限（轮，3~32）。
	TranslationAgentStallLimit int64 `json:"translation_agent_stall_limit"`
	// TranslationAgentContextWindow 是未知模型上下文窗口（token，16384~2097152）。
	TranslationAgentContextWindow int64 `json:"translation_agent_context_window"`
	// TranslationAgentOutputCap 是单请求输出上限（token，1024~262144，且不超过上下文窗口）。
	TranslationAgentOutputCap int64 `json:"translation_agent_output_cap"`
	// TranslationAgentCompactPercent 是自动压缩触发阈值（50~90）。
	TranslationAgentCompactPercent int64 `json:"translation_agent_compact_percent"`
	// TranslationAgentRecentHistoryTokens 是保留近期历史（token，512~131072）。
	TranslationAgentRecentHistoryTokens int64 `json:"translation_agent_recent_history_tokens"`
	// TranslationAgentSummaryTokens 是摘要目标（token，256~65536）。
	TranslationAgentSummaryTokens int64 `json:"translation_agent_summary_tokens"`
	// TranslationAgentChunkTargetChars 是分块目标字符数（500~100000，且不超过字符上限）。
	TranslationAgentChunkTargetChars int64 `json:"translation_agent_chunk_target_chars"`
	// TranslationAgentChunkMaxChars 是分块字符上限（1000~200000）。
	TranslationAgentChunkMaxChars int64 `json:"translation_agent_chunk_max_chars"`
	// TranslationAgentContextChars 是邻接参考窗口（前后各多少字符，0~20000）。
	TranslationAgentContextChars int64 `json:"translation_agent_context_chars"`
	// TranslationCallBudget 是整篇累计模型尝试预算；0 = 自动公式（64 + 32 × 初始分块数）。
	TranslationCallBudget int64 `json:"translation_call_budget"`
	// TranslationAgentReplayUnknown 表示请求结果未知时是否自动重放（默认关闭）。
	TranslationAgentReplayUnknown bool `json:"translation_agent_replay_unknown"`
	// TranslationConfirmBeforeStart 表示启动前是否确认术语与风格（默认关闭）。
	TranslationConfirmBeforeStart bool `json:"translation_confirm_before_start"`
	// NotificationsEnabled 是系统通知开关（默认开启）。
	NotificationsEnabled bool `json:"notifications_enabled"`
	// WebdavURL 是 WebDAV 同步目录地址（非敏感；空串 = 未配置）。
	WebdavURL string `json:"webdav_url"`
	// WebdavUsername 是 WebDAV 用户名（非敏感；空串 = 匿名）。
	WebdavUsername string `json:"webdav_username"`
	// SyncScopeHistory 表示同步范围包含浏览访问历史（默认 true）。
	SyncScopeHistory bool `json:"sync_scope_history"`
	// SyncScopeAuth 表示同步范围包含多账户登录态（默认 true）。
	SyncScopeAuth bool `json:"sync_scope_auth"`
	// SyncScopeSaucenao 表示同步范围包含 API Key 的加密档案（默认 true）。
	SyncScopeSaucenao bool `json:"sync_scope_saucenao"`
}

// 三个下载文件名模板的默认值；必须与 internal/filename 的默认常量一致
// （Rust 侧由 `filename_template` 模块提供，Go 侧为破除包依赖在此重复值）。
const (
	IllustFilenameTemplateDefault      = "{title}_{pid}_p{page}"
	NovelFilenameTemplateDefault       = "{title}_{nid}"
	NovelSeriesFilenameTemplateDefault = "{order}_{title}"
)

// Default 返回与 Rust `Settings::default()` 一致的默认配置。
func Default() *Settings {
	return &Settings{
		OutputDir:                           paths.DefaultOutputDir(),
		OutputFormats:                       []string{"txt", "markdown"},
		Language:                            "zh-CN",
		Theme:                               "auto",
		ThemeColor:                          "pixiv",
		StartupPage:                         "/browse/home",
		BackendPort:                         nil,
		MaxWaitSeconds:                      180,
		ShowR18:                             true,
		ThumbQualityGrid:                    "medium",
		ThumbQualityDetail:                  "medium",
		ThumbQualityFullscreen:              "large",
		ImageCacheMaxMib:                    DefaultImageCacheMaxMiB,
		DetailImageScale:                    1.0,
		NovelFontScale:                      1.0,
		NovelBgColor:                        "",
		IllustFilenameTemplate:              IllustFilenameTemplateDefault,
		NovelFilenameTemplate:               NovelFilenameTemplateDefault,
		NovelSeriesFilenameTemplate:         NovelSeriesFilenameTemplateDefault,
		SaucenaoAPIKey:                      "",
		TranslationAPIURL:                   "",
		TranslationAPIFormat:                "chat_completions",
		TranslationModel:                    "",
		TranslationModels:                   []string{},
		TranslationTargetLanguage:           "",
		TranslationTimeoutSeconds:           DefaultTranslationTimeoutSeconds,
		TranslationStreamIdleSeconds:        DefaultStreamIdleSeconds,
		TranslationExtra:                    jsontext.Value("{}"),
		TranslationAgentGlobalConcurrency:   8,
		TranslationAgentNovelConcurrency:    6,
		TranslationAgentActiveNovels:        2,
		TranslationAgentAdaptiveConcurrency: true,
		TranslationAgentRetryLimit:          2,
		TranslationAgentBackoffBaseMS:       1_000,
		TranslationAgentBackoffMaxSeconds:   120,
		TranslationAgentReworkRounds:        2,
		TranslationAgentSplitDepth:          3,
		TranslationAgentToolCorrections:     2,
		TranslationAgentMaxTurns:            24,
		TranslationAgentStallLimit:          8,
		TranslationAgentContextWindow:       131_072,
		TranslationAgentOutputCap:           16_384,
		TranslationAgentCompactPercent:      75,
		TranslationAgentRecentHistoryTokens: 4_096,
		TranslationAgentSummaryTokens:       2_048,
		TranslationAgentChunkTargetChars:    3_000,
		TranslationAgentChunkMaxChars:       6_000,
		TranslationAgentContextChars:        600,
		TranslationCallBudget:               0,
		TranslationAgentReplayUnknown:       false,
		TranslationConfirmBeforeStart:       false,
		NotificationsEnabled:                true,
		WebdavURL:                           "",
		WebdavUsername:                      "",
		SyncScopeHistory:                    true,
		SyncScopeAuth:                       true,
		SyncScopeSaucenao:                   true,
	}
}

// TemplateKind 是文件名模板用途：决定占位符白名单与必含项，与 Rust
// `filename_template::TemplateKind` 对应。
type TemplateKind int

const (
	// TemplateKindIllust 为插画（多页）：必须含 {page} 或 {page1}。
	TemplateKindIllust TemplateKind = iota
	// TemplateKindNovel 为小说单篇。
	TemplateKindNovel
	// TemplateKindNovelSeries 为系列各话：必须含 {order}。
	TemplateKindNovelSeries
)

// TemplateValidator 是注入的文件名模板校验钩子，由装配层注入
// internal/filename 的实现。返回的中文错误文案会原样成为结构化错误的 message。
//
// 两个包在同一波次并行建设，因此 config 不 import filename，避免包依赖倒置。
type TemplateValidator func(template string, kind TemplateKind) error

// loadOptions 承载 Load 的可选依赖。
type loadOptions struct {
	templateValidator TemplateValidator
}

// Option 配置 Load 的行为。
type Option func(*loadOptions)

// WithTemplateValidator 注入文件名模板校验钩子；未注入时 Load 跳过模板校验并
// 记一条 warn（不让设置加载因缺少下游实现而失败）。
func WithTemplateValidator(validator TemplateValidator) Option {
	return func(o *loadOptions) { o.templateValidator = validator }
}

// SettingsPath 返回 `<configDir>/settings.json`。
func SettingsPath(configDir string) string {
	return filepath.Join(configDir, SettingsFileName)
}

// Load 从 `configDir/settings.json` 加载配置：
//   - 文件不存在 → 写入默认值并返回；
//   - JSON 损坏 / 读失败 / 非对象 / 已知字段为 null → 备份 `settings.json.corrupt-{mtime_ns}`
//     后重建默认；
//   - 缺键用 Default 的值填充，未知键忽略（对齐 Rust 的容器级 serde default）；
//   - 旧值迁移与加载期归一规则全部照搬 Rust（非法值回落默认，不强制回写文件）。
//
// 与 Rust 一致，本函数永不返回错误：磁盘问题只记日志。调用方后续保存/打开 DB 时
// 会再次失败并暴露错误。
func Load(configDir string, opts ...Option) *Settings {
	var options loadOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}

	path := SettingsPath(configDir)
	if _, err := os.Stat(path); err != nil {
		// Rust `Path::exists` 对任何 stat 失败都返回 false：按「文件不存在」处理。
		settings := Default()
		if err := settings.Save(configDir); err != nil {
			slog.Warn("写入默认 settings.json 失败", "path", path, "err", err)
		}
		return settings
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		raw = nil // 对齐 Rust `read_to_string(...).unwrap_or_default()`
	}
	present := topLevelKeys(raw)
	settings := Default()
	strictErr := unmarshalSettings(raw, settings, present)

	if strictErr != nil {
		return rebuildCorrupt(path, configDir)
	}
	settings.normalize(present, options.templateValidator)
	return settings
}

// Save 持久化到 `configDir/settings.json`：2 空格缩进 + 末尾换行、非 ASCII 不转义
// （对齐 serde_json 的 to_string_pretty 与 ensure_ascii=false）。
//
// 写入采用「同目录临时文件 + rename」的原子替换，避免进程中断留下半截配置。
func (s *Settings) Save(configDir string) error {
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(s, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	data = append(data, '\n')

	path := SettingsPath(configDir)
	tmp, err := os.CreateTemp(configDir, SettingsFileName+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Rust 的 fs::write 默认 0644；保持一致，避免跨平台迁移改变文件权限。
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		// 权限调整失败不阻断保存（Windows 上可能无意义）。
		slog.Debug("调整 settings.json 临时文件权限失败", "path", tmpPath, "err", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// unmarshalSettings 严格反序列化：Rust serde 会把类型不符、顶层非对象、已知字段为
// null 都视为损坏；json/v2 对 null 是「置零且不报错」，需要显式补上这层检查。
func unmarshalSettings(raw []byte, settings *Settings, present map[string]jsontext.Value) error {
	if jsontext.Value(raw).Kind() != jsontext.KindBeginObject {
		return errors.New("settings.json 顶层必须是 JSON 对象")
	}
	if err := json.Unmarshal(raw, settings, jsontext.AllowDuplicateNames(true)); err != nil {
		return err
	}
	for key, value := range present {
		if value.Kind() != jsontext.KindNull {
			continue
		}
		// Option<i64> 与 serde_json::Value 接受 null；其余已知字段在 Rust 侧会报错。
		if key == "backend_port" || key == "translation_extra" {
			continue
		}
		if _, ok := settingsFieldNames[key]; ok {
			return fmt.Errorf("settings.json 的 %s 不能为 null", key)
		}
	}
	return nil
}

// normalize 执行加载期迁移与归一（顺序与 Rust 一致，顺序影响结果：
// context_window 的 32768→131072 迁移必须先于区间回落）。
func (s *Settings) normalize(present map[string]jsontext.Value, validator TemplateValidator) {
	if !slicesContains(StartupPages, s.StartupPage) {
		s.StartupPage = "/browse/home"
	}
	// 旧默认值迁移：存了字面量 "downloads" 的配置直接迁移；用户显式改过的路径不动。
	if s.OutputDir == "downloads" {
		s.OutputDir = paths.DefaultOutputDir()
	}
	if !slicesContains(ThumbGridTiers, s.ThumbQualityGrid) {
		s.ThumbQualityGrid = "medium"
	}
	if !slicesContains(ThumbDetailTiers, s.ThumbQualityDetail) {
		s.ThumbQualityDetail = "medium"
	}
	if !slicesContains(ThumbFullscreenTiers, s.ThumbQualityFullscreen) {
		s.ThumbQualityFullscreen = "large"
	}
	if s.ImageCacheMaxMib < ImageCacheMinMiB || s.ImageCacheMaxMib > ImageCacheMaxMiB {
		s.ImageCacheMaxMib = DefaultImageCacheMaxMiB
	}
	if !isFinite(s.DetailImageScale) ||
		s.DetailImageScale < DetailImageScaleMin || s.DetailImageScale > DetailImageScaleMax {
		s.DetailImageScale = 1.0
	}
	if !isFinite(s.NovelFontScale) || s.NovelFontScale < 0.75 || s.NovelFontScale > 2.0 {
		s.NovelFontScale = 1.0
	}
	if s.NovelBgColor != "" && !slicesContains(NovelBgColors, s.NovelBgColor) {
		s.NovelBgColor = ""
	}
	// 32768 是 1.2.x 的旧默认；一次性升级到 131072，显式改过其他值的用户不受影响。
	if s.TranslationAgentContextWindow == 32_768 {
		s.TranslationAgentContextWindow = 131_072
	}
	if !slicesContains(TranslationAPIFormats, s.TranslationAPIFormat) {
		s.TranslationAPIFormat = "chat_completions"
	}
	if s.TranslationTimeoutSeconds < TranslationTimeoutMinSeconds ||
		s.TranslationTimeoutSeconds > TranslationTimeoutMaxSeconds {
		s.TranslationTimeoutSeconds = DefaultTranslationTimeoutSeconds
	}
	if validator == nil {
		slog.Warn("未注入文件名模板校验钩子，跳过 settings.json 模板校验")
	} else {
		s.normalizeFilenameTemplate("illust_filename_template", TemplateKindIllust, IllustFilenameTemplateDefault, validator)
		s.normalizeFilenameTemplate("novel_filename_template", TemplateKindNovel, NovelFilenameTemplateDefault, validator)
		s.normalizeFilenameTemplate("novel_series_filename_template", TemplateKindNovelSeries, NovelSeriesFilenameTemplateDefault, validator)
	}
	s.normalizeTranslationAgent(present)
}

// normalizeFilenameTemplate 校验单个模板；非法值记 warn 并回落对应默认模板。
func (s *Settings) normalizeFilenameTemplate(key string, kind TemplateKind, fallback string, validator TemplateValidator) {
	var value string
	switch kind {
	case TemplateKindIllust:
		value = s.IllustFilenameTemplate
	case TemplateKindNovel:
		value = s.NovelFilenameTemplate
	case TemplateKindNovelSeries:
		value = s.NovelSeriesFilenameTemplate
	default:
		return
	}
	if err := validator(value, kind); err != nil {
		slog.Warn("settings.json 的文件名模板非法，回落默认模板", "key", key, "err", err)
		switch kind {
		case TemplateKindIllust:
			s.IllustFilenameTemplate = fallback
		case TemplateKindNovel:
			s.NovelFilenameTemplate = fallback
		case TemplateKindNovelSeries:
			s.NovelSeriesFilenameTemplate = fallback
		}
	}
}

// normalizeTranslationAgent 加载期归一：缺键或越界回落默认并记录；交叉约束冲突时
// 整组回落默认，不让手改 settings.json 写出会让运行层立刻拒绝的组合。
//
// 注意：Rust 用「文件里实际出现的键集合」区分「缺键」与「显式 0」。Go 的 Default
// 预填充已保证缺键为默认值，这里保留 present 判断以对齐 Rust 的日志与语义。
func (s *Settings) normalizeTranslationAgent(present map[string]jsontext.Value) {
	for _, rule := range TranslationAgentIntRules {
		ptr := rule.ptr(s)
		if ptr == nil {
			continue
		}
		if _, ok := present[rule.Key]; !ok {
			*ptr = rule.Default
			continue
		}
		if !rule.Contains(*ptr) {
			slog.Warn("settings.json 的运行参数越界，回落默认",
				"key", rule.Key, "value", *ptr, "default", rule.Default)
			*ptr = rule.Default
		}
	}
	for _, key := range TranslationAgentBoolKeys {
		if _, ok := present[key]; ok {
			continue
		}
		if ptr := boolSettingPtr(s, key); ptr != nil {
			*ptr = defaultBoolSetting(key)
		}
	}
	if s.TranslationAgentChunkTargetChars > s.TranslationAgentChunkMaxChars {
		slog.Warn("settings.json 的分块目标超过字符上限，两项回落默认")
		s.TranslationAgentChunkTargetChars = 3_000
		s.TranslationAgentChunkMaxChars = 6_000
	}
	if s.TranslationAgentOutputCap > s.TranslationAgentContextWindow {
		slog.Warn("settings.json 的输出上限超过上下文窗口，回落默认")
		s.TranslationAgentOutputCap = min(16_384, s.TranslationAgentContextWindow)
	}
	if s.TranslationAgentRecentHistoryTokens+s.TranslationAgentSummaryTokens > s.TranslationAgentContextWindow {
		slog.Warn("settings.json 的近期历史与摘要目标超过上下文窗口，两项回落默认")
		s.TranslationAgentRecentHistoryTokens = 4_096
		s.TranslationAgentSummaryTokens = 2_048
	}
}

// rebuildCorrupt 备份损坏文件、重建默认配置并返回默认值。
func rebuildCorrupt(path, configDir string) *Settings {
	backupCorrupt(path)
	settings := Default()
	if err := settings.Save(configDir); err != nil {
		slog.Warn("重建 settings.json 失败", "path", path, "err", err)
	}
	return settings
}

// backupCorrupt 复制 settings.json 为 `settings.json.corrupt-{mtime_ns}`；失败仅记日志。
func backupCorrupt(path string) {
	mtimeNS := int64(0)
	if info, err := os.Stat(path); err == nil {
		if ns := info.ModTime().UnixNano(); ns > 0 {
			mtimeNS = ns
		}
	}
	name := filepath.Base(path)
	backup := filepath.Join(filepath.Dir(path), fmt.Sprintf("%s.corrupt-%d", name, mtimeNS))
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Warn("备份损坏的 settings.json 失败", "path", path, "backup", backup, "err", err)
		return
	}
	if err := os.WriteFile(backup, data, 0o644); err != nil {
		slog.Warn("备份损坏的 settings.json 失败", "path", path, "backup", backup, "err", err)
	}
}

// topLevelKeys 返回文件里实际出现的顶层键；解析失败时返回空集合（对齐 Rust 的
// serde_json Value 解析失败分支）。重复键由 v2 显式允许，保留最后出现的值。
func topLevelKeys(raw []byte) map[string]jsontext.Value {
	var object map[string]jsontext.Value
	err := json.Unmarshal(raw, &object, jsontext.AllowDuplicateNames(true))
	if err != nil || object == nil {
		return nil
	}
	return object
}

// settingsFieldNames 是由结构体 tag 派生的已知键集合，用于识别 null 与未知键。
var settingsFieldNames = func() map[string]bool {
	names := make(map[string]bool)
	typ := reflect.TypeOf(Settings{})
	for i := range typ.NumField() {
		field := typ.Field(i)
		if name, ok := field.Tag.Lookup("json"); ok {
			if name, _, _ := strings.Cut(name, ","); name != "" && name != "-" {
				names[name] = true
			}
		}
	}
	return names
}()

// slicesContains 是 []string 的包含判断（避免为小常量表引入 slices 依赖）。
func slicesContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// isFinite 判断浮点是否有限（JSON 文本表达不了 NaN/inf，这里是纯防御，对齐 Rust）。
func isFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}
