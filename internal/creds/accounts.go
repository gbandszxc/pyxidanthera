package creds

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 与 Rust accounts.rs 一致的索引文件名 / 条目前缀。
const (
	AccountsFileName   = "accounts.json"
	AccountEntryPrefix = "u-"
)

// AccountInfo 是账号元信息，绝不含凭据。字段与 Rust 序列化形状逐字一致
// （saved_at 是最近登记时间，unix 秒）。
type AccountInfo struct {
	UserID     string `json:"user_id"`
	PixivID    string `json:"pixiv_id"`
	Name       string `json:"name"`
	ProfileImg string `json:"profile_img"`
	AvatarFile string `json:"avatar_file"`
	SavedAt    int64  `json:"saved_at"`
}

// UnmarshalJSON 复刻 Rust serde 对 user_id 的必填约束：缺字段会让整个索引
// 按损坏处理（备份后重置），而不是静默塞进一个空账号。其余字段按 serde
// default 语义允许缺失。
func (a *AccountInfo) UnmarshalJSON(data []byte) error {
	var wire struct {
		UserID     *string `json:"user_id"`
		PixivID    string  `json:"pixiv_id"`
		Name       string  `json:"name"`
		ProfileImg string  `json:"profile_img"`
		AvatarFile string  `json:"avatar_file"`
		SavedAt    int64   `json:"saved_at"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.UserID == nil {
		return errors.New("账号索引缺少 user_id")
	}
	*a = AccountInfo{
		UserID:     *wire.UserID,
		PixivID:    wire.PixivID,
		Name:       wire.Name,
		ProfileImg: wire.ProfileImg,
		AvatarFile: wire.AvatarFile,
		SavedAt:    wire.SavedAt,
	}
	return nil
}

// AccountInfoFromUser 从统一用户信息的 snake_case 映射构造账号元信息。
// 与 Rust from_user_value 相同：非对象或 user_id 缺失/为空返回 false；
// 其余字段非字符串按空串处理。
func AccountInfoFromUser(user map[string]any) (AccountInfo, bool) {
	str := func(key string) string {
		v, _ := user[key].(string)
		return v
	}
	userID := str("user_id")
	if userID == "" {
		return AccountInfo{}, false
	}
	return AccountInfo{
		UserID:     userID,
		PixivID:    str("pixiv_id"),
		Name:       str("name"),
		ProfileImg: str("profile_img"),
		SavedAt:    time.Now().Unix(),
	}, true
}

// accountsIndex 是 accounts.json 的结构；active 为 null 表示没有激活账号。
type accountsIndex struct {
	Active   *string       `json:"active"`
	Accounts []AccountInfo `json:"accounts"`
}

func emptyIndex() accountsIndex { return accountsIndex{Accounts: []AccountInfo{}} }

// AccountManager 负责 accounts.json 索引与每账号的系统凭据条目。
//
// CookieStore 实例按条目缓存；其内部自带 load 内存缓存，保证每个凭据条目
// 每进程至多真实读取一次（macOS 钥匙串首读会弹授权框）。
type AccountManager struct {
	configDir string
	store     SecretStore
	legacy    legacyStore

	mu     sync.Mutex
	stores map[string]*CookieStore

	indexMu sync.Mutex
}

// NewAccountManager 使用 mygo.Secrets 的 pixiv-tool.cookies service 存取账号凭据，
// 并启用旧 keyring 布局的一次性迁移。
func NewAccountManager(configDir string) *AccountManager {
	return newAccountManager(configDir, newMyGoStore(CookiesService), platformLegacy{})
}

// NewAccountManagerWith 使用注入的 SecretStore（必须已绑定
// pixiv-tool.cookies）；不访问旧 keyring 布局，避免测试/自定义后端误读真实凭据。
func NewAccountManagerWith(configDir string, store SecretStore) *AccountManager {
	return newAccountManager(configDir, store, noLegacy{})
}

func newAccountManager(configDir string, store SecretStore, legacy legacyStore) *AccountManager {
	return &AccountManager{
		configDir: configDir,
		store:     store,
		legacy:    legacy,
		stores:    make(map[string]*CookieStore),
	}
}

func (m *AccountManager) indexPath() string {
	return filepath.Join(m.configDir, AccountsFileName)
}

// Active 返回当前激活账号的 user_id；没有则为空串（对齐 Rust 的 Option 过滤空值）。
func (m *AccountManager) Active() string {
	m.indexMu.Lock()
	defer m.indexMu.Unlock()
	idx := m.loadIndex()
	if idx.Active == nil {
		return ""
	}
	return *idx.Active
}

// List 返回已保存账号列表（登记顺序）。
func (m *AccountManager) List() []AccountInfo {
	m.indexMu.Lock()
	defer m.indexMu.Unlock()
	idx := m.loadIndex()
	return append([]AccountInfo(nil), idx.Accounts...)
}

// EntryStore 返回账号的 CookieStore（实例缓存）；user_id 非法时 ok=false。
func (m *AccountManager) EntryStore(userID string) (*CookieStore, bool) {
	name, ok := entryName(userID)
	if !ok {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if store, ok := m.stores[name]; ok {
		return store, true
	}
	store := newCookieStore(m.store, CookiesService, name, m.legacy)
	m.stores[name] = store
	return store, true
}

// StoreCookies 覆盖保存账号的独立凭据（登记 / 切出时归档当前镜像用）。
func (m *AccountManager) StoreCookies(userID string, cookies map[string]string) error {
	store, ok := m.EntryStore(userID)
	if !ok {
		return errors.New("账号 ID 非法，无法保存登录态")
	}
	return store.Save(cookies)
}

// LoadCookies 读取账号的独立凭据（从未存过返回 nil）。
func (m *AccountManager) LoadCookies(userID string) (map[string]string, error) {
	store, ok := m.EntryStore(userID)
	if !ok {
		return nil, errors.New("账号 ID 非法，无法读取登录态")
	}
	return store.Load()
}

// Enroll 登记账号：覆盖凭据 + 索引 upsert（按 user_id 去重并保持登记顺序）
// + 设为激活。仅显式登录 / 同步登录调用。
func (m *AccountManager) Enroll(info AccountInfo, cookies map[string]string) error {
	if _, ok := entryName(info.UserID); !ok {
		return fmt.Errorf("账号 ID 非法: %s", info.UserID)
	}
	if err := m.StoreCookies(info.UserID, cookies); err != nil {
		return err
	}
	return m.Upsert(info)
}

// Upsert 只刷新账号元信息与 active，不访问系统凭据存储。已登记账号的
// avatar_file 为空时保留旧值（与 Rust 一致）。
func (m *AccountManager) Upsert(info AccountInfo) error {
	if _, ok := entryName(info.UserID); !ok {
		return fmt.Errorf("账号 ID 非法: %s", info.UserID)
	}
	m.indexMu.Lock()
	defer m.indexMu.Unlock()
	idx := m.loadIndex()
	replaced := false
	for i := range idx.Accounts {
		if idx.Accounts[i].UserID != info.UserID {
			continue
		}
		avatarFile := info.AvatarFile
		if avatarFile == "" {
			avatarFile = idx.Accounts[i].AvatarFile
		}
		next := info
		next.AvatarFile = avatarFile
		idx.Accounts[i] = next
		replaced = true
		break
	}
	if !replaced {
		idx.Accounts = append(idx.Accounts, info)
	}
	userID := info.UserID
	idx.Active = &userID
	return m.saveIndex(idx)
}

// SetActive 仅更新激活指针（切换账号用；目标不在列表时返回错误）。
func (m *AccountManager) SetActive(userID string) error {
	m.indexMu.Lock()
	defer m.indexMu.Unlock()
	idx := m.loadIndex()
	found := false
	for _, a := range idx.Accounts {
		if a.UserID == userID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("账号未登记: %s", userID)
	}
	active := userID
	idx.Active = &active
	return m.saveIndex(idx)
}

// SetActivePointer 直接设置 active 指针（"" = 清空），不校验账号列表。
// 同步导入结束按「本地既有 active 优先」还原或迁移时使用。
func (m *AccountManager) SetActivePointer(userID string) error {
	m.indexMu.Lock()
	defer m.indexMu.Unlock()
	idx := m.loadIndex()
	if userID == "" {
		idx.Active = nil
	} else {
		active := userID
		idx.Active = &active
	}
	return m.saveIndex(idx)
}

// Remove 移除账号：删除其独立凭据条目 + 索引移除（active 指向它则一并清空）。
// 凭据条目本就不存在视为已清（对齐 CookieStore.Clear 语义）。
func (m *AccountManager) Remove(userID string) error {
	if store, ok := m.EntryStore(userID); ok {
		if err := store.Clear(); err != nil {
			return err
		}
	}
	if name, ok := entryName(userID); ok {
		m.mu.Lock()
		delete(m.stores, name)
		m.mu.Unlock()
	}
	m.indexMu.Lock()
	defer m.indexMu.Unlock()
	idx := m.loadIndex()
	kept := idx.Accounts[:0]
	for _, a := range idx.Accounts {
		if a.UserID != userID {
			kept = append(kept, a)
		}
	}
	idx.Accounts = kept
	if idx.Active != nil && *idx.Active == userID {
		idx.Active = nil
	}
	return m.saveIndex(idx)
}

// loadIndex 读索引：文件不存在返回空；读失败 / JSON 损坏都按空处理。
// 损坏文件会 rename 成 accounts.json.corrupt-<纳秒> 备份（rename 而非 copy，
// 避免同一份坏文件反复产生备份）。
func (m *AccountManager) loadIndex() accountsIndex {
	path := m.indexPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return emptyIndex()
		}
		slog.Warn("读取账号索引失败（按空处理）", "err", err)
		return emptyIndex()
	}
	var idx accountsIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano())
		slog.Warn("账号索引损坏（移走备份后按空处理）", "err", err, "backup", backup)
		_ = os.Rename(path, backup)
		return emptyIndex()
	}
	if idx.Accounts == nil {
		idx.Accounts = []AccountInfo{}
	}
	return idx
}

func (m *AccountManager) saveIndex(idx accountsIndex) error {
	if idx.Accounts == nil {
		idx.Accounts = []AccountInfo{}
	}
	raw, err := json.Marshal(idx, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("账号索引序列化失败: %w", err)
	}
	if err := os.MkdirAll(m.configDir, 0o755); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(m.indexPath(), raw, 0o644); err != nil {
		return fmt.Errorf("写入账号索引失败: %w", err)
	}
	return nil
}

// ValidUserID 报告 user_id 是否可安全用作凭据条目名。同步导入校验云端
// user_id 时复用同一规则（Rust sync::archive 与 accounts::entry_name 共用）。
func ValidUserID(userID string) bool {
	_, ok := entryName(userID)
	return ok
}

// entryName 返回 keyring 条目名 u-<user_id>。user_id 只允许字母数字与 -/_，
// 长度按字节不超过 64，防御异常数据把条目名带出 service 命名空间。
func entryName(userID string) (string, bool) {
	id := strings.TrimSpace(userID)
	if id == "" || len(id) > 64 {
		return "", false
	}
	for i := range len(id) {
		b := id[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
			return "", false
		}
	}
	return AccountEntryPrefix + id, true
}
