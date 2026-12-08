// Package platform 提供跨平台系统集成小工具（对应 Rust `src-tauri/src/platform.rs`）。
//
// 行为沿用旧 Python `platform.py`：只负责「在文件管理器中打开/定位」，
// 以 `exec.Command(...).Start()` 启动、不等待退出。
package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// startCommand 是启动外部命令的接缝；测试替换它以记录目标路径而不真的打开
// 资源管理器。
var startCommand = func(name string, args ...string) error {
	return exec.Command(name, args...).Start()
}

// OpenDirInFileManager 在系统文件管理器中直接打开目录（进入目录而非选中）。
//
// 目录不存在时返回「路径不存在: <dir>」；启动失败返回「打开文件管理器失败: ...」。
func OpenDirInFileManager(dir string) error {
	if !pathExists(dir) {
		return fmt.Errorf("路径不存在: %s", dir)
	}
	return spawnOpen(dir)
}

// RevealInFileManager 在系统文件管理器中定位文件：
//   - 目标是目录时直接打开；
//   - 文件不存在时退化为打开所在目录（父目录也不存在则 Err）。
//
// 平台命令：Windows 文件走 `explorer /select,<path>`、目录走 `explorer <dir>`；
// macOS 文件走 `open -R <path>`、目录走 `open <dir>`；Linux 统一 `xdg-open <目录>`。
func RevealInFileManager(path string) error {
	target := path
	if !pathExists(target) {
		target = parentPath(path)
	}
	if !pathExists(target) {
		return fmt.Errorf("路径不存在: %s", target)
	}
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return OpenDirInFileManager(target)
	}
	return spawnReveal(target)
}

// spawnOpen 按平台启动「打开目录」命令。
func spawnOpen(dir string) error {
	var name string
	switch runtime.GOOS {
	case "windows":
		name = "explorer"
	case "darwin":
		name = "open"
	default:
		name = "xdg-open"
	}
	if err := startCommand(name, dir); err != nil {
		return fmt.Errorf("打开文件管理器失败: %w", err)
	}
	return nil
}

// spawnReveal 按平台启动「定位文件」命令；Linux 没有选中语义，退化为打开父目录。
func spawnReveal(target string) error {
	var name string
	var args []string
	switch runtime.GOOS {
	case "windows":
		name, args = "explorer", []string{"/select," + target}
	case "darwin":
		name, args = "open", []string{"-R", target}
	default:
		name, args = "xdg-open", []string{parentPath(target)}
	}
	if err := startCommand(name, args...); err != nil {
		return fmt.Errorf("打开文件管理器失败: %w", err)
	}
	return nil
}

// pathExists 对齐 Rust `Path::exists`：任何 stat 失败（含权限错误）都视为不存在。
func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// parentPath 对齐 Rust `Path::parent`：相对单段路径（如 "x"）的父目录为空串，
// 而不是 Go filepath.Dir 的 "."，避免把当前目录误当父目录。
func parentPath(path string) string {
	if path == "" {
		return ""
	}
	dir := filepath.Dir(path)
	if dir == "." && path != "." && path[0] != '.' {
		return ""
	}
	return dir
}
