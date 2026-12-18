package settings

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
)

// memSecrets 是凭据库的内存实现；failGet / failSet 用于模拟系统凭据不可用。
type memSecrets struct {
	mu      sync.Mutex
	data    map[string][]byte
	failGet bool
	failSet bool
	reads   int
}

func newMemSecrets() *memSecrets {
	return &memSecrets{data: make(map[string][]byte)}
}

func (m *memSecrets) Get(key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.failGet {
		return nil, errors.New("凭据库不可用")
	}
	value, ok := m.data[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), value...), nil
}

func (m *memSecrets) Set(key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSet {
		return errors.New("凭据库不可用")
	}
	m.data[key] = append([]byte(nil), value...)
	return nil
}

func (m *memSecrets) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[key]; !ok {
		return mygo.ErrSecretNotFound
	}
	delete(m.data, key)
	return nil
}

// testHolder 是设置内存状态的最小实现（与装配层共享快照 / 替换同构）。
type testHolder struct {
	mu    sync.Mutex
	value *config.Settings
}

func newTestHolder() *testHolder { return &testHolder{value: config.Default()} }

func (h *testHolder) snapshot() *config.Settings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.value
}

func (h *testHolder) replace(next *config.Settings) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.value = next
}

func (h *testHolder) get() *config.Settings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.value
}

type testEnv struct {
	service        *Service
	holder         *testHolder
	secrets        *memSecrets
	translationKey *creds.TranslationKey
	syncKeys       *creds.SyncKeys
	configDir      string
	dataDir        string
	settingsPath   string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("创建配置目录: %v", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("创建数据目录: %v", err)
	}
	secrets := newMemSecrets()
	holder := newTestHolder()
	translationKey := creds.NewTranslationKeyWith(secrets)
	syncKeys := creds.NewSyncKeysWith(secrets)
	service := NewService(
		WithPaths(configDir, dataDir),
		WithSettingsSnapshot(holder.snapshot),
		WithSettingsReplace(holder.replace),
		WithTranslationKeyStore(translationKey),
		WithSyncKeyStore(syncKeys),
	)
	return &testEnv{
		service:        service,
		holder:         holder,
		secrets:        secrets,
		translationKey: translationKey,
		syncKeys:       syncKeys,
		configDir:      configDir,
		dataDir:        dataDir,
		settingsPath:   filepath.Join(configDir, config.SettingsFileName),
	}
}

func requireIPCErr(t *testing.T, err error, code string, field *string, message string) {
	t.Helper()
	var payload *ipcerr.Error
	if !errors.As(err, &payload) {
		t.Fatalf("错误不是 *ipcerr.Error: %T %v", err, err)
	}
	if payload.Code != code {
		t.Fatalf("code = %q，期望 %q（%v）", payload.Code, code, payload)
	}
	if field == nil {
		if payload.Field != nil {
			t.Fatalf("field = %q，期望整体性错误", *payload.Field)
		}
	} else if payload.Field == nil || *payload.Field != *field {
		t.Fatalf("field = %v，期望 %q", payload.Field, *field)
	}
	if message != "" && payload.Message != message {
		t.Fatalf("message = %q，期望 %q", payload.Message, message)
	}
}

func applyTestPatch(t *testing.T, patch string) (*config.Settings, *ipcerr.Error) {
	t.Helper()
	updated, err := applyPatch(config.Default(), json.RawMessage(patch), t.TempDir(), defaultTemplateValidator)
	return updated, err
}

