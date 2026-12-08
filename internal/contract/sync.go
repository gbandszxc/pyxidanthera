package contract

// SyncConfigOverride 是 WebDAV 同步的命令级配置覆盖，设置弹窗草稿可直接测试 / 上传。
//
// 全部字段可选：非 nil 优先于已保存值，nil 读 settings / 凭据库。
// `case:ignore` 选项保留 Rust serde alias 的行为：同时接受 snake_case（IPC 契约
// 规定）与 camelCase（旧前端封装仍可能发送）两种键名。
type SyncConfigOverride struct {
	WebdavURL      *string `json:"webdav_url,case:ignore,omitempty"`
	WebdavUsername *string `json:"webdav_username,case:ignore,omitempty"`
	WebdavPassword *string `json:"webdav_password,case:ignore,omitempty"`
	SyncPassphrase *string `json:"sync_passphrase,case:ignore,omitempty"`
}

// SyncTestResult 是 `Sync.TestConnection` 的返回体：MKCOL 状态码 + 云端备份探测。
type SyncTestResult struct {
	// Status 固定 "ok"（失败走 error）。
	Status string `json:"status"`
	// HTTPStatus 是 MKCOL 实际返回的 HTTP 状态码（已存在 / 不支持 MKCOL 也算连接成功）。
	HTTPStatus uint16 `json:"http_status"`
	// HasBackup 表示云端是否已有同步包（GET 404 = 无备份）。
	HasBackup bool `json:"has_backup"`
	// BackupTime 是远端 Last-Modified 原文（HTTP 日期，前端可用 Date 解析）。
	BackupTime *string `json:"backup_time"`
}

// UploadSummary 是 `Sync.Upload` 的返回体：包大小与导出条数。
type UploadSummary struct {
	ExportedAt   string `json:"exported_at"`
	Bytes        uint64 `json:"bytes"`
	HistoryCount uint64 `json:"history_count"`
	AccountCount uint64 `json:"account_count"`
	// SaucenaoIncluded 只回布尔，不回显 key 原文。
	SaucenaoIncluded bool `json:"saucenao_included"`
}

// DownloadSummary 是 `Sync.Download` 的返回体：下载 → 解密 → 按范围合并的结果。
type DownloadSummary struct {
	ExportedAt       string `json:"exported_at"`
	HistoryImported  uint64 `json:"history_imported"`
	AccountsImported uint64 `json:"accounts_imported"`
	ActiveChanged    bool   `json:"active_changed"`
	AuthChanged      bool   `json:"auth_changed"`
	// SaucenaoRestored 表示本次恢复是否把云端携带的 API Key 写入了本机设置；
	// 只回布尔，不回显 key 原文。
	SaucenaoRestored bool `json:"saucenao_restored"`
}
