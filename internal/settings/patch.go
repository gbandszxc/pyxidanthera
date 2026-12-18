// patch.go 迁移 Rust `commands/settings_cmds.rs::apply_settings_patch` 的纯函数部分。
//
// 补丁是 partial JSON：只更新出现在白名单里的键，其余键（含未知键）原样忽略。
// 校验顺序、错误码、字段名与中文文案逐条照搬 Rust，保证前端按 `field` 停靠、
// 按 `code` 取 i18n 文案的行为不变。

package settings

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
)

// writableKeys 是可写入 settings.json 的键白名单（59 项）。
// `saucenao_api_key` 也在其中，但写入前要 trim，单独处理。
var writableKeys = []string{
	"translation_api_url",
	"translation_api_format",
	"translation_model",
	"translation_models",
	"translation_target_language",
	"translation_timeout_seconds",
	"translation_stream_idle_seconds",
	"translation_extra",
	"translation_agent_global_concurrency",
	"translation_agent_novel_concurrency",
	"translation_agent_active_novels",
	"translation_agent_adaptive_concurrency",
	"translation_agent_retry_limit",
	"translation_agent_backoff_base_ms",
	"translation_agent_backoff_max_seconds",
	"translation_agent_rework_rounds",
	"translation_agent_split_depth",
	"translation_agent_tool_corrections",
	"translation_agent_max_turns",
	"translation_agent_stall_limit",
	"translation_agent_context_window",
	"translation_agent_output_cap",
	"translation_agent_compact_percent",
	"translation_agent_recent_history_tokens",
	"translation_agent_summary_tokens",
	"translation_agent_chunk_target_chars",
	"translation_agent_chunk_max_chars",
	"translation_agent_context_chars",
	"translation_call_budget",
	"translation_agent_replay_unknown",
	"translation_confirm_before_start",
	"notifications_enabled",
	"startup_page",
	"output_dir",
	"output_formats",
	"language",
	"theme",
	"theme_color",
	"backend_port",
	"max_wait_seconds",
	"show_r18",
	"thumb_quality_grid",
	"thumb_quality_detail",
	"thumb_quality_fullscreen",
	"image_cache_max_mib",
	"image_preload_enabled",
	"image_preload_pages",
	"detail_image_scale",
	"novel_font_scale",
	"novel_bg_color",
	"illust_filename_template",
	"novel_filename_template",
	"novel_series_filename_template",
	"saucenao_api_key",
	"webdav_url",
	"webdav_username",
	"sync_scope_history",
	"sync_scope_auth",
	"sync_scope_saucenao",
}

// nullablePatchKeys 免于「非 Option 字段为 null」兜底检查的键：
//   - backend_port 是 Option<i64>；
//   - translation_extra 是 serde_json::Value（null 由翻译校验拒绝）；
//   - saucenao_api_key 在 serde 之前单独校验，null 会得到 saucenao_key_invalid。
//
// 其余键为 null 时 Rust serde 反解失败，统一以 settings_invalid 拒绝
// （json/v2 会把 null 静默置零，必须显式兜住）。
var nullablePatchKeys = map[string]bool{
	"backend_port":      true,
	"translation_extra": true,
	"saucenao_api_key":  true,
}

