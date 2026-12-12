// Package atomicfile 负责同目录临时写入与替换。调用方负责目标路径的业务校验。
package atomicfile

import (
	"log/slog"
	"os"
	"path/filepath"
)

// Options 保留各产物的临时文件命名、权限及目录策略。
type Options struct {
	Pattern   string
	CreateDir bool
	// Mode 为零时保留 CreateTemp 的私有权限，否则尽力设置目标权限。
	Mode os.FileMode
}

// Write 在写入和关闭成功后才替换目标。失败时只清理本次创建的临时文件。
func Write(path string, data []byte, opts Options) error {
	dir := filepath.Dir(path)
	if opts.CreateDir {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, opts.Pattern)
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		if opts.Mode != 0 {
			if chmodErr := os.Chmod(name, opts.Mode); chmodErr != nil {
				slog.Debug("调整临时文件权限失败", "err", chmodErr)
			}
		}
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}
