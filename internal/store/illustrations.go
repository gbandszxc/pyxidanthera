// illustrations.go 对应 Rust `db.rs` 的 illustrations 表接口。

package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// IllustrationRow 是 illustrations 表整行；saved_paths / saved_pages 是原始 JSON 文本。
type IllustrationRow struct {
	ArtworkID  int64   `json:"artwork_id"`
	Title      string  `json:"title"`
	AuthorID   int64   `json:"author_id"`
	AuthorName *string `json:"author_name"`
	IllustType int64   `json:"illust_type"`
	PageCount  int64   `json:"page_count"`
	SavedPaths string  `json:"saved_paths"`
	// SavedPages 是已保存页码（0 起升序），与 saved_paths 同序一一对应；
	// 旧行该列缺失/非法时按 saved_paths 推断（只影响读取，不写回）。
	SavedPages string `json:"saved_pages"`
	CapturedAt string `json:"captured_at"`
	Status     string `json:"status"`
}

// IllustrationInsert 是 illustrations 表插入参数（INSERT OR REPLACE）。
// saved_paths / saved_pages 是 JSON 数组文本，二者同序一一对应。
type IllustrationInsert struct {
	ArtworkID  int64
	Title      string
	AuthorID   int64
	AuthorName *string
	IllustType int64
	PageCount  int64
	SavedPaths string
	SavedPages string
	CapturedAt string
	Status     string
}

// NewIllustrationInsert 返回与 Rust `IllustrationInsert::default()` 相同的默认值。
func NewIllustrationInsert() *IllustrationInsert {
	return &IllustrationInsert{PageCount: 1, SavedPaths: "[]", SavedPages: "[]", Status: "ok"}
}

// IllustrationFilter 是 illustrations 分页过滤条件（无 series_id）。
type IllustrationFilter struct {
	AuthorID *int64
	Keyword  string
	Page     int64
	PageSize int64
}

// NewIllustrationFilter 返回与 Rust `IllustrationFilter::default()` 相同的默认值。
func NewIllustrationFilter() *IllustrationFilter {
	return &IllustrationFilter{Page: 1, PageSize: 50}
}

// illustrationColumns 显式列清单，避免旧库 ALTER 追加列后 SELECT * 的列序错位。
const illustrationColumns = `artwork_id, title, author_id, author_name, illust_type, page_count,
	saved_paths, saved_pages, captured_at, status`

