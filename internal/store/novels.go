// novels.go 对应 Rust `db.rs` 的 novels 表接口（下载记录与文件路径）。

package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// NovelRow 是 novels 表整行。
type NovelRow struct {
	NovelID          int64   `json:"novel_id"`
	Title            string  `json:"title"`
	SeriesID         *int64  `json:"series_id"`
	SeriesOrder      *int64  `json:"series_order"`
	AuthorID         int64   `json:"author_id"`
	AuthorName       *string `json:"author_name"`
	PageCount        *int64  `json:"page_count"`
	TextLength       *int64  `json:"text_length"`
	CapturedAt       string  `json:"captured_at"`
	ModificationDate *string `json:"modification_date"`
	TxtPath          *string `json:"txt_path"`
	MdPath           *string `json:"md_path"`
	EpubPath         *string `json:"epub_path"`
	Status           string  `json:"status"`
}

// NovelInsert 是 novels 表插入参数（INSERT OR REPLACE，同 id 覆写）。
type NovelInsert struct {
	NovelID          int64
	Title            string
	SeriesID         *int64
	SeriesOrder      *int64
	AuthorID         int64
	AuthorName       *string
	PageCount        *int64
	TextLength       *int64
	CapturedAt       string
	ModificationDate *string
	TxtPath          *string
	MdPath           *string
	EpubPath         *string
	Status           string
}

// NewNovelInsert 返回与 Rust `NovelInsert::default()` 相同的字段默认值
// （Go 结构体零值没有 status="ok"，调用方应从本函数起步再赋值）。
func NewNovelInsert() *NovelInsert {
	return &NovelInsert{Status: "ok"}
}

// NovelFilter 是 novels 分页过滤条件；SeriesID/AuthorID 为 nil 表示不过滤，
// Keyword 为空串表示不过滤（与 Rust `Option` 过滤空串语义一致）。
type NovelFilter struct {
	SeriesID *int64
	AuthorID *int64
	Keyword  string
	Page     int64
	PageSize int64
}

// NewNovelFilter 返回与 Rust `NovelFilter::default()` 相同的默认值（第 1 页、每页 50）。
func NewNovelFilter() *NovelFilter {
	return &NovelFilter{Page: 1, PageSize: 50}
}

// novelColumns 显式列清单：迁移过的旧库物理列序与新建库不同（ALTER 追加列），
// 因此不能用 SELECT * 后按位置扫描。
const novelColumns = `novel_id, title, series_id, series_order, author_id, author_name,
	page_count, text_length, captured_at, modification_date, txt_path, md_path, epub_path, status`

