// tasks.go 对应 Rust `db.rs` 的 tasks 表接口（下载任务记录）。

package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// TaskRow 是 tasks 表整行；failed_ids / pages 是原始 JSON 文本，由前端自行解析。
type TaskRow struct {
	TaskID     string  `json:"task_id"`
	SourceType string  `json:"source_type"`
	SourceID   string  `json:"source_id"`
	Category   string  `json:"category"`
	Status     string  `json:"status"`
	Total      int64   `json:"total"`
	Done       int64   `json:"done"`
	Skipped    int64   `json:"skipped"`
	FailedIDs  string  `json:"failed_ids"`
	Pages      string  `json:"pages"`
	CreatedAt  string  `json:"created_at"`
	UpdatedAt  string  `json:"updated_at"`
	Error      *string `json:"error"`
}

// TaskInsert 是任务插入参数。
type TaskInsert struct {
	TaskID     string
	SourceType string
	SourceID   string
	Category   string
	Status     string
	Pages      string
	CreatedAt  string
	UpdatedAt  string
}

// NewTaskInsert 返回与 Rust `TaskInsert::default()` 相同的默认值。
func NewTaskInsert() *TaskInsert {
	return &TaskInsert{Category: "novel", Status: "pending", Pages: "[]"}
}

// TaskField 是一次动态字段更新（列名来自内部调用方，非用户输入）。
type TaskField struct {
	Name  string
	Value any
}

// taskColumns 显式列清单，避免旧库 ALTER 追加列后列序错位。
const taskColumns = `task_id, source_type, source_id, category, status, total, done,
	skipped, failed_ids, pages, created_at, updated_at, error`

// InsertTask 插入任务记录（普通 INSERT，重复 task_id 会触发 UNIQUE 约束错误）。
func (d *DB) InsertTask(ctx context.Context, row *TaskInsert) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.ExecContext(ctx,
		`INSERT INTO tasks
		 (task_id, source_type, source_id, category, status, pages, created_at, updated_at)
		 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)`,
		row.TaskID, row.SourceType, row.SourceID, row.Category, row.Status,
		row.Pages, row.CreatedAt, row.UpdatedAt,
	)
	return err
}

// UpdateTaskFields 动态 SET 更新任务字段，并自动附带 updated_at = NowISO()。
// fields 为空时 no-op。
func (d *DB) UpdateTaskFields(ctx context.Context, taskID string, fields []TaskField) error {
	if len(fields) == 0 {
		return nil
	}
	sets := make([]string, 0, len(fields)+1)
	args := make([]any, 0, len(fields)+2)
	for _, f := range fields {
		sets = append(sets, f.Name+" = ?")
		v, err := sqlValue(f.Name, f.Value)
		if err != nil {
			return err
		}
		args = append(args, v)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, NowISO(), taskID)
	sql := "UPDATE tasks SET " + strings.Join(sets, ", ") + " WHERE task_id = ?"

	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.ExecContext(ctx, sql, args...)
	return err
}

// ListTasks 返回任务列表（created_at 倒序）；category 为空串表示不过滤。
func (d *DB) ListTasks(ctx context.Context, category string) ([]TaskRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	var (
		rows *sql.Rows
		err  error
	)
	if category != "" {
		rows, err = d.db.QueryContext(ctx,
			"SELECT "+taskColumns+" FROM tasks WHERE category = ?1 ORDER BY created_at DESC", category)
	} else {
		rows, err = d.db.QueryContext(ctx,
			"SELECT "+taskColumns+" FROM tasks ORDER BY created_at DESC")
	}
	if err != nil {
		return nil, err
	}
	return collectRows(rows, scanTask)
}

// GetTask 按 task_id 取整行；不存在时返回 ErrNotFound。
func (d *DB) GetTask(ctx context.Context, taskID string) (*TaskRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	row, err := scanTask(d.db.QueryRowContext(ctx,
		"SELECT "+taskColumns+" FROM tasks WHERE task_id = ?1", taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// DeleteTasks 删除任务记录并返回 (删除条数, 缺失 id 列表)：
// 有任意 id 不存在时整个批次不删除，deleted 为 0、missing 为缺失列表。
func (d *DB) DeleteTasks(ctx context.Context, ids []string) (int, []string, error) {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return 0, []string{}, nil
	}

	ph := placeholders(len(unique))
	args := make([]any, 0, len(unique))
	for _, id := range unique {
		args = append(args, id)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	rows, err := d.db.QueryContext(ctx, "SELECT task_id FROM tasks WHERE task_id IN ("+ph+")", args...)
	if err != nil {
		return 0, nil, err
	}
	existing := make(map[string]struct{}, len(unique))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, nil, err
		}
		existing[id] = struct{}{}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, nil, err
	}

	missing := make([]string, 0, len(unique))
	for _, id := range unique {
		if _, ok := existing[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return 0, missing, nil
	}

	res, err := d.db.ExecContext(ctx, "DELETE FROM tasks WHERE task_id IN ("+ph+")", args...)
	if err != nil {
		return 0, nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, nil, err
	}
	return int(n), []string{}, nil
}

// DeleteCompletedTasks 删除全部 status='done' 的任务记录并返回删除条数。
func (d *DB) DeleteCompletedTasks(ctx context.Context) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	res, err := d.db.ExecContext(ctx, "DELETE FROM tasks WHERE status = ?1", "done")
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// scanTask 按 taskColumns 顺序映射一行。
func scanTask(row rowScanner) (TaskRow, error) {
	var r TaskRow
	err := row.Scan(
		&r.TaskID, &r.SourceType, &r.SourceID, &r.Category, &r.Status, &r.Total, &r.Done,
		&r.Skipped, &r.FailedIDs, &r.Pages, &r.CreatedAt, &r.UpdatedAt, &r.Error,
	)
	return r, err
}
