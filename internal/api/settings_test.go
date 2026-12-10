package api

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/config"
	"github.com/gbandszxc/pyxidanthera/internal/creds"
	settingsdom "github.com/gbandszxc/pyxidanthera/internal/settings"
)

// apiTestSecrets 是凭据库的内存实现（测试不碰用户真实凭据）。
type apiTestSecrets struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newAPITestSecrets() *apiTestSecrets {
	return &apiTestSecrets{data: make(map[string][]byte)}
}

func (m *apiTestSecrets) Get(key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.data[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), value...), nil
}

func (m *apiTestSecrets) Set(key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = append([]byte(nil), value...)
	return nil
}

func (m *apiTestSecrets) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[key]; !ok {
		return mygo.ErrSecretNotFound
	}
	delete(m.data, key)
	return nil
}

// TestSettingsBindingDelegates 保护绑定层：未装配报「尚未装配」；装配后 Get 返回
// 派生标志，Save 成功回执固定为 {"status":"success"}，校验错误为结构化 JSON 文本。
func TestSettingsBindingDelegates(t *testing.T) {
	ctx := context.Background()
	stub := NewSettings()
	if _, err := stub.Get(ctx); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("未装配 Get 错误 = %v", err)
	}
	if _, err := stub.Save(ctx, json.RawMessage(`{}`), nil, nil); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("未装配 Save 错误 = %v", err)
	}

	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("创建配置目录: %v", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("创建数据目录: %v", err)
	}
	secrets := newAPITestSecrets()
	var mu sync.Mutex
	current := config.Default()
	translationKey := creds.NewTranslationKeyWith(secrets)
	service := settingsdom.NewService(
		settingsdom.WithPaths(configDir, dataDir),
		settingsdom.WithSettingsSnapshot(func() *config.Settings {
			mu.Lock()
			defer mu.Unlock()
			return current
		}),
		settingsdom.WithSettingsReplace(func(next *config.Settings) {
			mu.Lock()
			defer mu.Unlock()
			current = next
		}),
		settingsdom.WithTranslationKeyStore(translationKey),
		settingsdom.WithSyncKeyStore(creds.NewSyncKeysWith(secrets)),
	)
	settings := NewSettings(WithSettingsService(service))

	if err := translationKey.Write("k"); err != nil {
		t.Fatalf("写翻译 Key: %v", err)
	}
	raw, err := settings.Get(ctx)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	var object map[string]jsontext.Value
	if unmarshalErr := jsonv2.Unmarshal(raw, &object); unmarshalErr != nil {
		t.Fatalf("Get 不是 JSON 对象: %v", unmarshalErr)
	}
	if string(object["translation_key_configured"]) != "true" {
		t.Fatalf("派生标志错误: %s", raw)
	}

	// 校验失败：结构化错误文本（前端按 { 前缀与形状还原），不得落盘。
	_, err = settings.Save(ctx, json.RawMessage(`{"max_wait_seconds":1}`), nil, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "{") {
		t.Fatalf("Save 校验失败应为结构化 JSON 文本: %v", err)
	}
	var payload map[string]jsontext.Value
	if unmarshalErr := jsonv2.Unmarshal([]byte(err.Error()), &payload); unmarshalErr != nil {
		t.Fatalf("结构化错误不是 JSON: %v", unmarshalErr)
	}
	var code string
	if unmarshalErr := jsonv2.Unmarshal(payload["code"], &code); unmarshalErr != nil || code != "max_wait_invalid" {
		t.Fatalf("错误码 = %q (%v)", code, unmarshalErr)
	}

	success, err := settings.Save(ctx, json.RawMessage(`{"theme":"dark"}`), nil, nil)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if string(success) != `{"status":"success"}` {
		t.Fatalf("成功回执 = %s", success)
	}
	mu.Lock()
	defer mu.Unlock()
	if current.Theme != "dark" {
		t.Fatalf("内存快照未更新: %+v", current)
	}
}
