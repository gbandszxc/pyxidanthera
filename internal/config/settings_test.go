package config

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
)

// writeSettings 把 raw 写入临时 config 目录的 settings.json。
func writeSettings(t *testing.T, dir, raw string) {
	t.Helper()
	if err := os.WriteFile(SettingsPath(dir), []byte(raw), 0o644); err != nil {
		t.Fatalf("写 settings.json 失败: %v", err)
	}
}

// loadSettings 从临时目录加载（可选注入模板校验钩子）。
func loadSettings(t *testing.T, dir string, opts ...Option) *Settings {
	t.Helper()
	return Load(dir, opts...)
}

// requireIPCErr 断言结构化错误码/字段/文案逐字一致。
func requireIPCErr(t *testing.T, err *ipcerr.Error, code, message string, field *string) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误 code=%s，实际 nil", code)
	}
	if err.Code != code {
		t.Fatalf("code = %q，期望 %q", err.Code, code)
	}
	if err.Message != message {
		t.Fatalf("message = %q，期望 %q", err.Message, message)
	}
	switch {
	case field == nil && err.Field != nil:
		t.Fatalf("field = %q，期望 nil", *err.Field)
	case field != nil && err.Field == nil:
		t.Fatalf("field = nil，期望 %q", *field)
	case field != nil && err.Field != nil && *err.Field != *field:
		t.Fatalf("field = %q，期望 %q", *err.Field, *field)
	}
}

// TestSettingsHas59Keys 保护 settings.json 的线上形状：59 个键、snake_case、无重复。
func TestSettingsHas59Keys(t *testing.T) {
	typ := reflect.TypeOf(Settings{})
	if typ.NumField() != 59 {
		t.Fatalf("Settings 字段数 = %d，期望 59", typ.NumField())
	}
	seen := make(map[string]bool, 59)
	for i := range typ.NumField() {
		field := typ.Field(i)
		key, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if key == "" || key == "-" {
			t.Fatalf("字段 %s 缺少 json tag", field.Name)
		}
		if !isSnakeCase(key) {
			t.Fatalf("字段 %s 的键 %q 不是 snake_case", field.Name, key)
		}
		if seen[key] {
			t.Fatalf("重复的键 %q", key)
		}
		seen[key] = true
	}
	if len(seen) != 59 {
		t.Fatalf("唯一键数 = %d，期望 59", len(seen))
	}
}