// InsertIllustration 插入插画记录（INSERT OR REPLACE，同 id 覆写）。
func (d *DB) InsertIllustration(ctx context.Context, row *IllustrationInsert) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO illustrations
		 (artwork_id, title, author_id, author_name, illust_type, page_count,
		  saved_paths, saved_pages, captured_at, status)
		 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10)`,
		row.ArtworkID, row.Title, row.AuthorID, row.AuthorName, row.IllustType, row.PageCount,
		row.SavedPaths, row.SavedPages, row.CapturedAt, row.Status,
	)
	return err
}

// IsIllustDownloaded 报告 artwork_id 是否已有下载记录（查询失败返回 error，见 IsNovelDownloaded）。
func (d *DB) IsIllustDownloaded(ctx context.Context, artworkID int64) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var one int64
	err := d.db.QueryRowContext(ctx, "SELECT 1 FROM illustrations WHERE artwork_id = ?1", artworkID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// GetIllustration 按 artwork_id 取整行；不存在时返回 ErrNotFound。
func (d *DB) GetIllustration(ctx context.Context, artworkID int64) (*IllustrationRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	row, err := scanIllustration(d.db.QueryRowContext(ctx,
		"SELECT "+illustrationColumns+" FROM illustrations WHERE artwork_id = ?1", artworkID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ListIllustrations 分页查询（captured_at 倒序）并返回总数。
func (d *DB) ListIllustrations(ctx context.Context, filter *IllustrationFilter) ([]IllustrationRow, int64, error) {
	where, args := illustrationWhere(filter)

	d.mu.Lock()
	defer d.mu.Unlock()

	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM illustrations"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := max(filter.Page-1, 0) * filter.PageSize
	queryArgs := append(args, filter.PageSize, offset)
	rows, err := d.db.QueryContext(ctx,
		"SELECT "+illustrationColumns+" FROM illustrations"+where+" ORDER BY captured_at DESC LIMIT ? OFFSET ?",
		queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	out, err := collectRows(rows, scanIllustration)
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// DeleteIllustrations 批量删除插画记录并返回删除条数；deleteFiles 时删除
// saved_paths 数组内的全部文件（失败只记日志）。
func (d *DB) DeleteIllustrations(ctx context.Context, ids []int64, deleteFiles bool) (int, error) {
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
		rows, err := d.db.QueryContext(ctx,
			"SELECT saved_paths FROM illustrations WHERE artwork_id IN ("+ph+")", args...)
		if err != nil {
			return 0, err
		}
		var raw []string
		for rows.Next() {
			var savedPaths sql.NullString
			if err := rows.Scan(&savedPaths); err != nil {
				rows.Close()
				return 0, err
			}
			if savedPaths.Valid {
				raw = append(raw, savedPaths.String)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return 0, err
		}
		removeIllustrationFiles(raw)
	}

	res, err := d.db.ExecContext(ctx, "DELETE FROM illustrations WHERE artwork_id IN ("+ph+")", args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// DeleteAllIllustrations 清空 illustrations 表并返回删除条数；deleteFiles 语义同上。
func (d *DB) DeleteAllIllustrations(ctx context.Context, deleteFiles bool) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if deleteFiles {
		rows, err := d.db.QueryContext(ctx, "SELECT saved_paths FROM illustrations")
		if err != nil {
			return 0, err
		}
		var raw []string
		for rows.Next() {
			var savedPaths sql.NullString
			if err := rows.Scan(&savedPaths); err != nil {
				rows.Close()
				return 0, err
			}
			if savedPaths.Valid {
				raw = append(raw, savedPaths.String)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return 0, err
		}
		removeIllustrationFiles(raw)
	}

	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM illustrations").Scan(&total); err != nil {
		return 0, err
	}
	if _, err := d.db.ExecContext(ctx, "DELETE FROM illustrations"); err != nil {
		return 0, err
	}
	return int(total), nil
}

// removeIllustrationFiles 解析 saved_paths JSON 数组并逐个删除；非法 JSON 跳过。
func removeIllustrationFiles(rawPaths []string) {
	for _, raw := range rawPaths {
		var paths []string
		if err := json.Unmarshal([]byte(raw), &paths); err != nil {
			continue
		}
		for _, p := range paths {
			removeFile(p)
		}
	}
}

// scanIllustration 按 illustrationColumns 顺序映射一行，并在读取出口归一 saved_pages。
func scanIllustration(row rowScanner) (IllustrationRow, error) {
	var r IllustrationRow
	err := row.Scan(
		&r.ArtworkID, &r.Title, &r.AuthorID, &r.AuthorName, &r.IllustType, &r.PageCount,
		&r.SavedPaths, &r.SavedPages, &r.CapturedAt, &r.Status,
	)
	if err != nil {
		return r, err
	}
	r.SavedPages = normalizeSavedPages(r.SavedPages, r.SavedPaths, r.IllustType)
	return r, nil
}

// illustrationWhere 把过滤条件拼成 WHERE 子句与参数。
func illustrationWhere(filter *IllustrationFilter) (string, []any) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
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

// normalizeSavedPages 归一已存页码（纯函数，读取出口使用，不写回）：
// saved_pages 为空/非法 JSON 时按 saved_paths 推断——ugoira（illust_type==2）
// 为 [0]，普通作品为 [0..len)；saved_paths 也非法时返回 []。
// 已有合法非空数组则去重升序后原样返回。
func normalizeSavedPages(savedPages, savedPaths string, illustType int64) string {
	if pages, ok := parseIntArray(savedPages); ok && len(pages) > 0 {
		slices.Sort(pages)
		pages = slices.Compact(pages)
		if b, err := json.Marshal(pages); err == nil {
			return string(b)
		}
		return "[]"
	}

	pathCount := jsonArrayLen(savedPaths)
	inferred := make([]int64, 0, pathCount)
	if illustType == 2 {
		inferred = append(inferred, 0)
	} else {
		for i := range pathCount {
			inferred = append(inferred, int64(i))
		}
	}
	if b, err := json.Marshal(inferred); err == nil {
		return string(b)
	}
	return "[]"
}

// parseIntArray 按 serde `as_i64` 的语义解析 JSON 数组中的非负整数：
// 只接受整数字面量（"1.0" / "1e3" / 超 int64 均忽略），返回 (页码, 是否为合法数组)。
func parseIntArray(raw string) ([]int64, bool) {
	var items []jsontext.Value
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, false
	}
	out := make([]int64, 0, len(items))
	for _, item := range items {
		n, err := strconv.ParseInt(strings.TrimSpace(string(item)), 10, 64)
		if err == nil && n >= 0 {
			out = append(out, n)
		}
	}
	return out, true
}

// jsonArrayLen 返回 JSON 数组长度；非法 JSON 或非数组返回 0
// （等价 Rust `from_str::<Vec<_>>(..).unwrap_or_default().len()`）。
func jsonArrayLen(raw string) int {
	var items []jsontext.Value
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return 0
	}
	return len(items)
}
