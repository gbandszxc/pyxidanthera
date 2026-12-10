// Package settings 承载设置补丁应用、保存编排与运行期变更通知。
//
// 迁移自 Rust `commands/settings_cmds.rs`（1,211 行）与 `settings.rs` 的
// 保存期校验：补丁是 partial JSON，只更新白名单键；校验错误结构与文案、落盘
// 时机、凭据写入与回滚顺序全部照搬 Rust（ADR 0044）。
//
// 与运行期对象的分工：Rust 把设置表放在 AppState 的短锁里，各服务在需要时
// 读取快照；Go 侧由装配层注入 `Snapshot` / `Replace`（与 sync 的
// `SettingsStore.Snapshot()` 同源），并通过 RegisterListener 把「设置键变化」
// 通知给缓存了配置的领域服务。监听分两段：Validate 在落盘前执行（失败即中止
// 保存、不落盘），Apply 在配置与凭据全部写成功后执行（失败只记 warn，因为磁盘
// 已是真相源）。
package settings

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	"github.com/gbandszxc/pyxidanthera/internal/filename"
	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
)

// errUnassembled 是依赖未注入时的统一返回；装配层必须注入快照、替换与路径。
var errUnassembled = errors.New("Pyxidanthera：设置服务尚未装配")

// Option 配置设置服务的可选依赖。
type Option func(*Service)

// WithPaths 注入配置目录与数据目录：settings.json 落在 configDir，
// 相对输出目录锚定 dataDir（与 Rust AppPaths 相同）。
func WithPaths(configDir, dataDir string) Option {
	return func(s *Service) {
		s.configDir = configDir
		s.dataDir = dataDir
	}
}

// WithSettingsSnapshot 注入当前设置的只读快照来源。
//
// 实现必须与 sync.SettingsStore.Snapshot() 同源，并返回只读副本；调用方
// （任务、翻译、同步）在每次操作前取快照，因此本函数可能被高频调用。
func WithSettingsSnapshot(snapshot func() *config.Settings) Option {
	return func(s *Service) { s.snapshot = snapshot }
}

// WithSettingsReplace 注入内存快照的原子替换入口；只在磁盘写入（含凭据）全部
// 成功后被调用，保证磁盘失败时内存保持旧值（与 Rust「先落盘再更新内存」一致）。
func WithSettingsReplace(replace func(*config.Settings)) Option {
	return func(s *Service) { s.replace = replace }
}

// WithTranslationKeyStore 注入翻译 API Key 的系统凭据条目。
func WithTranslationKeyStore(store *creds.TranslationKey) Option {
	return func(s *Service) { s.translationKey = store }
}

// WithSyncKeyStore 注入同步凭据（WebDAV 密码、同步口令）的条目。
func WithSyncKeyStore(store *creds.SyncKeys) Option {
	return func(s *Service) { s.syncKeys = store }
}

// WithTemplateValidator 注入文件名模板校验钩子；未注入时使用 internal/filename
// 的实现（与 config.Load 的注入语义一致）。
func WithTemplateValidator(validator config.TemplateValidator) Option {
	return func(s *Service) { s.templateValidator = validator }
}

// ChangeListener 是一个领域对设置变更的响应。
//
// Validate 在落盘前调用：返回结构化错误时整次保存中止（不写 settings.json、
// 不写凭据、不替换内存）。Apply 在配置与凭据全部落盘成功后调用：返回错误只
// 记 warn（磁盘已更新，内存仍会替换成新快照）。
type ChangeListener struct {
	// Name 是唯一标识（重复注册覆盖旧值），只用于日志，不得含敏感信息。
	Name string
	// Validate 可选；old / new 只读，不得修改。
	Validate func(ctx context.Context, oldSettings, newSettings *config.Settings) *ipcerr.Error
	// Apply 可选；old / new 只读，不得修改。
	Apply func(ctx context.Context, oldSettings, newSettings *config.Settings) error
}

