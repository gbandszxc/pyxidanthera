package creds

import (
	"sync"
	"testing"

	"github.com/egoist/mygo"
)

// enableLegacyAccess 打开旧布局访问，并在测试结束后恢复默认（测试进程默认关闭）。
func enableLegacyAccess(t *testing.T) {
	t.Helper()
	previous := legacyAccessOverride
	enabled := true
	legacyAccessOverride = &enabled
	t.Cleanup(func() { legacyAccessOverride = previous })
}

// stubLegacy 用桩替换旧布局读取/删除（不触碰任何真实凭据库）。
func stubLegacy(t *testing.T, read func(service, account string) (string, error), del func(service, account string) error) {
	t.Helper()
	prevRead, prevDelete := legacyReadFor, legacyDeleteFor
	legacyReadFor = read
	legacyDeleteFor = del
	t.Cleanup(func() {
		legacyReadFor = prevRead
		legacyDeleteFor = prevDelete
	})
}

// fakeStore 是内存版 SecretStore，服务名由测试构造的 CookieStore/keys 持有，
// 只按 account 索引，足以验证分片、缓存与迁移行为。
type fakeStore struct {
	mu     sync.Mutex
	values map[string]string
	gets   map[string]int

	getErr    error
	setErr    error
	deleteErr error
}

func newFakeStore() *fakeStore {
	return &fakeStore{values: make(map[string]string), gets: make(map[string]int)}
}

func (f *fakeStore) Get(key string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets[key]++
	if f.getErr != nil {
		return nil, f.getErr
	}
	value, ok := f.values[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return []byte(value), nil
}

func (f *fakeStore) Set(key string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setErr != nil {
		return f.setErr
	}
	f.values[key] = string(value)
	return nil
}

func (f *fakeStore) Delete(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if _, ok := f.values[key]; !ok {
		return mygo.ErrSecretNotFound
	}
	delete(f.values, key)
	return nil
}

func (f *fakeStore) value(key string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.values[key]
	return value, ok
}

func (f *fakeStore) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.values))
	for key := range f.values {
		out = append(out, key)
	}
	return out
}

func (f *fakeStore) getCount(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets[key]
}

// fakeLegacy 模拟旧 keyring 布局；key 为 service+account，避免测试关心平台细节。
type fakeLegacy struct {
	mu     sync.Mutex
	values map[string]string
	reads  map[string]int

	readErr   error
	deleteErr error
}

func newFakeLegacy() *fakeLegacy {
	return &fakeLegacy{values: make(map[string]string), reads: make(map[string]int)}
}

func legacyKey(service, account string) string { return service + "\x00" + account }

func (f *fakeLegacy) read(service, account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := legacyKey(service, account)
	f.reads[key]++
	if f.readErr != nil {
		return "", f.readErr
	}
	value, ok := f.values[key]
	if !ok {
		return "", mygo.ErrSecretNotFound
	}
	return value, nil
}

func (f *fakeLegacy) delete(service, account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	key := legacyKey(service, account)
	if _, ok := f.values[key]; !ok {
		return mygo.ErrSecretNotFound
	}
	delete(f.values, key)
	return nil
}

func (f *fakeLegacy) set(service, account, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.values[legacyKey(service, account)] = value
}

func (f *fakeLegacy) value(service, account string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.values[legacyKey(service, account)]
	return value, ok
}

func (f *fakeLegacy) readCount(service, account string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[legacyKey(service, account)]
}
