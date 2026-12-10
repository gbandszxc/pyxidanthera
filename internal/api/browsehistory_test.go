package api

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gbandszxc/Pyxidanthera/internal/store"
)

// newAPIBrowseHistory 打开临时 SQLite 数据库并返回绑定服务（不碰用户真实数据）。
func newAPIBrowseHistory(t *testing.T) (*BrowseHistory, *store.DB) {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewBrowseHistory(WithBrowseHistoryDB(db)), db
}

// TestBrowseHistoryRecordListDedupeAndKinds 保护浏览访问历史的去重置顶、
// 分类过滤、分页校验与返回形状（迁移自 Rust browse_history 命令语义）。
func TestBrowseHistoryRecordListDedupeAndKinds(t *testing.T) {
	service, db := newAPIBrowseHistory(t)
	ctx := context.Background()

	// 用固定 visited_at 直接落库，避免墙钟同刻导致排序断言不稳定；Record 绑定
	// 路径另用一条新记录验证。
	for _, entry := range []*store.BrowseHistoryEntry{
		{Kind: "illust", WorkID: 1, Title: "旧标题", AuthorID: 42, AuthorName: "作者", PageCount: 3, VisitedAt: "2026-01-01T00:00:00.000000Z"},
		{Kind: "manga", WorkID: 2, Title: "漫画", AuthorID: 43, AuthorName: "作者", PageCount: 3, VisitedAt: "2026-01-02T00:00:00.000000Z"},
		{Kind: "illust", WorkID: 1, Title: "新标题", AuthorID: 42, AuthorName: "作者", PageCount: 3, VisitedAt: "2026-01-03T00:00:00.000000Z"},
	} {
		if err := db.RecordBrowseHistory(ctx, entry); err != nil {
			t.Fatalf("写入浏览历史: %v", err)
		}
	}
	recordRaw, err := service.Record(ctx, "novel", 3, "小说", 44, "作者", nil, 1, 1)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if string(recordRaw) != `{"status":"success"}` {
		t.Fatalf("Record 回执 = %s", recordRaw)
	}

	raw, err := service.List(ctx, 1, 10, nil)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var object map[string]jsontext.Value
	if unmarshalErr := jsonv2.Unmarshal(raw, &object); unmarshalErr != nil {
		t.Fatalf("List 不是 JSON 对象: %v", unmarshalErr)
	}
	var total int64
	if unmarshalErr := jsonv2.Unmarshal(object["total"], &total); unmarshalErr != nil || total != 3 {
		t.Fatalf("total = %d (%v)，期望 3（同 kind+work_id 应去重）", total, unmarshalErr)
	}
	var page, pageSize int64
	if err := jsonv2.Unmarshal(object["page"], &page); err != nil || page != 1 {
		t.Fatalf("page = %d (%v)", page, err)
	}
	if err := jsonv2.Unmarshal(object["page_size"], &pageSize); err != nil || pageSize != 10 {
		t.Fatalf("page_size = %d (%v)", pageSize, err)
	}
	var items []store.BrowseHistoryRow
	if err := jsonv2.Unmarshal(object["items"], &items); err != nil {
		t.Fatalf("items 行形状错误: %v", err)
	}
	if len(items) != 3 || items[0].WorkID != 3 || items[1].WorkID != 1 || items[1].Title != "新标题" || items[2].WorkID != 2 {
		t.Fatalf("排序 / 覆盖错误: %+v", items)
	}

	kindIllust := "illust"
	raw, err = service.List(ctx, 1, 10, &kindIllust)
	if err != nil {
		t.Fatalf("分类 List: %v", err)
	}
	if err := jsonv2.Unmarshal(raw, &object); err != nil {
		t.Fatalf("List 不是 JSON 对象: %v", err)
	}
	if err := jsonv2.Unmarshal(object["total"], &total); err != nil || total != 1 {
		t.Fatalf("illust total = %d (%v)", total, err)
	}
	if err := jsonv2.Unmarshal(object["items"], &items); err != nil || len(items) != 1 || items[0].Kind != "illust" {
		t.Fatalf("分类过滤错误: %+v (%v)", items, err)
	}

	unknown := "novelx"
	if _, err := service.List(ctx, 1, 10, &unknown); err == nil || !strings.Contains(err.Error(), "未知浏览历史类别") {
		t.Fatalf("未知类别未拒绝: %v", err)
	}
	if _, err := service.List(ctx, 0, 10, nil); err == nil || !strings.Contains(err.Error(), "页码必须大于等于 1") {
		t.Fatalf("非法页码未拒绝: %v", err)
	}
	if _, err := service.List(ctx, 1, 201, nil); err == nil || !strings.Contains(err.Error(), "1–200") {
		t.Fatalf("非法每页条数未拒绝: %v", err)
	}

	clearRaw, err := service.Clear(ctx)
	if err != nil {
		t.Fatalf("Clear: %v", err)
	}
	var deleted int
	var clearObject map[string]jsontext.Value
	if err := jsonv2.Unmarshal(clearRaw, &clearObject); err != nil {
		t.Fatalf("Clear 不是 JSON 对象: %v", err)
	}
	if err := jsonv2.Unmarshal(clearObject["deleted"], &deleted); err != nil || deleted != 3 {
		t.Fatalf("deleted = %d (%v)，期望 3", deleted, err)
	}
	if string(clearObject["status"]) != `"success"` {
		t.Fatalf("status = %s", clearObject["status"])
	}

	raw, err = service.List(ctx, 1, 10, nil)
	if err != nil {
		t.Fatalf("清空后 List: %v", err)
	}
	if !strings.Contains(string(raw), `"items":[]`) {
		t.Fatalf("空列表应编码为 [] 而不是 null: %s", raw)
	}
}

