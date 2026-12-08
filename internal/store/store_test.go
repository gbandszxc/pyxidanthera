package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ---------- 测试基础设施 ----------

// openTestDB 打开（或创建）测试库并登记清理。
func openTestDB(t *testing.T, path string) *DB {
	t.Helper()
	ctx := context.Background()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Logf("Close: %v", err)
		}
	})
	return db
}

// newTestDB 在临时目录创建全新库。
func newTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	return openTestDB(t, path), path
}

// openRaw 用驱动程序直接打开库（用于造旧库与迁移前快照）。
func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open(%s): %v", path, err)
	}
	if err := conn.Ping(); err != nil {
		conn.Close()
		t.Fatalf("ping %s: %v", path, err)
	}
	return conn
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

// ---------- 表结构与迁移 ----------

var allTables = []string{
	"novels", "tasks", "illustrations", "browse_history",
	"saucenao_search_history", "browse_search_history",
}

type tableInfoRow struct {
	CID     int64
	Name    string
	Type    string
	NotNull int64
	Dflt    sql.NullString
	PK      int64
}

func snapshotTableInfo(t *testing.T, conn *sql.DB, table string) []tableInfoRow {
	t.Helper()
	rows, err := conn.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	defer rows.Close()
	var out []tableInfoRow
	for rows.Next() {
		var r tableInfoRow
		if err := rows.Scan(&r.CID, &r.Name, &r.Type, &r.NotNull, &r.Dflt, &r.PK); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info(%s) rows: %v", table, err)
	}
	return out
}

func snapshotCounts(t *testing.T, conn *sql.DB, tables []string) map[string]int64 {
	t.Helper()
	out := make(map[string]int64, len(tables))
	for _, table := range tables {
		var n int64
		if err := conn.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		out[table] = n
	}
	return out
}

// snapshotMaster 返回 sqlite_master 的 name → sql（内部索引名保留）。
func snapshotMaster(t *testing.T, conn *sql.DB) map[string]string {
	t.Helper()
	rows, err := conn.Query("SELECT name, sql FROM sqlite_master ORDER BY name")
	if err != nil {
		t.Fatalf("sqlite_master: %v", err)
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var name string
		var def sql.NullString
		if err := rows.Scan(&name, &def); err != nil {
			t.Fatalf("scan sqlite_master: %v", err)
		}
		out[name] = def.String
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("sqlite_master rows: %v", err)
	}
	return out
}

func TestFreshSchemaHasAllTablesAndIndexes(t *testing.T) {
	db, _ := newTestDB(t)
	master := snapshotMaster(t, db.db)

	for _, table := range allTables {
		if _, ok := master[table]; !ok {
			t.Errorf("缺少表 %s（sqlite_master: %v）", table, namesOf(master))
		}
	}
	for _, idx := range []string{
		"idx_novels_series", "idx_novels_author", "idx_illustrations_author",
		"idx_browse_history_visited", "idx_saucenao_search_history_searched",
		"idx_browse_search_history_searched",
	} {
		if _, ok := master[idx]; !ok {
			t.Errorf("缺少索引 %s", idx)
		}
	}
	// 新库的 6 张表列结构必须与 Rust SCHEMA_SQL 一致（防止 DDL 漂移）。
	wantNovelCols := []string{
		"novel_id", "title", "series_id", "series_order", "author_id", "author_name",
		"page_count", "text_length", "captured_at", "modification_date",
		"txt_path", "md_path", "epub_path", "status",
	}
	if got := columnNames(snapshotTableInfo(t, db.db, "novels")); !slices.Equal(got, wantNovelCols) {
		t.Errorf("novels 列序 = %v，期望 %v", got, wantNovelCols)
	}
}

func namesOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func columnNames(rows []tableInfoRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}

