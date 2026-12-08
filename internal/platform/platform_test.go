package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type spawnCall struct {
	name string
	args []string
}

// withFakeSpawn 替换启动命令的接缝并返回记录；测试结束自动恢复。
func withFakeSpawn(t *testing.T) *[]spawnCall {
	t.Helper()
	original := startCommand
	calls := &[]spawnCall{}
	startCommand = func(name string, args ...string) error {
		*calls = append(*calls, spawnCall{name: name, args: args})
		return nil
	}
	t.Cleanup(func() { startCommand = original })
	return calls
}

// TestExistingPathRecordsTarget 迁移自 Rust `existing_path_records_last_opened`：
// 文件走「定位文件」命令，目录走「打开目录」命令。
func TestExistingPathRecordsTarget(t *testing.T) {
	calls := withFakeSpawn(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "test.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatalf("写测试文件失败: %v", err)
	}

	if err := RevealInFileManager(file); err != nil {
		t.Fatalf("定位已存在文件失败: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("应启动一次文件管理器，实际 %d 次", len(*calls))
	}
	call := (*calls)[0]
	switch runtime.GOOS {
	case "windows":
		if call.name != "explorer" || len(call.args) != 1 || call.args[0] != "/select,"+file {
			t.Fatalf("Windows 定位文件命令错误: %+v", call)
		}
	case "darwin":
		if call.name != "open" || len(call.args) != 2 || call.args[0] != "-R" || call.args[1] != file {
			t.Fatalf("macOS 定位文件命令错误: %+v", call)
		}
	default:
		if call.name != "xdg-open" || len(call.args) != 1 || call.args[0] != dir {
			t.Fatalf("Linux 定位文件应打开父目录: %+v", call)
		}
	}

	if err := OpenDirInFileManager(dir); err != nil {
		t.Fatalf("打开已存在目录失败: %v", err)
	}
	if len(*calls) != 2 {
		t.Fatalf("应再启动一次文件管理器，实际 %d 次", len(*calls))
	}
	openCall := (*calls)[1]
	if len(openCall.args) != 1 || openCall.args[0] != dir {
		t.Fatalf("打开目录命令错误: %+v", openCall)
	}
}

// TestMissingPathIsError 迁移自 Rust `missing_path_is_error`：父目录也不存在时才走
// 「路径不存在」分支（父目录存在会退化为打开父目录）。
func TestMissingPathIsError(t *testing.T) {
	withFakeSpawn(t)
	missing := filepath.Join(t.TempDir(), "nope", "missing-child")
	err := RevealInFileManager(missing)
	if err == nil || !strings.HasPrefix(err.Error(), "路径不存在:") {
		t.Fatalf("reveal 缺失路径的错误文案不符: %v", err)
	}
	err = OpenDirInFileManager(missing)
	if err == nil || !strings.HasPrefix(err.Error(), "路径不存在:") {
		t.Fatalf("openDir 缺失路径的错误文案不符: %v", err)
	}
	// Rust 对空路径的 parent 为空串 → 视为不存在，而不是退化为当前目录。
	if err := RevealInFileManager(""); err == nil || !strings.HasPrefix(err.Error(), "路径不存在:") {
		t.Fatalf("空路径必须报「路径不存在」: %v", err)
	}
}

// TestRevealMissingFileFallsBackToParent 保护 Rust 的退化语义：文件缺失但父目录存在
// 时打开父目录，而不是报错。
func TestRevealMissingFileFallsBackToParent(t *testing.T) {
	calls := withFakeSpawn(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.txt")
	if err := RevealInFileManager(missing); err != nil {
		t.Fatalf("父目录存在时必须退化为打开父目录: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("应启动一次文件管理器，实际 %d 次", len(*calls))
	}
	args := (*calls)[0].args
	if len(args) != 1 || args[0] != dir {
		t.Fatalf("应打开父目录 %q，实际 %+v", dir, *calls)
	}
}
