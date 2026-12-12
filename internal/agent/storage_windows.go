//go:build windows

package agent

import (
	"io/fs"
	"syscall"
)

// Lstat 已携带文件属性。直接读取重解析点位，避免为每一级目录再查一次路径。
// 非标准 FileInfo 无法确认属性时拒绝使用。
func isReparse(info fs.FileInfo) bool {
	if info == nil || info.Mode()&fs.ModeSymlink != 0 {
		return true
	}
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
