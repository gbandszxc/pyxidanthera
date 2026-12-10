// service.go 迁移自 Rust `sync/service.rs`：同步编排——配置解析（含草稿覆盖）
// → 导出 / 导入 → 加解密 → WebDAV。
//
// 命令层只做参数转发，所有语义在这里；TestConnection 不解析同步口令
// （设置弹窗可以先测连通性再设口令，ADR 0049）。

package sync

import (
	"context"
	"fmt"
	"strings"

	json "encoding/json/v2"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
	"github.com/gbandszxc/Pyxidanthera/internal/contract"
	"github.com/gbandszxc/Pyxidanthera/internal/creds"
	"github.com/gbandszxc/Pyxidanthera/internal/ipcerr"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// SettingsStore 是同步编排所需的设置视图与写回入口。
//
// 实现方必须与设置服务共享同一份内存状态（Rust AppState 的短锁快照语义），
// 否则下载恢复 API Key 后其他服务仍看到旧值。Snapshot 返回只读副本。
type SettingsStore interface {
	// Snapshot 返回当前设置快照；调用方只读，不修改返回对象。
	Snapshot() *config.Settings
	// UpdateSaucenaoAPIKey 把云端恢复的 Key 写入内存并持久化 settings.json；
	// 失败时不得把 Key 原文放进错误文案。
	UpdateSaucenaoAPIKey(key string) error
}

// Option 配置同步服务的可选依赖。
type Option func(*Service)

// WithDB 注入 SQLite 数据库（浏览历史导出 / 合并）。
func WithDB(db *store.DB) Option { return func(s *Service) { s.db = db } }

// WithAccounts 注入多账号管理器（账户索引与每账号登录态条目）。
func WithAccounts(accounts *creds.AccountManager) Option {
	return func(s *Service) { s.accounts = accounts }
}

// WithCookieStore 注入当前账号的默认登录态镜像（`pyxidanthera.cookies/default`）。
func WithCookieStore(cookies *creds.CookieStore) Option {
	return func(s *Service) { s.cookies = cookies }
}

// WithSyncKeys 注入同步专用凭据（WebDAV 密码、同步口令）。
func WithSyncKeys(keys *creds.SyncKeys) Option {
	return func(s *Service) { s.keys = keys }
}

// WithSettings 注入设置状态（快照与 API Key 写回）。
func WithSettings(settings SettingsStore) Option {
	return func(s *Service) { s.settings = settings }
}

// WithSessionInvalidator 注入 pixiv 会话缓存失效钩子；账户写回后调用，
// 避免收藏 / 标签继续按旧账号取数。
func WithSessionInvalidator(invalidate func()) Option {
	return func(s *Service) { s.invalidateSession = invalidate }
}

// Service 是 WebDAV 同步的领域服务。构造时必须注入 Settings、SyncKeys 与
// 所需范围对应的依赖；绑定层只在服务未注入时返回「尚未装配」。
type Service struct {
	db       *store.DB
	accounts *creds.AccountManager
	cookies  *creds.CookieStore
	keys     *creds.SyncKeys
	settings SettingsStore
	dav      *webdavClient

	invalidateSession func()
}

// NewService 创建同步服务；未注入的依赖在对应范围被使用时才访问。
func NewService(opts ...Option) *Service {
	service := &Service{dav: newWebdavClient()}
	for _, opt := range opts {
		opt(service)
	}
	return service
}

// TestConnectionOutcome 是测试连接结果：MKCOL 状态码 + 云端备份探测。
type TestConnectionOutcome struct {
	// HTTPStatus 是 MKCOL 实际返回的 HTTP 状态码。
	HTTPStatus uint16
	// BackupTime 是云端同步文件的 `Last-Modified` 原文；无备份（404）→ nil。
	BackupTime *string
}

// TestConnection 建目录（已存在也算通）后探测远端是否有同步包，不读不写包内容，
// 不要求同步口令。
func (s *Service) TestConnection(ctx context.Context, over *contract.SyncConfigOverride) (TestConnectionOutcome, *ipcerr.Error) {
	settings := s.settings.Snapshot()
	endpoint, err := resolveEndpoint(settings, over, s.keys.Read)
	if err != nil {
		return TestConnectionOutcome{}, err
	}
	status, err := s.dav.TestConnection(ctx, endpoint)
	if err != nil {
		return TestConnectionOutcome{}, err
	}
	backupTime, err := s.dav.ProbeBackup(ctx, endpoint)
	if err != nil {
		return TestConnectionOutcome{}, err
	}
	return TestConnectionOutcome{HTTPStatus: status, BackupTime: backupTime}, nil
}

// Upload 导出 + 加密 + 上传。
func (s *Service) Upload(ctx context.Context, rawScopes []string, over *contract.SyncConfigOverride) (contract.UploadSummary, *ipcerr.Error) {
	scopes, err := NormalizeScopes(rawScopes)
	if err != nil {
		return contract.UploadSummary{}, err
	}
	settings := s.settings.Snapshot()
	endpoint, err := resolveEndpoint(settings, over, s.keys.Read)
	if err != nil {
		return contract.UploadSummary{}, err
	}
	passphrase, err := resolvePassphrase(over, s.keys.Read)
	if err != nil {
		return contract.UploadSummary{}, err
	}

	payload, counts, err := BuildPayload(ctx, s.db, s.accounts, scopes, settings.SaucenaoAPIKey)
	if err != nil {
		return contract.UploadSummary{}, err
	}
	plaintext, marshalErr := json.Marshal(&payload)
	if marshalErr != nil {
		return contract.UploadSummary{}, errInternal("同步包序列化失败")
	}
	packed, err := Encrypt(passphrase, plaintext)
	if err != nil {
		return contract.UploadSummary{}, err
	}
	if _, err := s.dav.Upload(ctx, endpoint, packed); err != nil {
		return contract.UploadSummary{}, err
	}

	return contract.UploadSummary{
		ExportedAt:       payload.ExportedAt,
		Bytes:            uint64(len(packed)),
		HistoryCount:     counts.HistoryCount,
		AccountCount:     counts.AccountCount,
		SaucenaoIncluded: payload.SaucenaoAPIKey != nil,
	}, nil
}

// Download 下载 + 解密 + 按所选范围合并写回。
func (s *Service) Download(ctx context.Context, rawScopes []string, over *contract.SyncConfigOverride) (contract.DownloadSummary, *ipcerr.Error) {
	scopes, err := NormalizeScopes(rawScopes)
	if err != nil {
		return contract.DownloadSummary{}, err
	}
	settings := s.settings.Snapshot()
	endpoint, err := resolveEndpoint(settings, over, s.keys.Read)
	if err != nil {
		return contract.DownloadSummary{}, err
	}
	passphrase, err := resolvePassphrase(over, s.keys.Read)
	if err != nil {
		return contract.DownloadSummary{}, err
	}

	packed, err := s.dav.Download(ctx, endpoint)
	if err != nil {
		return contract.DownloadSummary{}, err
	}
	plaintext, err := Decrypt(passphrase, packed)
	if err != nil {
		return contract.DownloadSummary{}, err
	}
	payload, err := ParsePayload(plaintext)
	if err != nil {
		return contract.DownloadSummary{}, err
	}

	var historyImported uint64
	if containsScope(scopes, ScopeHistory) && payload.History != nil {
		historyImported, err = ImportHistory(ctx, s.db, *payload.History)
		if err != nil {
			return contract.DownloadSummary{}, err
		}
	}

	var accountsImported uint64
	var activeChanged, authChanged bool
	if containsScope(scopes, ScopeAuth) && payload.Accounts != nil {
		accountsImported, activeChanged, authChanged, err = s.importAccounts(payload.Accounts)
		if err != nil {
			return contract.DownloadSummary{}, err
		}
	}

	// API Key（ADR 0053）：包内 key 非空才覆盖本机设置并持久化；未选范围或
	// 云端未携带时本机保持不变。
	var saucenaoRestored bool
	if containsScope(scopes, ScopeSaucenaoKey) && payload.SaucenaoAPIKey != nil {
		if saveErr := s.settings.UpdateSaucenaoAPIKey(*payload.SaucenaoAPIKey); saveErr != nil {
			// 不回显底层错误（实现方可能把 Key 原文放进错误链）。
			return contract.DownloadSummary{}, errInternal("写入 SauceNAO API Key 设置失败")
		}
		saucenaoRestored = true
	}

	return contract.DownloadSummary{
		ExportedAt:       payload.ExportedAt,
		HistoryImported:  historyImported,
		AccountsImported: accountsImported,
		ActiveChanged:    activeChanged,
		AuthChanged:      authChanged,
		SaucenaoRestored: saucenaoRestored,
	}, nil
}

// resolveEndpoint 解析 WebDAV 端点：over 优先，其次 settings / 凭据库。
//
// 与 Rust 一致：用户名是否算「已配置」用 trim 后判断，但实际用于 Basic Auth
// 的是原值；密码空串视为未配置。
func resolveEndpoint(
	settings *config.Settings,
	over *contract.SyncConfigOverride,
	readCredential func(account string) (string, bool, error),
) (webDavEndpoint, *ipcerr.Error) {
	if over == nil {
		over = &contract.SyncConfigOverride{}
	}

	rawURL := settings.WebdavURL
	if over.WebdavURL != nil {
		rawURL = *over.WebdavURL
	}
	if strings.TrimSpace(rawURL) == "" {
		return webDavEndpoint{}, errConfigIncomplete("webdav_url")
	}

	username := settings.WebdavUsername
	if over.WebdavUsername != nil {
		username = *over.WebdavUsername
	}

	var password string
	if over.WebdavPassword != nil {
		password = *over.WebdavPassword
	} else {
		value, found, err := readCredential(creds.WebDAVPasswordAccount)
		if err != nil {
			return webDavEndpoint{}, errInternal(err.Error())
		}
		if found {
			password = value
		}
	}

	if strings.TrimSpace(username) != "" && password == "" {
		return webDavEndpoint{}, errConfigIncomplete("webdav_password")
	}
	return newWebDavEndpoint(rawURL, username, password)
}

// resolvePassphrase 解析同步口令：over 优先，其次凭据库；trim 后为空（未配置
// 或显式清除）= 使用内置默认口令派生密钥（ADR 0049）。不做长度限制。
func resolvePassphrase(
	over *contract.SyncConfigOverride,
	readCredential func(account string) (string, bool, error),
) (string, *ipcerr.Error) {
	if over == nil {
		over = &contract.SyncConfigOverride{}
	}
	var value string
	if over.SyncPassphrase != nil {
		value = *over.SyncPassphrase
	} else {
		read, found, err := readCredential(creds.SyncPassphraseAccount)
		if err != nil {
			return "", errInternal(err.Error())
		}
		if found {
			value = read
		}
	}
	passphrase := strings.TrimSpace(value)
	if passphrase == "" {
		return creds.DefaultSyncPassphrase, nil
	}
	return passphrase, nil
}

// importAccounts 账户写回：
//   - 逐条 StoreCookies + Upsert（同名覆盖），跳过条目已在解析期过滤；
//   - active 规则：本地已有 active 则保持不变；仅当本地无 active 且云端 active
//     在导入集合内时才落 default 并切换；云端 active == 本地 active 时用新
//     cookies 刷新 default；
//   - 不删除本地额外账户；
//   - 任何账户写入后失效 pixiv 会话缓存。
func (s *Service) importAccounts(payload *AccountsPayload) (uint64, bool, bool, *ipcerr.Error) {
	localActive := s.accounts.Active()
	imported := make([]struct {
		userID  string
		cookies map[string]string
	}, 0, len(payload.Items))

	for _, item := range payload.Items {
		if err := s.accounts.StoreCookies(item.UserID, item.Cookies); err != nil {
			return 0, false, false, errInternal(fmt.Sprintf("保存账号 %s 登录态失败", item.UserID))
		}
		if err := s.accounts.Upsert(item.Info); err != nil {
			return 0, false, false, errInternal(fmt.Sprintf("写入账号 %s 信息失败", item.UserID))
		}
		imported = append(imported, struct {
			userID  string
			cookies map[string]string
		}{userID: item.UserID, cookies: item.Cookies})
	}

	var activeChanged, defaultWritten bool
	findCookies := func(userID string) map[string]string {
		for _, item := range imported {
			if item.userID == userID {
				return item.cookies
			}
		}
		return nil
	}

	if localActive != "" {
		// Upsert 会把 active 指向最后写入的账号，这里还原本地既有选择。
		if err := s.accounts.SetActivePointer(localActive); err != nil {
			return 0, false, false, errInternal("恢复当前账号失败")
		}
		if payload.Active != nil && *payload.Active == localActive {
			if cookies := findCookies(localActive); cookies != nil {
				if err := s.cookies.Save(cookies); err != nil {
					return 0, false, false, errInternal("写入当前账号登录态失败")
				}
				defaultWritten = true
			}
		}
	} else {
		if payload.Active != nil {
			if cookies := findCookies(*payload.Active); cookies != nil {
				if err := s.cookies.Save(cookies); err != nil {
					return 0, false, false, errInternal("写入当前账号登录态失败")
				}
				if err := s.accounts.SetActivePointer(*payload.Active); err != nil {
					return 0, false, false, errInternal("切换当前账号失败")
				}
				activeChanged = true
				defaultWritten = true
			} else {
				// 云端 active 不在导入集合：保持没有 active（不擅自挑一个）。
				if err := s.accounts.SetActivePointer(""); err != nil {
					return 0, false, false, errInternal("更新当前账号失败")
				}
			}
		} else if err := s.accounts.SetActivePointer(""); err != nil {
			return 0, false, false, errInternal("更新当前账号失败")
		}
	}

	accountsImported := uint64(len(imported))
	authChanged := accountsImported > 0 || defaultWritten
	if authChanged && s.invalidateSession != nil {
		s.invalidateSession()
	}
	return accountsImported, activeChanged, authChanged, nil
}
