package creds

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"unicode/utf8"
)

// 与 Rust cookies.rs 保持一致的 service / account；多账号条目在此基础上派生
// u-<user_id> 与 <account>.pN。
const (
	CookiesService = "pixiv-tool.cookies"
	CookiesAccount = "default"

	shardHeaderVersion = 2

	// shardLimit 是单片字节上限。mygo.Secrets.MaxSecretSize 为 2560 字节，
	// 取 2400 给分片头与平台编码留余量；Rust 在 Windows 用 1200 个 UTF-16
	// 单元（最多 2400 字节），迁移后仍是同一量级。三平台都必须分片：
	// mygo.Secrets 在所有平台统一按 2560 字节拒绝写入。
	shardLimit = 2400
)

type shardHeader struct {
	V     int `json:"v"`
	Parts int `json:"parts"`
}

var (
	errCookieCorrupt = errors.New("系统凭据存储中的登录态已损坏，请重新登录")
	errCookieInvalid = errors.New("系统凭据存储中的登录态格式无效，请重新登录")
)

// CookieStore 是单个 keyring 条目的登录态存取器（service 固定为
// pixiv-tool.cookies，account 为 default 或 u-<user_id>）。
//
// 内存缓存与 Rust 一致：macOS 钥匙串首次读取会弹授权框，每个实例每进程只允许
// 一次真实读取；Save/Clear 同步更新缓存。多账号管理器按条目复用同一实例。
type CookieStore struct {
	store   SecretStore
	legacy  legacyStore
	service string
	account string

	mu sync.Mutex
	// cache 非 nil 且 loaded 为 true 表示已读过；空 map 等价无登录态。
	cache      map[string]string
	loaded     bool
	parts      int
	knownParts bool
}

// NewCookieStore 返回默认条目的登录态存取器（service pixiv-tool.cookies、
// account default）。
func NewCookieStore() *CookieStore {
	return newCookieStore(newMyGoStore(CookiesService), CookiesService, CookiesAccount, platformLegacy{})
}

// NewCookieStoreForAccount 返回指定账号条目的登录态存取器（多账号使用
// u-<user_id>，default 恒为当前激活账号的镜像）。
func NewCookieStoreForAccount(account string) *CookieStore {
	return newCookieStore(newMyGoStore(CookiesService), CookiesService, account, platformLegacy{})
}

// NewCookieStoreWith 用注入的 SecretStore 构造默认条目存取器，service 必须
// 已绑定为 pixiv-tool.cookies。注入实现视为测试/自定义后端，不访问旧 keyring
// 布局，避免误读用户真实凭据；默认构造函数才启用一次性迁移。
func NewCookieStoreWith(store SecretStore) *CookieStore {
	return newCookieStore(store, CookiesService, CookiesAccount, noLegacy{})
}

// NewCookieStoreForAccountWith 用注入的 SecretStore 构造指定账号条目的存取器
// （不访问旧 keyring 布局）。
func NewCookieStoreForAccountWith(store SecretStore, account string) *CookieStore {
	return newCookieStore(store, CookiesService, account, noLegacy{})
}

func newCookieStore(store SecretStore, service, account string, legacy legacyStore) *CookieStore {
	return &CookieStore{store: store, legacy: legacy, service: service, account: account}
}

