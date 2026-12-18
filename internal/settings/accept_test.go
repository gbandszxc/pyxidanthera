package settings

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/config"
)

// TestApplyPatchAcceptsContractBoundaries 保护合法值不会被误拒（迁移 Rust
// `patch_validates_startup_page` / `patch_updates_and_validates_image_cache_max` /
// `patch_validates_translation_timeout` / `patch_novel_font_scale_*` 等正向断言）。
func TestApplyPatchAcceptsContractBoundaries(t *testing.T) {
	cases := []struct {
		name  string
		patch string
	}{
		{"启动页白名单", `{"startup_page":"/tools/tasks"}`},
		{"缩略图档位", `{"thumb_quality_grid":"large","thumb_quality_detail":"original","thumb_quality_fullscreen":"original"}`},
		{"图片缓存下限", `{"image_cache_max_mib":256}`},
		{"图片缓存上限", `{"image_cache_max_mib":2048}`},
		{"图片预加载开关", `{"image_preload_enabled":false}`},
		{"图片预加载页数下限", `{"image_preload_pages":1}`},
		{"图片预加载页数上限", `{"image_preload_pages":20}`},
		{"翻译超时下限", `{"translation_timeout_seconds":30}`},
		{"翻译超时上限", `{"translation_timeout_seconds":3600}`},
		{"流间空闲下限", `{"translation_stream_idle_seconds":10}`},
		{"流间空闲上限", `{"translation_stream_idle_seconds":300}`},
		{"详情缩放下限", `{"detail_image_scale":0.5}`},
		{"字号缩放上限", `{"novel_font_scale":2.0}`},
		{"阅读背景全部语义键", `{"novel_bg_color":"blush"}`},
		{"阅读背景跟随主题", `{"novel_bg_color":""}`},
		{"Chat 协议", `{"translation_api_format":"chat_completions"}`},
		{"Responses 协议", `{"translation_api_format":"responses"}`},
		{"Anthropic 协议", `{"translation_api_format":"anthropic"}`},
		{"本机 HTTP 端点", `{"translation_api_url":"http://127.0.0.1:11434/v1"}`},
		{"HTTPS 端点", `{"translation_api_url":"https://api.example.com/v1"}`},
		{"目标语言 code", `{"translation_target_language":"zh-TW"}`},
		{"目标语言地区写法", `{"translation_target_language":"en-US"}`},
		{"目标语言留空", `{"translation_target_language":""}`},
		{"调用预算上限", `{"translation_call_budget":1000000}`},
		{"运行参数边界组合", `{"translation_agent_global_concurrency":16,"translation_agent_novel_concurrency":1,"translation_agent_active_novels":8,"translation_agent_retry_limit":5,"translation_agent_rework_rounds":0,"translation_agent_context_chars":20000}`},
		{"同步范围布尔", `{"sync_scope_history":false,"sync_scope_auth":false,"sync_scope_saucenao":false}`},
		{"通知开关", `{"notifications_enabled":false}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			updated, err := applyTestPatch(t, tc.patch)
			if err != nil {
				t.Fatalf("合法补丁被拒绝: %v", err)
			}
			if updated == nil {
				t.Fatalf("未返回更新后的设置")
			}
		})
	}
	// 启动页四个入口全部接受。
	for _, page := range config.StartupPages {
		updated, err := applyTestPatch(t, `{"startup_page":"`+page+`"}`)
		if err != nil || updated.StartupPage != page {
			t.Fatalf("启动页 %q 被拒绝: %v", page, err)
		}
	}
	// 五个阅读背景色全部接受。
	for _, color := range config.NovelBgColors {
		updated, err := applyTestPatch(t, `{"novel_bg_color":"`+color+`"}`)
		if err != nil || updated.NovelBgColor != color {
			t.Fatalf("背景色 %q 被拒绝: %v", color, err)
		}
	}
}

// TestFilenameTemplateSaveRoundtrip 迁移 Rust `filename_template_patch_save_roundtrip`：
// 合法自定义模板落盘后重新加载必须原样保留（加载期校验不得误伤）。
func TestFilenameTemplateSaveRoundtrip(t *testing.T) {
	env := newTestEnv(t)
	err := env.service.Save(t.Context(), json.RawMessage(`{"illust_filename_template":"{uid}_{pid}_{page}"}`), nil, nil)
	if err != nil {
		t.Fatalf("保存自定义模板: %v", err)
	}
	loaded := config.Load(filepath.Join(env.configDir), config.WithTemplateValidator(defaultTemplateValidator))
	if loaded.IllustFilenameTemplate != "{uid}_{pid}_{page}" {
		t.Fatalf("模板未原样保留: %q", loaded.IllustFilenameTemplate)
	}
	if loaded.NovelFilenameTemplate != config.NovelFilenameTemplateDefault {
		t.Fatalf("未改动的默认模板被修改: %q", loaded.NovelFilenameTemplate)
	}
}
