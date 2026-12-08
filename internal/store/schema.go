// schema.go 是 Rust `db.rs` 中 `SCHEMA_SQL` 与 `init_schema` 的逐字迁移。
//
// 兼容性约定：CREATE 语句文本、列顺序、默认值、索引与 Rust 版完全一致；
// 迁移只做「列不存在才 ALTER」的幂等追加，不建版本表、不写 user_version，
// 因此用户既有的 data/app.db（由 Rust 或旧 Python 写入）可被直接打开使用。

package store

import (
	"context"
	"database/sql"
	"fmt"
)

// 以下每条语句都是 SCHEMA_SQL 中一个完整的单语句（database/sql 一次只执行一条）。
const (
	createNovelsSQL = `CREATE TABLE IF NOT EXISTS novels (
    novel_id          INTEGER PRIMARY KEY,
    title             TEXT NOT NULL,
    series_id         INTEGER,
    series_order      INTEGER,
    author_id         INTEGER NOT NULL,
    author_name       TEXT,
    page_count        INTEGER,
    text_length       INTEGER,
    captured_at       TEXT NOT NULL,
    modification_date TEXT,
    txt_path          TEXT,
    md_path           TEXT,
    epub_path         TEXT,
    status            TEXT NOT NULL DEFAULT 'ok'
)`

	createIdxNovelsSeriesSQL = `CREATE INDEX IF NOT EXISTS idx_novels_series ON novels(series_id)`
	createIdxNovelsAuthorSQL = `CREATE INDEX IF NOT EXISTS idx_novels_author ON novels(author_id)`

	createTasksSQL = `CREATE TABLE IF NOT EXISTS tasks (
    task_id     TEXT PRIMARY KEY,
    source_type TEXT NOT NULL,
    source_id   TEXT NOT NULL,
    category    TEXT NOT NULL DEFAULT 'novel',
    status      TEXT NOT NULL DEFAULT 'pending',
    total       INTEGER DEFAULT 0,
    done        INTEGER DEFAULT 0,
    skipped     INTEGER DEFAULT 0,
    failed_ids  TEXT DEFAULT '[]',
    pages       TEXT NOT NULL DEFAULT '[]',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    error       TEXT
)`

	createIllustrationsSQL = `CREATE TABLE IF NOT EXISTS illustrations (
    artwork_id  INTEGER PRIMARY KEY,
    title       TEXT NOT NULL,
    author_id   INTEGER NOT NULL,
    author_name TEXT,
    illust_type INTEGER DEFAULT 0,
    page_count  INTEGER DEFAULT 1,
    saved_paths TEXT DEFAULT '[]',
    saved_pages TEXT NOT NULL DEFAULT '[]',
    captured_at TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'ok'
)`

	createIdxIllustrationsAuthorSQL = `CREATE INDEX IF NOT EXISTS idx_illustrations_author ON illustrations(author_id)`

	createBrowseHistorySQL = `CREATE TABLE IF NOT EXISTS browse_history (
    work_id     INTEGER NOT NULL,
    kind        TEXT    NOT NULL,
    title       TEXT    NOT NULL DEFAULT '',
    author_id   INTEGER NOT NULL DEFAULT 0,
    author_name TEXT    NOT NULL DEFAULT '',
    cover       TEXT    NOT NULL DEFAULT '',
    page_count  INTEGER NOT NULL DEFAULT 0,
    x_restrict  INTEGER NOT NULL DEFAULT 0,
    visited_at  TEXT    NOT NULL,
    PRIMARY KEY (kind, work_id)
)`

	createIdxBrowseHistoryVisitedSQL = `CREATE INDEX IF NOT EXISTS idx_browse_history_visited ON browse_history(visited_at DESC)`

	createSaucenaoSearchHistorySQL = `CREATE TABLE IF NOT EXISTS saucenao_search_history (
    id           INTEGER PRIMARY KEY,
    source_type  TEXT NOT NULL,             -- 'file' | 'url'
    source       TEXT NOT NULL UNIQUE,      -- 本地绝对路径或公网图片 URL（去重键）
    label        TEXT NOT NULL DEFAULT '',  -- 文件名或 URL（列表展示文本）
    result_count INTEGER NOT NULL DEFAULT 0,
    searched_at  TEXT NOT NULL              -- RFC3339 UTC
)`

	createIdxSaucenaoSearchHistorySearchedSQL = `CREATE INDEX IF NOT EXISTS idx_saucenao_search_history_searched
    ON saucenao_search_history(searched_at DESC)`

	createBrowseSearchHistorySQL = `CREATE TABLE IF NOT EXISTS browse_search_history (
    id           INTEGER PRIMARY KEY,
    word         TEXT NOT NULL,             -- 搜索词（trim 后入库）
    kind         TEXT NOT NULL,             -- 'illust' | 'manga' | 'novel' | 'user'
    "order"      TEXT NOT NULL DEFAULT '',  -- 排序（SQL 关键字列名加引号）
    mode         TEXT NOT NULL DEFAULT '',  -- 过滤模式
    s_mode       TEXT NOT NULL DEFAULT '',  -- 搜索方式
    users_iri    TEXT NOT NULL DEFAULT '',  -- 收藏数档位过滤（空 = 未用）
    creator_only INTEGER NOT NULL DEFAULT 1, -- 仅创作者账号（kind=user 有效，工作搜索恒默认 1 不读）
    searched_at  TEXT NOT NULL,             -- RFC3339 UTC，最新在前
    UNIQUE(word, kind, "order", mode, s_mode, users_iri)
)`

	createIdxBrowseSearchHistorySearchedSQL = `CREATE INDEX IF NOT EXISTS idx_browse_search_history_searched
    ON browse_search_history(searched_at DESC)`
)

