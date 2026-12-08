// browse_history.go 对应 Rust `db.rs` 的 browse_history 表接口
// （自有浏览 UI 的访问历史，同步上传/下载也走这里）。

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// BrowseHistoryEntry 是一次浏览访问的插入参数；visited_at 由调用方给 NowISO()。
// Cover 为 nil 时按 Rust `unwrap_or("")` 落库为空串。
type BrowseHistoryEntry struct {
	Kind       string
	WorkID     int64
	Title      string
	AuthorID   int64
	AuthorName string
	Cover      *string
	PageCount  int64
	XRestrict  int64
	VisitedAt  string
}

// BrowseHistoryRow 是 browse_history 表整行。
type BrowseHistoryRow struct {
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

// browseHistoryColumns 显式列清单，避免旧库物理列序差异影响扫描。
const browseHistoryColumns = `work_id, kind, title, author_id, author_name, cover,
	page_count, x_restrict, visited_at`

// importBrowseHistorySQL 同步导入的 upsert：仅当导入行 visited_at 严格晚于本地行才覆盖。
const importBrowseHistorySQL = `INSERT INTO browse_history
 (work_id, kind, title, author_id, author_name, cover, page_count, x_restrict, visited_at)
 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)
 ON CONFLICT(kind, work_id) DO UPDATE SET
     title = excluded.title,
     author_id = excluded.author_id,
     author_name = excluded.author_name,
     cover = excluded.cover,
     page_count = excluded.page_count,
     x_restrict = excluded.x_restrict,
     visited_at = excluded.visited_at
 WHERE excluded.visited_at > browse_history.visited_at`

// RecordBrowseHistory 记录一次浏览访问（同 kind+work_id 覆写并按新 visited_at 置顶）。
func (d *DB) RecordBrowseHistory(ctx context.Context, entry *BrowseHistoryEntry) error {
	cover := ""
	if entry.Cover != nil {
		cover = *entry.Cover
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO browse_history
		 (work_id, kind, title, author_id, author_name, cover, page_count, x_restrict, visited_at)
		 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)`,
		entry.WorkID, entry.Kind, entry.Title, entry.AuthorID, entry.AuthorName,
		cover, entry.PageCount, entry.XRestrict, entry.VisitedAt,
	)
	return err
}

// ListBrowseHistory 分页查询浏览历史（最近访问在前；同刻按 work_id 倒序）。
// kind 为 nil 查全部；"illust" / "manga" / "novel" 按类别过滤；其它值返回中文错误。
func (d *DB) ListBrowseHistory(ctx context.Context, page, pageSize int64, kind *string) ([]BrowseHistoryRow, int64, error) {
	if kind != nil && *kind != "illust" && *kind != "manga" && *kind != "novel" {
		return nil, 0, fmt.Errorf("未知浏览历史类别: %s", *kind)
	}
	offset, err := historyOffset(page, pageSize)
	if err != nil {
		return nil, 0, err
	}

	where := ""
	args := make([]any, 0, 1)
	if kind != nil {
		where = " WHERE kind = ?"
		args = append(args, *kind)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM browse_history"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(args, pageSize, offset)
	rows, err := d.db.QueryContext(ctx,
		"SELECT "+browseHistoryColumns+" FROM browse_history"+where+
			" ORDER BY visited_at DESC, work_id DESC LIMIT ? OFFSET ?",
		queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	out, err := collectRows(rows, scanBrowseHistory)
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// BrowseHistoryTitle 取单条浏览历史的标题（译文导出离线命名兜底用）；
// 无记录返回 ErrNotFound。
func (d *DB) BrowseHistoryTitle(ctx context.Context, kind string, workID int64) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var title string
	err := d.db.QueryRowContext(ctx,
		"SELECT title FROM browse_history WHERE kind = ?1 AND work_id = ?2", kind, workID).Scan(&title)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return title, nil
}

// ExportBrowseHistory 导出全部浏览历史（同步上传用；不分页，访问时间倒序）。
func (d *DB) ExportBrowseHistory(ctx context.Context) ([]BrowseHistoryRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, err := d.db.QueryContext(ctx,
		"SELECT "+browseHistoryColumns+" FROM browse_history ORDER BY visited_at DESC, work_id DESC")
	if err != nil {
		return nil, err
	}
	return collectRows(rows, scanBrowseHistory)
}

// ImportBrowseHistory 批量 upsert（ON CONFLICT(kind, work_id)）：
// 仅当导入行 visited_at 严格晚于本地行才覆盖，返回实际插入 + 更新的行数。
// 每 500 行一个事务（Rust 的 CHUNK_ROWS），避免长时间持有数据库锁。
func (d *DB) ImportBrowseHistory(ctx context.Context, rows []BrowseHistoryRow) (int, error) {
	const chunkRows = 500
	written := 0
	for start := 0; start < len(rows); start += chunkRows {
		end := min(start+chunkRows, len(rows))
		n, err := d.importBrowseHistoryChunk(ctx, rows[start:end])
		if err != nil {
			return written, err
		}
		written += n
	}
	return written, nil
}

// importBrowseHistoryChunk 在单个事务内 upsert一批行，返回写入行数。
func (d *DB) importBrowseHistoryChunk(ctx context.Context, rows []BrowseHistoryRow) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, importBrowseHistorySQL)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	written := 0
	for _, row := range rows {
		res, err := stmt.ExecContext(ctx,
			row.WorkID, row.Kind, row.Title, row.AuthorID, row.AuthorName,
			row.Cover, row.PageCount, row.XRestrict, row.VisitedAt,
		)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		written += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return written, nil
}

// ClearBrowseHistory 清空浏览历史并返回删除条数。
func (d *DB) ClearBrowseHistory(ctx context.Context) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM browse_history").Scan(&total); err != nil {
		return 0, err
	}
	if _, err := d.db.ExecContext(ctx, "DELETE FROM browse_history"); err != nil {
		return 0, err
	}
	return int(total), nil
}

// scanBrowseHistory 按 browseHistoryColumns 顺序映射一行。
func scanBrowseHistory(row rowScanner) (BrowseHistoryRow, error) {
	var r BrowseHistoryRow
	err := row.Scan(
		&r.WorkID, &r.Kind, &r.Title, &r.AuthorID, &r.AuthorName, &r.Cover,
		&r.PageCount, &r.XRestrict, &r.VisitedAt,
	)
	return r, err
}
