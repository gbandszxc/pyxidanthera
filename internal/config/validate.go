package config

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
)

// 列表/网格封面档位、详情页档位、全屏档位；与 Rust 常量逐字一致。
var (
	// ThumbGridTiers 是列表/网格封面可选档位。
	ThumbGridTiers = []string{"small", "medium", "large"}
	// ThumbDetailTiers 是详情页主图可选档位（medium = 接口 regular 原样）。
	ThumbDetailTiers = []string{"medium", "large", "original"}
	// ThumbFullscreenTiers 是全屏浮层可选档位。
	ThumbFullscreenTiers = []string{"large", "original"}
)

// NovelBgColors 是小说阅读背景色可选语义键（空串 = 跟随主题，不在此表内）。
var NovelBgColors = []string{"green", "kraft", "warm", "mist", "blush"}

// StartupPages 是四个核心导航入口；发现默认展示推荐首页。
var StartupPages = []string{
	"/browse/home",
	"/browse/feed",
	"/browse/bookmark",
	"/tools/tasks",
}

// ThemeColors 是 Material 3 色板白名单（保存期校验见 settings_cmds）。
var ThemeColors = []string{"pixiv", "indigo", "jade", "violet", "amber"}

// TranslationAPIFormats 是翻译接口协议白名单（Rust translation_legacy 常量）。
var TranslationAPIFormats = []string{"chat_completions", "responses", "anthropic"}

// 数值区间常量；加载期回落与保存期校验共用，避免两处漂移。
const (
	// DefaultImageCacheMaxMiB 是图片磁盘缓存上限默认值（512 MiB，ADR 0028）。
	DefaultImageCacheMaxMiB int64 = 512
	// ImageCacheMinMiB 是图片缓存上限合法区间下限。
	ImageCacheMinMiB int64 = 256
	// ImageCacheMaxMiB 是图片缓存上限合法区间上限（2 GiB）。
	ImageCacheMaxMiB int64 = 2048

	// DefaultImagePreloadPages 是作品查看器默认向后预加载页数。
	DefaultImagePreloadPages int64 = 6
	// ImagePreloadMinPages 是图片预加载页数合法区间下限。
	ImagePreloadMinPages int64 = 1
	// ImagePreloadMaxPages 是图片预加载页数合法区间上限。
	ImagePreloadMaxPages int64 = 20

	// DetailImageScaleMin 是详情页图片缩放下限（撑满舞台宽度的一半）。
	DetailImageScaleMin = 0.5
	// DetailImageScaleMax 是详情页图片缩放上限（撑满舞台宽度）。
	DetailImageScaleMax = 1.0

	// NovelFontScaleMin 是小说字号缩放下限。
	NovelFontScaleMin = 0.75
	// NovelFontScaleMax 是小说字号缩放上限。
	NovelFontScaleMax = 2.0

	// DefaultTranslationTimeoutSeconds 是单请求超时默认值（10 分钟）。
	DefaultTranslationTimeoutSeconds int64 = 600
	// TranslationTimeoutMinSeconds 是单请求超时合法区间下限。
	TranslationTimeoutMinSeconds int64 = 30
	// TranslationTimeoutMaxSeconds 是单请求超时合法区间上限（1 小时）。
	TranslationTimeoutMaxSeconds int64 = 3600

	// DefaultStreamIdleSeconds 是流间空闲看门狗默认值（60 秒，ADR 0050）。
	DefaultStreamIdleSeconds int64 = 60
	// StreamIdleMinSeconds 是看门狗合法区间下限。
	StreamIdleMinSeconds int64 = 10
	// StreamIdleMaxSeconds 是看门狗合法区间上限。
	StreamIdleMaxSeconds int64 = 300
)

// IntRule 是通用 Agent 运行参数的整数区间定义。
//
// 加载期回落与保存期校验共用本表（单一真相源），避免两处区间漂移。
type IntRule struct {
	// Key 是 settings.json 键名。
	Key string
	// Default 是缺省/越界回落值。
	Default int64
	// Min 是合法区间下限（含）。
	Min int64
	// Max 是合法区间上限（含）。
	Max int64
	// Label 是中文提示用的字段名。
	Label string
}

// Contains 判断值是否落在闭区间内。
func (r IntRule) Contains(value int64) bool {
	return value >= r.Min && value <= r.Max
}

// Message 返回保存期校验的中文兜底文案（与 Rust 逐字一致）。
func (r IntRule) Message() string {
	return fmt.Sprintf("%s必须是 %d~%d 之间的整数", r.Label, r.Min, r.Max)
}

