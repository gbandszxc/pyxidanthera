package app

import (
	"encoding/json/jsontext"
	"sync"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/filename"
)

// SettingsStore 是设置的可读写快照：磁盘只在保存流程里由 settings.Service
// 写入，这里只维护内存中的当前值。Snapshot 返回深拷贝，调用方可随意读取而
// 不会与下一个保存请求竞争。
type SettingsStore struct {
	mu      sync.RWMutex
	current *config.Settings
}

// NewSettingsStore 用已加载的设置初始化快照。
func NewSettingsStore(initial *config.Settings) *SettingsStore {
	return &SettingsStore{current: cloneSettings(initial)}
}

// Snapshot 返回当前设置的副本；尚未初始化时为 nil。
func (s *SettingsStore) Snapshot() *config.Settings {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSettings(s.current)
}

// Replace 原子替换当前快照；只在设置保存成功后调用。
func (s *SettingsStore) Replace(next *config.Settings) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.current = cloneSettings(next)
	s.mu.Unlock()
}

// cloneSettings 深拷贝设置：切片与原始 JSON 都与调用方隔离。
func cloneSettings(settings *config.Settings) *config.Settings {
	if settings == nil {
		return nil
	}
	clone := *settings
	if settings.BackendPort != nil {
		port := *settings.BackendPort
		clone.BackendPort = &port
	}
	clone.OutputFormats = append([]string(nil), settings.OutputFormats...)
	clone.TranslationModels = append([]string(nil), settings.TranslationModels...)
	clone.TranslationExtra = append(jsontext.Value(nil), settings.TranslationExtra...)
	return &clone
}

// LoadSettings 读取 `configDir/settings.json`，并用与保存流程相同的文件名模板
// 校验器做加载期归一（非法模板回落到默认值）。
func LoadSettings(configDir string) *config.Settings {
	return config.Load(configDir, config.WithTemplateValidator(ConfigTemplateValidator))
}

// ConfigTemplateValidator 把配置层的模板用途映射到 internal/filename 的校验。
func ConfigTemplateValidator(template string, kind config.TemplateKind) error {
	switch kind {
	case config.TemplateKindIllust:
		return filename.ValidateTemplate(template, filename.KindIllust)
	case config.TemplateKindNovelSeries:
		return filename.ValidateTemplate(template, filename.KindNovelSeries)
	default:
		return filename.ValidateTemplate(template, filename.KindNovel)
	}
}