// InsertNovel 插入小说记录（INSERT OR REPLACE，同 id 覆写）。
func (d *DB) InsertNovel(ctx context.Context, row *NovelInsert) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO novels
		 (novel_id, title, series_id, series_order, author_id, author_name,
		  page_count, text_length, captured_at, modification_date,
		  txt_path, md_path, epub_path, status)
		 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14)`,
		row.NovelID, row.Title, row.SeriesID, row.SeriesOrder, row.AuthorID, row.AuthorName,
		row.PageCount, row.TextLength, row.CapturedAt, row.ModificationDate,
		row.TxtPath, row.MdPath, row.EpubPath, row.Status,
	)
	return err
}

// UpdateNovelPaths 只更新非 nil 的 txt_path / md_path；两者都 nil 时不做任何事。
func (d *DB) UpdateNovelPaths(ctx context.Context, novelID int64, txtPath, mdPath *string) error {
	if txtPath == nil && mdPath == nil {
		return nil
	}
	sets := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if txtPath != nil {
		sets = append(sets, "txt_path = ?")
		args = append(args, *txtPath)
	}
	if mdPath != nil {
		sets = append(sets, "md_path = ?")
		args = append(args, *mdPath)
	}
	args = append(args, novelID)
	sql := "UPDATE novels SET " + strings.Join(sets, ", ") + " WHERE novel_id = ?"

	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.ExecContext(ctx, sql, args...)
	return err
}

// UpdateNovelEpubPath 回写单篇 EPUB 导出路径（系列整包不落 novels 表）。
func (d *DB) UpdateNovelEpubPath(ctx context.Context, novelID int64, epubPath string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.ExecContext(ctx, "UPDATE novels SET epub_path = ? WHERE novel_id = ?", epubPath, novelID)
	return err
}

// IsNovelDownloaded 报告 novel_id 是否已有下载记录。
// 与 Rust 不同的是查询失败会返回 error（Rust 吞掉错误并记日志后返回 false）。
func (d *DB) IsNovelDownloaded(ctx context.Context, novelID int64) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var one int64
	err := d.db.QueryRowContext(ctx, "SELECT 1 FROM novels WHERE novel_id = ?1", novelID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// GetNovel 按 novel_id 取整行；不存在时返回 ErrNotFound。
func (d *DB) GetNovel(ctx context.Context, novelID int64) (*NovelRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	row, err := scanNovel(d.db.QueryRowContext(ctx,
		"SELECT "+novelColumns+" FROM novels WHERE novel_id = ?1", novelID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ListNovels 分页查询（title LIKE，captured_at 倒序）并返回总数。
func (d *DB) ListNovels(ctx context.Context, filter *NovelFilter) ([]NovelRow, int64, error) {
	where, args := novelWhere(filter)

	d.mu.Lock()
	defer d.mu.Unlock()

	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM novels"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := max(filter.Page-1, 0) * filter.PageSize
	queryArgs := append(args, filter.PageSize, offset)
	rows, err := d.db.QueryContext(ctx,
		"SELECT "+novelColumns+" FROM novels"+where+" ORDER BY captured_at DESC LIMIT ? OFFSET ?",
		queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	out, err := collectRows(rows, scanNovel)
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// DeleteNovels 批量删除 novel 记录并返回删除条数；deleteFiles 时先取路径逐个删除
// （删除文件失败只记日志，不影响记录删除）。
func (d *DB) DeleteNovels(ctx context.Context, ids []int64, deleteFiles bool) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	ph := placeholders(len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if deleteFiles {
		paths, err := collectNovelFilePaths(ctx, d.db,
			"SELECT txt_path, md_path, epub_path FROM novels WHERE novel_id IN ("+ph+")", args...)
		if err != nil {
			return 0, err
		}
		for _, p := range paths {
			removeFile(p)
		}
	}

	res, err := d.db.ExecContext(ctx, "DELETE FROM novels WHERE novel_id IN ("+ph+")", args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// DeleteAllNovels 清空 novels 表并返回删除条数；deleteFiles 语义同 DeleteNovels。
func (d *DB) DeleteAllNovels(ctx context.Context, deleteFiles bool) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if deleteFiles {
		paths, err := collectNovelFilePaths(ctx, d.db, "SELECT txt_path, md_path, epub_path FROM novels")
		if err != nil {
			return 0, err
		}
		for _, p := range paths {
			removeFile(p)
		}
	}

	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM novels").Scan(&total); err != nil {
		return 0, err
	}
	if _, err := d.db.ExecContext(ctx, "DELETE FROM novels"); err != nil {
		return 0, err
	}
	return int(total), nil
}

// collectNovelFilePaths 取 novels 行的三个可空路径列中所有非 NULL 值。
func collectNovelFilePaths(ctx context.Context, db *sql.DB, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var txt, md, epub sql.NullString
		if err := rows.Scan(&txt, &md, &epub); err != nil {
			return nil, err
		}
		for _, p := range []sql.NullString{txt, md, epub} {
			if p.Valid {
				out = append(out, p.String)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// scanNovel 按 novelColumns 的顺序映射一行。
func scanNovel(row rowScanner) (NovelRow, error) {
	var r NovelRow
	err := row.Scan(
		&r.NovelID, &r.Title, &r.SeriesID, &r.SeriesOrder, &r.AuthorID, &r.AuthorName,
		&r.PageCount, &r.TextLength, &r.CapturedAt, &r.ModificationDate,
		&r.TxtPath, &r.MdPath, &r.EpubPath, &r.Status,
	)
	return r, err
}

// novelWhere 把过滤条件拼成 WHERE 子句与参数（Rust `novel_where` 语义）。
func novelWhere(filter *NovelFilter) (string, []any) {
	conds := make([]string, 0, 3)
	args := make([]any, 0, 3)
	if filter.SeriesID != nil {
		conds = append(conds, "series_id = ?")
		args = append(args, *filter.SeriesID)
	}
	if filter.AuthorID != nil {
		conds = append(conds, "author_id = ?")
		args = append(args, *filter.AuthorID)
	}
	if filter.Keyword != "" {
		conds = append(conds, "title LIKE ?")
		args = append(args, "%"+filter.Keyword+"%")
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}