// Value 从 Settings 取该键的整数值（键名由本表保证有效）。
func (r IntRule) Value(s *Settings) int64 {
	if ptr := r.ptr(s); ptr != nil {
		return *ptr
	}
	return r.Default
}

// ptr 取该键在 Settings 中的可变引用；未知键返回 nil。
func (r IntRule) ptr(s *Settings) *int64 {
	switch r.Key {
	case "translation_agent_global_concurrency":
		return &s.TranslationAgentGlobalConcurrency
	case "translation_agent_novel_concurrency":
		return &s.TranslationAgentNovelConcurrency
	case "translation_agent_active_novels":
		return &s.TranslationAgentActiveNovels
	case "translation_agent_retry_limit":
		return &s.TranslationAgentRetryLimit
	case "translation_agent_backoff_base_ms":
		return &s.TranslationAgentBackoffBaseMS
	case "translation_agent_backoff_max_seconds":
		return &s.TranslationAgentBackoffMaxSeconds
	case "translation_agent_rework_rounds":
		return &s.TranslationAgentReworkRounds
	case "translation_agent_split_depth":
		return &s.TranslationAgentSplitDepth
	case "translation_agent_tool_corrections":
		return &s.TranslationAgentToolCorrections
	case "translation_agent_max_turns":
		return &s.TranslationAgentMaxTurns
	case "translation_agent_stall_limit":
		return &s.TranslationAgentStallLimit
	case "translation_agent_context_window":
		return &s.TranslationAgentContextWindow
	case "translation_agent_output_cap":
		return &s.TranslationAgentOutputCap
	case "translation_agent_compact_percent":
		return &s.TranslationAgentCompactPercent
	case "translation_agent_recent_history_tokens":
		return &s.TranslationAgentRecentHistoryTokens
	case "translation_agent_summary_tokens":
		return &s.TranslationAgentSummaryTokens
	case "translation_agent_chunk_target_chars":
		return &s.TranslationAgentChunkTargetChars
	case "translation_agent_chunk_max_chars":
		return &s.TranslationAgentChunkMaxChars
	case "translation_agent_context_chars":
		return &s.TranslationAgentContextChars
	case "translation_call_budget":
		return &s.TranslationCallBudget
	}
	return nil
}

// TranslationAgentIntRules 是计划 §7.1 的运行参数（整数部分）；`translation_call_budget`
// 的 0 表示自动预算。顺序与 Rust 表一致。
var TranslationAgentIntRules = []IntRule{
	{Key: "translation_agent_global_concurrency", Default: 8, Min: 1, Max: 16, Label: "全局模型请求并发上限"},
	{Key: "translation_agent_novel_concurrency", Default: 6, Min: 1, Max: 16, Label: "单小说子任务并发"},
	{Key: "translation_agent_active_novels", Default: 2, Min: 1, Max: 8, Label: "同时活跃小说数"},
	{Key: "translation_agent_retry_limit", Default: 2, Min: 0, Max: 5, Label: "自动网络重试次数"},
	{Key: "translation_agent_backoff_base_ms", Default: 1_000, Min: 500, Max: 30_000, Label: "自动退避基础延迟（毫秒）"},
	{Key: "translation_agent_backoff_max_seconds", Default: 120, Min: 10, Max: 600, Label: "自动退避上限（秒）"},
	{Key: "translation_agent_rework_rounds", Default: 2, Min: 0, Max: 5, Label: "质检返工轮数"},
	{Key: "translation_agent_split_depth", Default: 3, Min: 0, Max: 5, Label: "超限细分深度"},
	{Key: "translation_agent_tool_corrections", Default: 2, Min: 0, Max: 3, Label: "工具参数纠错次数"},
	{Key: "translation_agent_max_turns", Default: 24, Min: 4, Max: 128, Label: "单子任务模型轮次"},
	{Key: "translation_agent_stall_limit", Default: 8, Min: 3, Max: 32, Label: "主 Agent 无进展上限"},
	{Key: "translation_agent_context_window", Default: 131_072, Min: 16_384, Max: 2_097_152, Label: "未知模型上下文窗口"},
	{Key: "translation_agent_output_cap", Default: 16_384, Min: 1_024, Max: 262_144, Label: "单请求输出上限"},
	{Key: "translation_agent_compact_percent", Default: 75, Min: 50, Max: 90, Label: "自动压缩触发百分比"},
	{Key: "translation_agent_recent_history_tokens", Default: 4_096, Min: 512, Max: 131_072, Label: "保留近期历史 token"},
	{Key: "translation_agent_summary_tokens", Default: 2_048, Min: 256, Max: 65_536, Label: "摘要目标 token"},
	{Key: "translation_agent_chunk_target_chars", Default: 3_000, Min: 500, Max: 100_000, Label: "分块目标字符数"},
	{Key: "translation_agent_chunk_max_chars", Default: 6_000, Min: 1_000, Max: 200_000, Label: "分块字符上限"},
	{Key: "translation_agent_context_chars", Default: 600, Min: 0, Max: 20_000, Label: "邻接参考窗口字符数"},
	{Key: "translation_call_budget", Default: 0, Min: 0, Max: 1_000_000, Label: "整篇累计模型调用预算（0 = 自动）"},
}

