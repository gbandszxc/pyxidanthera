// archive.go 迁移自 Rust `sync/archive.rs`：同步载荷（加密前的 JSON）的导出、
// 解析与浏览历史合并。
//
// ```json
// {
//   "version": 1,
//   "exported_at": "<UTC RFC3339>",
//   "history": [ ... ] | null,
//   "accounts": { "active": "uid" | null, "items": [ ... ] } | null,
//   "saucenao_api_key": "..." | null
// }
// ```
//
// 未选范围对应字段为 null。`saucenao_api_key` 是 v1 载荷的追加字段（ADR 0053）：
// 解析对未知字段宽容、旧包缺该字段也合法，PAYLOAD_VERSION 保持 1。导出侧只写
// 「已登记 + 有 PHPSESSID」的账户与 trim 后非空的本机 SauceNAO Key；
// 导入侧逐条校验，非法条目静默跳过（历史按「仅更晚覆盖」合并，账户索引同名
// 覆盖，Key 非空才覆盖本机）。

package sync

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"log/slog"
	"strings"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/creds"
	"github.com/gbandszxc/Pyxidanthera/internal/ipcerr"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// PayloadVersion 是载荷版本；不认识的一律 `sync_payload_invalid`。
const PayloadVersion uint32 = 1

// HistoryItem 是浏览历史条目（字段与 `browse_history` 表一一对应）。
type HistoryItem struct {
	WorkID     int64  `json:"work_id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	AuthorID   int64  `json:"author_id"`
	AuthorName string `json:"author_name"`
	Cover      string `json:"cover"`
	PageCount  int64  `json:"page_count"`
	XRestrict  int64  `json:"x_restrict"`
	VisitedAt  string `json:"visited_at"`
}

// AccountItem 是单账户载荷：元信息 + 完整 cookie map（含 PHPSESSID / x-csrf-token 等）。
type AccountItem struct {
	UserID  string            `json:"user_id"`
	Info    creds.AccountInfo `json:"info"`
	Cookies map[string]string `json:"cookies"`
}

// AccountsPayload 是账户范围载荷。
type AccountsPayload struct {
	Active *string       `json:"active"`
	Items  []AccountItem `json:"items"`
}

// SyncPayload 是加密前的完整载荷。未选范围的字段为 nil（序列化为 null）。
type SyncPayload struct {
	Version    uint32           `json:"version"`
	ExportedAt string           `json:"exported_at"`
	History    *[]HistoryItem   `json:"history"`
	Accounts   *AccountsPayload `json:"accounts"`
	// SaucenaoAPIKey 仅在 scope 含 saucenao 且本机 trim 后非空时携带（ADR 0053）。
	SaucenaoAPIKey *string `json:"saucenao_api_key"`
}

// ExportCounts 是导出计数（上传摘要用）。
type ExportCounts struct {
	HistoryCount uint64
	AccountCount uint64
}

// ParsedPayload 是解析后的载荷（已过滤非法条目）。
type ParsedPayload struct {
	ExportedAt string
	History    *[]HistoryItem
	Accounts   *AccountsPayload
	// SaucenaoAPIKey 是云端携带的 Key（解析期已 trim 并滤掉空白；nil = 不覆盖本机）。
	SaucenaoAPIKey *string
}

// IsValidKind 报告浏览历史 kind 是否在白名单内（与浏览历史列表过滤值一致）。
func IsValidKind(kind string) bool {
	switch kind {
	case "illust", "manga", "novel":
		return true
	default:
		return false
	}
}

// NormalizeVisitedAt 把任意 RFC3339 时间（容忍时区偏移）归一到 UTC 微秒精度 + Z。
// 归一后长度固定 27，可直接用字符串比较判断「更晚」；解析失败返回 ok=false。
func NormalizeVisitedAt(raw string) (string, bool) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000Z"), true
}

// BuildPayload 统计状态里的浏览历史与登录态，构造载荷（未选范围字段为 nil）。
//
// saucenaoAPIKey 传本机当前值；仅当 scope 含 saucenao 且 trim 后非空才写入载荷
// （ADR 0053），否则字段为 nil。
func BuildPayload(
	ctx context.Context,
	db *store.DB,
	accounts *creds.AccountManager,
	scopes []Scope,
	saucenaoAPIKey string,
) (SyncPayload, ExportCounts, *ipcerr.Error) {
	payload := SyncPayload{Version: PayloadVersion, ExportedAt: store.NowISO()}
	var counts ExportCounts

	if containsScope(scopes, ScopeHistory) {
		rows, err := db.ExportBrowseHistory(ctx)
		if err != nil {
			return SyncPayload{}, ExportCounts{}, errInternal("读取浏览历史失败")
		}
		items := make([]HistoryItem, 0, len(rows))
		for _, row := range rows {
			items = append(items, historyItemFromRow(row))
		}
		counts.HistoryCount = uint64(len(items))
		payload.History = &items
	}

	if containsScope(scopes, ScopeAuth) {
		items := make([]AccountItem, 0)
		for _, info := range accounts.List() {
			cookies, err := accounts.LoadCookies(info.UserID)
			if err != nil {
				// 只记账号标识，不记凭据内容。
				slog.Warn("同步导出跳过账号：登录态读取失败", "user_id", info.UserID)
				continue
			}
			// 无 PHPSESSID 的账号无法恢复登录态，跳过（不导出空壳）。
			if !hasPHPSessID(cookies) {
				continue
			}
			items = append(items, AccountItem{
				UserID:  info.UserID,
				Info:    info,
				Cookies: cookies,
			})
		}
		counts.AccountCount = uint64(len(items))
		var active *string
		if value := accounts.Active(); value != "" {
			active = &value
		}
		payload.Accounts = &AccountsPayload{Active: active, Items: items}
	}

	if containsScope(scopes, ScopeSaucenaoKey) {
		if key := strings.TrimSpace(saucenaoAPIKey); key != "" {
			payload.SaucenaoAPIKey = &key
		}
	}

	return payload, counts, nil
}

// historyItemFromRow 把数据库整行映射为载荷条目。
func historyItemFromRow(row store.BrowseHistoryRow) HistoryItem {
	return HistoryItem{
		WorkID:     row.WorkID,
		Kind:       row.Kind,
		Title:      row.Title,
		AuthorID:   row.AuthorID,
		AuthorName: row.AuthorName,
		Cover:      row.Cover,
		PageCount:  row.PageCount,
		XRestrict:  row.XRestrict,
		VisitedAt:  row.VisitedAt,
	}
}

// hasPHPSessID 报告 cookie map 是否带非空 PHPSESSID（恢复登录态的必要条件）。
func hasPHPSessID(cookies map[string]string) bool {
	return strings.TrimSpace(cookies["PHPSESSID"]) != ""
}

// rawPayload 是原样载荷的形状（宽松解析；逐条校验交给 ParsePayload）。
type rawPayload struct {
	Version        uint32            `json:"version"`
	ExportedAt     string            `json:"exported_at"`
	History        *[]jsontext.Value `json:"history"`
	Accounts       jsontext.Value    `json:"accounts"`
	SaucenaoAPIKey *string           `json:"saucenao_api_key"`
}

// ParsePayload 解析解密后的 JSON：版本校验 + 历史行过滤（kind / work_id /
// visited_at）+ 账户条目过滤（user_id 词法、PHPSESSID、info 与条目 user_id 一致）。
//
// 非法行不是错误——历史行跳过、账户条目跳过；只有整体 JSON 或版本不对才是
// `sync_payload_invalid`。
func ParsePayload(data []byte) (ParsedPayload, *ipcerr.Error) {
	var raw rawPayload
	if err := json.Unmarshal(data, &raw); err != nil {
		return ParsedPayload{}, errPayloadInvalid()
	}
	if raw.Version != PayloadVersion {
		return ParsedPayload{}, errPayloadInvalid()
	}

	parsed := ParsedPayload{ExportedAt: raw.ExportedAt}

	if raw.History != nil {
		items := make([]HistoryItem, 0, len(*raw.History))
		for _, value := range *raw.History {
			var item HistoryItem
			if err := json.Unmarshal(value, &item); err != nil {
				continue
			}
			if normalized, ok := normalizeHistoryItem(item); ok {
				items = append(items, normalized)
			}
		}
		parsed.History = &items
	}

	if isJSONNull(raw.Accounts) {
		parsed.Accounts = nil
	} else {
		accounts, err := parseAccounts(raw.Accounts)
		if err != nil {
			return ParsedPayload{}, err
		}
		parsed.Accounts = accounts
	}

	// v1 追加字段（ADR 0053）：trim 后非空才算携带；旧包无该字段或值为空白
	// → nil，下载侧据此保持本机不变。
	if raw.SaucenaoAPIKey != nil {
		if key := strings.TrimSpace(*raw.SaucenaoAPIKey); key != "" {
			parsed.SaucenaoAPIKey = &key
		}
	}

	return parsed, nil
}

// isJSONNull 报告 jsontext 值是否缺失或为 JSON null。
func isJSONNull(value jsontext.Value) bool {
	if len(value) == 0 {
		return true
	}
	return bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

// normalizeHistoryItem 单条历史行校验与归一；不合法 → ok=false。
func normalizeHistoryItem(item HistoryItem) (HistoryItem, bool) {
	item.Kind = strings.TrimSpace(item.Kind)
	if !IsValidKind(item.Kind) || item.WorkID <= 0 {
		return HistoryItem{}, false
	}
	visitedAt, ok := NormalizeVisitedAt(item.VisitedAt)
	if !ok {
		return HistoryItem{}, false
	}
	item.VisitedAt = visitedAt
	return item, true
}

// parseAccounts 账户载荷解析：结构不对（不是对象 / items 不是数组）→ 整体
// `sync_payload_invalid`；单条非法 → 跳过。
func parseAccounts(value jsontext.Value) (*AccountsPayload, *ipcerr.Error) {
	var raw struct {
		Active *string        `json:"active"`
		Items  jsontext.Value `json:"items"`
	}
	if err := json.Unmarshal(value, &raw); err != nil {
		return nil, errPayloadInvalid()
	}

	var entries []jsontext.Value
	switch {
	case len(raw.Items) == 0:
		// 字段缺失等同 Rust serde 的 #[serde(default)]：空列表。
	case isJSONNull(raw.Items):
		// 显式 null 不是数组；Rust 对 Vec 字段会报类型错误 → 整体无效。
		return nil, errPayloadInvalid()
	default:
		if err := json.Unmarshal(raw.Items, &entries); err != nil {
			return nil, errPayloadInvalid()
		}
	}

	items := make([]AccountItem, 0, len(entries))
	for _, entry := range entries {
		var item AccountItem
		if err := json.Unmarshal(entry, &item); err != nil {
			continue
		}
		userID := strings.TrimSpace(item.UserID)
		if !creds.ValidUserID(userID) || item.Info.UserID != userID || !hasPHPSessID(item.Cookies) {
			continue
		}
		item.UserID = userID
		items = append(items, item)
	}

	var active *string
	if raw.Active != nil {
		if userID := strings.TrimSpace(*raw.Active); creds.ValidUserID(userID) {
			active = &userID
		}
	}
	return &AccountsPayload{Active: active, Items: items}, nil
}

// ImportHistory 浏览历史合并写库：返回实际插入 + 更新的行数。
func ImportHistory(ctx context.Context, db *store.DB, items []HistoryItem) (uint64, *ipcerr.Error) {
	rows := make([]store.BrowseHistoryRow, 0, len(items))
	for _, item := range items {
		// ParsePayload 已归一；这里再兜一层，非法行不写库。
		visitedAt, ok := NormalizeVisitedAt(item.VisitedAt)
		if !ok || !IsValidKind(item.Kind) || item.WorkID <= 0 {
			continue
		}
		rows = append(rows, store.BrowseHistoryRow{
			WorkID:     item.WorkID,
			Kind:       item.Kind,
			Title:      item.Title,
			AuthorID:   item.AuthorID,
			AuthorName: item.AuthorName,
			Cover:      item.Cover,
			PageCount:  item.PageCount,
			XRestrict:  item.XRestrict,
			VisitedAt:  visitedAt,
		})
	}
	written, err := db.ImportBrowseHistory(ctx, rows)
	if err != nil {
		return 0, errInternal("写入浏览历史失败")
	}
	return uint64(written), nil
}