// TestDefaultMatchesRust 迁移自 Rust `defaults_match_python` 与 `translation_agent_defaults_match_plan`。
func TestDefaultMatchesRust(t *testing.T) {
	s := Default()
	if !strings.HasSuffix(filepath.ToSlash(s.OutputDir), "Downloads/pyxidanthera") {
		t.Fatalf("默认输出目录错误: %q", s.OutputDir)
	}
	if len(s.OutputFormats) != 2 || s.OutputFormats[0] != "txt" || s.OutputFormats[1] != "markdown" {
		t.Fatalf("output_formats 默认值错误: %v", s.OutputFormats)
	}
	checks := map[string]bool{
		"language":                                s.Language == "zh-CN",
		"theme":                                   s.Theme == "auto",
		"theme_color":                             s.ThemeColor == "pixiv",
		"startup_page":                            s.StartupPage == "/browse/home",
		"backend_port":                            s.BackendPort == nil,
		"max_wait_seconds":                        s.MaxWaitSeconds == 180,
		"show_r18":                                s.ShowR18,
		"thumb_quality_grid":                      s.ThumbQualityGrid == "medium",
		"thumb_quality_detail":                    s.ThumbQualityDetail == "medium",
		"thumb_quality_fullscreen":                s.ThumbQualityFullscreen == "large",
		"image_cache_max_mib":                     s.ImageCacheMaxMib == DefaultImageCacheMaxMiB,
		"image_preload_enabled":                   s.ImagePreloadEnabled,
		"image_preload_pages":                     s.ImagePreloadPages == DefaultImagePreloadPages,
		"detail_image_scale":                      s.DetailImageScale == 1.0,
		"novel_font_scale":                        s.NovelFontScale == 1.0,
		"novel_bg_color":                          s.NovelBgColor == "",
		"illust_filename_template":                s.IllustFilenameTemplate == IllustFilenameTemplateDefault,
		"novel_filename_template":                 s.NovelFilenameTemplate == NovelFilenameTemplateDefault,
		"novel_series_filename_template":          s.NovelSeriesFilenameTemplate == NovelSeriesFilenameTemplateDefault,
		"saucenao_api_key":                        s.SaucenaoAPIKey == "",
		"translation_api_format":                  s.TranslationAPIFormat == "chat_completions",
		"translation_timeout_seconds":             s.TranslationTimeoutSeconds == DefaultTranslationTimeoutSeconds,
		"translation_stream_idle_seconds":         s.TranslationStreamIdleSeconds == DefaultStreamIdleSeconds,
		"translation_extra":                       string(s.TranslationExtra) == "{}",
		"translation_agent_global_concurrency":    s.TranslationAgentGlobalConcurrency == 8,
		"translation_agent_novel_concurrency":     s.TranslationAgentNovelConcurrency == 6,
		"translation_agent_active_novels":         s.TranslationAgentActiveNovels == 2,
		"translation_agent_adaptive_concurrency":  s.TranslationAgentAdaptiveConcurrency,
		"translation_agent_retry_limit":           s.TranslationAgentRetryLimit == 2,
		"translation_agent_backoff_base_ms":       s.TranslationAgentBackoffBaseMS == 1_000,
		"translation_agent_backoff_max_seconds":   s.TranslationAgentBackoffMaxSeconds == 120,
		"translation_agent_rework_rounds":         s.TranslationAgentReworkRounds == 2,
		"translation_agent_split_depth":           s.TranslationAgentSplitDepth == 3,
		"translation_agent_tool_corrections":      s.TranslationAgentToolCorrections == 2,
		"translation_agent_max_turns":             s.TranslationAgentMaxTurns == 24,
		"translation_agent_stall_limit":           s.TranslationAgentStallLimit == 8,
		"translation_agent_context_window":        s.TranslationAgentContextWindow == 131_072,
		"translation_agent_output_cap":            s.TranslationAgentOutputCap == 16_384,
		"translation_agent_compact_percent":       s.TranslationAgentCompactPercent == 75,
		"translation_agent_recent_history_tokens": s.TranslationAgentRecentHistoryTokens == 4_096,
		"translation_agent_summary_tokens":        s.TranslationAgentSummaryTokens == 2_048,
		"translation_agent_chunk_target_chars":    s.TranslationAgentChunkTargetChars == 3_000,
		"translation_agent_chunk_max_chars":       s.TranslationAgentChunkMaxChars == 6_000,
		"translation_agent_context_chars":         s.TranslationAgentContextChars == 600,
		"translation_call_budget":                 s.TranslationCallBudget == 0,
		"translation_agent_replay_unknown":        !s.TranslationAgentReplayUnknown,
		"translation_confirm_before_start":        !s.TranslationConfirmBeforeStart,
		"notifications_enabled":                   s.NotificationsEnabled,
		"webdav_url":                              s.WebdavURL == "",
		"webdav_username":                         s.WebdavUsername == "",
		"sync_scope_history":                      s.SyncScopeHistory,
		"sync_scope_auth":                         s.SyncScopeAuth,
		"sync_scope_saucenao":                     s.SyncScopeSaucenao,
	}
	for key, ok := range checks {
		if !ok {
			t.Fatalf("默认值错误: %s", key)
		}
	}
	if err := ValidateAgentSettings(s); err != nil {
		t.Fatalf("默认配置必须通过运行参数校验: %v", err)
	}
}

// TestSaveEmitsAllKeys 保护保存形状：59 个键全部输出（不因 omitempty 丢键）。
func TestSaveEmitsAllKeys(t *testing.T) {
	data, err := json.Marshal(Default(), jsontext.WithIndent("  "))
	if err != nil {
		t.Fatalf("marshal 失败: %v", err)
	}
	var object map[string]jsontext.Value
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("输出不是 JSON 对象: %v", err)
	}
	if len(object) != 59 {
		t.Fatalf("保存键数 = %d，期望 59", len(object))
	}
}

