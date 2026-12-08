// Package sync 实现 WebDAV 同步领域逻辑：加密包格式（PTSYNC01）、载荷
// （浏览历史 / 多账户登录态 / SauceNAO API Key）与最小 WebDAV 客户端。
//
// 迁移自 Rust `src-tauri/src/sync/{mod,crypto,archive,webdav,service}.rs`；
// 错误一律是 `*ipcerr.Error`（`{code, field, message}`，错误码与前端
// `sync.errors.*` 逐字对应）。任何日志、错误文案都不得出现 WebDAV 密码、
// 同步口令、Cookie 或 API Key 原文。
package sync

import (
	"strings"

	"github.com/gbandszxc/pixiv-tool/internal/ipcerr"
)

// 同步错误码（与 Rust `SyncError` 的 code 逐字一致）。
const (
	CodeConfigIncomplete = "sync_config_incomplete"
	CodeURLInvalid       = "sync_url_invalid"
	CodeAuthFailed       = "sync_auth_failed"
	CodeNotFound         = "sync_not_found"
	CodeHTTPError        = "sync_http_error"
	CodeNetworkError     = "sync_network_error"
	CodeOversize         = "sync_oversize"
	CodePayloadInvalid   = "sync_payload_invalid"
	CodeDecryptFailed    = "sync_decrypt_failed"
	CodeNoScope          = "sync_no_scope"
	CodeInternal         = "sync_internal"
)

// RemoteFileName 是远端固定文件名（`${base_url}/pixiv-tool-sync.bin`）。
const RemoteFileName = "pixiv-tool-sync.bin"

// Scope 是同步范围（命令参数白名单内的取值）。
type Scope int

const (
	// ScopeHistory 是浏览访问历史（`browse_history` 表）。
	ScopeHistory Scope = iota
	// ScopeAuth 是 pixiv 多账户登录态（账号索引 + 每账号凭据条目）。
	ScopeAuth
	// ScopeSaucenaoKey 是 SauceNAO API Key（随加密档案同步，日志与错误文案不出现原文）。
	ScopeSaucenaoKey
)

// NormalizeScopes 归一化 `scopes` 参数：去重 + 白名单过滤；空集或含未知值
// 返回 `sync_no_scope`。与 Rust `normalize_scopes` 一致（每项先 trim）。
func NormalizeScopes(raw []string) ([]Scope, *ipcerr.Error) {
	scopes := make([]Scope, 0, len(raw))
	for _, value := range raw {
		var scope Scope
		switch strings.TrimSpace(value) {
		case "history":
			scope = ScopeHistory
		case "auth":
			scope = ScopeAuth
		case "saucenao":
			scope = ScopeSaucenaoKey
		default:
			return nil, errNoScope()
		}
		if !containsScope(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	if len(scopes) == 0 {
		return nil, errNoScope()
	}
	return scopes, nil
}

// containsScope 报告 scope 是否已在列表中（归一化后的范围集合最多 3 项）。
func containsScope(scopes []Scope, scope Scope) bool {
	for _, item := range scopes {
		if item == scope {
			return true
		}
	}
	return false
}

// errConfigIncomplete 是 WebDAV 地址 / 用户名缺失（field 指明缺哪个键）。
func errConfigIncomplete(field string) *ipcerr.Error {
	return ipcerr.New(CodeConfigIncomplete, ipcerr.Field(field), "WebDAV 同步配置不完整")
}

// errURLInvalid 表示地址不是 http/https，或不是可用的目录 URL。
func errURLInvalid() *ipcerr.Error {
	return ipcerr.New(CodeURLInvalid, ipcerr.Field("webdav_url"), "WebDAV 地址必须是 http/https 链接")
}

// errAuthFailed 是 401 / 403：地址对但凭据被拒。
func errAuthFailed() *ipcerr.Error {
	return ipcerr.New(CodeAuthFailed, ipcerr.Field("webdav_password"), "WebDAV 认证失败，请检查用户名与密码")
}

// errNotFound 是远端包不存在（GET 404）。
func errNotFound() *ipcerr.Error {
	return ipcerr.New(CodeNotFound, nil, "远端没有可恢复的同步包，请先上传一次")
}

// errHTTPStatus 是其他非 2xx 响应；文案只带状态码。
func errHTTPStatus(status int) *ipcerr.Error {
	return ipcerr.New(CodeHTTPError, ipcerr.Field("webdav_url"), "WebDAV 服务返回 HTTP %d", status)
}

// errNetwork 是连接 / 超时 / TLS 等网络层错误；detail 不得含 URL 或凭据。
func errNetwork(detail string) *ipcerr.Error {
	return ipcerr.New(CodeNetworkError, ipcerr.Field("webdav_url"), "%s", detail)
}

// errOversize 是下载体积超过上限（文案按 MiB 取整，与 Rust 一致）。
func errOversize(limit int64) *ipcerr.Error {
	return ipcerr.New(CodeOversize, nil, "远端同步包超过 %d MiB 上限", limit/(1024*1024))
}

// errPayloadInvalid 表示解密后的载荷不是本工具认识的同步包。
func errPayloadInvalid() *ipcerr.Error {
	return ipcerr.New(CodePayloadInvalid, nil, "同步包内容无效或版本不受支持")
}

// errDecryptFailed 是解密失败（认证失败 / 截断 / 头部参数异常）的统一文案。
func errDecryptFailed() *ipcerr.Error {
	return ipcerr.New(CodeDecryptFailed, ipcerr.Field("sync_passphrase"), "同步包解密失败，请检查同步口令")
}

// errNoScope 表示范围参数为空或含未知值。
func errNoScope() *ipcerr.Error {
	return ipcerr.New(CodeNoScope, nil, "请至少选择一个同步范围")
}

// errInternal 是本地状态读写失败（数据库 / 账号索引 / 凭据库）。
func errInternal(detail string) *ipcerr.Error {
	return ipcerr.New(CodeInternal, nil, "%s", detail)
}