// legacySchema 是迁移前（旧 Rust/Python 版本）的建表语句：
// novels 无 epub_path；tasks 无 category/pages；illustrations 无 saved_pages；
// browse_search_history 无 creator_only。
var legacySchema = []string{
	`CREATE TABLE novels (
        novel_id INTEGER PRIMARY KEY, title TEXT NOT NULL,
        series_id INTEGER, series_order INTEGER,
        author_id INTEGER NOT NULL, author_name TEXT,
        page_count INTEGER, text_length INTEGER,
        captured_at TEXT NOT NULL, modification_date TEXT,
        txt_path TEXT, md_path TEXT,
        status TEXT NOT NULL DEFAULT 'ok')`,
	`CREATE INDEX idx_novels_series ON novels(series_id)`,
	`CREATE INDEX idx_novels_author ON novels(author_id)`,
	`CREATE TABLE tasks (
        task_id TEXT PRIMARY KEY, source_type TEXT NOT NULL,
        source_id TEXT NOT NULL,
        status TEXT NOT NULL DEFAULT 'pending',
        total INTEGER DEFAULT 0, done INTEGER DEFAULT 0, skipped INTEGER DEFAULT 0,
        failed_ids TEXT DEFAULT '[]', created_at TEXT NOT NULL,
        updated_at TEXT NOT NULL, error TEXT)`,
	`CREATE TABLE illustrations (
        artwork_id INTEGER PRIMARY KEY, title TEXT NOT NULL,
        author_id INTEGER NOT NULL, author_name TEXT,
        illust_type INTEGER DEFAULT 0, page_count INTEGER DEFAULT 1,
        saved_paths TEXT DEFAULT '[]', captured_at TEXT NOT NULL,
        status TEXT NOT NULL DEFAULT 'ok')`,
	`CREATE INDEX idx_illustrations_author ON illustrations(author_id)`,
	`CREATE TABLE browse_history (
        work_id INTEGER NOT NULL, kind TEXT NOT NULL,
        title TEXT NOT NULL DEFAULT '', author_id INTEGER NOT NULL DEFAULT 0,
        author_name TEXT NOT NULL DEFAULT '', cover TEXT NOT NULL DEFAULT '',
        page_count INTEGER NOT NULL DEFAULT 0, x_restrict INTEGER NOT NULL DEFAULT 0,
        visited_at TEXT NOT NULL, PRIMARY KEY (kind, work_id))`,
	`CREATE INDEX idx_browse_history_visited ON browse_history(visited_at DESC)`,
	`CREATE TABLE saucenao_search_history (
        id INTEGER PRIMARY KEY, source_type TEXT NOT NULL,
        source TEXT NOT NULL UNIQUE, label TEXT NOT NULL DEFAULT '',
        result_count INTEGER NOT NULL DEFAULT 0, searched_at TEXT NOT NULL)`,
	`CREATE INDEX idx_saucenao_search_history_searched
        ON saucenao_search_history(searched_at DESC)`,
	`CREATE TABLE browse_search_history (
        id INTEGER PRIMARY KEY, word TEXT NOT NULL, kind TEXT NOT NULL,
        "order" TEXT NOT NULL DEFAULT '', mode TEXT NOT NULL DEFAULT '',
        s_mode TEXT NOT NULL DEFAULT '', users_iri TEXT NOT NULL DEFAULT '',
        searched_at TEXT NOT NULL,
        UNIQUE(word, kind, "order", mode, s_mode, users_iri))`,
	`CREATE INDEX idx_browse_search_history_searched
        ON browse_search_history(searched_at DESC)`,
}

var legacyData = []string{
	`INSERT INTO novels (novel_id, title, author_id, captured_at, txt_path)
        VALUES (1, '旧库小说', 2, '2026-01-01T00:00:00+00:00', '/tmp/old.txt')`,
	`INSERT INTO tasks (task_id, source_type, source_id, status, created_at, updated_at)
        VALUES ('t1', 'single', '1', 'done', '2026-01-01T00:00:00+00:00', '2026-01-01T00:00:00+00:00')`,
	`INSERT INTO illustrations (artwork_id, title, author_id, illust_type, saved_paths, captured_at)
        VALUES (9, 'legacy', 1, 0, '["/a/p0.png","/a/p1.png"]', '2026-01-01T00:00:00+00:00')`,
	`INSERT INTO browse_history (work_id, kind, title, visited_at)
        VALUES (7, 'illust', '浏览旧记录', '2026-01-01T00:00:00+00:00')`,
	`INSERT INTO saucenao_search_history (source_type, source, label, result_count, searched_at)
        VALUES ('url', 'https://example.com/a.jpg', 'a.jpg', 3, '2026-01-01T00:00:00+00:00')`,
	`INSERT INTO browse_search_history (word, kind, "order", mode, s_mode, users_iri, searched_at)
        VALUES ('旧词', 'illust', '', '', '', '', '2026-01-01T00:00:00+00:00')`,
}