// TestLoadCreatesFileWithDefaults 迁移自 Rust `init_creates_file_with_defaults`。
func TestLoadCreatesFileWithDefaults(t *testing.T) {
	dir := t.TempDir()
	s := loadSettings(t, dir)
	if s.MaxWaitSeconds != 180 {
		t.Fatalf("默认 max_wait_seconds = %d", s.MaxWaitSeconds)
	}
	raw, err := os.ReadFile(SettingsPath(dir))
	if err != nil {
		t.Fatalf("默认文件未写入: %v", err)
	}
	text := string(raw)
	for _, part := range []string{
		"\"max_wait_seconds\": 180",
		"\"translation_timeout_seconds\": 600",
		"\"language\": \"zh-CN\"",
		"\"translation_extra\": {}",
	} {
		if !strings.Contains(text, part) {
			t.Fatalf("默认文件缺少 %q:\n%s", part, text)
		}
	}
	if !strings.HasSuffix(text, "\n") {
		t.Fatalf("settings.json 末尾必须有换行")
	}
	if !strings.Contains(text, "  \"output_dir\":") {
		t.Fatalf("settings.json 必须是 2 空格缩进")
	}
}

// TestLoadMissingKeysFilledUnknownIgnored 迁移自 Rust `missing_keys_filled_and_unknown_ignored`。
func TestLoadMissingKeysFilledUnknownIgnored(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"output_dir":"/tmp/x","unknown_key":123}`)
	s := loadSettings(t, dir)
	if s.OutputDir != "/tmp/x" {
		t.Fatalf("output_dir = %q", s.OutputDir)
	}
	if s.Language != "zh-CN" {
		t.Fatalf("缺键 language 应回填默认，实际 %q", s.Language)
	}
	if len(s.OutputFormats) != 2 {
		t.Fatalf("缺键 output_formats 应回填默认，实际 %v", s.OutputFormats)
	}
	if !s.ShowR18 || s.ThumbQualityGrid != "medium" || s.ThumbQualityDetail != "medium" ||
		s.ThumbQualityFullscreen != "large" || s.ImageCacheMaxMib != DefaultImageCacheMaxMiB ||
		!s.ImagePreloadEnabled || s.ImagePreloadPages != DefaultImagePreloadPages ||
		s.DetailImageScale != 1.0 || s.NovelFontScale != 1.0 || s.NovelBgColor != "" {
		t.Fatalf("缺键的新增字段未回填默认: %+v", s)
	}
	if s.IllustFilenameTemplate != IllustFilenameTemplateDefault ||
		s.NovelFilenameTemplate != NovelFilenameTemplateDefault ||
		s.NovelSeriesFilenameTemplate != NovelSeriesFilenameTemplateDefault {
		t.Fatalf("缺键的模板未回填默认: %+v", s)
	}
	if s.TranslationAPIFormat != "chat_completions" ||
		s.TranslationTimeoutSeconds != DefaultTranslationTimeoutSeconds ||
		s.StartupPage != "/browse/home" {
		t.Fatalf("缺键的翻译/启动页未回填默认: %+v", s)
	}
}

// TestStartupPageRoundtripAndInvalidFallback 迁移自同名 Rust 测试。
func TestStartupPageRoundtripAndInvalidFallback(t *testing.T) {
	dir := t.TempDir()
	for _, page := range StartupPages {
		s := Default()
		s.StartupPage = page
		if err := s.Save(dir); err != nil {
			t.Fatalf("保存 startup_page=%s 失败: %v", page, err)
		}
		if got := loadSettings(t, dir).StartupPage; got != page {
			t.Fatalf("合法启动页 %q 往返后变成 %q", page, got)
		}
	}
	writeSettings(t, dir, `{"startup_page":"/unknown","theme":"dark"}`)
	s := loadSettings(t, dir)
	if s.StartupPage != "/browse/home" {
		t.Fatalf("非法启动页应回落默认，实际 %q", s.StartupPage)
	}
	if s.Theme != "dark" {
		t.Fatalf("其余键不应被连带重置，theme=%q", s.Theme)
	}
}

// TestInvalidThumbTierFallsBackOnLoad 迁移自 Rust `invalid_thumb_tier_falls_back_to_default_on_load`。
func TestInvalidThumbTierFallsBackOnLoad(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"thumb_quality_grid":"huge","thumb_quality_detail":"small","thumb_quality_fullscreen":"medium"}`)
	s := loadSettings(t, dir)
	if s.ThumbQualityGrid != "medium" || s.ThumbQualityDetail != "medium" || s.ThumbQualityFullscreen != "large" {
		t.Fatalf("非法档位未回落默认: %+v", s)
	}
	writeSettings(t, dir, `{"thumb_quality_grid":"small","thumb_quality_detail":"original","thumb_quality_fullscreen":"original"}`)
	s = loadSettings(t, dir)
	if s.ThumbQualityGrid != "small" || s.ThumbQualityDetail != "original" || s.ThumbQualityFullscreen != "original" {
		t.Fatalf("合法档位必须原样保留: %+v", s)
	}
}

