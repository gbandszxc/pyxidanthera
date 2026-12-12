package app

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/config"
)

func TestLogOutputFormatAndAgentDebug(t *testing.T) {
	dir := t.TempDir()
	output, err := NewLogOutput(dir, false)
	if err != nil {
		t.Fatalf("打开日志失败: %v", err)
	}
	debugEnabled := false
	output.SetAgentDebug(func() bool { return debugEnabled })
	output.Logger.Debug("novel=1 job=abc agent=main phase=prepare event=probe-disabled")
	output.Logger.Debug("普通包的调试日志应被丢弃")
	debugEnabled = true
	output.Logger.Debug("novel=1 job=abc agent=main phase=prepare event=probe")
	output.Logger.Info("hello", "k", "v")
	output.Flush()
	if err := output.Close(); err != nil {
		t.Fatalf("关闭日志失败: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "app.log"))
	if err != nil {
		t.Fatalf("读取日志失败: %v", err)
	}
	text := string(raw)
	linePattern := regexp.MustCompile(`(?m)^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{3} \[INFO\] \[app\] hello k=v$`)
	if !linePattern.MatchString(text) {
		t.Fatalf("日志格式不符合约定:\n%s", text)
	}
	if !strings.Contains(text, "[DEBUG] [agent] novel=1") || !strings.Contains(text, "event=probe\n") {
		t.Fatalf("详细诊断开启后 agent 调试日志未写入:\n%s", text)
	}
	if strings.Contains(text, "probe-disabled") {
		t.Fatalf("详细诊断关闭时仍写入了 agent 调试日志:\n%s", text)
	}
	if strings.Contains(text, "普通包的调试日志") {
		t.Fatalf("非 agent 调试日志不应写入:\n%s", text)
	}
}

// 同一文件跨进程重开后，轮转条件仍是“已有内容 + 本次 > 上限”，不能提前一字节。
func TestLogRotationBoundaries(t *testing.T) {
	for _, remaining := range []int64{0, 1, 3, 64, 257} {
		for _, delta := range []int64{-1, 0, 1} {
			n := remaining + delta
			if n < 0 {
				continue
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "app.log")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			before := MaxLogFileSize - remaining
			if err := os.Truncate(path, before); err != nil {
				t.Fatal(err)
			}
			file, err := openRotatingFile(dir)
			if err != nil {
				t.Fatal(err)
			}
			written, writeErr := file.Write(bytes.Repeat([]byte("x"), int(n)))
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil || int64(written) != n {
				t.Fatalf("写入 %d，%v %v", written, writeErr, closeErr)
			}
			want := before + n
			if n > remaining {
				want = n
			}
			if info, err := os.Stat(path); err != nil || info.Size() != want {
				t.Fatalf("剩余 %d，追加 %d，期望大小 %d，%v", remaining, n, want, err)
			}
		}
	}
}

func TestLogRotationReplacesCurrentFile(t *testing.T) {
	dir := t.TempDir()
	file, err := openRotatingFile(dir)
	if err != nil {
		t.Fatalf("打开日志失败: %v", err)
	}
	chunk := bytes.Repeat([]byte("x"), 4<<20)
	if _, err := file.Write(chunk); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	replacement := append(chunk, 'y')
	if _, err := file.Write(replacement); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("关闭失败: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取日志目录失败: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "app.log" {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("轮转后目录应只含 app.log，实际: %v", names)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "app.log"))
	if err != nil {
		t.Fatalf("读取当前日志失败: %v", err)
	}
	if !bytes.Equal(raw, replacement) {
		t.Fatalf("当前日志应只含超限后写入的内容，实际 %d 字节，期望 %d 字节", len(raw), len(replacement))
	}
}

func TestSettingsStoreSnapshotIsIsolated(t *testing.T) {
	store := NewSettingsStore(config.Default())

	snapshot := store.Snapshot()
	snapshot.OutputFormats[0] = "pdf"
	snapshot.TranslationModels = append(snapshot.TranslationModels, "leaked")
	snapshot.TranslationExtra = append(snapshot.TranslationExtra, ' ')
	if got := store.Snapshot(); got.OutputFormats[0] != "txt" || len(got.TranslationModels) != 0 || string(got.TranslationExtra) != "{}" {
		t.Fatalf("修改快照影响了内部状态: %+v", got)
	}

	next := config.Default()
	next.MaxWaitSeconds = 99
	next.OutputFormats = []string{"epub"}
	port := int64(7777)
	next.BackendPort = &port
	store.Replace(next)
	next.MaxWaitSeconds = 1
	next.OutputFormats[0] = "html"
	port = 8888
	got := store.Snapshot()
	if got.MaxWaitSeconds != 99 || got.OutputFormats[0] != "epub" || got.BackendPort == nil || *got.BackendPort != 7777 {
		t.Fatalf("替换后仍与调用方共享状态: %+v", got)
	}
	*got.BackendPort = 9999
	if current := store.Snapshot(); current.BackendPort == nil || *current.BackendPort != 7777 {
		t.Fatalf("修改快照的指针字段影响了内部状态: %+v", current)
	}
}