func createLegacyDB(t *testing.T, path string) {
	t.Helper()
	conn := openRaw(t, path)
	for _, stmt := range legacySchema {
		if _, err := conn.Exec(stmt); err != nil {
			conn.Close()
			t.Fatalf("执行旧库 DDL 失败: %v\n%s", err, stmt)
		}
	}
	for _, stmt := range legacyData {
		if _, err := conn.Exec(stmt); err != nil {
			conn.Close()
			t.Fatalf("写入旧库数据失败: %v\n%s", err, stmt)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("关闭旧库: %v", err)
	}
}

// TestLegacyDatabaseMigrationPreservesData 按迁移前的建表语句构造旧 schema 库，
// 证明 Open 的幂等 ALTER 不改变已有列/索引、不丢数据，并补齐缺失列。
func TestLegacyDatabaseMigrationPreservesData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	createLegacyDB(t, path)

	conn := openRaw(t, path)
	beforeInfo := make(map[string][]tableInfoRow, len(allTables))
	for _, table := range allTables {
		beforeInfo[table] = snapshotTableInfo(t, conn, table)
	}
	beforeCounts := snapshotCounts(t, conn, allTables)
	beforeMaster := snapshotMaster(t, conn)
	conn.Close()

	t.Logf("迁移前 sqlite_master:")
	for _, name := range sortedKeys(beforeMaster) {
		t.Logf("  %s | %s", name, strings.ReplaceAll(beforeMaster[name], "\n", " "))
	}
	t.Logf("迁移前各表行数: %v", beforeCounts)

	db := openTestDB(t, path)
	afterCounts := snapshotCounts(t, db.db, allTables)
	afterMaster := snapshotMaster(t, db.db)
	t.Logf("迁移后 sqlite_master:")
	for _, name := range sortedKeys(afterMaster) {
		t.Logf("  %s | %s", name, strings.ReplaceAll(afterMaster[name], "\n", " "))
	}
	t.Logf("迁移后各表行数: %v", afterCounts)

	for _, table := range allTables {
		if beforeCounts[table] != afterCounts[table] {
			t.Errorf("%s 行数变化: %d -> %d（数据丢失）", table, beforeCounts[table], afterCounts[table])
		}
	}

	// 已有列（含顺序、类型、约束、默认值）必须原样保留；新列只能追加在末尾。
	// 只有这 4 张表应有迁移追加列（browse_history / saucenao_search_history 不应变化）。
	migrationTargets := map[string]bool{
		"tasks": true, "illustrations": true, "novels": true, "browse_search_history": true,
	}
	for _, table := range allTables {
		after := snapshotTableInfo(t, db.db, table)
		before := beforeInfo[table]
		if len(after) == len(before) {
			if migrationTargets[table] {
				t.Errorf("%s 未追加迁移列", table)
			}
			continue
		}
		if !migrationTargets[table] {
			t.Errorf("%s 不应追加迁移列: %+v", table, after[len(before):])
			continue
		}
		if !slices.Equal(before, after[:len(before)]) {
			t.Errorf("%s 已有列结构被改变\nbefore: %+v\nafter:  %+v", table, before, after[:len(before)])
		}
	}

	// 追加列的名称/类型/NOT NULL/默认值必须与 Rust 迁移语句一致。
	wantAdded := map[string][]tableInfoRow{
		"tasks": {
			{Name: "category", Type: "TEXT", NotNull: 1, Dflt: sql.NullString{String: "'novel'", Valid: true}},
			{Name: "pages", Type: "TEXT", NotNull: 1, Dflt: sql.NullString{String: "'[]'", Valid: true}},
		},
		"illustrations": {
			{Name: "saved_pages", Type: "TEXT", NotNull: 1, Dflt: sql.NullString{String: "'[]'", Valid: true}},
		},
		"novels": {
			{Name: "epub_path", Type: "TEXT"},
		},
		"browse_search_history": {
			{Name: "creator_only", Type: "INTEGER", NotNull: 1, Dflt: sql.NullString{String: "1", Valid: true}},
		},
	}
	for table, wants := range wantAdded {
		after := snapshotTableInfo(t, db.db, table)
		added := after[len(beforeInfo[table]):]
		if len(added) != len(wants) {
			t.Errorf("%s 追加列数 = %d，期望 %d: %+v", table, len(added), len(wants), added)
			continue
		}
		for i, want := range wants {
			got := added[i]
			if got.Name != want.Name || got.Type != want.Type || got.NotNull != want.NotNull ||
				got.Dflt.String != want.Dflt.String || got.Dflt.Valid != want.Dflt.Valid {
				t.Errorf("%s 追加列 %d = %+v，期望 %+v", table, i, got, want)
			}
		}
	}

	// 索引定义不应被迁移改写。
	for name, def := range beforeMaster {
		if isTableName(name) {
			continue
		}
		if afterMaster[name] != def {
			t.Errorf("索引/对象 %s 定义被改写\nbefore: %s\nafter:  %s", name, def, afterMaster[name])
		}
	}

	// 旧行在新列上取默认值，读取出口按 saved_paths 推断页码。
	if row, err := db.GetNovel(context.Background(), 1); err != nil {
		t.Errorf("读取旧小说行: %v", err)
	} else if row.EpubPath != nil || *row.TxtPath != "/tmp/old.txt" {
		t.Errorf("旧小说行迁移后 epub_path=%v txt_path=%v", row.EpubPath, row.TxtPath)
	}
	if row, err := db.GetIllustration(context.Background(), 9); err != nil {
		t.Errorf("读取旧插画行: %v", err)
	} else if row.SavedPages != "[0,1]" {
		t.Errorf("旧插画 saved_pages = %q，期望由 saved_paths 推断为 [0,1]", row.SavedPages)
	}
	if task, err := db.GetTask(context.Background(), "t1"); err != nil {
		t.Errorf("读取旧任务行: %v", err)
	} else if task.Category != "novel" || task.Pages != "[]" {
		t.Errorf("旧任务新列默认值 category=%q pages=%q", task.Category, task.Pages)
	}
	if rows, err := db.ListBrowseSearchHistory(context.Background(), BrowseSearchHistoryKeep); err != nil {
		t.Errorf("读取旧浏览搜索历史: %v", err)
	} else if len(rows) != 1 || !rows[0].CreatorOnly {
		t.Errorf("旧浏览搜索历史 = %+v，期望 creator_only 默认 true", rows)
	}
}

