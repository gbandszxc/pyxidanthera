//go:build windows

package agent

import (
	"io/fs"
	"syscall"
)

// fileAttributeReparsePoint 是 Windows 文件属性里的重解析点标志（junction /
// 符号链接 / mount point 都会置位）。
const fileAttributeReparsePoint = 0x400

// isReparse 判断路径是否为重解析点。Go 的 os.Lstat 只把部分符号链接标成
// ModeSymlink，Windows junction 需要读文件属性才能识别；存储层用它阻止
// 路径逃逸。
func isReparse(path string, info fs.FileInfo) bool {
	if info != nil && info.Mode()&fs.ModeSymlink != 0 {
		return true
	}
	pointer, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attributes, err := syscall.GetFileAttributes(pointer)
	if err != nil {
		return false
	}
	return attributes&fileAttributeReparsePoint != 0
}