// Service 是设置领域服务，实现 sync.SettingsStore 所需的快照与 Key 写回语义。
type Service struct {
	saveMu sync.Mutex

	snapshot func() *config.Settings
	replace  func(*config.Settings)

	configDir string
	dataDir   string

	translationKey    *creds.TranslationKey
	syncKeys          *creds.SyncKeys
	templateValidator config.TemplateValidator

	listenersMu sync.Mutex
	listeners   []ChangeListener
}

// NewService 创建设置服务；无参构造合法，但方法会返回「尚未装配」，直到装配层
// 注入快照、替换与路径。
func NewService(opts ...Option) *Service {
	s := &Service{}
	for _, opt := range opts {
		opt(s)
	}
	if s.templateValidator == nil {
		s.templateValidator = defaultTemplateValidator
	}
	return s
}

// defaultTemplateValidator 把 config 的模板用途映射到 internal/filename 的实现。
func defaultTemplateValidator(template string, kind config.TemplateKind) error {
	var filenameKind filename.TemplateKind
	switch kind {
	case config.TemplateKindIllust:
		filenameKind = filename.KindIllust
	case config.TemplateKindNovel:
		filenameKind = filename.KindNovel
	case config.TemplateKindNovelSeries:
		filenameKind = filename.KindNovelSeries
	default:
		filenameKind = filename.KindNovel
	}
	return filename.ValidateTemplate(template, filenameKind)
}

// RegisterListener 注册一个领域监听；同名监听覆盖旧值并保持首次注册位置。
// validate / apply 可为 nil（该阶段无动作）。
func (s *Service) RegisterListener(name string, validate func(context.Context, *config.Settings, *config.Settings) *ipcerr.Error, apply func(context.Context, *config.Settings, *config.Settings) error) {
	s.listenersMu.Lock()
	defer s.listenersMu.Unlock()
	for i := range s.listeners {
		if s.listeners[i].Name == name {
			s.listeners[i].Validate = validate
			s.listeners[i].Apply = apply
			return
		}
	}
	s.listeners = append(s.listeners, ChangeListener{Name: name, Validate: validate, Apply: apply})
}

// Snapshot 返回当前设置快照；委托给装配层注入的来源，调用方只读。
// 未装配时返回 nil。
func (s *Service) Snapshot() *config.Settings {
	if s == nil || s.snapshot == nil {
		return nil
	}
	return s.snapshot()
}

// Preferences 返回设置快照，启动时可读取主题与默认页，无需访问系统凭据库。
func (s *Service) Preferences() (json.RawMessage, error) {
	current := s.Snapshot()
	if current == nil {
		return nil, errUnassembled
	}
	data, err := jsonv2.Marshal(current)
	if err != nil {
		return nil, fmt.Errorf("无法读取设置: %w", err)
	}
	return json.RawMessage(data), nil
}

// Get 返回设置快照及翻译、同步凭据的配置状态，供设置弹窗使用。
func (s *Service) Get(ctx context.Context) (json.RawMessage, error) {
	data, err := s.Preferences()
	if err != nil {
		return nil, err
	}
	var object map[string]jsontext.Value
	if err := jsonv2.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("无法读取设置: %w", err)
	}

	keySet := false
	keyError := ""
	if s.translationKey == nil {
		keyError = "无法读取翻译 API Key，请检查系统凭据存储"
	} else {
		key, found, readErr := s.translationKey.Read()
		if readErr != nil {
			keyError = readErr.Error()
		} else {
			keySet = found && key != ""
		}
	}
	object["translation_key_configured"] = boolValue(keySet)
	object["translation_key_error"] = stringValueJSON(keyError)
	// 凭据库不可用时按未配置降级，不影响其余设置读取（Rust 同语义）。
	object["webdav_password_configured"] = boolValue(s.hasSyncCredential(creds.WebDAVPasswordAccount))
	object["sync_passphrase_configured"] = boolValue(s.hasSyncCredential(creds.SyncPassphraseAccount))

	result, err := jsonv2.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("无法读取设置: %w", err)
	}
	return json.RawMessage(result), nil
}