func isTableName(name string) bool {
	return slices.Contains(allTables, name)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestSchemaIsIdempotentAcrossReopen(t *testing.T) {
	db, path := newTestDB(t)
	db2 := openTestDB(t, path) // 同一文件二次打开：schema + 迁移不炸

	row := NewNovelInsert()
	row.NovelID = 1
	row.Title = "t"
	row.CapturedAt = "2026-01-01T00:00:00+00:00"
	if err := db.InsertNovel(context.Background(), row); err != nil {
		t.Fatalf("InsertNovel: %v", err)
	}
	if _, err := db2.GetNovel(context.Background(), 1); err != nil {
		t.Fatalf("二次打开的连接读不到写入行: %v", err)
	}
}

func TestNotFoundSentinels(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	if _, err := db.GetNovel(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetNovel 缺失行错误 = %v，期望 ErrNotFound", err)
	}
	if _, err := db.GetIllustration(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetIllustration 缺失行错误 = %v，期望 ErrNotFound", err)
	}
	if _, err := db.GetTask(ctx, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTask 缺失行错误 = %v，期望 ErrNotFound", err)
	}
	if _, err := db.BrowseHistoryTitle(ctx, "illust", 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("BrowseHistoryTitle 缺失行错误 = %v，期望 ErrNotFound", err)
	}
}

func TestNowISOFormat(t *testing.T) {
	// 格式必须与 Rust 版一致：微秒精度、UTC 用 Z 后缀，字典序即时间序。
	pattern := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z$`)
	for _, ts := range []string{NowISO(), NowISO()} {
		if !pattern.MatchString(ts) {
			t.Errorf("NowISO() = %q，不符合 RFC3339 微秒 UTC（Z）格式", ts)
		}
	}
}

func TestHistoryOffsetValidation(t *testing.T) {
	for _, tc := range []struct{ page, size int64 }{
		{0, 20}, {-1, 20}, {math.MinInt64, 20}, {1, -1}, {1, 0}, {1, 201},
		{1, math.MaxInt64}, {math.MaxInt64, 200},
	} {
		if _, err := historyOffset(tc.page, tc.size); err == nil {
			t.Errorf("historyOffset(%d,%d) 未拒绝非法分页", tc.page, tc.size)
		}
	}
	if off, err := historyOffset(1, 200); err != nil || off != 0 {
		t.Errorf("historyOffset(1,200) = (%d,%v)", off, err)
	}
	if off, err := historyOffset(math.MaxInt64, 1); err != nil || off != math.MaxInt64-1 {
		t.Errorf("historyOffset(MaxInt64,1) = (%d,%v)", off, err)
	}
}