// schemaStatements 按 Rust SCHEMA_SQL 的原始顺序执行（建表 → 建索引）。
var schemaStatements = []string{
	createNovelsSQL,
	createIdxNovelsSeriesSQL,
	createIdxNovelsAuthorSQL,
	createTasksSQL,
	createIllustrationsSQL,
	createIdxIllustrationsAuthorSQL,
	createBrowseHistorySQL,
	createIdxBrowseHistoryVisitedSQL,
	createSaucenaoSearchHistorySQL,
	createIdxSaucenaoSearchHistorySearchedSQL,
	createBrowseSearchHistorySQL,
	createIdxBrowseSearchHistorySearchedSQL,
}

// columnMigration 是一次「列不存在才追加」的轻量迁移。
type columnMigration struct {
	table  string
	column string
	alter  string
}

// columnMigrations 的顺序与 Rust `init_schema` 一致；顺序本身不影响结果，
// 但保留原顺序便于与源码逐行对照。
var columnMigrations = []columnMigration{
	{"tasks", "category", "ALTER TABLE tasks ADD COLUMN category TEXT NOT NULL DEFAULT 'novel'"},
	{"tasks", "pages", "ALTER TABLE tasks ADD COLUMN pages TEXT NOT NULL DEFAULT '[]'"},
	{"illustrations", "saved_pages", "ALTER TABLE illustrations ADD COLUMN saved_pages TEXT NOT NULL DEFAULT '[]'"},
	{"novels", "epub_path", "ALTER TABLE novels ADD COLUMN epub_path TEXT"},
	{"browse_search_history", "creator_only", "ALTER TABLE browse_search_history ADD COLUMN creator_only INTEGER NOT NULL DEFAULT 1"},
}

// initSchema 建表并执行轻量迁移；每次 Open 都会调用，必须幂等。
func (d *DB) initSchema(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, stmt := range schemaStatements {
		if _, err := d.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("初始化数据库表结构: %w", err)
		}
	}
	for _, m := range columnMigrations {
		exists, err := hasColumn(ctx, d.db, m.table, m.column)
		if err != nil {
			return fmt.Errorf("检查 %s.%s 列是否存在: %w", m.table, m.column, err)
		}
		if exists {
			continue
		}
		if _, err := d.db.ExecContext(ctx, m.alter); err != nil {
			return fmt.Errorf("迁移 %s.%s 列: %w", m.table, m.column, err)
		}
	}
	return nil
}

// hasColumn 通过 PRAGMA table_info 判断表是否已有某列（Rust 同名函数）。
// table 仅来自本包内部常量，不做外部输入校验。
func hasColumn(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return false, err
	}
	defer rows.Close()

	var found bool
	for rows.Next() {
		var (
			cid     int64
			name    string
			typ     string
			notNull int64
			dflt    sql.NullString
			pk      int64
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return found, nil
}