// TranslationAgentBoolKeys 是布尔运行参数键；保存时只校验类型。
var TranslationAgentBoolKeys = []string{
	"translation_agent_replay_unknown",
	"translation_confirm_before_start",
	"translation_agent_adaptive_concurrency",
}

// TranslationAgentIntRule 按键查整数区间定义；未知键返回 false。
func TranslationAgentIntRule(key string) (IntRule, bool) {
	for _, rule := range TranslationAgentIntRules {
		if rule.Key == key {
			return rule, true
		}
	}
	return IntRule{}, false
}

// Validate 校验 JSON 值形式的运行参数（bool / 非整数 / 越界都拒绝），通过时返回整数。
func (r IntRule) Validate(value jsontext.Value) (int64, *ipcerr.Error) {
	number, ok := intValue(value)
	if !ok || !r.Contains(number) {
		return 0, ipcerr.New("agent_int_invalid", ipcerr.Field(r.Key), "%s", r.Message())
	}
	return number, nil
}

// ValidateAgentSettings 保存前交叉校验：单项区间之外，还要保证输出/摘要/分块预算自洽。
func ValidateAgentSettings(settings *Settings) *ipcerr.Error {
	for _, rule := range TranslationAgentIntRules {
		value := rule.Value(settings)
		if !rule.Contains(value) {
			return ipcerr.New("agent_int_invalid", ipcerr.Field(rule.Key), "%s", rule.Message())
		}
	}
	if settings.TranslationAgentChunkTargetChars > settings.TranslationAgentChunkMaxChars {
		return ipcerr.New("agent_settings_invalid", nil, "分块目标字符数不能超过分块字符上限")
	}
	if settings.TranslationAgentOutputCap > settings.TranslationAgentContextWindow {
		return ipcerr.New("agent_settings_invalid", nil, "单请求输出上限不能超过未知模型上下文窗口")
	}
	if settings.TranslationAgentRecentHistoryTokens+settings.TranslationAgentSummaryTokens >
		settings.TranslationAgentContextWindow {
		return ipcerr.New("agent_settings_invalid", nil, "保留近期历史与摘要目标之和不能超过上下文窗口")
	}
	return nil
}

// ValidateOutputDir 校验输出目录并返回锚定后的绝对路径（错误 field 固定 output_dir）：
//   - 空/全空白 → output_dir_empty；
//   - 含控制字符（< 0x20）→ output_dir_invalid；
//   - Windows 含 `*?"<>|` → output_dir_invalid（message 按出现顺序列出并去重）；
//   - 相对路径 → 锚定 dataDir；指向已存在文件 → output_dir_invalid；
//   - create_dir_all 失败 → output_dir_create_failed（message 含系统错误原因）。
func ValidateOutputDir(value, dataDir string) (string, *ipcerr.Error) {
	const field = "output_dir"
	if strings.TrimSpace(value) == "" {
		return "", ipcerr.New("output_dir_empty", ipcerr.Field(field), "输出目录不能为空")
	}
	for _, c := range value {
		if c < 32 {
			return "", ipcerr.New("output_dir_invalid", ipcerr.Field(field), "输出目录包含非法控制字符")
		}
	}
	if runtime.GOOS == "windows" {
		illegal := map[rune]bool{'*': true, '?': true, '"': true, '<': true, '>': true, '|': true}
		var found strings.Builder
		seen := make(map[rune]bool, len(illegal))
		for _, c := range value {
			if illegal[c] && !seen[c] {
				seen[c] = true
				found.WriteRune(c)
			}
		}
		if found.Len() > 0 {
			return "", ipcerr.New("output_dir_invalid", ipcerr.Field(field),
				"输出目录包含非法字符: %s", found.String())
		}
	}
	path := paths.AnchorOutputDir(value, dataDir)
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return "", ipcerr.New("output_dir_invalid", ipcerr.Field(field), "输出目录指向一个已有文件")
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", ipcerr.New("output_dir_create_failed", ipcerr.Field(field),
			"无法创建输出目录: %v", err)
	}
	return path, nil
}

