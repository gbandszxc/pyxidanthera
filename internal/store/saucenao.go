// saucenao.go 对应 Rust `db.rs` 的 saucenao_search_history 表接口
// （以图识图搜索历史；同 source 覆写刷新，表内只保留最近 Keep 条）。

package store

import (
	"context"
	"fmt"
)

// SaucenaoSearchHistoryEntry 是一次以图识图搜索的插入参数；searched_at 由调用方给 NowISO()。
type SaucenaoSearchHistoryEntry struct {
	SourceType  string
	Source      string
	Label       string
	ResultCount int64
	SearchedAt  string
}

// SaucenaoSearchHistoryRow 是 saucenao_search_history 表整行。
type SaucenaoSearchHistoryRow struct {
	ID          int64  `json:"id"`
	SourceType  string `json:"source_type"`
	Source      string `json:"source"`
	Label       string `json:"label"`
	ResultCount int64  `json:"result_count"`
	SearchedAt  string `json:"searched_at"`
}

// RecordSaucenaoSearchHistory 记录一次搜索（同 source 覆写并按新 searched_at 置顶），
// 随后裁剪到最近 SaucenaoSearchHistoryKeep 条（超出裁剪最旧）。
func (d *DB) RecordSaucenaoSearchHistory(ctx context.Context, entry *SaucenaoSearchHistoryEntry) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if _, err := d.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO saucenao_search_history
		 (source_type, source, label, result_count, searched_at)
		 VALUES (?1, ?2, ?3, ?4, ?5)`,
		entry.SourceType, entry.Source, entry.Label, entry.ResultCount, entry.SearchedAt,
	); err != nil {
		return err
	}
	// 本次刚写入的行 searched_at 最新，必然保留。
	_, err := d.db.ExecContext(ctx,
		`DELETE FROM saucenao_search_history WHERE id NOT IN
		 (SELECT id FROM saucenao_search_history
		  ORDER BY searched_at DESC, id DESC LIMIT ?1)`,
		SaucenaoSearchHistoryKeep)
	return err
}

// ListSaucenaoSearchHistory 返回最新在前的搜索历史；limit 取值 1–Keep。
func (d *DB) ListSaucenaoSearchHistory(ctx context.Context, limit int64) ([]SaucenaoSearchHistoryRow, error) {
	if limit < 1 || limit > SaucenaoSearchHistoryKeep {
		return nil, fmt.Errorf("limit 必须在 1~%d 之间", SaucenaoSearchHistoryKeep)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, err := d.db.QueryContext(ctx,
		`SELECT id, source_type, source, label, result_count, searched_at
		 FROM saucenao_search_history
		 ORDER BY searched_at DESC, id DESC LIMIT ?1`, limit)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(row rowScanner) (SaucenaoSearchHistoryRow, error) {
		var r SaucenaoSearchHistoryRow
		err := row.Scan(&r.ID, &r.SourceType, &r.Source, &r.Label, &r.ResultCount, &r.SearchedAt)
		return r, err
	})
}

// DeleteSaucenaoSearchHistory 删除单条搜索历史并返回删除条数（0 = id 不存在）。
func (d *DB) DeleteSaucenaoSearchHistory(ctx context.Context, id int64) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	res, err := d.db.ExecContext(ctx, "DELETE FROM saucenao_search_history WHERE id = ?1", id)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// ClearSaucenaoSearchHistory 清空搜索历史并返回删除条数。
func (d *DB) ClearSaucenaoSearchHistory(ctx context.Context) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM saucenao_search_history").Scan(&total); err != nil {
		return 0, err
	}
	if _, err := d.db.ExecContext(ctx, "DELETE FROM saucenao_search_history"); err != nil {
		return 0, err
	}
	return int(total), nil
}
