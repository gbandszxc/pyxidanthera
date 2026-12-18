package config

import (
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
)

// TestTranslationAgentIntRuleBoundaries 保护区间规则表的每一条边界（迁移自 Rust
// `translation_agent_defaults_match_plan` / 越界回落的表驱动核心）。
func TestTranslationAgentIntRuleBoundaries(t *testing.T) {
	for _, rule := range TranslationAgentIntRules {
		if !rule.Contains(rule.Default) {
			t.Fatalf("%s 的默认值 %d 不在区间 %d~%d", rule.Key, rule.Default, rule.Min, rule.Max)
		}
		for _, value := range []int64{rule.Min, rule.Default, rule.Max} {
			got, err := rule.Validate(jsontext.Value(strconv.FormatInt(value, 10)))
			if err != nil {
				t.Fatalf("%s 的合法值 %d 被拒绝: %v", rule.Key, value, err)
			}
			if got != value {
				t.Fatalf("%s 返回 %d，期望 %d", rule.Key, got, value)
			}
		}
		for _, value := range []int64{rule.Min - 1, rule.Max + 1} {
			if _, err := rule.Validate(jsontext.Value(strconv.FormatInt(value, 10))); err == nil {
				t.Fatalf("%s 的越界值 %d 未被拒绝", rule.Key, value)
			}
		}
		if _, err := rule.Validate(jsontext.Value(strconv.FormatInt(rule.Min-1, 10))); err != nil {
			requireIPCErr(t, err, "agent_int_invalid", rule.Message(), ipcerr.Field(rule.Key))
		}
	}

	// JSON 类型严格性：1.0 / bool / 字符串 / null 都不是整数。
	first := TranslationAgentIntRules[0]
	for _, raw := range []string{"8.0", "true", "\"8\"", "null", "1e2"} {
		if _, err := first.Validate(jsontext.Value(raw)); err == nil {
			t.Fatalf("运行参数 %s 非法接受 %s", first.Key, raw)
		}
	}
}

// TestValidateAgentSettingsCross 迁移自 Rust `translation_agent_cross_validation_rejects_conflicts`。
func TestValidateAgentSettingsCross(t *testing.T) {
	if err := ValidateAgentSettings(Default()); err != nil {
		t.Fatalf("默认配置应通过: %v", err)
	}

	settings := Default()
	settings.TranslationAgentOutputCap = 100_000
	settings.TranslationAgentContextWindow = 32_768
	err := ValidateAgentSettings(settings)
	requireIPCErr(t, err, "agent_settings_invalid", "单请求输出上限不能超过未知模型上下文窗口", nil)

	settings = Default()
	settings.TranslationAgentChunkTargetChars = 10_000
	err = ValidateAgentSettings(settings)
	requireIPCErr(t, err, "agent_settings_invalid", "分块目标字符数不能超过分块字符上限", nil)

	settings = Default()
	settings.TranslationAgentRecentHistoryTokens = 130_000
	settings.TranslationAgentSummaryTokens = 65_000
	err = ValidateAgentSettings(settings)
	requireIPCErr(t, err, "agent_settings_invalid", "保留近期历史与摘要目标之和不能超过上下文窗口", nil)

	settings = Default()
	settings.TranslationAgentGlobalConcurrency = 0
	err = ValidateAgentSettings(settings)
	requireIPCErr(t, err, "agent_int_invalid", "全局模型请求并发上限必须是 1~16 之间的整数",
		ipcerr.Field("translation_agent_global_concurrency"))
}