// applyPatch 把 partial JSON 覆盖到当前设置并返回新对象（不落盘、不改 current）。
// dataDir 用于把相对输出目录锚定为绝对路径（与 Rust 相同，校验时会创建目录）。
func applyPatch(current *config.Settings, patch []byte, dataDir string, validator config.TemplateValidator) (*config.Settings, *ipcerr.Error) {
	if jsontext.Value(patch).Kind() != jsontext.KindBeginObject {
		return nil, ipcerr.New("settings_invalid", nil, "settings 必须是 JSON 对象")
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(patch, &fields, jsontext.AllowDuplicateNames(true)); err != nil {
		return nil, ipcerr.New("settings_invalid", nil, "settings 必须是 JSON 对象")
	}

	if value, ok := fields["output_dir"]; ok {
		if _, err := config.ValidateOutputDirValue(value, dataDir); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["startup_page"]; ok {
		if err := config.ValidateThumbTier(value, config.StartupPages,
			ipcerr.New("startup_page_invalid", ipcerr.Field("startup_page"), "应用启动页无效")); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["max_wait_seconds"]; ok {
		if _, err := config.ValidateMaxWaitValue(value); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["translation_timeout_seconds"]; ok {
		if _, err := config.ValidateTranslationTimeoutValue(value); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["translation_stream_idle_seconds"]; ok {
		if _, err := config.ValidateStreamIdleValue(value); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["translation_models"]; ok {
		if value.Kind() != jsontext.KindBeginArray {
			return nil, ipcerr.New("translation_models_invalid", ipcerr.Field("translation_models"), "模型列表必须是数组")
		}
	}
	// 运行参数与加载期回落共用 config 的同一张区间表，键名/区间不会漂移。
	for _, rule := range config.TranslationAgentIntRules {
		if value, ok := fields[rule.Key]; ok {
			if _, err := rule.Validate(value); err != nil {
				return nil, err
			}
		}
	}
	for _, key := range config.TranslationAgentBoolKeys {
		if value, ok := fields[key]; ok && !isBool(value) {
			return nil, ipcerr.New("agent_bool_invalid", ipcerr.Field(key), "设置项 %s 必须是布尔值", key)
		}
	}
	if value, ok := fields["notifications_enabled"]; ok && !isBool(value) {
		return nil, ipcerr.New("settings_bool_invalid", ipcerr.Field("notifications_enabled"),
			"设置项 notifications_enabled 必须是布尔值")
	}
	for _, key := range []string{"sync_scope_history", "sync_scope_auth", "sync_scope_saucenao"} {
		if value, ok := fields[key]; ok && !isBool(value) {
			return nil, ipcerr.New("settings_bool_invalid", ipcerr.Field(key), "设置项 %s 必须是布尔值", key)
		}
	}
	if value, ok := fields["theme_color"]; ok {
		if err := config.ValidateThemeColorValue(value); err != nil {
			return nil, err
		}
	}
	for _, tier := range []struct {
		key     string
		allowed []string
		message string
	}{
		{"thumb_quality_grid", config.ThumbGridTiers, "列表缩略图档位无效"},
		{"thumb_quality_detail", config.ThumbDetailTiers, "详情页缩略图档位无效"},
		{"thumb_quality_fullscreen", config.ThumbFullscreenTiers, "全屏缩略图档位无效"},
	} {
		if value, ok := fields[tier.key]; ok {
			if err := config.ValidateThumbTier(value, tier.allowed,
				ipcerr.New("thumb_tier_invalid", ipcerr.Field(tier.key), "%s", tier.message)); err != nil {
				return nil, err
			}
		}
	}
	if value, ok := fields["image_cache_max_mib"]; ok {
		if _, err := config.ValidateImageCacheMaxValue(value); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["image_preload_enabled"]; ok && !isBool(value) {
		return nil, ipcerr.New("image_preload_enabled_invalid", ipcerr.Field("image_preload_enabled"), "图片预加载开关必须是布尔值")
	}
	if value, ok := fields["image_preload_pages"]; ok {
		if _, err := config.ValidateImagePreloadPagesValue(value); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["show_r18"]; ok && !isBool(value) {
		return nil, ipcerr.New("show_r18_invalid", ipcerr.Field("show_r18"), "R-18 展示开关必须是布尔值")
	}
	if value, ok := fields["detail_image_scale"]; ok {
		if err := config.ValidateDetailImageScaleValue(value); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["novel_font_scale"]; ok {
		if err := config.ValidateNovelFontScaleValue(value); err != nil {
			return nil, err
		}
	}
	if value, ok := fields["novel_bg_color"]; ok {
		if err := config.ValidateNovelBgColorValue(value); err != nil {
			return nil, err
		}
	}
	for _, template := range []struct {
		key  string
		kind config.TemplateKind
	}{
		{"illust_filename_template", config.TemplateKindIllust},
		{"novel_filename_template", config.TemplateKindNovel},
		{"novel_series_filename_template", config.TemplateKindNovelSeries},
	} {
		if value, ok := fields[template.key]; ok {
			if err := config.ValidateFilenameTemplateValue(value, template.kind, template.key, validator); err != nil {
				return nil, err
			}
		}
	}

	// 白名单之外的键在合并阶段被忽略；合并以「当前设置的序列化结果」为底，
	// 保证未出现的键保持原值（与 Rust serde_json::to_value + insert 等价）。
	data, err := json.Marshal(current)
	if err != nil {
		return nil, ipcerr.New("settings_invalid", nil, "序列化设置失败: %v", err)
	}
	var merged map[string]jsontext.Value
	if err := json.Unmarshal(data, &merged); err != nil {
		return nil, ipcerr.New("settings_invalid", nil, "序列化设置失败: 结构异常")
	}
	for _, key := range writableKeys {
		if value, ok := fields[key]; ok {
			merged[key] = value
		}
	}
	// Rust serde 对非 Option 字段的 null 会反解失败；json/v2 的零值语义会放过它。
	for _, key := range writableKeys {
		if nullablePatchKeys[key] {
			continue
		}
		if value, ok := fields[key]; ok && value.Kind() == jsontext.KindNull {
			return nil, ipcerr.New("settings_invalid", nil, "设置字段格式不正确")
		}
	}
	// saucenao_api_key 保存前 trim（必须字符串；不做长度上限，保持简单）。
	if value, ok := fields["saucenao_api_key"]; ok {
		key, ok := stringValue(value)
		if !ok {
			return nil, ipcerr.New("saucenao_key_invalid", ipcerr.Field("saucenao_api_key"), "Saucenao API Key 必须是字符串")
		}
		merged["saucenao_api_key"] = jsonString(strings.TrimSpace(key))
	}

	mergedData, err := json.Marshal(merged)
	if err != nil {
		return nil, ipcerr.New("settings_invalid", nil, "序列化设置失败: %v", err)
	}
	updated := config.Default()
	if err := json.Unmarshal(mergedData, updated); err != nil {
		return nil, ipcerr.New("settings_invalid", nil, "设置字段格式不正确")
	}
	// 翻译 / 运行参数的整体校验在补丁应用之后统一兜底（与 Rust 顺序一致）。
	if err := validateTranslationSettings(updated); err != nil {
		return nil, ipcerr.New("translation_settings_invalid", nil, "%s", err.Error())
	}
	if err := config.ValidateAgentSettings(updated); err != nil {
		return nil, err
	}
	return updated, nil
}

// isBool 判断 JSON 值是否为布尔（null / 数字 / 字符串都不是）。
func isBool(value jsontext.Value) bool {
	return value.Kind() == jsontext.KindTrue || value.Kind() == jsontext.KindFalse
}

// stringValue 严格解析 JSON 字符串：null / bool / 数字都拒绝。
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

// jsonString 把 Go 字符串编码为 JSON 原文（用于写回合并对象）。
func jsonString(text string) jsontext.Value {
	data, err := json.Marshal(text)
	if err != nil {
		// 字符串编码不会失败；兜底返回空串，避免把错误字符串写进配置。
		return jsontext.Value(`""`)
	}
	return jsontext.Value(data)
}
