package api

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gbandszxc/pyxidanthera/internal/paths"
)

// apiTestMaintenancePaths 构造临时 data / config / logs 目录（不碰用户真实数据）。
func apiTestMaintenancePaths(t *testing.T) paths.Paths {
	t.Helper()
	root := t.TempDir()
	p := paths.Paths{
		DataDir:   root,
		ConfigDir: filepath.Join(root, "config"),
		LogsDir:   filepath.Join(root, "logs"),
	}
	for _, dir := range []string{p.DataDir, p.ConfigDir, p.LogsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("创建目录 %s: %v", dir, err)
		}
	}
	return p
}

func apiTestWrite(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建父目录: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写入 %s: %v", path, err)
	}
}

// apiTestCacheGate 是翻译缓存门的探针实现。
type apiTestCacheGate struct {
	active      int
	lockOK      bool
	locked      int
	invalidated int
	released    int
}

func (g *apiTestCacheGate) ActiveJobs() int { return g.active }

func (g *apiTestCacheGate) TryBlockMaintenance(ctx context.Context) (func(), bool) {
	if !g.lockOK {
		return nil, false
	}
	g.locked++
	return func() { g.released++ }, true
}

func (g *apiTestCacheGate) InvalidateCache() { g.invalidated++ }

// TestMaintenanceCountsTailsAndClearsOnlyManagedFiles 迁移 Rust
// `maintenance_counts_tails_and_clears_only_managed_files`：统计只覆盖受管目录，
// 清理只删白名单目录，日志截断保留活动句柄，用户数据库不被动。
func TestMaintenanceCountsTailsAndClearsOnlyManagedFiles(t *testing.T) {
	p := apiTestMaintenancePaths(t)
	translation := filepath.Join(p.DataDir, "translations")
	apiTestWrite(t, filepath.Join(translation, "42", "book.json"), "12345")
	apiTestWrite(t, filepath.Join(p.DataDir, "app.db"), "keep")
	images := filepath.Join(p.DataDir, "cache", "img")
	apiTestWrite(t, filepath.Join(images, "a.jpg"), "abc")
	apiTestWrite(t, filepath.Join(images, "sub", "b.jpg"), "de")

	logText := (func() string {
		var b strings.Builder
		for i := range 500 {
			b.WriteString("第 ")
			b.WriteString(strconv.Itoa(i))
			b.WriteString(" 行\n")
		}
		return b.String()
	})()
	apiTestWrite(t, filepath.Join(p.LogsDir, "app.log"), logText)
	apiTestWrite(t, filepath.Join(p.LogsDir, "app_old.log"), "old")

	gate := &apiTestCacheGate{active: 0, lockOK: true}
	service := NewMaintenance(WithMaintenancePaths(p), WithTranslationCacheGate(gate))
	ctx := context.Background()

	raw, err := service.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	var info maintenanceInfo
	if unmarshalErr := jsonv2.Unmarshal(raw, &info); unmarshalErr != nil {
		t.Fatalf("Info 不是合法 JSON: %v (%s)", unmarshalErr, raw)
	}
	if info.Translation.Path != translation || info.Translation.Bytes != 5 || info.Translation.Files != 1 {
		t.Fatalf("翻译缓存统计错误: %+v", info.Translation)
	}
	if info.Images.Path != images || info.Images.Bytes != 5 || info.Images.Files != 2 {
		t.Fatalf("图片缓存统计错误: %+v", info.Images)
	}
	if info.Logs.Path != p.LogsDir || info.Logs.Bytes != uint64(len(logText))+3 || info.Logs.Files != 2 {
		t.Fatalf("日志统计错误: %+v", info.Logs)
	}

	// 缓存类型白名单：路径穿越与未知 kind 都拒绝。
	if _, err := maintCachePath(p, "../"); err == nil || !strings.Contains(err.Error(), "缓存类型无效") {
		t.Fatalf("非法缓存类型未拒绝: %v", err)
	}
	if _, err := service.ClearCache(ctx, "../"); err == nil || !strings.Contains(err.Error(), "缓存类型无效") {
		t.Fatalf("clear_cache 非法类型未拒绝: %v", err)
	}
	// 数据目录本身与越界路径拒绝，日志目录放行。
	if err := maintCheckPath(p, p.DataDir); err == nil {
		t.Fatalf("数据目录本身不应可清理")
	}
	outside := t.TempDir()
	if err := maintCheckPath(p, outside); err == nil {
		t.Fatalf("越界目录不应可清理")
	}
	if err := maintCheckPath(p, p.LogsDir); err != nil {
		t.Fatalf("日志目录应可清理: %v", err)
	}

	// 翻译缓存清理：只删 translations（含嵌套），不动 app.db / 图片缓存。
	if _, err := service.ClearCache(ctx, "translation"); err != nil {
		t.Fatalf("清理翻译缓存: %v", err)
	}
	if gate.locked != 1 || gate.released != 1 || gate.invalidated != 1 {
		t.Fatalf("翻译缓存门未按顺序使用: %+v", gate)
	}
	if _, err := os.Stat(translation); err != nil {
		t.Fatalf("翻译缓存目录本身应保留: %v", err)
	}
	raw, err = service.Info(ctx)
	if err != nil {
		t.Fatalf("清理后 Info: %v", err)
	}
	if unmarshalErr := jsonv2.Unmarshal(raw, &info); unmarshalErr != nil {
		t.Fatalf("Info 不是合法 JSON: %v", unmarshalErr)
	}
	if info.Translation.Bytes != 0 || info.Translation.Files != 0 {
		t.Fatalf("翻译缓存未清空: %+v", info.Translation)
	}
	if info.Images.Bytes != 5 || info.Images.Files != 2 {
		t.Fatalf("图片缓存被误删: %+v", info.Images)
	}
	if _, err := os.Stat(filepath.Join(p.DataDir, "app.db")); err != nil {
		t.Fatalf("app.db 被误删: %v", err)
	}

	// 日志尾部：最多 200 行、从最新向前取、行首残段丢弃。
	tail, err := service.ReadLogs(ctx)
	if err != nil {
		t.Fatalf("ReadLogs: %v", err)
	}
	lines := strings.Split(tail, "\n")
	if len(lines) != 200 {
		t.Fatalf("日志尾部行数 = %d，期望 200", len(lines))
	}
	if lines[0] != "第 300 行" || lines[199] != "第 499 行" {
		t.Fatalf("日志尾部范围错误: %q ... %q", lines[0], lines[199])
	}

	// 活动 logger 句柄在截断后仍可追加（只截断、不删除）。
	handle, err := os.OpenFile(filepath.Join(p.LogsDir, "app.log"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatalf("打开活动日志: %v", err)
	}
	defer handle.Close()
	if _, err := service.ClearLogs(ctx); err != nil {
		t.Fatalf("ClearLogs: %v", err)
	}
	if _, err := handle.WriteString("new"); err != nil {
		t.Fatalf("截断后追加: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(p.LogsDir, "app.log"))
	if err != nil {
		t.Fatalf("读取日志: %v", err)
	}
	if string(content) != "new" {
		t.Fatalf("活动句柄写入丢失: %q", content)
	}
	if info, err := os.Stat(filepath.Join(p.LogsDir, "app_old.log")); err != nil || info.Size() != 0 {
		t.Fatalf("轮转日志未截断: %v size=%d", err, info.Size())
	}

	// 图片缓存清理不设门，且只清 cache/img。
	if _, err := service.ClearCache(ctx, "images"); err != nil {
		t.Fatalf("清理图片缓存: %v", err)
	}
	if _, err := os.Stat(images); err != nil {
		t.Fatalf("图片缓存目录本身应保留: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.DataDir, "app.db")); err != nil {
		t.Fatalf("app.db 被图片缓存清理误删: %v", err)
	}
}

// TestMaintenanceTranslationGate 保护「翻译在跑时拒绝清理」及门失败分支。
func TestMaintenanceTranslationGate(t *testing.T) {
	p := apiTestMaintenancePaths(t)
	apiTestWrite(t, filepath.Join(p.DataDir, "translations", "x.json"), "0123456789")

	active := &apiTestCacheGate{active: 1}
	service := NewMaintenance(WithMaintenancePaths(p), WithTranslationCacheGate(active))
	if _, err := service.ClearCache(context.Background(), "translation"); err == nil ||
		!strings.Contains(err.Error(), "小说翻译正在进行") {
		t.Fatalf("有任务在跑时应拒绝：%v", err)
	}
	if _, err := os.Stat(filepath.Join(p.DataDir, "translations", "x.json")); err != nil {
		t.Fatalf("拒绝清理时不应删除文件: %v", err)
	}

	busy := &apiTestCacheGate{lockOK: false}
	service = NewMaintenance(WithMaintenancePaths(p), WithTranslationCacheGate(busy))
	if _, err := service.ClearCache(context.Background(), "translation"); err == nil ||
		!strings.Contains(err.Error(), "小说翻译正在进行") {
		t.Fatalf("写锁取不到时应拒绝：%v", err)
	}
}

// TestMaintenanceSymlinkBoundary 保护不跟随符号链接删除目标（Windows 无权限
// 创建链接时跳过）。
func TestMaintenanceSymlinkBoundary(t *testing.T) {
	p := apiTestMaintenancePaths(t)
	images := filepath.Join(p.DataDir, "cache", "img")
	if err := os.MkdirAll(images, 0o755); err != nil {
		t.Fatalf("创建图片缓存目录: %v", err)
	}
	link := filepath.Join(images, "escape")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("当前环境无法创建符号链接: %v", err)
	}
	if err := maintCheckPath(p, link); err == nil ||
		!strings.Contains(err.Error(), "不是应用内的普通目录") {
		t.Fatalf("符号链接未被拒绝: %v", err)
	}
	service := NewMaintenance(WithMaintenancePaths(p))
	// 缓存内出现链接时清理整体拒绝，不跟随。
	if _, err := service.ClearCache(context.Background(), "images"); err == nil ||
		!strings.Contains(err.Error(), "缓存包含链接") {
		t.Fatalf("清理含链接缓存未拒绝: %v", err)
	}
}

// TestMaintenanceReadLogsRedactsCredentials 保护读取侧脱敏：Cookie /
// Authorization / API Key / token / 已知凭据原文不得出现在返回文本中。
func TestMaintenanceReadLogsRedactsCredentials(t *testing.T) {
	p := apiTestMaintenancePaths(t)
	logText := strings.Join([]string{
		"2026-12-09 [INFO] [sync] 正常行",
		"Cookie: SESSDATA=abc",
		"Authorization: Bearer {{SECRET_2c2r2x7u}}",
		`{"api_key":"{{SECRET_6ek7g8vq}}","count":3}`,
		"token={{SECRET_r6v7gq2n}}&mode=all",
		"custom known-secret-value here",
		"2026-12-09 [WARN] [agent] 结束",
	}, "\n")
	apiTestWrite(t, filepath.Join(p.LogsDir, "app.log"), logText)
	service := NewMaintenance(
		WithMaintenancePaths(p),
		WithMaintenanceSensitiveValues(func() []string { return []string{"known-secret-value"} }),
	)
	text, err := service.ReadLogs(context.Background())
	if err != nil {
		t.Fatalf("ReadLogs: %v", err)
	}
	for _, secret := range []string{"SESSDATA=abc", "{{SECRET_2c2r2x7u}}", "{{SECRET_6ek7g8vq}}", "{{SECRET_r6v7gq2n}}", "known-secret-value"} {
		if strings.Contains(text, secret) {
			t.Fatalf("日志文本泄漏凭据 %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, "[已脱敏]") {
		t.Fatalf("日志文本未标记脱敏: %s", text)
	}
	if !strings.Contains(text, "正常行") || !strings.Contains(text, "结束") {
		t.Fatalf("脱敏误伤了普通日志: %s", text)
	}
}

// TestMaintenanceInfoJSONShape 保护 maintenance_info 的线上形状（三个受管目录，
// 每个含 path/bytes/files，均为数字而非字符串）。
func TestMaintenanceInfoJSONShape(t *testing.T) {
	p := apiTestMaintenancePaths(t)
	service := NewMaintenance(WithMaintenancePaths(p))
	raw, err := service.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	var object map[string]jsontext.Value
	if unmarshalErr := jsonv2.Unmarshal(raw, &object); unmarshalErr != nil {
		t.Fatalf("Info 不是 JSON 对象: %v", unmarshalErr)
	}
	for _, key := range []string{"translation", "images", "logs"} {
		value, ok := object[key]
		if !ok {
			t.Fatalf("Info 缺少 %q: %s", key, raw)
		}
		var entry map[string]jsontext.Value
		if err := jsonv2.Unmarshal(value, &entry); err != nil {
			t.Fatalf("%s 不是对象: %v", key, err)
		}
		for _, field := range []string{"path", "bytes", "files"} {
			if _, ok := entry[field]; !ok {
				t.Fatalf("%s 缺少 %s: %s", key, field, raw)
			}
		}
	}
}

// TestMaintenanceUnassembled 保护无注入时的「尚未装配」返回。
func TestMaintenanceUnassembled(t *testing.T) {
	service := NewMaintenance()
	ctx := context.Background()
	if _, err := service.ClearLogs(ctx); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("ClearLogs 错误 = %v", err)
	}
	if _, err := service.Info(ctx); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("Info 错误 = %v", err)
	}
	if _, err := service.ReadLogs(ctx); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("ReadLogs 错误 = %v", err)
	}
	if _, err := service.ClearCache(ctx, "images"); !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("ClearCache 错误 = %v", err)
	}
}