// TestNovelFontScaleLoadFallback 迁移自 Rust `invalid_novel_font_scale_falls_back_to_default_on_load`。
func TestNovelFontScaleLoadFallback(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"novel_font_scale":9.9}`)
	if got := loadSettings(t, dir).NovelFontScale; got != 1.0 {
		t.Fatalf("越界字号缩放应回落 1.0，实际 %v", got)
	}
	for _, scale := range []string{"0.75", "1.25", "2.0"} {
		writeSettings(t, dir, `{"novel_font_scale":`+scale+`}`)
		if got := loadSettings(t, dir).NovelFontScale; got != mustFloat(t, scale) {
			t.Fatalf("合法字号缩放 %s 被改成 %v", scale, got)
		}
	}
}

// TestDetailImageScaleLoadFallback 迁移自 Rust `invalid_detail_image_scale_falls_back_to_default_on_load`。
func TestDetailImageScaleLoadFallback(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"9.9", "0.1", "0.0"} {
		writeSettings(t, dir, `{"detail_image_scale":`+bad+`}`)
		if got := loadSettings(t, dir).DetailImageScale; got != 1.0 {
			t.Fatalf("非法详情页缩放 %s 应回落 1.0，实际 %v", bad, got)
		}
	}
	for _, good := range []string{"0.5", "0.75", "1.0"} {
		writeSettings(t, dir, `{"detail_image_scale":`+good+`}`)
		if got := loadSettings(t, dir).DetailImageScale; got != mustFloat(t, good) {
			t.Fatalf("合法详情页缩放 %s 被改成 %v", good, got)
		}
	}
}

// TestNovelBgColorLoadFallback 迁移自 Rust `invalid_novel_bg_color_falls_back_to_default_on_load`。
func TestNovelBgColorLoadFallback(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"novel_bg_color":"hotpink"}`)
	if got := loadSettings(t, dir).NovelBgColor; got != "" {
		t.Fatalf("非法背景色应回落空串，实际 %q", got)
	}
	for _, color := range []string{"", "green", "kraft", "warm", "mist", "blush"} {
		writeSettings(t, dir, `{"novel_bg_color":"`+color+`"}`)
		if got := loadSettings(t, dir).NovelBgColor; got != color {
			t.Fatalf("合法背景色 %q 被改成 %q", color, got)
		}
	}
}