// ValidateOutputDirValue 是 JSON 值形式的输出目录校验（非字符串 → output_dir_invalid）。
func ValidateOutputDirValue(value jsontext.Value, dataDir string) (string, *ipcerr.Error) {
	text, ok := stringValue(value)
	if !ok {
		return "", ipcerr.New("output_dir_invalid", ipcerr.Field("output_dir"), "输出目录必须是字符串")
	}
	return ValidateOutputDir(text, dataDir)
}

// ValidateMaxWait 校验最大等待时间：必须是 30..=86400 的整数。
func ValidateMaxWait(value int64) *ipcerr.Error {
	if value >= 30 && value <= 86_400 {
		return nil
	}
	return maxWaitError()
}

// ValidateMaxWaitValue 是 JSON 值形式的最大等待时间校验（bool/非整数/越界都拒绝）。
func ValidateMaxWaitValue(value jsontext.Value) (int64, *ipcerr.Error) {
	number, ok := intValue(value)
	if !ok || ValidateMaxWait(number) != nil {
		return 0, maxWaitError()
	}
	return number, nil
}

func maxWaitError() *ipcerr.Error {
	return ipcerr.New("max_wait_invalid", ipcerr.Field("max_wait_seconds"),
		"最大等待时间必须是 30~86400 秒之间的整数")
}

// ValidateTranslationTimeoutValue 是 JSON 值形式的翻译超时校验。
func ValidateTranslationTimeoutValue(value jsontext.Value) (int64, *ipcerr.Error) {
	number, ok := intValue(value)
	if !ok || number < TranslationTimeoutMinSeconds || number > TranslationTimeoutMaxSeconds {
		return 0, translationTimeoutError()
	}
	return number, nil
}

func translationTimeoutError() *ipcerr.Error {
	return ipcerr.New("translation_timeout_invalid", ipcerr.Field("translation_timeout_seconds"),
		"翻译超时时间必须是 %d~%d 秒之间的整数",
		TranslationTimeoutMinSeconds, TranslationTimeoutMaxSeconds)
}

// ValidateStreamIdleValue 是 JSON 值形式的流间空闲看门狗校验。
func ValidateStreamIdleValue(value jsontext.Value) (int64, *ipcerr.Error) {
	number, ok := intValue(value)
	if !ok || number < StreamIdleMinSeconds || number > StreamIdleMaxSeconds {
		return 0, streamIdleError()
	}
	return number, nil
}

func streamIdleError() *ipcerr.Error {
	return ipcerr.New("stream_idle_invalid", ipcerr.Field("translation_stream_idle_seconds"),
		"流间空闲看门狗必须是 %d~%d 秒之间的整数",
		StreamIdleMinSeconds, StreamIdleMaxSeconds)
}

// ValidateImageCacheMaxValue 是 JSON 值形式的图片缓存上限校验。
func ValidateImageCacheMaxValue(value jsontext.Value) (int64, *ipcerr.Error) {
	number, ok := intValue(value)
	if !ok || number < ImageCacheMinMiB || number > ImageCacheMaxMiB {
		return 0, imageCacheMaxError()
	}
	return number, nil
}

func imageCacheMaxError() *ipcerr.Error {
	return ipcerr.New("image_cache_max_invalid", ipcerr.Field("image_cache_max_mib"),
		"图片缓存上限必须是 %d~%d MiB 之间的整数",
		ImageCacheMinMiB, ImageCacheMaxMiB)
}

// ValidateImagePreloadPagesValue 是 JSON 值形式的图片预加载页数校验。
func ValidateImagePreloadPagesValue(value jsontext.Value) (int64, *ipcerr.Error) {
	number, ok := intValue(value)
	if !ok || number < ImagePreloadMinPages || number > ImagePreloadMaxPages {
		return 0, imagePreloadPagesError()
	}
	return number, nil
}

func imagePreloadPagesError() *ipcerr.Error {
	return ipcerr.New("image_preload_pages_invalid", ipcerr.Field("image_preload_pages"),
		"图片预加载页数必须是 %d~%d 之间的整数",
		ImagePreloadMinPages, ImagePreloadMaxPages)
}

// ValidateNovelFontScaleValue 是 JSON 值形式的小说字号缩放校验：bool/非数字/越界都拒绝。
func ValidateNovelFontScaleValue(value jsontext.Value) *ipcerr.Error {
	scale, ok := floatValue(value)
	if !ok || scale < NovelFontScaleMin || scale > NovelFontScaleMax {
		return ipcerr.New("novel_font_scale_invalid", ipcerr.Field("novel_font_scale"),
			"小说字号缩放必须是 0.75~2.0 之间的数字")
	}
	return nil
}

