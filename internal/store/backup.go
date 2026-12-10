package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"
)

// Snapshot 通过 SQLite 的备份接口复制一致快照，包含已提交到 WAL 的数据。
// 调用者应提供独占的暂存目标文件。
func Snapshot(ctx context.Context, source, destination string) error {
	sourceURI, err := databaseURI(source, "ro")
	if err != nil {
		return err
	}
	destinationURI, err := databaseURI(destination, "rwc")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", sourceURI)
	if err != nil {
		return err
	}
	defer db.Close()

	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driverConn any) error {
		sourceConn, ok := driverConn.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return fmt.Errorf("SQLite 驱动不支持创建快照")
		}
		backup, err := sourceConn.NewBackup(destinationURI)
		if err != nil {
			return err
		}
		_, stepErr := backup.Step(-1)
		return errors.Join(stepErr, backup.Finish())
	})
}

func databaseURI(path, mode string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	slashPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	uri := url.URL{Scheme: "file", Path: slashPath, RawQuery: "mode=" + mode}
	return uri.String(), nil
}
