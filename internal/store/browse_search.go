// browse_search.go 对应 Rust `db.rs` 的 browse_search_history 表接口
// （浏览关键词搜索历史；word+kind+order+mode+s_mode+users_iri 六元组全等去重）。

package store

import (
	"context"
	"fmt"
)

// BrowseSearchHistoryEntry 是一次浏览搜索的插入参数；searched_at 由调用方给 NowISO()。
// creator_only 仅 kind=user（用户搜索）有语义；作品搜索恒填 true 且不参与展示。
type BrowseSearchHistoryEntry struct {
	Word        string
	Kind        string
	Order       string
	Mode        string
	SMode       string
	UsersIRI    string
	CreatorOnly bool
	SearchedAt  string
}

// BrowseSearchHistoryRow 是 browse_search_history 表整行。
type BrowseSearchHistoryRow struct {
	ID          int64  `json:"id"`
	Word        string `json:"word"`
	Kind        string `json:"kind"`
	Order       string `json:"order"`
	Mode        string `json:"mode"`
	SMode       string `json:"s_mode"`
	UsersIRI    string `json:"users_iri"`
	CreatorOnly bool   `json:"creator_only"`
	SearchedAt  string `json:"searched_at"`
}

// RecordBrowseSearchHistory 记录一次浏览搜索（六元组全等去重，重复搜索覆写并按新
// searched_at 置顶），随后裁剪到最近 BrowseSearchHistoryKeep 条。
func (d *DB) RecordBrowseSearchHistory(ctx context.Context, entry *BrowseSearchHistoryEntry) error {
	creatorOnly := int64(0)
	if entry.CreatorOnly {
		creatorOnly = 1
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	if _, err := d.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO browse_search_history
		 (word, kind, "order", mode, s_mode, users_iri, creator_only, searched_at)
		 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)`,
		entry.Word, entry.Kind, entry.Order, entry.Mode, entry.SMode, entry.UsersIRI,
		creatorOnly, entry.SearchedAt,
	); err != nil {
		return err
	}
	_, err := d.db.ExecContext(ctx,
		`DELETE FROM browse_search_history WHERE id NOT IN
		 (SELECT id FROM browse_search_history
		  ORDER BY searched_at DESC, id DESC LIMIT ?1)`,
		BrowseSearchHistoryKeep)
	return err
}

// ListBrowseSearchHistory 返回最新在前的浏览搜索历史；limit 取值 1–Keep。
func (d *DB) ListBrowseSearchHistory(ctx context.Context, limit int64) ([]BrowseSearchHistoryRow, error) {
	if limit < 1 || limit > BrowseSearchHistoryKeep {
		return nil, fmt.Errorf("limit 必须在 1~%d 之间", BrowseSearchHistoryKeep)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, err := d.db.QueryContext(ctx,
		`SELECT id, word, kind, "order", mode, s_mode, users_iri, creator_only, searched_at
		 FROM browse_search_history
		 ORDER BY searched_at DESC, id DESC LIMIT ?1`, limit)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(row rowScanner) (BrowseSearchHistoryRow, error) {
		var r BrowseSearchHistoryRow
		var creatorOnly int64
		err := row.Scan(&r.ID, &r.Word, &r.Kind, &r.Order, &r.Mode, &r.SMode, &r.UsersIRI, &creatorOnly, &r.SearchedAt)
		if err != nil {
			return r, err
		}
		r.CreatorOnly = creatorOnly != 0
		return r, nil
	})
}

// DeleteBrowseSearchHistory 删除单条浏览搜索历史并返回删除条数（0 = id 不存在）。
func (d *DB) DeleteBrowseSearchHistory(ctx context.Context, id int64) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	res, err := d.db.ExecContext(ctx, "DELETE FROM browse_search_history WHERE id = ?1", id)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// ClearBrowseSearchHistory 清空浏览搜索历史并返回删除条数。
func (d *DB) ClearBrowseSearchHistory(ctx context.Context) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM browse_search_history").Scan(&total); err != nil {
		return 0, err
	}
	if _, err := d.db.ExecContext(ctx, "DELETE FROM browse_search_history"); err != nil {
		return 0, err
	}
	return int(total), nil
}