// ValidateDetailImageScaleValue 是 JSON 值形式的详情页图片缩放校验。
func ValidateDetailImageScaleValue(value jsontext.Value) *ipcerr.Error {
	scale, ok := floatValue(value)
	if !ok || scale < DetailImageScaleMin || scale > DetailImageScaleMax {
		return ipcerr.New("detail_image_scale_invalid", ipcerr.Field("detail_image_scale"),
			"详情页图片缩放必须是 0.5~1.0 之间的数字")
	}
	return nil
}

// ValidateNovelBgColorValue 是 JSON 值形式的阅读背景色校验：必须是白名单语义键或空串。
func ValidateNovelBgColorValue(value jsontext.Value) *ipcerr.Error {
	color, ok := stringValue(value)
	if !ok || (color != "" && !slicesContains(NovelBgColors, color)) {
		return ipcerr.New("novel_bg_color_invalid", ipcerr.Field("novel_bg_color"), "阅读背景色无效")
	}
	return nil
}

// ValidateFilenameTemplateValue 是 JSON 值形式的下载文件名模板校验：非字符串拒绝；
// 内容经注入的 TemplateValidator 校验（未注入时跳过并记 warn）。
func ValidateFilenameTemplateValue(value jsontext.Value, kind TemplateKind, field string, validator TemplateValidator) *ipcerr.Error {
	template, ok := stringValue(value)
	if !ok {
		return ipcerr.New("filename_template_invalid", ipcerr.Field(field), "文件名模板必须是字符串")
	}
	if validator == nil {
		slog.Warn("未注入文件名模板校验钩子，跳过模板校验", "field", field)
		return nil
	}
	if err := validator(template, kind); err != nil {
		return ipcerr.New("filename_template_invalid", ipcerr.Field(field), "%s", err.Error())
	}
	return nil
}

// ValidateThumbTier 校验枚举字符串：非字符串或不在 allowed 内 → 返回调用方预构造的载荷。
// settings_save 的缩略图档位与启动页共用（code/field 由调用点给定）。
func ValidateThumbTier(value jsontext.Value, allowed []string, invalid *ipcerr.Error) *ipcerr.Error {
	tier, ok := stringValue(value)
	if !ok || !slicesContains(allowed, tier) {
		return invalid
	}
	return nil
}

// ValidateThemeColorValue 是 JSON 值形式的主题色板校验。
func ValidateThemeColorValue(value jsontext.Value) *ipcerr.Error {
	color, ok := stringValue(value)
	if !ok || !slicesContains(ThemeColors, color) {
		return ipcerr.New("palette_invalid", ipcerr.Field("theme_color"), "主题色板无效")
	}
	return nil
}

// intValue 严格解析 JSON 整数：仅接受数字字面量且必须是整数语法（1.0 / 1e2 / null /
// bool / 字符串都拒绝），对齐 serde_json `Value::as_i64`。
func intValue(value jsontext.Value) (int64, bool) {
	if value.Kind() != jsontext.KindNumber {
		return 0, false
	}
	var number int64
	if err := json.Unmarshal(value, &number); err != nil {
		return 0, false
	}
	return number, true
}

// floatValue 严格解析 JSON 数字：仅接受数字字面量，且要求有限值。
func floatValue(value jsontext.Value) (float64, bool) {
	if value.Kind() != jsontext.KindNumber {
		return 0, false
	}
	var number float64
	if err := json.Unmarshal(value, &number); err != nil {
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

// stringValue 严格解析 JSON 字符串：null / bool / 数字都拒绝（json/v2 对 null 不报错，
// 必须先用 Kind 区分）。
func stringValue(value jsontext.Value) (string, bool) {
	if value.Kind() != jsontext.KindString {
		return "", false
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return "", false
	}
	return text, true
}

// defaultBoolSetting 返回布尔运行参数在缺键时的默认值。
func defaultBoolSetting(key string) bool {
	switch key {
	case "translation_agent_adaptive_concurrency":
		return true
	case "translation_agent_replay_unknown", "translation_confirm_before_start":
		return false
	}
	return false
}

// boolSettingPtr 取布尔运行参数在 Settings 中的引用；未知键返回 nil。
func boolSettingPtr(s *Settings, key string) *bool {
	switch key {
	case "translation_agent_replay_unknown":
		return &s.TranslationAgentReplayUnknown
	case "translation_confirm_before_start":
		return &s.TranslationConfirmBeforeStart
	case "translation_agent_adaptive_concurrency":
		return &s.TranslationAgentAdaptiveConcurrency
	}
	return nil
}