// TestApplyPatchValidationTable 覆盖 settings_save 的字段级校验路由：每个键必须
// 得到 Rust 的 code / field / 中文文案（数值区间本身由 config 的表驱动测试守护）。
func TestApplyPatchValidationTable(t *testing.T) {
	errorCases := []struct {
		name    string
		patch   string
		code    string
		field   *string
		message string
	}{
		{"patch 非对象", `"x"`, "settings_invalid", nil, "settings 必须是 JSON 对象"},
		{"patch null", `null`, "settings_invalid", nil, "settings 必须是 JSON 对象"},
		{"输出目录空白", `{"output_dir":"   "}`, "output_dir_empty", ipcerr.Field("output_dir"), "输出目录不能为空"},
		{"输出目录非字符串", `{"output_dir":42}`, "output_dir_invalid", ipcerr.Field("output_dir"), "输出目录必须是字符串"},
		{"输出目录指向文件", `{"output_dir":"{{OUTPUT_FILE}}"}`, "output_dir_invalid", ipcerr.Field("output_dir"), "输出目录指向一个已有文件"},
		{"启动页无效", `{"startup_page":"/unknown"}`, "startup_page_invalid", ipcerr.Field("startup_page"), "应用启动页无效"},
		{"最大等待越界", `{"max_wait_seconds":10}`, "max_wait_invalid", ipcerr.Field("max_wait_seconds"), "最大等待时间必须是 30~86400 秒之间的整数"},
		{"翻译超时越界", `{"translation_timeout_seconds":10}`, "translation_timeout_invalid", ipcerr.Field("translation_timeout_seconds"), "翻译超时时间必须是 30~3600 秒之间的整数"},
		{"流间空闲越界", `{"translation_stream_idle_seconds":5}`, "stream_idle_invalid", ipcerr.Field("translation_stream_idle_seconds"), "流间空闲看门狗必须是 10~300 秒之间的整数"},
		{"模型列表非数组", `{"translation_models":"txt"}`, "translation_models_invalid", ipcerr.Field("translation_models"), "模型列表必须是数组"},
		{"运行参数越界", `{"translation_agent_global_concurrency":0}`, "agent_int_invalid", ipcerr.Field("translation_agent_global_concurrency"), "全局模型请求并发上限必须是 1~16 之间的整数"},
		{"运行参数布尔类型", `{"translation_agent_replay_unknown":"yes"}`, "agent_bool_invalid", ipcerr.Field("translation_agent_replay_unknown"), "设置项 translation_agent_replay_unknown 必须是布尔值"},
		{"通知开关类型", `{"notifications_enabled":"no"}`, "settings_bool_invalid", ipcerr.Field("notifications_enabled"), "设置项 notifications_enabled 必须是布尔值"},
		{"同步范围类型", `{"sync_scope_history":1}`, "settings_bool_invalid", ipcerr.Field("sync_scope_history"), "设置项 sync_scope_history 必须是布尔值"},
		{"色板无效", `{"theme_color":"neon"}`, "palette_invalid", ipcerr.Field("theme_color"), "主题色板无效"},
		{"列表档位无效", `{"thumb_quality_grid":"huge"}`, "thumb_tier_invalid", ipcerr.Field("thumb_quality_grid"), "列表缩略图档位无效"},
		{"详情档位无效", `{"thumb_quality_detail":3}`, "thumb_tier_invalid", ipcerr.Field("thumb_quality_detail"), "详情页缩略图档位无效"},
		{"全屏档位无效", `{"thumb_quality_fullscreen":"medium"}`, "thumb_tier_invalid", ipcerr.Field("thumb_quality_fullscreen"), "全屏缩略图档位无效"},
		{"图片缓存越界", `{"image_cache_max_mib":255}`, "image_cache_max_invalid", ipcerr.Field("image_cache_max_mib"), "图片缓存上限必须是 256~2048 MiB 之间的整数"},
		{"图片预加载开关类型", `{"image_preload_enabled":"true"}`, "image_preload_enabled_invalid", ipcerr.Field("image_preload_enabled"), "图片预加载开关必须是布尔值"},
		{"图片预加载页数越界", `{"image_preload_pages":0}`, "image_preload_pages_invalid", ipcerr.Field("image_preload_pages"), "图片预加载页数必须是 1~20 之间的整数"},
		{"图片预加载页数超上限", `{"image_preload_pages":21}`, "image_preload_pages_invalid", ipcerr.Field("image_preload_pages"), "图片预加载页数必须是 1~20 之间的整数"},
		{"R18 类型", `{"show_r18":"true"}`, "show_r18_invalid", ipcerr.Field("show_r18"), "R-18 展示开关必须是布尔值"},
		{"详情缩放越界", `{"detail_image_scale":0.4}`, "detail_image_scale_invalid", ipcerr.Field("detail_image_scale"), "详情页图片缩放必须是 0.5~1.0 之间的数字"},
		{"字号缩放越界", `{"novel_font_scale":2.5}`, "novel_font_scale_invalid", ipcerr.Field("novel_font_scale"), "小说字号缩放必须是 0.75~2.0 之间的数字"},
		{"阅读背景色无效", `{"novel_bg_color":"hotpink"}`, "novel_bg_color_invalid", ipcerr.Field("novel_bg_color"), "阅读背景色无效"},
		{"插画模板未知占位", `{"illust_filename_template":"{foo}_{pid}_p{page}"}`, "filename_template_invalid", ipcerr.Field("illust_filename_template"), ""},
		{"系列模板缺 order", `{"novel_series_filename_template":"{title}_{nid}"}`, "filename_template_invalid", ipcerr.Field("novel_series_filename_template"), ""},
		{"模板非字符串", `{"novel_filename_template":42}`, "filename_template_invalid", ipcerr.Field("novel_filename_template"), "文件名模板必须是字符串"},
		{"Saucenao Key 类型", `{"saucenao_api_key":42}`, "saucenao_key_invalid", ipcerr.Field("saucenao_api_key"), "Saucenao API Key 必须是字符串"},
		{"Saucenao Key 为 null", `{"saucenao_api_key":null}`, "saucenao_key_invalid", ipcerr.Field("saucenao_api_key"), "Saucenao API Key 必须是字符串"},
		{"非 Option 字段为 null", `{"language":null}`, "settings_invalid", nil, "设置字段格式不正确"},
		{"数组字段类型错误", `{"output_formats":"txt"}`, "settings_invalid", nil, "设置字段格式不正确"},
		{"协议无效", `{"translation_api_format":"grpc"}`, "translation_settings_invalid", nil, "翻译接口协议无效，请在设置中选择"},
		{"URL 非 HTTPS", `{"translation_api_url":"http://example.com"}`, "translation_settings_invalid", nil, "翻译 URL 须为 HTTPS（本机可用 HTTP），不能包含凭据、查询参数或片段"},
		{"模型 ID 含控制字符", `{"translation_model":"a\u0001b"}`, "translation_settings_invalid", nil, "翻译模型 ID 无效"},
		{"目标语言无效", `{"translation_target_language":"xx"}`, "translation_settings_invalid", nil, "翻译目标语言无效，请在设置中选择"},
		{"高级 JSON 非对象", `{"translation_extra":42}`, "translation_settings_invalid", nil, "翻译高级 JSON 必须是对象"},
		{"高级 JSON 覆盖系统提示", `{"translation_api_format":"anthropic","translation_extra":{"system":"x"}}`, "translation_settings_invalid", nil, "高级 JSON 不能覆盖模型、消息、系统提示、输出格式、流式、工具或凭据字段"},
		{"运行参数交叉冲突", `{"translation_agent_output_cap":100000,"translation_agent_context_window":32768}`, "agent_settings_invalid", nil, "单请求输出上限不能超过未知模型上下文窗口"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			patch := tc.patch
			if strings.Contains(patch, "{{OUTPUT_FILE}}") {
				// 指向一个已存在的普通文件：输出目录校验拒绝。
				file := filepath.Join(t.TempDir(), "file.txt")
				if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
					t.Fatalf("写入文件: %v", err)
				}
				patch = strings.ReplaceAll(patch, "{{OUTPUT_FILE}}", strings.ReplaceAll(file, `\`, `\\`))
			}
			updated, err := applyTestPatch(t, patch)
			if err == nil {
				t.Fatalf("补丁应被拒绝，实际得到 %+v", updated)
			}
			requireIPCErr(t, err, tc.code, tc.field, tc.message)
			// 结构化错误在线上是 {code, field?, message} JSON 文本。
			if !strings.HasPrefix(err.Error(), "{") {
				t.Fatalf("错误文本必须以 { 开头: %q", err.Error())
			}
			var payload map[string]jsontext.Value
			if unmarshalErr := jsonv2.Unmarshal([]byte(err.Error()), &payload); unmarshalErr != nil {
				t.Fatalf("错误载荷不是 JSON: %v", unmarshalErr)
			}
			if _, ok := payload["code"]; !ok {
				t.Fatalf("错误载荷缺少 code: %s", err.Error())
			}
			if _, ok := payload["message"]; !ok {
				t.Fatalf("错误载荷缺少 message: %s", err.Error())
			}
		})
	}
}

// TestApplyPatchMergesWhitelistAndPreservesUnknown 迁移 Rust
// `patch_updates_only_whitelisted_keys` / `patch_empty_is_noop`。
func TestApplyPatchMergesWhitelistAndPreservesUnknown(t *testing.T) {
	current := config.Default()
	updated, err := applyPatch(current, json.RawMessage(`{
		"language":"en-US",
		"theme":"dark",
		"theme_color":"jade",
		"max_wait_seconds":3600,
		"translation_timeout_seconds":900,
		"translation_models":["model-a","model-b"],
		"backend_port":null,
		"output_formats":["txt"],
		"translation_agent_replay_unknown":true,
		"translation_call_budget":64,
		"notifications_enabled":false,
		"hacked_field":"x",
		"translation_api_key":"ignored-credential"
	}`), t.TempDir(), defaultTemplateValidator)
	if err != nil {
		t.Fatalf("补丁应通过: %v", err)
	}
	if updated.Language != "en-US" || updated.Theme != "dark" || updated.ThemeColor != "jade" {
		t.Fatalf("白名单键未覆盖: %+v", updated)
	}
	if updated.MaxWaitSeconds != 3600 || updated.TranslationTimeoutSeconds != 900 {
		t.Fatalf("数值键未覆盖: %+v", updated)
	}
	if len(updated.TranslationModels) != 2 || updated.TranslationModels[0] != "model-a" {
		t.Fatalf("模型列表 = %v", updated.TranslationModels)
	}
	if updated.BackendPort != nil {
		t.Fatalf("backend_port 应为 nil")
	}
	if len(updated.OutputFormats) != 1 || updated.OutputFormats[0] != "txt" {
		t.Fatalf("输出格式 = %v", updated.OutputFormats)
	}
	if !updated.TranslationAgentReplayUnknown || updated.TranslationCallBudget != 64 {
		t.Fatalf("运行参数未覆盖: %+v", updated)
	}
	if updated.NotificationsEnabled {
		t.Fatalf("通知开关应被关闭")
	}
	if updated.OutputDir != current.OutputDir {
		t.Fatalf("未出现的键被修改: %q", updated.OutputDir)
	}

	noop, err := applyPatch(current, json.RawMessage(`{}`), t.TempDir(), defaultTemplateValidator)
	if err != nil {
		t.Fatalf("空补丁应通过: %v", err)
	}
	if noop.Language != current.Language || noop.MaxWaitSeconds != current.MaxWaitSeconds {
		t.Fatalf("空补丁改变了设置: %+v", noop)
	}
}

// TestApplyPatchSaucenaoTrimAndFilenameTemplates 迁移 Rust
// `patch_trims_saucenao_api_key` / `patch_updates_and_validates_filename_templates`。
func TestApplyPatchSaucenaoTrimAndFilenameTemplates(t *testing.T) {
	updated, err := applyPatch(config.Default(), json.RawMessage(`{
		"saucenao_api_key":"  abc123  ",
		"illust_filename_template":"{user}_{title}_{pid}_p{page1}",
		"novel_filename_template":"{nid}_{title}",
		"novel_series_filename_template":"{sid}_{order}_{title}"
	}`), t.TempDir(), defaultTemplateValidator)
	if err != nil {
		t.Fatalf("合法模板与 Key 应通过: %v", err)
	}
	if updated.SaucenaoAPIKey != "abc123" {
		t.Fatalf("Saucenao Key 未 trim: %q", updated.SaucenaoAPIKey)
	}
	if updated.IllustFilenameTemplate != "{user}_{title}_{pid}_p{page1}" {
		t.Fatalf("插画模板 = %q", updated.IllustFilenameTemplate)
	}
	// 缺键保持原值。
	untouched, err := applyPatch(updated, json.RawMessage(`{"language":"en-US"}`), t.TempDir(), defaultTemplateValidator)
	if err != nil {
		t.Fatalf("无关补丁: %v", err)
	}
	if untouched.NovelFilenameTemplate != "{nid}_{title}" || untouched.SaucenaoAPIKey != "abc123" {
		t.Fatalf("缺键被重置: %+v", untouched)
	}
}

// TestSaveOrderAndListeners 保护「校验 → 落盘 → 凭据 → 通知 → 换内存」的顺序：
// Validate 阶段磁盘与凭据都未更新，Apply 阶段两者都已更新而内存仍为旧值。
func TestSaveOrderAndListeners(t *testing.T) {
	env := newTestEnv(t)
	var mu sync.Mutex
	var validateSeen, applySeen bool
	env.service.RegisterListener("probe",
		func(ctx context.Context, oldSettings, newSettings *config.Settings) *ipcerr.Error {
			mu.Lock()
			defer mu.Unlock()
			validateSeen = true
			if _, err := os.Stat(env.settingsPath); err == nil {
				t.Fatalf("Validate 阶段不应已落盘")
			}
			if key, found, err := env.translationKey.Read(); err == nil && found && key != "" {
				t.Fatalf("Validate 阶段不应已写凭据: %q", key)
			}
			if oldSettings.Language != "zh-CN" || newSettings.Language != "en-US" {
				t.Fatalf("监听拿到错误的 old/new: %q -> %q", oldSettings.Language, newSettings.Language)
			}
			return nil
		},
		func(ctx context.Context, oldSettings, newSettings *config.Settings) error {
			mu.Lock()
			defer mu.Unlock()
			applySeen = true
			raw, err := os.ReadFile(env.settingsPath)
			if err != nil {
				t.Fatalf("Apply 阶段设置应已落盘: %v", err)
			}
			if !strings.Contains(string(raw), `"en-US"`) {
				t.Fatalf("磁盘内容未更新: %s", raw)
			}
			if key, found, err := env.translationKey.Read(); err != nil || !found || key != "k1" {
				t.Fatalf("Apply 阶段凭据应已写入: key=%q found=%v err=%v", key, found, err)
			}
			if env.holder.get().Language != "zh-CN" {
				t.Fatalf("Apply 阶段内存应仍为旧值")
			}
			return nil
		})

	webdav := "  spaced  "
	passphrase := "  pass  "
	err := env.service.Save(context.Background(), json.RawMessage(`{"language":"en-US","translation_api_key":"  k1  "}`), &webdav, &passphrase)
	if err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !validateSeen || !applySeen {
		t.Fatalf("监听未按阶段调用: validate=%v apply=%v", validateSeen, applySeen)
	}
	if env.holder.get().Language != "en-US" {
		t.Fatalf("内存快照未替换: %+v", env.holder.get())
	}
	if key, found, err := env.translationKey.Read(); err != nil || !found || key != "k1" {
		t.Fatalf("翻译 Key = %q found=%v err=%v", key, found, err)
	}
	if value, found, err := env.syncKeys.Read(creds.WebDAVPasswordAccount); err != nil || !found || value != "  spaced  " {
		t.Fatalf("WebDAV 密码不应 trim: %q found=%v err=%v", value, found, err)
	}
	if value, found, err := env.syncKeys.Read(creds.SyncPassphraseAccount); err != nil || !found || value != "pass" {
		t.Fatalf("同步口令应 trim: %q found=%v err=%v", value, found, err)
	}
}

// TestSaveValidationListenerBlocksPersistence 保护监听校验失败时不落盘、不写凭据、
// 不换内存（结构化错误原样返回给前端）。
func TestSaveValidationListenerBlocksPersistence(t *testing.T) {
	env := newTestEnv(t)
	custom := ipcerr.New("notifications_invalid", ipcerr.Field("notifications_enabled"), "通知服务不可用")
	env.service.RegisterListener("blocker", func(context.Context, *config.Settings, *config.Settings) *ipcerr.Error {
		return custom
	}, nil)

	webdav := "should-not-be-written"
	err := env.service.Save(context.Background(), json.RawMessage(`{"language":"en-US"}`), &webdav, nil)
	if err != custom {
		t.Fatalf("应原样返回监听的结构化错误，实际 %v", err)
	}
	if _, statErr := os.Stat(env.settingsPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("校验失败时不应落盘")
	}
	if _, found, _ := env.syncKeys.Read(creds.WebDAVPasswordAccount); found {
		t.Fatalf("校验失败时不应写凭据")
	}
	if env.holder.get().Language != "zh-CN" {
		t.Fatalf("校验失败时内存被修改")
	}
}

// TestSaveCredentialFailureRollsBackConfig 迁移 Rust settings_save 的凭据失败回滚：
// 磁盘恢复旧值、内存保持旧值，错误码/字段逐字。
func TestSaveCredentialFailureRollsBackConfig(t *testing.T) {
	t.Run("翻译 Key 失败", func(t *testing.T) {
		env := newTestEnv(t)
		env.secrets.failSet = true
		err := env.service.Save(context.Background(), json.RawMessage(`{"language":"en-US","translation_api_key":"k1"}`), nil, nil)
		requireIPCErr(t, err, "credential_save_failed", ipcerr.Field("translation_api_key"), "")
		assertRollback(t, env)
	})
	t.Run("同步凭据失败", func(t *testing.T) {
		env := newTestEnv(t)
		env.secrets.failSet = true
		webdav := "pwd"
		err := env.service.Save(context.Background(), json.RawMessage(`{"language":"en-US"}`), &webdav, nil)
		requireIPCErr(t, err, "sync_credential_save_failed", ipcerr.Field("webdav_password"), "同步凭据保存失败，请检查系统凭据存储")
		assertRollback(t, env)
	})
}

// assertRollback 断言磁盘回到旧值（zh-CN）且内存未被替换。
func assertRollback(t *testing.T, env *testEnv) {
	t.Helper()
	loaded := config.Load(env.configDir, config.WithTemplateValidator(defaultTemplateValidator))
	if loaded.Language != "zh-CN" {
		t.Fatalf("回滚后磁盘语言 = %q，期望 zh-CN", loaded.Language)
	}
	if env.holder.get().Language != "zh-CN" {
		t.Fatalf("回滚后内存语言 = %q，期望 zh-CN", env.holder.get().Language)
	}
}

// TestSaveDiskFailureKeepsMemory 保护磁盘失败时 save_failed 且内存保持旧值。
func TestSaveDiskFailureKeepsMemory(t *testing.T) {
	env := newTestEnv(t)
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("构造阻塞文件: %v", err)
	}
	service := NewService(
		WithPaths(filepath.Join(blocker, "config"), env.dataDir),
		WithSettingsSnapshot(env.holder.snapshot),
		WithSettingsReplace(env.holder.replace),
		WithTranslationKeyStore(env.translationKey),
		WithSyncKeyStore(env.syncKeys),
	)
	err := service.Save(context.Background(), json.RawMessage(`{"language":"en-US"}`), nil, nil)
	requireIPCErr(t, err, "save_failed", nil, "")
	if env.holder.get().Language != "zh-CN" {
		t.Fatalf("磁盘失败时内存被修改")
	}
}

// TestTranslationKeyValidation 覆盖独立凭据参数的类型 / 长度 / 控制字符规则。
func TestTranslationKeyValidation(t *testing.T) {
	longKey := strings.Repeat("a", 1201)
	cases := []struct {
		name    string
		value   string
		code    string
		message string
	}{
		{"非字符串", `42`, "translation_key_invalid", "翻译 API Key 必须是字符串"},
		{"过长", `"` + longKey + `"`, "translation_key_invalid", "翻译 API Key 过长或含控制字符"},
		{"控制字符", `"a\u0001b"`, "translation_key_invalid", "翻译 API Key 过长或含控制字符"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			patch := `{"translation_api_key":` + tc.value + `}`
			err := env.service.Save(context.Background(), json.RawMessage(patch), nil, nil)
			requireIPCErr(t, err, tc.code, ipcerr.Field("translation_api_key"), tc.message)
			if _, statErr := os.Stat(env.settingsPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("凭据参数非法时不应落盘")
			}
		})
	}
}

func TestPreferencesDoesNotReadSystemCredentials(t *testing.T) {
	for mask := range 8 {
		env := newTestEnv(t)
		if mask&1 != 0 {
			if err := env.translationKey.Write("example"); err != nil {
				t.Fatal(err)
			}
		}
		if mask&2 != 0 {
			if err := env.syncKeys.Write(creds.WebDAVPasswordAccount, "example"); err != nil {
				t.Fatal(err)
			}
		}
		if mask&4 != 0 {
			if err := env.syncKeys.Write(creds.SyncPassphraseAccount, "example"); err != nil {
				t.Fatal(err)
			}
		}
		for _, unavailable := range []bool{false, true} {
			env.secrets.failGet = unavailable
			for i := range 2 {
				if i == 1 {
					if _, err := env.service.Get(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				before := env.secrets.reads
				raw, err := env.service.Preferences()
				if err != nil {
					t.Fatal(err)
				}
				var object map[string]jsontext.Value
				if err := jsonv2.Unmarshal(raw, &object); err != nil {
					t.Fatal(err)
				}
				if _, ok := object["startup_page"]; !ok || env.secrets.reads != before {
					t.Fatalf("设置快照缺少默认启动页或额外读取了凭据，mask=%d", mask)
				}
				for _, key := range []string{"translation_key_configured", "translation_key_error", "webdav_password_configured", "sync_passphrase_configured"} {
					if _, ok := object[key]; ok {
						t.Fatalf("普通偏好混入了 %s", key)
					}
				}
			}
		}
	}
}

// TestGetDerivedCredentialFlags 保护 settings_get 的四个派生标志与脱敏边界。
func TestGetDerivedCredentialFlags(t *testing.T) {
	env := newTestEnv(t)
	if err := env.translationKey.Write("secret-key"); err != nil {
		t.Fatalf("写翻译 Key: %v", err)
	}
	if err := env.syncKeys.Write(creds.WebDAVPasswordAccount, "pwd"); err != nil {
		t.Fatalf("写 WebDAV 密码: %v", err)
	}
	raw, err := env.service.Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if strings.Contains(string(raw), "secret-key") || strings.Contains(string(raw), "pwd") {
		t.Fatalf("Get 泄漏凭据原文: %s", raw)
	}
	var object map[string]jsontext.Value
	if unmarshalErr := jsonv2.Unmarshal(raw, &object); unmarshalErr != nil {
		t.Fatalf("Get 不是 JSON 对象: %v", unmarshalErr)
	}
	for key, want := range map[string]string{
		"translation_key_configured": "true",
		"translation_key_error":      `""`,
		"webdav_password_configured": "true",
		"sync_passphrase_configured": "false",
	} {
		if got := string(object[key]); got != want {
			t.Fatalf("%s = %s，期望 %s", key, got, want)
		}
	}
	if _, ok := object["output_dir"]; !ok {
		t.Fatalf("Get 缺少设置字段 output_dir")
	}

	// 凭据删除后标志回落 false。
	if err := env.translationKey.Write(""); err != nil {
		t.Fatalf("删除翻译 Key: %v", err)
	}
	raw, err = env.service.Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := jsonv2.Unmarshal(raw, &object); err != nil {
		t.Fatalf("Get 不是 JSON 对象: %v", err)
	}
	if string(object["translation_key_configured"]) != "false" {
		t.Fatalf("删除后标志应为 false: %s", object["translation_key_configured"])
	}

	// 凭据库读取失败：false + 错误文案，不影响其余字段。
	env.secrets.failGet = true
	raw, err = env.service.Get(context.Background())
	if err != nil {
		t.Fatalf("Get 不应因凭据错误失败: %v", err)
	}
	if err := jsonv2.Unmarshal(raw, &object); err != nil {
		t.Fatalf("Get 不是 JSON 对象: %v", err)
	}
	if string(object["translation_key_configured"]) != "false" {
		t.Fatalf("读取失败时标志应为 false")
	}
	var message string
	if err := jsonv2.Unmarshal(object["translation_key_error"], &message); err != nil || message == "" {
		t.Fatalf("读取失败时应返回错误文案: %q err=%v", message, err)
	}
}

// TestUpdateSaucenaoAPIKey 迁移 Rust `store_saucenao_key_updates_memory_and_disk`：
// 先落盘再换内存，失败时内存保持旧值。
func TestUpdateSaucenaoAPIKey(t *testing.T) {
	env := newTestEnv(t)
	if err := env.service.UpdateSaucenaoAPIKey("restored-key"); err != nil {
		t.Fatalf("写回失败: %v", err)
	}
	if env.holder.get().SaucenaoAPIKey != "restored-key" {
		t.Fatalf("内存未更新")
	}
	if loaded := config.Load(env.configDir, config.WithTemplateValidator(defaultTemplateValidator)); loaded.SaucenaoAPIKey != "restored-key" {
		t.Fatalf("磁盘未更新: %q", loaded.SaucenaoAPIKey)
	}

	// 磁盘失败：错误不带 Key 原文，内存保持旧值。
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("构造阻塞文件: %v", err)
	}
	env.service = NewService(
		WithPaths(filepath.Join(blocker, "config"), env.dataDir),
		WithSettingsSnapshot(env.holder.snapshot),
		WithSettingsReplace(env.holder.replace),
	)
	err := env.service.UpdateSaucenaoAPIKey("another-key")
	if err == nil {
		t.Fatalf("磁盘失败应返回错误")
	}
	if strings.Contains(err.Error(), "another-key") {
		t.Fatalf("错误文案泄漏 Key: %v", err)
	}
	if env.holder.get().SaucenaoAPIKey != "restored-key" {
		t.Fatalf("失败后内存被修改: %q", env.holder.get().SaucenaoAPIKey)
	}
}

// TestUnassembledService 保护无参构造的「尚未装配」返回。
func TestUnassembledService(t *testing.T) {
	service := NewService()
	if _, err := service.Get(context.Background()); !errors.Is(err, errUnassembled) {
		t.Fatalf("Get 未返回尚未装配: %v", err)
	}
	if err := service.Save(context.Background(), json.RawMessage(`{}`), nil, nil); !errors.Is(err, errUnassembled) {
		t.Fatalf("Save 未返回尚未装配: %v", err)
	}
	if service.Snapshot() != nil {
		t.Fatalf("未装配的 Snapshot 应为 nil")
	}
}
