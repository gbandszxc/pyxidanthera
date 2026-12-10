// Package store 是 Pyxidanthera 的 SQLite 元数据层：novels、tasks、illustrations、
// browse_history 与两类搜索历史。
//
// 与 Rust 版 db.rs 的兼容约束（用户既有 data/app.db 必须原样可用）：
//   - 表结构、索引与轻量迁移（按列存在性判断的幂等 ALTER）逐字一致；
//   - 单连接模型：*sql.DB 设 SetMaxOpenConns(1)，并用包内互斥锁让每个方法整体串行，
//     等价 Rust 的 Arc<Mutex<Connection>>；
//   - 时间戳统一走 NowISO()（RFC3339 UTC、固定 6 位微秒、Z 后缀）；
//   - 库里只存元数据与文件路径；登录凭据永不入库。
//
// *DB 可被多个 goroutine 共享，但不得按值复制。
package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动，CGO_ENABLED=0 可用
)

const (
	// SaucenaoSearchHistoryKeep 是以图识图搜索历史的保留条数上限
	// （超出裁剪最旧；list 的 limit 上限同值）。源码常量为 200，
	// 注释与 SPEC 里写的 50 是历史遗留错误。
	SaucenaoSearchHistoryKeep = 200

	// BrowseSearchHistoryKeep 是浏览搜索历史的保留条数上限（语义同上）。
	BrowseSearchHistoryKeep = 200
)

// TerminalTaskStatuses 是任务终态集合：删除任务记录前据此判断是否需要先 cancel。
var TerminalTaskStatuses = [3]string{"done", "failed", "canceled"}

// IsTerminalTaskStatus 报告任务状态是否为终态。
func IsTerminalTaskStatus(status string) bool {
	for _, s := range TerminalTaskStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// ErrNotFound 表示按主键/唯一键查询的记录不存在；调用方用 errors.Is 判断。
// Rust 侧对应 `Option<T>` 的 None 分支（含 rusqlite 的 QueryReturnedNoRows）。
var ErrNotFound = errors.New("记录不存在")

// DB 是进程内唯一的 SQLite 句柄；所有导出方法带 context.Context、整体串行。
type DB struct {
	db *sql.DB
	mu sync.Mutex
}

// Open 打开（或创建）数据库，设置 PRAGMA 后初始化表结构并执行轻量迁移。
// 父目录不存在时自动创建，行为与 Rust `Db::open` 一致。
func Open(ctx context.Context, path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("创建数据库目录失败: %w", err)
	}
	sqlDB, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败 %s: %w", path, err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := sqlDB.PingContext(ctx); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("打开数据库失败 %s: %w", path, err)
	}
	for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON"} {
		if _, err := sqlDB.ExecContext(ctx, pragma); err != nil {
			sqlDB.Close()
			return nil, fmt.Errorf("设置数据库 PRAGMA %q 失败: %w", pragma, err)
		}
	}
	d := &DB{db: sqlDB}
	if err := d.initSchema(ctx); err != nil {
		sqlDB.Close()
		return nil, err
	}
	return d, nil
}

// Close 关闭底层连接；重复调用返回 sql.ErrConnDone。
func (d *DB) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.db.Close()
}

// NowISO 返回统一 UTC ISO 时间戳，等价 Rust 的
// `chrono::Utc::now().to_rfc3339_opts(SecondsFormat::Micros, true)`：
// 形如 2026-01-02T03:04:05.123456Z（固定 6 位微秒、UTC 用 Z 后缀，
// use_z=true 是 Rust 源码的写法，也是用户既有数据的实际形态）。
// 字典序即时间序，可直接用于 SQL 排序。
func NowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
}

// rowScanner 抽象 QueryRow/Query 的扫描入口，供各表共用行映射。
type rowScanner interface {
	Scan(dest ...any) error
}

// collectRows 把查询结果收敛为切片；空结果返回非 nil 空切片，
// 与 Rust Vec 序列化成 []（而非 null）保持一致。
func collectRows[T any](rows *sql.Rows, scan func(rowScanner) (T, error)) ([]T, error) {
	defer rows.Close()
	out := make([]T, 0)
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// placeholders 生成 "?,?,?" 形式的 IN 占位符（n >= 1）。
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// sqlValue 把任务字段的动态值转换为驱动参数，语义对齐 Rust `json_to_sql`：
// null→NULL、bool→0/1、整数→INTEGER、浮点→REAL、字符串→TEXT、数组/对象→JSON 文本。
func sqlValue(name string, v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case bool:
		if x {
			return int64(1), nil
		}
		return int64(0), nil
	case int:
		return int64(x), nil
	case int64:
		return x, nil
	case uint:
		if uint64(x) <= math.MaxInt64 {
			return int64(x), nil
		}
		return float64(x), nil
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), nil
		}
		return float64(x), nil
	case float64:
		return x, nil
	case string:
		return x, nil
	case []byte:
		return string(x), nil
	case jsontext.Value:
		var inner any
		if err := json.Unmarshal(x, &inner); err != nil {
			return nil, fmt.Errorf("任务字段 %s 的 JSON 值非法: %w", name, err)
		}
		return sqlValue(name, inner)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return nil, fmt.Errorf("任务字段 %s 无法序列化: %w", name, err)
		}
		return string(b), nil
	}
}