// Save 应用 partial JSON 补丁并持久化，返回 nil 表示成功。
//
// 顺序照搬 Rust `settings_save`：
//  1. 纯函数校验补丁（含输出目录 / 模板 / 翻译 / 运行参数）；
//  2. 校验翻译 API Key、同步口令与 WebDAV 密码参数；
//  3. 各领域 Validate 监听（失败即返回结构化错误，不落盘）；
//  4. settings.json 落盘；
//  5. 凭据写入；失败时回滚 settings.json（回滚也失败则报整体性错误）；
//  6. Apply 监听（失败只记 warn）；
//  7. 替换内存快照。
//
// webdavPassword / syncPassphrase 省略 = 保持，空串 = 删除；TranslationExtra
// 等值不合法时返回 *ipcerr.Error（前端按 field / code 展示）。
func (s *Service) Save(ctx context.Context, patch json.RawMessage, webdavPassword, syncPassphrase *string) error {
	if s.snapshot == nil || s.replace == nil || s.configDir == "" || s.dataDir == "" {
		return errUnassembled
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	old := cloneSettings(s.snapshot())
	if old == nil {
		return errUnassembled
	}
	updated, patchErr := applyPatch(old, patch, s.dataDir, s.templateValidator)
	if patchErr != nil {
		return patchErr
	}

	var fields map[string]jsontext.Value
	if err := jsonv2.Unmarshal(patch, &fields, jsontext.AllowDuplicateNames(true)); err != nil {
		return ipcerr.New("settings_invalid", nil, "settings 必须是 JSON 对象")
	}
	var keyPatch *string
	if value, ok := fields["translation_api_key"]; ok {
		key, keyErr := validateTranslationAPIKey(value)
		if keyErr != nil {
			return keyErr
		}
		keyPatch = &key
	}
	// 同步口令只 trim，不做长度校验（ADR 0049）：空串 = 删除凭据。
	var passphrasePatch *string
	if syncPassphrase != nil {
		trimmed := strings.TrimSpace(*syncPassphrase)
		passphrasePatch = &trimmed
	}
	// WebDAV 密码不做 trim（空格可能是密码的一部分）；空串 = 删除凭据。
	webdavPatch := webdavPassword

	listeners := s.listenersSnapshot()
	for _, listener := range listeners {
		if listener.Validate == nil {
			continue
		}
		if err := listener.Validate(ctx, old, updated); err != nil {
			return err
		}
	}

	// 先落盘再更新内存：磁盘失败时内存保持旧值，避免两处状态漂移。
	if err := updated.Save(s.configDir); err != nil {
		return ipcerr.New("save_failed", nil, "保存设置失败: %v", err)
	}
	if keyPatch != nil {
		if err := s.writeTranslationKey(*keyPatch); err != nil {
			return s.credentialFailure(old, "credential_save_failed", "translation_api_key", err.Error())
		}
	}
	for _, credential := range []struct {
		account string
		field   string
		value   *string
	}{
		{creds.SyncPassphraseAccount, "sync_passphrase", passphrasePatch},
		{creds.WebDAVPasswordAccount, "webdav_password", webdavPatch},
	} {
		if credential.value == nil {
			continue
		}
		if err := s.writeSyncCredential(credential.account, *credential.value); err != nil {
			return s.credentialFailure(old, "sync_credential_save_failed", credential.field, "同步凭据保存失败，请检查系统凭据存储")
		}
	}

	// 落盘成功后通知；Apply 失败不改变保存结果（磁盘已是真相源）。错误详情可能
	// 含凭据，只记录监听名。
	for _, listener := range listeners {
		if listener.Apply == nil {
			continue
		}
		if err := listener.Apply(ctx, old, updated); err != nil {
			slog.Warn("设置变更监听应用失败", "listener", listener.Name)
		}
	}
	s.replace(updated)
	return nil
}

// UpdateSaucenaoAPIKey 把云端恢复的 Key 写入内存并持久化 settings.json；
// 对应 sync 下载流程（ADR 0053）。失败文案不含 Key 原文。
func (s *Service) UpdateSaucenaoAPIKey(key string) error {
	if s.snapshot == nil || s.replace == nil || s.configDir == "" {
		return errUnassembled
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	updated := cloneSettings(s.snapshot())
	if updated == nil {
		return errUnassembled
	}
	updated.SaucenaoAPIKey = key
	if err := updated.Save(s.configDir); err != nil {
		return errors.New("写入 Saucenao API Key 设置失败")
	}
	s.replace(updated)
	return nil
}

// listenersSnapshot 复制监听列表，避免在回调期间持锁（回调可再注册监听）。
func (s *Service) listenersSnapshot() []ChangeListener {
	s.listenersMu.Lock()
	defer s.listenersMu.Unlock()
	out := make([]ChangeListener, len(s.listeners))
	copy(out, s.listeners)
	return out
}

// writeTranslationKey 写入（空串删除）翻译 API Key；未装配凭据库视为保存失败。
func (s *Service) writeTranslationKey(key string) error {
	if s.translationKey == nil {
		return errors.New("无法保存翻译 API Key")
	}
	return s.translationKey.Write(key)
}

// writeSyncCredential 写入（空串删除）同步凭据；未装配凭据库视为保存失败。
func (s *Service) writeSyncCredential(account, value string) error {
	if s.syncKeys == nil {
		return errors.New("无法保存同步凭据")
	}
	return s.syncKeys.Write(account, value)
}

// hasSyncCredential 判断同步凭据是否存在且非空；凭据库不可用时按未配置降级。
func (s *Service) hasSyncCredential(account string) bool {
	if s.syncKeys == nil {
		return false
	}
	value, found, err := s.syncKeys.Read(account)
	if err != nil {
		return false
	}
	return found && value != ""
}

// credentialFailure 在凭据写入失败时回滚 settings.json，返回结构化错误。
// 回滚成功时携带字段级错误；回滚失败则返回整体性错误（Rust 同文案）。
func (s *Service) credentialFailure(old *config.Settings, code, field, message string) *ipcerr.Error {
	if err := old.Save(s.configDir); err != nil {
		return ipcerr.New(code, nil, "凭据保存失败且配置回滚失败，请重新保存设置")
	}
	return ipcerr.New(code, ipcerr.Field(field), "%s", message)
}

// validateTranslationAPIKey 校验独立凭据参数 translation_api_key：
// 必须字符串、trim 后长度（UTF-16 码元）不超过 1200、不含控制字符。
func validateTranslationAPIKey(value jsontext.Value) (string, *ipcerr.Error) {
	key, ok := stringValue(value)
	if !ok {
		return "", ipcerr.New("translation_key_invalid", ipcerr.Field("translation_api_key"),
			"翻译 API Key 必须是字符串")
	}
	key = strings.TrimSpace(key)
	if len(utf16.Encode([]rune(key))) > 1200 || containsControl(key) {
		return "", ipcerr.New("translation_key_invalid", ipcerr.Field("translation_api_key"),
			"翻译 API Key 过长或含控制字符")
	}
	return key, nil
}

// boolValue 构造 JSON 布尔原文。
func boolValue(value bool) jsontext.Value {
	if value {
		return jsontext.Value("true")
	}
	return jsontext.Value("false")
}

// stringValueJSON 构造 JSON 字符串原文；编码失败时退回空串。
func stringValueJSON(text string) jsontext.Value {
	data, err := jsonv2.Marshal(text)
	if err != nil {
		return jsontext.Value(`""`)
	}
	return jsontext.Value(data)
}

// cloneSettings 复制设置（含切片与高级 JSON），供回滚 / 并发读取使用。
func cloneSettings(in *config.Settings) *config.Settings {
	if in == nil {
		return nil
	}
	out := *in
	out.OutputFormats = append([]string(nil), in.OutputFormats...)
	out.TranslationModels = append([]string(nil), in.TranslationModels...)
	out.TranslationExtra = append(jsontext.Value(nil), in.TranslationExtra...)
	return &out
}