// TestValidateOutputDirRules 迁移自 Rust `validate_output_dir_rules`。
func TestValidateOutputDirRules(t *testing.T) {
	dataDir := t.TempDir()
	field := ipcerr.Field("output_dir")

	if _, err := ValidateOutputDir("   ", dataDir); err != nil {
		requireIPCErr(t, err, "output_dir_empty", "输出目录不能为空", field)
	} else {
		t.Fatalf("空白输出目录必须报 output_dir_empty")
	}
	if _, err := ValidateOutputDir("ab\u0001cd", dataDir); err != nil {
		requireIPCErr(t, err, "output_dir_invalid", "输出目录包含非法控制字符", field)
	} else {
		t.Fatalf("控制字符必须报 output_dir_invalid")
	}

	anchored, err := ValidateOutputDir("pixiv-out", dataDir)
	if err != nil {
		t.Fatalf("相对路径应通过校验: %v", err)
	}
	if anchored != filepath.Join(dataDir, "pixiv-out") {
		t.Fatalf("相对路径未锚定 dataDir: %q", anchored)
	}
	if info, statErr := os.Stat(anchored); statErr != nil || !info.IsDir() {
		t.Fatalf("校验通过后应创建输出目录: %v", statErr)
	}

	filePath := filepath.Join(dataDir, "existing-file")
	if writeErr := os.WriteFile(filePath, []byte("x"), 0o644); writeErr != nil {
		t.Fatalf("写测试文件失败: %v", writeErr)
	}
	if _, err := ValidateOutputDir(filePath, dataDir); err != nil {
		requireIPCErr(t, err, "output_dir_invalid", "输出目录指向一个已有文件", field)
	}

	blocker := filepath.Join(dataDir, "blocker")
	if writeErr := os.WriteFile(blocker, []byte("x"), 0o644); writeErr != nil {
		t.Fatalf("写阻塞文件失败: %v", writeErr)
	}
	_, err = ValidateOutputDir(filepath.Join(blocker, "sub"), dataDir)
	if err == nil || err.Code != "output_dir_create_failed" || !strings.HasPrefix(err.Message, "无法创建输出目录: ") {
		t.Fatalf("创建失败应返回 output_dir_create_failed: %+v", err)
	}

	if runtime.GOOS == "windows" {
		_, err = ValidateOutputDir("a*b?c*", dataDir)
		requireIPCErr(t, err, "output_dir_invalid", "输出目录包含非法字符: *?", field)
	}

	// JSON 值形式：非字符串（含 null）单独报「必须是字符串」。
	if _, err := ValidateOutputDirValue(jsontext.Value("null"), dataDir); err != nil {
		requireIPCErr(t, err, "output_dir_invalid", "输出目录必须是字符串", field)
	}
}

// TestValidateMaxWaitRules 迁移自 Rust `validate_max_wait_rules`。
func TestValidateMaxWaitRules(t *testing.T) {
	for _, value := range []int64{30, 180, 86_400} {
		if err := ValidateMaxWait(value); err != nil {
			t.Fatalf("合法最大等待时间 %d 被拒绝: %v", value, err)
		}
	}
	field := ipcerr.Field("max_wait_seconds")
	for _, value := range []int64{29, 86_401} {
		requireIPCErr(t, ValidateMaxWait(value), "max_wait_invalid",
			"最大等待时间必须是 30~86400 秒之间的整数", field)
	}
	if _, err := ValidateMaxWaitValue(jsontext.Value("180")); err != nil {
		t.Fatalf("合法 JSON 整数被拒绝: %v", err)
	}
	requireIPCErr(t, mustMaxWaitErr(t, "true"), "max_wait_invalid",
		"最大等待时间必须是 30~86400 秒之间的整数", field)
	requireIPCErr(t, mustMaxWaitErr(t, "\"180\""), "max_wait_invalid",
		"最大等待时间必须是 30~86400 秒之间的整数", field)
	requireIPCErr(t, mustMaxWaitErr(t, "180.0"), "max_wait_invalid",
		"最大等待时间必须是 30~86400 秒之间的整数", field)
	requireIPCErr(t, mustMaxWaitErr(t, "null"), "max_wait_invalid",
		"最大等待时间必须是 30~86400 秒之间的整数", field)
}

func mustMaxWaitErr(t *testing.T, raw string) *ipcerr.Error {
	t.Helper()
	_, err := ValidateMaxWaitValue(jsontext.Value(raw))
	return err
}

// TestValidateTranslationTimeoutRules 迁移自 Rust `validate_translation_timeout_rules`。
func TestValidateTranslationTimeoutRules(t *testing.T) {
	const message = "翻译超时时间必须是 30~3600 秒之间的整数"
	field := ipcerr.Field("translation_timeout_seconds")
	for _, value := range []int64{30, 600, 3600} {
		got, err := ValidateTranslationTimeoutValue(jsontext.Value(strconv.FormatInt(value, 10)))
		if err != nil || got != value {
			t.Fatalf("合法超时 %d 被拒绝: %v", value, err)
		}
	}
	for _, raw := range []string{"29", "3601", "0", "-5", "true", "\"600\"", "null", "600.5"} {
		_, err := ValidateTranslationTimeoutValue(jsontext.Value(raw))
		requireIPCErr(t, err, "translation_timeout_invalid", message, field)
	}
}

