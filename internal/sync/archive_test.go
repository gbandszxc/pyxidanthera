package sync

import (
	"context"
	jsonv2 "encoding/json/v2"
	"fmt"
	"testing"

	"github.com/gbandszxc/Pyxidanthera/internal/creds"
	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

func TestNormalizeVisitedAt(t *testing.T) {
	// 时区偏移统一换算成 UTC，并补足微秒
	if got, ok := NormalizeVisitedAt("2026-01-01T08:00:00+08:00"); !ok || got != "2026-01-01T00:00:00.000000Z" {
		t.Fatalf("+08:00 归一 = %q, %v", got, ok)
	}
	if got, ok := NormalizeVisitedAt(" 2026-01-01T00:00:00.123Z "); !ok || got != "2026-01-01T00:00:00.123000Z" {
		t.Fatalf("毫秒归一 = %q, %v", got, ok)
	}
	// 归一后长度固定，字符串序 == 时间序
	earlier, ok1 := NormalizeVisitedAt("2026-01-01T07:59:59+08:00")
	later, ok2 := NormalizeVisitedAt("2026-01-01T00:00:00Z")
	if !ok1 || !ok2 || len(earlier) != 27 || len(later) != 27 || !(earlier < later) {
		t.Fatalf("归一长度/序错误: %q (%d), %q (%d)", earlier, len(earlier), later, len(later))
	}
	for _, bad := range []string{"", "not-a-date", "2026-13-01T00:00:00Z", "1700000000"} {
		if _, ok := NormalizeVisitedAt(bad); ok {
			t.Fatalf("%q 不应通过", bad)
		}
	}
}

func TestImportOnlyOverwritesWithLaterVisit(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := db.RecordBrowseHistory(ctx, &store.BrowseHistoryEntry{
		Kind: "illust", WorkID: 7, Title: "local", AuthorID: 1, AuthorName: "a",
		PageCount: 1, XRestrict: 0, VisitedAt: "2026-01-02T00:00:00.000000Z",
	}); err != nil {
		t.Fatalf("写入本地历史失败: %v", err)
	}

	// 更早 → 跳过，返回 0
	written, err := ImportHistory(ctx, db, []HistoryItem{historyItem(7, "illust", "2026-01-01T08:00:00+08:00")})
	if err != nil || written != 0 {
		t.Fatalf("更早导入 = %d, %v", written, err)
	}
	rows, _, _ := db.ListBrowseHistory(ctx, 1, 10, nil)
	if rows[0].Title != "local" || rows[0].VisitedAt != "2026-01-02T00:00:00.000000Z" {
		t.Fatalf("更早导入改动了本地行: %+v", rows[0])
	}

	// 更晚 → 覆盖（1 行），且时间被归一
	written, err = ImportHistory(ctx, db, []HistoryItem{historyItem(7, "illust", "2026-01-03T00:00:00+08:00")})
	if err != nil || written != 1 {
		t.Fatalf("更晚导入 = %d, %v", written, err)
	}
	rows, _, _ = db.ListBrowseHistory(ctx, 1, 10, nil)
	if rows[0].Title != "title-7" || rows[0].VisitedAt != "2026-01-02T16:00:00.000000Z" {
		t.Fatalf("更晚导入结果 = %+v", rows[0])
	}

	// 同一时间 → 不覆盖
	written, err = ImportHistory(ctx, db, []HistoryItem{historyItem(7, "illust", "2026-01-02T16:00:00.000000Z")})
	if err != nil || written != 0 {
		t.Fatalf("同刻导入 = %d, %v", written, err)
	}

	// 新键 → 插入
	written, err = ImportHistory(ctx, db, []HistoryItem{historyItem(8, "novel", "2025-01-01T00:00:00Z")})
	if err != nil || written != 1 {
		t.Fatalf("新键导入 = %d, %v", written, err)
	}
	if _, total := mustListCount(t, db); total != 2 {
		t.Fatalf("导入后总数 = %d", total)
	}
}

func TestImportSkipsInvalidHistoryRows(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	written, err := ImportHistory(ctx, db, []HistoryItem{
		historyItem(0, "illust", "2026-01-01T00:00:00Z"), // work_id 非法
		historyItem(1, "video", "2026-01-01T00:00:00Z"),  // kind 非法
		historyItem(2, "illust", "garbage"),              // 时间非法
		historyItem(3, "manga", "2026-01-01T00:00:00Z"),  // 合法
	})
	if err != nil || written != 1 {
		t.Fatalf("非法行导入 = %d, %v", written, err)
	}
	rows, total := mustListCount(t, db)
	if total != 1 || rows[0].WorkID != 3 {
		t.Fatalf("非法行导入结果: total=%d rows=%+v", total, rows)
	}
}

func TestParseFiltersInvalidRowsAndAccounts(t *testing.T) {
	payload := []byte(`{
		"version": 1,
		"exported_at": "2026-01-01T00:00:00.000000Z",
		"history": [
			{"work_id": 1, "kind": "illust", "visited_at": "2026-01-01T08:00:00+08:00"},
			{"work_id": 2, "kind": "bogus", "visited_at": "2026-01-01T00:00:00Z"},
			{"work_id": 0, "kind": "novel", "visited_at": "2026-01-01T00:00:00Z"},
			{"work_id": 3, "kind": "manga", "visited_at": "nope"}
		],
		"accounts": {
			"active": "111",
			"items": [
				{"user_id": "111", "info": {"user_id": "111", "name": "A"}, "cookies": {"PHPSESSID": "s1"}},
				{"user_id": "bad id", "info": {"user_id": "bad id"}, "cookies": {"PHPSESSID": "s2"}},
				{"user_id": "222", "info": {"user_id": "222"}, "cookies": {}},
				{"user_id": "333", "info": {"user_id": "444"}, "cookies": {"PHPSESSID": "s3"}},
				{"user_id": "444", "info": {"user_id": "444"}, "cookies": {"PHPSESSID": "s4"}}
			]
		}
	}`)
	parsed, err := ParsePayload(payload)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if parsed.ExportedAt != "2026-01-01T00:00:00.000000Z" {
		t.Fatalf("exported_at = %q", parsed.ExportedAt)
	}
	if parsed.History == nil || len(*parsed.History) != 1 {
		t.Fatalf("history = %+v", parsed.History)
	}
	item := (*parsed.History)[0]
	if item.WorkID != 1 || item.VisitedAt != "2026-01-01T00:00:00.000000Z" {
		t.Fatalf("history[0] = %+v", item)
	}

	if parsed.Accounts == nil {
		t.Fatal("accounts 不应为 nil")
	}
	if parsed.Accounts.Active == nil || *parsed.Accounts.Active != "111" {
		t.Fatalf("active = %v", parsed.Accounts.Active)
	}
	if len(parsed.Accounts.Items) != 2 {
		t.Fatalf("items = %d", len(parsed.Accounts.Items))
	}
	if parsed.Accounts.Items[0].UserID != "111" || parsed.Accounts.Items[1].UserID != "444" {
		t.Fatalf("items = %+v", parsed.Accounts.Items)
	}

	// 未选范围 → 字段为 null
	none, err := ParsePayload([]byte(`{"version":1,"exported_at":"x","history":null,"accounts":null}`))
	if err != nil {
		t.Fatalf("解析空载荷失败: %v", err)
	}
	if none.History != nil || none.Accounts != nil || none.SaucenaoAPIKey != nil {
		t.Fatalf("空载荷应全部为 nil: %+v", none)
	}
}

func TestParseRejectsBadVersionAndJSON(t *testing.T) {
	for _, raw := range [][]byte{
		[]byte(`{"version":2,"exported_at":"x"}`),
		[]byte(`{"version":1,"exported_at":"x","history":"nope"}`),
		[]byte(`not json`),
		[]byte(`[]`),
	} {
		if _, err := ParsePayload(raw); err == nil || err.Code != CodePayloadInvalid {
			t.Fatalf("%q 应返回 sync_payload_invalid，实际 %v", raw, err)
		}
	}
}

func TestBuildAndParseRoundtripSaucenaoKey(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	accounts := creds.NewAccountManagerWith(t.TempDir(), newMemSecrets())
	scopes := []Scope{ScopeSaucenaoKey}

	payload, _, err := BuildPayload(ctx, db, accounts, scopes, "  abc-key-123  ")
	if err != nil {
		t.Fatalf("构造载荷失败: %v", err)
	}
	if payload.SaucenaoAPIKey == nil || *payload.SaucenaoAPIKey != "abc-key-123" {
		t.Fatalf("payload key = %v", payload.SaucenaoAPIKey)
	}
	raw, marshalErr := jsonv2.Marshal(&payload)
	if marshalErr != nil {
		t.Fatalf("序列化失败: %v", marshalErr)
	}
	parsed, err := ParsePayload(raw)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if parsed.SaucenaoAPIKey == nil || *parsed.SaucenaoAPIKey != "abc-key-123" {
		t.Fatalf("parsed key = %v", parsed.SaucenaoAPIKey)
	}

	// 本机未配置（空串）或空白 → 不携带
	for _, key := range []string{"", "   "} {
		payload, _, err := BuildPayload(ctx, db, accounts, scopes, key)
		if err != nil || payload.SaucenaoAPIKey != nil {
			t.Fatalf("key %q 不应携带: %v", key, err)
		}
	}
	// scope 不含 saucenao：本机有 key 也不携带
	payload, _, err = BuildPayload(ctx, db, accounts, []Scope{ScopeHistory}, "abc-key-123")
	if err != nil || payload.SaucenaoAPIKey != nil {
		t.Fatalf("history 范围不应携带 key: %v", err)
	}
}

// 下载侧兼容：v1 追加字段 trim 后非空才保留；空白与旧载荷（无该字段）都解析
// 为 nil，本机设置保持不变。
func TestParseSaucenaoKeyBlankAndLegacyCompat(t *testing.T) {
	withKey := []byte(`{"version":1,"exported_at":"x","history":null,"accounts":null,"saucenao_api_key":"  abc123  "}`)
	parsed, err := ParsePayload(withKey)
	if err != nil || parsed.SaucenaoAPIKey == nil || *parsed.SaucenaoAPIKey != "abc123" {
		t.Fatalf("带 key 解析 = %v, %v", parsed.SaucenaoAPIKey, err)
	}

	blank := []byte(`{"version":1,"exported_at":"x","history":null,"accounts":null,"saucenao_api_key":"   "}`)
	if parsed, err := ParsePayload(blank); err != nil || parsed.SaucenaoAPIKey != nil {
		t.Fatalf("空白 key 应丢弃: %v, %v", parsed.SaucenaoAPIKey, err)
	}

	legacy := []byte(`{"version":1,"exported_at":"x","history":null,"accounts":null}`)
	parsed, err = ParsePayload(legacy)
	if err != nil || parsed.SaucenaoAPIKey != nil || parsed.History != nil || parsed.Accounts != nil {
		t.Fatalf("旧载荷解析 = %+v, %v", parsed, err)
	}
}

func TestBuildPayloadExportsOnlyAccountsWithSession(t *testing.T) {
	ctx := context.Background()
	secrets := newMemSecrets()
	accounts := creds.NewAccountManagerWith(t.TempDir(), secrets)
	if err := accounts.StoreCookies("111", map[string]string{"PHPSESSID": "s1", "x-csrf-token": "c"}); err != nil {
		t.Fatalf("写入 111 登录态失败: %v", err)
	}
	if err := accounts.Upsert(creds.AccountInfo{UserID: "111", Name: "A"}); err != nil {
		t.Fatalf("登记 111 失败: %v", err)
	}
	// 无 PHPSESSID 的账号不应导出（无法恢复登录态）。
	if err := accounts.StoreCookies("222", map[string]string{"x-csrf-token": "c"}); err != nil {
		t.Fatalf("写入 222 登录态失败: %v", err)
	}
	if err := accounts.Upsert(creds.AccountInfo{UserID: "222", Name: "B"}); err != nil {
		t.Fatalf("登记 222 失败: %v", err)
	}
	if err := accounts.SetActive("111"); err != nil {
		t.Fatalf("切换 active 失败: %v", err)
	}

	payload, counts, err := BuildPayload(ctx, openTestDB(t), accounts, []Scope{ScopeAuth}, "")
	if err != nil {
		t.Fatalf("构造账户载荷失败: %v", err)
	}
	if counts.AccountCount != 1 {
		t.Fatalf("账户计数 = %d", counts.AccountCount)
	}
	if payload.History != nil || payload.SaucenaoAPIKey != nil {
		t.Fatalf("未选范围不应携带字段: %+v", payload)
	}
	if payload.Accounts == nil || payload.Accounts.Active == nil || *payload.Accounts.Active != "111" {
		t.Fatalf("accounts = %+v", payload.Accounts)
	}
	if len(payload.Accounts.Items) != 1 {
		t.Fatalf("items = %d", len(payload.Accounts.Items))
	}
	item := payload.Accounts.Items[0]
	if item.UserID != "111" || item.Cookies["PHPSESSID"] != "s1" || item.Info.Name != "A" {
		t.Fatalf("item = %+v", item)
	}
}

// historyItem 构造测试历史行。
func historyItem(workID int64, kind, visitedAt string) HistoryItem {
	return HistoryItem{
		WorkID: workID, Kind: kind, Title: fmt.Sprintf("title-%d", workID), AuthorID: 1,
		AuthorName: "author", PageCount: 1, VisitedAt: visitedAt,
	}
}

// mustListCount 查询第一页并同时返回总数。
func mustListCount(t *testing.T, db *store.DB) ([]store.BrowseHistoryRow, int64) {
	t.Helper()
	rows, total, err := db.ListBrowseHistory(context.Background(), 1, 10, nil)
	if err != nil {
		t.Fatalf("查询浏览历史失败: %v", err)
	}
	return rows, total
}
