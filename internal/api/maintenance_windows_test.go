package api

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/paths"
)

func TestMaintenanceWithDataJunction(t *testing.T) {
	target := t.TempDir()
	parent := t.TempDir()
	dataDir := filepath.Join(parent, "data")
	makeJunction := func(link, dest string) {
		t.Helper()
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"New-Item -ErrorAction Stop -ItemType Junction -Path $env:PIXIV_TEST_LINK -Target $env:PIXIV_TEST_TARGET | Out-Null")
		cmd.Env = append(os.Environ(), "PIXIV_TEST_LINK="+link, "PIXIV_TEST_TARGET="+dest)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("创建测试目录联接: %v (%s)", err, output)
		}
	}
	makeJunction(dataDir, target)
	logsDir := filepath.Join(dataDir, "logs")
	apiTestWrite(t, filepath.Join(logsDir, "app.log"), "通过联接读取日志")
	image := filepath.Join(target, "cache", "img", "sample.png")
	apiTestWrite(t, image, "cache")
	service := NewMaintenance(WithMaintenancePaths(paths.Paths{DataDir: dataDir, LogsDir: logsDir}))
	ctx := context.Background()
	if log, err := service.ReadLogs(ctx); err != nil || log != "通过联接读取日志" {
		t.Fatalf("读取日志失败: %q, %v", log, err)
	}
	if _, err := service.ClearCache(ctx, "images"); err != nil {
		t.Fatalf("清理联接数据根内的缓存失败: %v", err)
	}
	if _, err := os.Stat(image); !os.IsNotExist(err) {
		t.Fatalf("缓存清理后文件仍存在: %v", err)
	}
	external := t.TempDir()
	externalImage := filepath.Join(external, "sample.png")
	apiTestWrite(t, externalImage, "keep")
	makeJunction(filepath.Join(target, "cache", "img", "external"), external)
	if _, err := service.ClearCache(ctx, "images"); err == nil {
		t.Fatal("应拒绝清理缓存内的目录联接")
	}
	if content, err := os.ReadFile(externalImage); err != nil || string(content) != "keep" {
		t.Fatalf("联接目标被改动: %q, %v", content, err)
	}
}