// TestValidateStreamIdleRules 保护流间空闲看门狗区间（ADR 0050）。
func TestValidateStreamIdleRules(t *testing.T) {
	const message = "流间空闲看门狗必须是 10~300 秒之间的整数"
	field := ipcerr.Field("translation_stream_idle_seconds")
	for _, value := range []int64{10, 60, 300} {
		got, err := ValidateStreamIdleValue(jsontext.Value(strconv.FormatInt(value, 10)))
		if err != nil || got != value {
			t.Fatalf("合法看门狗 %d 被拒绝: %v", value, err)
		}
	}
	for _, raw := range []string{"9", "301", "0", "-1", "true", "\"60\"", "null", "60.5"} {
		_, err := ValidateStreamIdleValue(jsontext.Value(raw))
		requireIPCErr(t, err, "stream_idle_invalid", message, field)
	}
}

// TestValidateImageCacheMaxRules 迁移自 Rust `validate_image_cache_max_rules`。
func TestValidateImageCacheMaxRules(t *testing.T) {
	const message = "图片缓存上限必须是 256~2048 MiB 之间的整数"
	field := ipcerr.Field("image_cache_max_mib")
	for _, value := range []int64{256, 512, 2048} {
		got, err := ValidateImageCacheMaxValue(jsontext.Value(strconv.FormatInt(value, 10)))
		if err != nil || got != value {
			t.Fatalf("合法缓存上限 %d 被拒绝: %v", value, err)
		}
	}
	for _, raw := range []string{"255", "2049", "0", "-5", "true", "\"512\"", "null", "512.5"} {
		_, err := ValidateImageCacheMaxValue(jsontext.Value(raw))
		requireIPCErr(t, err, "image_cache_max_invalid", message, field)
	}
}

// TestValidateImagePreloadPagesRules 保护图片预加载页数的 JSON 校验边界。
func TestValidateImagePreloadPagesRules(t *testing.T) {
	const message = "图片预加载页数必须是 1~20 之间的整数"
	field := ipcerr.Field("image_preload_pages")
	for _, value := range []int64{1, 6, 20} {
		got, err := ValidateImagePreloadPagesValue(jsontext.Value(strconv.FormatInt(value, 10)))
		if err != nil || got != value {
			t.Fatalf("合法预加载页数 %d 被拒绝: %v", value, err)
		}
	}
	for _, raw := range []string{"0", "21", "-1", "true", "\"6\"", "null", "6.5"} {
		_, err := ValidateImagePreloadPagesValue(jsontext.Value(raw))
		requireIPCErr(t, err, "image_preload_pages_invalid", message, field)
	}
}

// TestValidateNovelFontScaleRules 迁移自 Rust `validate_novel_font_scale_rules`。
func TestValidateNovelFontScaleRules(t *testing.T) {
	const message = "小说字号缩放必须是 0.75~2.0 之间的数字"
	field := ipcerr.Field("novel_font_scale")
	for _, raw := range []string{"1.0", "0.75", "2.0", "1.25", "1"} {
		if err := ValidateNovelFontScaleValue(jsontext.Value(raw)); err != nil {
			t.Fatalf("合法字号缩放 %s 被拒绝: %v", raw, err)
		}
	}
	for _, raw := range []string{"0.5", "2.5", "9.9", "\"abc\"", "true", "null"} {
		requireIPCErr(t, ValidateNovelFontScaleValue(jsontext.Value(raw)),
			"novel_font_scale_invalid", message, field)
	}
}

// TestValidateDetailImageScaleRules 迁移自 Rust `validate_detail_image_scale_rules`。
func TestValidateDetailImageScaleRules(t *testing.T) {
	const message = "详情页图片缩放必须是 0.5~1.0 之间的数字"
	field := ipcerr.Field("detail_image_scale")
	for _, raw := range []string{"1.0", "0.5", "1", "0.75"} {
		if err := ValidateDetailImageScaleValue(jsontext.Value(raw)); err != nil {
			t.Fatalf("合法详情页缩放 %s 被拒绝: %v", raw, err)
		}
	}
	for _, raw := range []string{"0.4", "1.5", "9.9", "\"abc\"", "true", "null"} {
		requireIPCErr(t, ValidateDetailImageScaleValue(jsontext.Value(raw)),
			"detail_image_scale_invalid", message, field)
	}
}