// TestTranslationAPIFormatLoadFallback 迁移自 Rust `invalid_translation_api_format_falls_back_to_default_on_load`。
func TestTranslationAPIFormatLoadFallback(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"translation_api_format":"grpc"}`)
	if got := loadSettings(t, dir).TranslationAPIFormat; got != "chat_completions" {
		t.Fatalf("非法协议应回落 chat_completions，实际 %q", got)
	}
	for _, format := range []string{"responses", "anthropic"} {
		writeSettings(t, dir, `{"translation_api_format":"`+format+`"}`)
		if got := loadSettings(t, dir).TranslationAPIFormat; got != format {
			t.Fatalf("合法协议 %q 被改成 %q", format, got)
		}
	}
}

// TestTimeoutAndCacheLoadFallback 迁移自 Rust 的超时/缓存上限往返测试。
func TestTimeoutAndCacheLoadFallback(t *testing.T) {
	dir := t.TempDir()
	for _, seconds := range []int64{TranslationTimeoutMinSeconds, 900, TranslationTimeoutMaxSeconds} {
		writeSettings(t, dir, `{"translation_timeout_seconds":`+itoa(seconds)+`}`)
		if got := loadSettings(t, dir).TranslationTimeoutSeconds; got != seconds {
			t.Fatalf("合法超时 %d 被改成 %d", seconds, got)
		}
	}
	for _, seconds := range []int64{0, -1, TranslationTimeoutMaxSeconds + 1} {
		writeSettings(t, dir, `{"translation_timeout_seconds":`+itoa(seconds)+`}`)
		if got := loadSettings(t, dir).TranslationTimeoutSeconds; got != DefaultTranslationTimeoutSeconds {
			t.Fatalf("非法超时 %d 应回落默认，实际 %d", seconds, got)
		}
	}
	for _, mib := range []int64{ImageCacheMinMiB, 512, 1024, ImageCacheMaxMiB} {
		writeSettings(t, dir, `{"image_cache_max_mib":`+itoa(mib)+`}`)
		if got := loadSettings(t, dir).ImageCacheMaxMib; got != mib {
			t.Fatalf("合法缓存上限 %d 被改成 %d", mib, got)
		}
	}
	for _, mib := range []int64{0, -1, ImageCacheMaxMiB + 1} {
		writeSettings(t, dir, `{"image_cache_max_mib":`+itoa(mib)+`}`)
		if got := loadSettings(t, dir).ImageCacheMaxMib; got != DefaultImageCacheMaxMiB {
			t.Fatalf("非法缓存上限 %d 应回落默认，实际 %d", mib, got)
		}
	}
	for _, pages := range []int64{ImagePreloadMinPages, 6, ImagePreloadMaxPages} {
		writeSettings(t, dir, `{"image_preload_pages":`+itoa(pages)+`}`)
		if got := loadSettings(t, dir).ImagePreloadPages; got != pages {
			t.Fatalf("合法预加载页数 %d 被改成 %d", pages, got)
		}
	}
	for _, pages := range []int64{0, -1, ImagePreloadMaxPages + 1} {
		writeSettings(t, dir, `{"image_preload_pages":`+itoa(pages)+`}`)
		if got := loadSettings(t, dir).ImagePreloadPages; got != DefaultImagePreloadPages {
			t.Fatalf("非法预加载页数 %d 应回落默认，实际 %d", pages, got)
		}
	}
	writeSettings(t, dir, `{"image_preload_enabled":false}`)
	if loadSettings(t, dir).ImagePreloadEnabled {
		t.Fatalf("显式关闭的 image_preload_enabled 未保留")
	}
}

// fakeTemplateValidator 模拟 internal/filename 的校验规则（只覆盖测试所需分支）。
func fakeTemplateValidator(template string, kind TemplateKind) error {
	if template == "" {
		return errors.New("模板不能为空")
	}
	if strings.Contains(template, "{foo}") {
		return errors.New("未知占位符：{foo}")
	}
	switch kind {
	case TemplateKindIllust:
		if !strings.Contains(template, "{page}") && !strings.Contains(template, "{page1}") {
			return errors.New("插画模板必须包含 {page} 或 {page1}")
		}
	case TemplateKindNovelSeries:
		if !strings.Contains(template, "{order}") {
			return errors.New("小说系列模板必须包含 {order}")
		}
	}
	return nil
}

// TestFilenameTemplateLoadFallback 迁移自 Rust `filename_template_roundtrip_and_invalid_fallback_on_load`。
func TestFilenameTemplateLoadFallback(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"illust_filename_template":"{user}_{pid}_p{page1}","novel_filename_template":"{nid}_{title}","novel_series_filename_template":"{sid}_{order}_{title}"}`)
	s := loadSettings(t, dir, WithTemplateValidator(fakeTemplateValidator))
	if s.IllustFilenameTemplate != "{user}_{pid}_p{page1}" ||
		s.NovelFilenameTemplate != "{nid}_{title}" ||
		s.NovelSeriesFilenameTemplate != "{sid}_{order}_{title}" {
		t.Fatalf("合法自定义模板必须原样保留: %+v", s)
	}

	writeSettings(t, dir, `{"illust_filename_template":"{foo}_{pid}_p{page}","novel_filename_template":"","novel_series_filename_template":"{title}_{nid}"}`)
	s = loadSettings(t, dir, WithTemplateValidator(fakeTemplateValidator))
	if s.IllustFilenameTemplate != IllustFilenameTemplateDefault ||
		s.NovelFilenameTemplate != NovelFilenameTemplateDefault ||
		s.NovelSeriesFilenameTemplate != NovelSeriesFilenameTemplateDefault {
		t.Fatalf("非法模板应回落默认: %+v", s)
	}

	// 未注入钩子：跳过校验，保留文件里的值（装配期由内部 filename 实现兜底）。
	writeSettings(t, dir, `{"illust_filename_template":"{foo}_{pid}_p{page}"}`)
	s = loadSettings(t, dir)
	if s.IllustFilenameTemplate != "{foo}_{pid}_p{page}" {
		t.Fatalf("未注入钩子时不应改写模板，实际 %q", s.IllustFilenameTemplate)
	}
}