// Save 覆盖保存登录态。超限时自动分片；成功后同步更新内存缓存，并尽力删除
// 旧 keyring 布局中的残留条目（避免清除后旧登录态又被迁移回来）。
func (c *CookieStore) Save(cookies map[string]string) error {
	if cookies == nil {
		cookies = map[string]string{}
	}
	payload, err := json.Marshal(cookies)
	if err != nil {
		return fmt.Errorf("登录态序列化失败: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	parts, err := c.writePayloadLocked(string(payload))
	if err != nil {
		return err
	}
	c.rememberLoaded(cookies, parts)
	c.cleanupLegacyLocked()
	return nil
}

// Load 读取登录态。nil = 从未存储过；坏 JSON 返回「登录态已损坏」，
// 非对象 JSON 返回「格式无效」。读取失败（含用户拒绝授权）不写缓存，下次重试。
func (c *CookieStore) Load() (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.loaded {
		return visible(c.cache), nil
	}

	payload, parts, err := c.readNewPayloadLocked()
	if err != nil {
		if errors.Is(err, errCookieCorrupt) || errors.Is(err, errCookieInvalid) {
			return nil, err
		}
		if !isNotFound(err) {
			return nil, fmt.Errorf("读取登录态失败: %w", err)
		}
		return c.migrateLocked()
	}
	cookies, err := parseCookies(payload)
	if err != nil {
		return nil, err
	}
	c.rememberLoaded(cookies, parts)
	return visible(cookies), nil
}

// Clear 清除登录态。条目不存在视为已清空；成功后清缓存，并尽力清理旧布局。
func (c *CookieStore) Clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.clearShardsLocked(); err != nil {
		return err
	}
	if err := c.store.Delete(c.account); err != nil && !isNotFound(err) {
		return fmt.Errorf("清除登录态失败: %w", err)
	}
	c.rememberLoaded(map[string]string{}, 0)
	c.cleanupLegacyLocked()
	return nil
}

// readNewPayloadLocked 读取新布局条目；头是分片头则拼分片，否则整个条目即
// payload（兼容 v1 单条格式）。
func (c *CookieStore) readNewPayloadLocked() (string, int, error) {
	raw, err := c.store.Get(c.account)
	if err != nil {
		return "", 0, err
	}
	parts, ok := parseShardHeader(raw)
	if !ok {
		return string(raw), 0, nil
	}
	var b strings.Builder
	for i := 1; i <= parts; i++ {
		part, err := c.store.Get(partAccount(c.account, i))
		if err != nil {
			return "", 0, errCookieCorrupt
		}
		b.WriteString(string(part))
	}
	return b.String(), parts, nil
}

// migrateLocked 在新布局没有条目时尝试读取旧 keyring 布局。旧数据格式损坏、
// 读取或写入失败都只记一条不含原文的日志，并按「未登录」缓存，避免每次启动
// 反复访问系统凭据库。
func (c *CookieStore) migrateLocked() (map[string]string, error) {
	payload, oldParts, err := readLegacyPayload(c.legacy, c.service, c.account)
	if err != nil {
		if !isNotFound(err) {
			slog.Warn("旧登录态迁移失败，按未登录处理", "service", c.service, "account", c.account, "err", err)
		}
		c.rememberLoaded(map[string]string{}, 0)
		return nil, nil
	}
	cookies, err := parseCookies(payload)
	if err != nil {
		slog.Warn("旧登录态迁移失败，按未登录处理", "service", c.service, "account", c.account, "reason", "旧条目内容已损坏")
		c.rememberLoaded(map[string]string{}, 0)
		return nil, nil
	}
	newParts, err := c.writePayloadLocked(payload)
	if err != nil {
		slog.Warn("旧登录态迁移失败，按未登录处理", "service", c.service, "account", c.account, "err", err)
		c.rememberLoaded(map[string]string{}, 0)
		return nil, nil
	}
	if err := c.deleteLegacyLocked(oldParts); err != nil {
		slog.Warn("旧登录态已迁移，但删除旧条目失败", "service", c.service, "account", c.account, "err", err)
	}
	c.rememberLoaded(cookies, newParts)
	return visible(cookies), nil
}

// writePayloadLocked 先清旧分片再写新数据；分片先写、头最后写，读到分片头
// 才视为有效数据（部分写入自然退回未登录/损坏）。返回 0 表示单条存储。
func (c *CookieStore) writePayloadLocked(payload string) (int, error) {
	if err := c.clearShardsLocked(); err != nil {
		return 0, err
	}
	parts := chunkPayload(payload, shardLimit)
	if len(parts) <= 1 {
		if err := c.store.Set(c.account, []byte(payload)); err != nil {
			return 0, fmt.Errorf("保存登录态失败: %w", err)
		}
		return 0, nil
	}
	for i, part := range parts {
		if err := c.store.Set(partAccount(c.account, i+1), []byte(part)); err != nil {
			return 0, fmt.Errorf("保存登录态失败（分片 %d）: %w", i+1, err)
		}
	}
	if err := c.store.Set(c.account, marshalShardHeader(len(parts))); err != nil {
		return 0, fmt.Errorf("保存登录态失败: %w", err)
	}
	return len(parts), nil
}

// clearShardsLocked 删除全部分片。已读过头或写入过则用缓存的分片数，否则
// 读一次主条目；读取/解析失败按 0 处理（对齐 Rust，不为此阻塞保存或清除）。
func (c *CookieStore) clearShardsLocked() error {
	parts := 0
	if c.knownParts {
		parts = c.parts
	} else if raw, err := c.store.Get(c.account); err == nil {
		if n, ok := parseShardHeader(raw); ok {
			parts = n
		}
	}
	for i := 1; i <= parts; i++ {
		if err := c.store.Delete(partAccount(c.account, i)); err != nil && !isNotFound(err) {
			return fmt.Errorf("清除登录态分片失败: %w", err)
		}
	}
	c.parts = 0
	c.knownParts = true
	return nil
}

// deleteLegacyLocked 删除旧布局的分片与主条目，返回首个非「不存在」错误。
func (c *CookieStore) deleteLegacyLocked(parts int) error {
	var firstErr error
	for i := 1; i <= parts; i++ {
		if err := c.legacy.delete(c.service, partAccount(c.account, i)); err != nil && !isNotFound(err) && firstErr == nil {
			firstErr = err
		}
	}
	if err := c.legacy.delete(c.service, c.account); err != nil && !isNotFound(err) && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// cleanupLegacyLocked 在新布局成功写入/清除后清理旧布局。旧主条目可能带分片头，
// 需要先读它才能知道要删哪些分片；失败只记日志。
func (c *CookieStore) cleanupLegacyLocked() {
	stored, err := c.legacy.read(c.service, c.account)
	parts := 0
	switch {
	case err == nil:
		if n, ok := parseShardHeader([]byte(stored)); ok {
			parts = n
		}
	case !isNotFound(err):
		slog.Warn("清理旧登录态失败", "service", c.service, "account", c.account, "err", err)
		return
	}
	if err := c.deleteLegacyLocked(parts); err != nil {
		slog.Warn("清理旧登录态失败", "service", c.service, "account", c.account, "err", err)
	}
}

func (c *CookieStore) rememberLoaded(cookies map[string]string, parts int) {
	c.cache = cloneMap(cookies)
	c.loaded = true
	c.parts = parts
	c.knownParts = true
}

func partAccount(account string, i int) string { return fmt.Sprintf("%s.p%d", account, i) }

func marshalShardHeader(parts int) []byte {
	return []byte(fmt.Sprintf(`{"v":%d,"parts":%d}`, shardHeaderVersion, parts))
}

// parseShardHeader 仅在 v 与 parts 都存在、v==2 且 parts 非负时认作分片头；
// 缺字段或负数的 JSON 按 Rust serde 语义视为 v1 普通载荷。
func parseShardHeader(payload []byte) (parts int, ok bool) {
	var h struct {
		V     *int `json:"v"`
		Parts *int `json:"parts"`
	}
	if err := json.Unmarshal(payload, &h); err != nil {
		return 0, false
	}
	if h.V == nil || h.Parts == nil || *h.V != shardHeaderVersion || *h.Parts < 0 {
		return 0, false
	}
	return *h.Parts, true
}

// parseCookies 按 Rust 的宽松规则解析登录态：JSON 对象内非字符串值退化为空串；
// 解析失败与非对象使用两条固定中文错误，绝不回显系统凭据里的原文。
func parseCookies(payload string) (map[string]string, error) {
	var value any
	if err := json.Unmarshal([]byte(payload), &value); err != nil {
		return nil, errCookieCorrupt
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, errCookieInvalid
	}
	cookies := make(map[string]string, len(obj))
	for k, v := range obj {
		s, _ := v.(string)
		cookies[k] = s
	}
	return cookies, nil
}

// chunkPayload 按字节上限切分，不拆 Unicode 字符（非 BMP 字符按完整码点计）。
func chunkPayload(payload string, limit int) []string {
	var parts []string
	var current strings.Builder
	count := 0
	for _, r := range payload {
		size := utf8.RuneLen(r)
		if size < 0 {
			size = len(string(r))
		}
		if count+size > limit && current.Len() > 0 {
			parts = append(parts, current.String())
			current.Reset()
			count = 0
		}
		current.WriteRune(r)
		count += size
		if count == limit {
			parts = append(parts, current.String())
			current.Reset()
			count = 0
		}
	}
	if current.Len() > 0 {
		parts = append(parts, current.String())
	}
	return parts
}

func cloneMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// visible 把内部缓存映射为调用方可见结果：空 map 等价 Rust 的 None。
func visible(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return cloneMap(m)
}