// TestBrowseHistorySearchListDeleteClear 保护搜索历史的默认 limit、排序、
// 单条删除幂等与清空回执（迁移自 Rust browse_search_history 命令）。
func TestBrowseHistorySearchListDeleteClear(t *testing.T) {
	service, db := newAPIBrowseHistory(t)
	ctx := context.Background()

	entries := []*store.BrowseSearchHistoryEntry{
		{Word: "旧", Kind: "illust", Order: "date_d", Mode: "all", SMode: "", UsersIRI: "", CreatorOnly: true, SearchedAt: "2026-01-01T00:00:00.000000Z"},
		{Word: "新", Kind: "illust", Order: "popular_d", Mode: "all", SMode: "s_usr_full", UsersIRI: "5000", CreatorOnly: false, SearchedAt: "2026-02-01T00:00:00.000000Z"},
	}
	for _, entry := range entries {
		if err := db.RecordBrowseSearchHistory(ctx, entry); err != nil {
			t.Fatalf("记录搜索历史: %v", err)
		}
	}

	rows, err := service.SearchList(ctx, nil)
	if err != nil {
		t.Fatalf("SearchList: %v", err)
	}
	if len(rows) != 2 || rows[0].Word != "新" || rows[1].Word != "旧" {
		t.Fatalf("搜索历史排序错误: %+v", rows)
	}
	if rows[0].SMode != "s_usr_full" || rows[0].UsersIRI != "5000" || rows[0].CreatorOnly {
		t.Fatalf("搜索历史字段映射错误: %+v", rows[0])
	}
	limitOne := uint32(1)
	rows, err = service.SearchList(ctx, &limitOne)
	if err != nil {
		t.Fatalf("limit=1 SearchList: %v", err)
	}
	if len(rows) != 1 || rows[0].Word != "新" {
		t.Fatalf("limit 未生效: %+v", rows)
	}
	limitZero := uint32(0)
	if _, err := service.SearchList(ctx, &limitZero); err == nil || !strings.Contains(err.Error(), "limit 必须在 1~200 之间") {
		t.Fatalf("limit=0 未拒绝: %v", err)
	}

	id := rows[0].ID
	deleteRaw, err := service.SearchDelete(ctx, id)
	if err != nil {
		t.Fatalf("SearchDelete: %v", err)
	}
	var object map[string]jsontext.Value
	if err := jsonv2.Unmarshal(deleteRaw, &object); err != nil {
		t.Fatalf("SearchDelete 不是 JSON 对象: %v", err)
	}
	var deleted int
	if err := jsonv2.Unmarshal(object["deleted"], &deleted); err != nil || deleted != 1 {
		t.Fatalf("单条删除 deleted = %d (%v)", deleted, err)
	}
	// 再次删除同一 id 幂等：deleted=0。
	deleteRaw, err = service.SearchDelete(ctx, id)
	if err != nil {
		t.Fatalf("重复 SearchDelete: %v", err)
	}
	if err := jsonv2.Unmarshal(deleteRaw, &object); err != nil {
		t.Fatalf("SearchDelete 不是 JSON 对象: %v", err)
	}
	if err := jsonv2.Unmarshal(object["deleted"], &deleted); err != nil || deleted != 0 {
		t.Fatalf("幂等删除 deleted = %d (%v)", deleted, err)
	}

	clearRaw, err := service.SearchClear(ctx)
	if err != nil {
		t.Fatalf("SearchClear: %v", err)
	}
	if err := jsonv2.Unmarshal(clearRaw, &object); err != nil {
		t.Fatalf("SearchClear 不是 JSON 对象: %v", err)
	}
	if err := jsonv2.Unmarshal(object["deleted"], &deleted); err != nil || deleted != 1 {
		t.Fatalf("清空 deleted = %d (%v)", deleted, err)
	}
	// 空表返回非 nil 空切片。
	rows, err = service.SearchList(ctx, nil)
	if err != nil {
		t.Fatalf("清空后 SearchList: %v", err)
	}
	if rows == nil || len(rows) != 0 {
		t.Fatalf("空搜索历史应返回非 nil 空切片: %#v", rows)
	}
}

// TestBrowseHistoryUnassembled 保护无注入时的「尚未装配」返回。
func TestBrowseHistoryUnassembled(t *testing.T) {
	service := NewBrowseHistory()
	ctx := context.Background()
	if _, err := service.Record(ctx, "illust", 1, "t", 1, "a", nil, 1, 0); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("Record 错误 = %v", err)
	}
	if _, err := service.List(ctx, 1, 10, nil); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("List 错误 = %v", err)
	}
	if _, err := service.Clear(ctx); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("Clear 错误 = %v", err)
	}
	if _, err := service.SearchList(ctx, nil); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("SearchList 错误 = %v", err)
	}
	if _, err := service.SearchDelete(ctx, 1); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("SearchDelete 错误 = %v", err)
	}
	if _, err := service.SearchClear(ctx); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("SearchClear 错误 = %v", err)
	}
}