// TestCorruptFileBackedUpAndRebuilt 迁移自 Rust `corrupt_file_backed_up_and_rebuilt`。
func TestCorruptFileBackedUpAndRebuilt(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, "{ not valid json !!!")
	s := loadSettings(t, dir)
	if s.MaxWaitSeconds != 180 {
		t.Fatalf("损坏文件应回落默认，实际 %d", s.MaxWaitSeconds)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录失败: %v", err)
	}
	backups := 0
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".corrupt-") {
			backups++
		}
	}
	if backups != 1 {
		t.Fatalf("应恰好有一个损坏备份，实际 %d", backups)
	}
}

// TestKnownFieldNullIsCorrupt 保护严格性：Rust serde 对已知非 Option 字段的 null 报错，
// 整份配置按损坏处理并重建默认（json/v2 的 null 置零不报错，必须显式拦截）。
func TestKnownFieldNullIsCorrupt(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"output_dir":"/custom/out","language":null}`)
	s := loadSettings(t, dir)
	if !strings.HasSuffix(filepath.ToSlash(s.OutputDir), "Downloads/pyxidanthera") {
		t.Fatalf("null 字段应触发整份重建默认，output_dir=%q", s.OutputDir)
	}
	if s.Language != "zh-CN" {
		t.Fatalf("null 字段应触发整份重建默认，language=%q", s.Language)
	}
	entries, _ := os.ReadDir(dir)
	backups := 0
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".corrupt-") {
			backups++
		}
	}
	if backups != 1 {
		t.Fatalf("null 字段应产生一份损坏备份，实际 %d", backups)
	}

	// 顶层 null / 数组同样视为损坏。
	writeSettings(t, dir, `null`)
	s = loadSettings(t, dir)
	if s.Language != "zh-CN" || s.MaxWaitSeconds != 180 {
		t.Fatalf("顶层 null 应重建默认: %+v", s)
	}
}

// TestMigratesLegacyDownloadsOutputDir 迁移自 Rust `migrates_legacy_downloads_output_dir`。
func TestMigratesLegacyDownloadsOutputDir(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"output_dir":"downloads"}`)
	s := loadSettings(t, dir)
	if s.OutputDir == "downloads" {
		t.Fatalf("旧默认 downloads 必须迁移")
	}
	if !strings.HasSuffix(filepath.ToSlash(s.OutputDir), "Downloads/pyxidanthera") {
		t.Fatalf("迁移结果错误: %q", s.OutputDir)
	}
}

// TestSaveRoundtrip 迁移自 Rust `save_roundtrip`：Save→Load 语义等价。
func TestSaveRoundtrip(t *testing.T) {
	dir := t.TempDir()
	want := Default()
	want.MaxWaitSeconds = 3600
	want.Language = "en-US"
	want.TranslationModel = "中文模型"
	if err := want.Save(dir); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	got := loadSettings(t, dir)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Save→Load 不满足语义等价:\nwant=%+v\n got=%+v", want, got)
	}
	raw, err := os.ReadFile(SettingsPath(dir))
	if err != nil {
		t.Fatalf("读文件失败: %v", err)
	}
	if !strings.Contains(string(raw), "中文模型") {
		t.Fatalf("非 ASCII 不得转义:\n%s", raw)
	}
}