// TestValidateNovelBgColorRules 迁移自 Rust `validate_novel_bg_color_rules`。
func TestValidateNovelBgColorRules(t *testing.T) {
	field := ipcerr.Field("novel_bg_color")
	for _, raw := range []string{`""`, `"green"`, `"kraft"`, `"warm"`, `"mist"`, `"blush"`} {
		if err := ValidateNovelBgColorValue(jsontext.Value(raw)); err != nil {
			t.Fatalf("合法背景色 %s 被拒绝: %v", raw, err)
		}
	}
	for _, raw := range []string{`"hotpink"`, "1", "true", "null"} {
		requireIPCErr(t, ValidateNovelBgColorValue(jsontext.Value(raw)),
			"novel_bg_color_invalid", "阅读背景色无效", field)
	}
}

// TestValidateThumbTierRules 迁移自 Rust `validate_thumb_tier_rules`，并覆盖启动页复用。
func TestValidateThumbTierRules(t *testing.T) {
	invalid := ipcerr.New("thumb_tier_invalid", ipcerr.Field("thumb_quality_grid"), "列表缩略图档位无效")
	if err := ValidateThumbTier(jsontext.Value(`"large"`), ThumbGridTiers, invalid); err != nil {
		t.Fatalf("合法档位被拒绝: %v", err)
	}
	for _, raw := range []string{`"huge"`, "1", "null"} {
		requireIPCErr(t, ValidateThumbTier(jsontext.Value(raw), ThumbGridTiers, invalid),
			"thumb_tier_invalid", "列表缩略图档位无效", ipcerr.Field("thumb_quality_grid"))
	}

	startupErr := ipcerr.New("startup_page_invalid", ipcerr.Field("startup_page"), "应用启动页无效")
	if err := ValidateThumbTier(jsontext.Value(`"/browse/home"`), StartupPages, startupErr); err != nil {
		t.Fatalf("合法启动页被拒绝: %v", err)
	}
	requireIPCErr(t, ValidateThumbTier(jsontext.Value(`"/unknown"`), StartupPages, startupErr),
		"startup_page_invalid", "应用启动页无效", ipcerr.Field("startup_page"))

	themeErr := ValidateThemeColorValue(jsontext.Value(`"amber"`))
	if themeErr != nil {
		t.Fatalf("合法色板被拒绝: %v", themeErr)
	}
	requireIPCErr(t, ValidateThemeColorValue(jsontext.Value(`"hotpink"`)),
		"palette_invalid", "主题色板无效", ipcerr.Field("theme_color"))
}

// TestValidateFilenameTemplateValueRules 迁移自 Rust `validate_filename_template_rules`。
func TestValidateFilenameTemplateValueRules(t *testing.T) {
	for _, raw := range []string{"42", "true", "null"} {
		err := ValidateFilenameTemplateValue(jsontext.Value(raw), TemplateKindIllust, "illust_filename_template", fakeTemplateValidator)
		requireIPCErr(t, err, "filename_template_invalid", "文件名模板必须是字符串",
			ipcerr.Field("illust_filename_template"))
	}

	// 未注入钩子：跳过校验（装配期再兜底），不得把错误归咎于用户输入。
	if err := ValidateFilenameTemplateValue(jsontext.Value(`""`), TemplateKindNovel, "novel_filename_template", nil); err != nil {
		t.Fatalf("未注入钩子时应跳过校验: %v", err)
	}

	err := ValidateFilenameTemplateValue(jsontext.Value(`""`), TemplateKindNovel, "novel_filename_template", fakeTemplateValidator)
	requireIPCErr(t, err, "filename_template_invalid", "模板不能为空", ipcerr.Field("novel_filename_template"))

	err = ValidateFilenameTemplateValue(jsontext.Value(`"{title}_{pid}"`), TemplateKindIllust, "illust_filename_template", fakeTemplateValidator)
	requireIPCErr(t, err, "filename_template_invalid", "插画模板必须包含 {page} 或 {page1}",
		ipcerr.Field("illust_filename_template"))
}
