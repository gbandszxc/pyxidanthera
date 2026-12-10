// translate.go 迁移 Rust `translation_legacy.rs::validate_settings` 的设置侧校验。
//
// 只覆盖「保存设置时能立刻判定」的规则；实际翻译请求的协议细节仍由
// internal/llm 负责。错误文案逐字照搬 Rust，前端按关键字识别（不新增 code）。

package settings

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"strings"
	"unicode"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/llm"
)

// targetLanguages 是目标语言白名单：code → 提示词语言名（附原文名便于模型对齐）。
// code 同时用于「原文已是目标语言」的快速判定与前端选择项；与 Rust
// `TARGET_LANGUAGES` 逐字一致。
var targetLanguages = []struct {
	Code string
	Name string
}{
	{"zh-CN", "简体中文"},
	{"zh-TW", "繁體中文"},
	{"en", "英文（English）"},
	{"ja", "日文（日本語）"},
	{"ko", "韩文（한국어）"},
	{"es", "西班牙文（Español）"},
	{"fr", "法文（Français）"},
	{"de", "德文（Deutsch）"},
	{"ru", "俄文（Русский）"},
}

// validateTranslationSettings 校验协议、URL、模型 ID、目标语言与高级 JSON。
// 与 Rust 相同：目标语言留空时不校验界面语言，非法界面语言只在真正翻译时拒绝。
func validateTranslationSettings(settings *config.Settings) error {
	format, err := llm.ResolveFormat(settings.TranslationAPIFormat)
	if err != nil {
		return err
	}
	if strings.TrimSpace(settings.TranslationAPIURL) != "" {
		if _, err := llm.CompletionEndpoint(settings.TranslationAPIURL, format); err != nil {
			return err
		}
	}
	if len(settings.TranslationModel) > 256 || containsControl(settings.TranslationModel) {
		return errors.New("翻译模型 ID 无效")
	}
	if strings.TrimSpace(settings.TranslationTargetLanguage) != "" {
		if _, _, err := resolveTargetLanguage(settings); err != nil {
			return err
		}
	}
	return validateTranslationExtra(settings.TranslationExtra, format)
}

// validateTranslationExtra 校验高级 JSON：必须是对象、不得覆盖核心契约字段、
// 序列化后不超过 16KB（规则与 Rust `validate_options` / llm.ValidateExtra 一致）。
func validateTranslationExtra(raw jsontext.Value, format llm.Format) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return errors.New("翻译高级 JSON 必须是对象")
	}
	return llm.ValidateExtra(value, format)
}

// resolveTargetLanguage 返回本次生效的目标语言（code, 提示词语言名）：
// 设置留空跟随界面语言；不在白名单内即拒绝（文案与 Rust 一致）。
func resolveTargetLanguage(settings *config.Settings) (string, string, error) {
	raw := settings.TranslationTargetLanguage
	if strings.TrimSpace(raw) == "" {
		raw = settings.Language
	}
	code := normalizeLanguageCode(raw)
	for _, language := range targetLanguages {
		if language.Code == code {
			return language.Code, language.Name, nil
		}
	}
	return "", "", errors.New("翻译目标语言无效，请在设置中选择")
}

// normalizeLanguageCode 归一化语言标签：忽略大小写与地区写法，兼容界面语言的
// en-US、zh-Hant（与 Rust `normalize_language_code` 同规则）。
func normalizeLanguageCode(value string) string {
	text := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(value, "_", "-")))
	base, _, _ := strings.Cut(text, "-")
	switch {
	case base == "zh" && (strings.Contains(text, "tw") || strings.Contains(text, "hk") || strings.Contains(text, "hant")):
		return "zh-TW"
	case base == "zh":
		return "zh-CN"
	default:
		return base
	}
}

// containsControl 判断字符串是否含 Unicode 控制字符（Rust char::is_control）。
func containsControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