// TestTranslationAgentNormalization 迁移自 Rust 的 agent 越界/缺键/交叉冲突测试。
func TestTranslationAgentNormalization(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{
		"translation_agent_global_concurrency": 0,
		"translation_agent_context_window": 100,
		"translation_agent_chunk_target_chars": 9999,
		"translation_agent_chunk_max_chars": 6000,
		"translation_call_budget": -1
	}`)
	s := loadSettings(t, dir)
	if s.TranslationAgentGlobalConcurrency != 8 {
		t.Fatalf("越界并发应回落 8，实际 %d", s.TranslationAgentGlobalConcurrency)
	}
	if s.TranslationAgentContextWindow != 131_072 {
		t.Fatalf("越界上下文窗口应回落 131072，实际 %d", s.TranslationAgentContextWindow)
	}
	if s.TranslationAgentChunkTargetChars != 3_000 || s.TranslationAgentChunkMaxChars != 6_000 {
		t.Fatalf("交叉冲突应整组回落默认: target=%d max=%d",
			s.TranslationAgentChunkTargetChars, s.TranslationAgentChunkMaxChars)
	}
	if s.TranslationCallBudget != 0 {
		t.Fatalf("越界预算应回落 0，实际 %d", s.TranslationCallBudget)
	}
	if s.TranslationAgentRetryLimit != 2 || s.TranslationAgentSplitDepth != 3 ||
		s.TranslationAgentToolCorrections != 2 || s.TranslationAgentContextChars != 600 ||
		s.TranslationAgentRecentHistoryTokens != 4_096 || s.TranslationAgentReplayUnknown {
		t.Fatalf("缺键的运行参数未回填默认: %+v", s)
	}

	// 显式 0 是 retry_limit 的合法值，必须保留（present 判断的意义）。
	writeSettings(t, dir, `{"translation_agent_retry_limit":0}`)
	if got := loadSettings(t, dir).TranslationAgentRetryLimit; got != 0 {
		t.Fatalf("显式合法 0 被改成 %d", got)
	}

	// 1.2.x 旧默认 32768 一次性迁移到 131072。
	writeSettings(t, dir, `{"translation_agent_context_window":32768}`)
	if got := loadSettings(t, dir).TranslationAgentContextWindow; got != 131_072 {
		t.Fatalf("32768 应迁移到 131072，实际 %d", got)
	}

	// output_cap 超过（合法的）上下文窗口 → 回落到 min(16384, window)。
	writeSettings(t, dir, `{"translation_agent_context_window":20000,"translation_agent_output_cap":262144}`)
	if got := loadSettings(t, dir).TranslationAgentOutputCap; got != 16_384 {
		t.Fatalf("output_cap 应回落 min(16384, window)，实际 %d", got)
	}

	// recent + summary 超过上下文窗口 → 两项回落默认。
	writeSettings(t, dir, `{"translation_agent_context_window":16384,"translation_agent_recent_history_tokens":16000,"translation_agent_summary_tokens":16000}`)
	s = loadSettings(t, dir)
	if s.TranslationAgentRecentHistoryTokens != 4_096 || s.TranslationAgentSummaryTokens != 2_048 {
		t.Fatalf("近期历史+摘要超窗应回落默认: recent=%d summary=%d",
			s.TranslationAgentRecentHistoryTokens, s.TranslationAgentSummaryTokens)
	}
}

// isSnakeCase 判断键名只含小写字母、数字与下划线。
func isSnakeCase(key string) bool {
	for _, c := range key {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return key != ""
}

// mustFloat 把测试字面量转为 float64。
func mustFloat(t *testing.T, text string) float64 {
	t.Helper()
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		t.Fatalf("测试字面量 %q 不是浮点数: %v", text, err)
	}
	return value
}

// itoa 把整数转为十进制字面量，用于拼接 JSON。
func itoa(value int64) string { return strconv.FormatInt(value, 10) }
