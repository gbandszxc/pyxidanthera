package sync

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/creds"
	"github.com/gbandszxc/Pyxidanthera/internal/ipcerr"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// memSecrets 是 creds.SecretStore 的内存实现（测试不碰用户真实凭据库）。
type memSecrets struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newMemSecrets() *memSecrets {
	return &memSecrets{data: make(map[string][]byte)}
}

func (m *memSecrets) Get(key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.data[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), value...), nil
}

func (m *memSecrets) Set(key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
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

// fakeSettings 是 SettingsStore 的内存实现（记录 API Key 写回）。
type fakeSettings struct {
	mu       sync.Mutex
	settings config.Settings
}

func newFakeSettings() *fakeSettings {
	value := *config.Default()
	return &fakeSettings{settings: value}
}

func (f *fakeSettings) Snapshot() *config.Settings {
	f.mu.Lock()
	defer f.mu.Unlock()
	value := f.settings
	return &value
}

func (f *fakeSettings) UpdateSaucenaoAPIKey(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings.SaucenaoAPIKey = key
	return nil
}

// mutate 在锁内修改设置（测试模拟设置保存）。
func (f *fakeSettings) mutate(update func(*config.Settings)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	update(&f.settings)
}

// openTestDB 在临时目录打开 app.db；测试结束自动关闭。
func openTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// testService 组装完整依赖的 Service（全部走临时目录与内存凭据）。
type testService struct {
	service  *Service
	db       *store.DB
	accounts *creds.AccountManager
	cookies  *creds.CookieStore
	keys     *creds.SyncKeys
	settings *fakeSettings
	secrets  *memSecrets
}

func newTestService(t *testing.T) *testService {
	t.Helper()
	secrets := newMemSecrets()
	accounts := creds.NewAccountManagerWith(t.TempDir(), secrets)
	settings := newFakeSettings()
	svc := NewService(
		WithDB(openTestDB(t)),
		WithAccounts(accounts),
		WithCookieStore(creds.NewCookieStoreWith(secrets)),
		WithSyncKeys(creds.NewSyncKeysWith(secrets)),
		WithSettings(settings),
	)
	return &testService{
		service:  svc,
		db:       svc.db,
		accounts: accounts,
		cookies:  svc.cookies,
		keys:     svc.keys,
		settings: settings,
		secrets:  secrets,
	}
}

// mustCode 断言结构化错误码。
func mustCode(t *testing.T, err *ipcerr.Error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误码 %s，实际无错误", want)
	}
	if err.Code != want {
		t.Fatalf("错误码 = %s，期望 %s（message=%s）", err.Code, want, err.Message)
	}
}
