// history.go 实现 novels + illustrations 的联合历史列表（Rust `list_history`）
// 及历史行的文件探测（封面路径 / 小说预览 / 文件是否已移除）。

package store

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
)

// HistoryRow 是历史联合查询行（统一形状）。
type HistoryRow struct {
	ID         int64   `json:"id"`
	Category   string  `json:"category"` // "novel" | "illustration"
	Title      string  `json:"title"`
	AuthorName *string `json:"author_name"`
	Pages      *int64  `json:"pages"`
	// SeriesID 仅小说有；插画为 nil。
	SeriesID *int64 `json:"series_id"`
	// IllustType 仅插画有；小说为 nil。
	IllustType *int64 `json:"illust_type"`
	CapturedAt string `json:"captured_at"`
	// CoverPath / PreviewText 按 Rust serde 约定，nil 时整个字段不出现。
	CoverPath   *string `json:"cover_path,omitempty"`
	PreviewText *string `json:"preview_text,omitempty"`
	FileRemoved bool    `json:"file_removed"`
}

// historyOffset 校验 IPC 分页参数（页码 ≥1、每页 1–200）并返回 OFFSET；
// SQLite 的负 LIMIT 表示全表，必须在此拒绝，偏移溢出也同样拒绝。
func historyOffset(page, pageSize int64) (int64, error) {
	if page < 1 || pageSize < 1 || pageSize > 200 {
		return 0, errors.New("页码必须大于等于 1，每页条数必须在 1–200 之间")
	}
	p := page - 1
	if p > math.MaxInt64/pageSize {
		return 0, errors.New("分页偏移超出支持范围")
	}
	return p * pageSize, nil
}

// ListHistory 分页联合查询小说与插画历史，返回统一行形状与总数。
// category 只接受 "all" | "novel" | "illustration"；keyword 为空串表示不过滤。
func (d *DB) ListHistory(ctx context.Context, category string, page, pageSize int64, keyword string) ([]HistoryRow, int64, error) {
	if category != "all" && category != "novel" && category != "illustration" {
		return nil, 0, fmt.Errorf("未知历史分类: %s", category)
	}
	offset, err := historyOffset(page, pageSize)
	if err != nil {
		return nil, 0, err
	}

	hasKeyword := keyword != ""
	novelWhere, illustWhere := "", ""
	if hasKeyword {
		novelWhere = " WHERE title LIKE ?"
		illustWhere = " WHERE title LIKE ?"
	}
	novelSQL := `SELECT novel_id AS id, 'novel' AS category, title, author_name,
		page_count AS pages, series_id, NULL AS illust_type, captured_at,
		txt_path, md_path, NULL AS saved_paths
		FROM novels` + novelWhere
	illustSQL := `SELECT artwork_id AS id, 'illustration' AS category, title, author_name,
		page_count AS pages, NULL AS series_id, illust_type, captured_at,
		NULL AS txt_path, NULL AS md_path, saved_paths
		FROM illustrations` + illustWhere

	var union string
	switch category {
	case "novel":
		union = novelSQL
	case "illustration":
		union = illustSQL
	default:
		union = novelSQL + " UNION ALL " + illustSQL
	}

	// Rust 的参数顺序：category=all 时先给 novel 子查询一个 keyword，再给插画一个。
	countArgs := make([]any, 0, 2)
	if category == "all" && hasKeyword {
		countArgs = append(countArgs, "%"+keyword+"%")
	}
	if hasKeyword {
		countArgs = append(countArgs, "%"+keyword+"%")
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	var total int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ("+union+")", countArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(countArgs, pageSize, offset)
	rows, err := d.db.QueryContext(ctx,
		`SELECT id, category, title, author_name, pages, series_id, illust_type,
		 captured_at, txt_path, md_path, saved_paths
		 FROM (`+union+`) ORDER BY captured_at DESC LIMIT ? OFFSET ?`,
		queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	out, err := collectRows(rows, scanHistory)
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// scanHistory 映射联合查询行，并按类别探测封面/预览文件是否存在。
func scanHistory(row rowScanner) (HistoryRow, error) {
	var (
		r                      HistoryRow
		txtPath, mdPath, saved *string
	)
	err := row.Scan(
		&r.ID, &r.Category, &r.Title, &r.AuthorName, &r.Pages, &r.SeriesID,
		&r.IllustType, &r.CapturedAt, &txtPath, &mdPath, &saved,
	)
	if err != nil {
		return r, err
	}

	switch r.Category {
	case "illustration":
		if saved != nil {
			var paths []string
			if err := json.Unmarshal([]byte(*saved), &paths); err == nil {
				for _, p := range paths {
					if !isImagePath(p) {
						continue
					}
					if fileExists(p) {
						cover := p
						r.CoverPath = &cover
					} else {
						r.FileRemoved = true
					}
					break
				}
			}
		}
	case "novel":
		path := txtPath
		if path == nil {
			path = mdPath
		}
		if path != nil {
			if fileExists(*path) {
				r.PreviewText = readNovelPreview(*path)
			} else {
				r.FileRemoved = true
			}
		}
	}
	return r, nil
}
