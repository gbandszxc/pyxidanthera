package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/gbandszxc/pixiv-tool/internal/paths"
)

// errMaintenanceUnassembled 是依赖未注入时的统一返回；集成单元用 WithMaintenancePaths 装配。
var errMaintenanceUnassembled = errors.New("pixiv-tool：维护服务尚未装配")

// TranslationCacheGate 是翻译缓存清理的并发门（由集成单元把翻译服务适配到本接口）。
//
// Rust 在清理翻译缓存前先拒绝「有任务在跑或收尾中」，再尝试取得维护写锁；
// 清理成功后再递增缓存世代，让迟到回调的旧世代写入被拒绝。
type TranslationCacheGate interface {
	// ActiveJobs 返回运行中 / 收尾中的翻译任务数。
	ActiveJobs() int
	// TryBlockMaintenance 尝试取得清理写锁；ok=false 表示仍有翻译在途。
	// 成功时必须返回释放函数（可为空函数），清理结束调用。
	TryBlockMaintenance(ctx context.Context) (release func(), ok bool)
	// InvalidateCache 在清理成功后递增世代并清空索引。
	InvalidateCache()
}

// MaintenanceOption 配置维护服务的可选依赖（路径、翻译并发门等）。
type MaintenanceOption func(*Maintenance)

// WithMaintenancePaths 注入数据 / 配置 / 日志目录（拒绝前端提供任意路径）。
func WithMaintenancePaths(appPaths paths.Paths) MaintenanceOption {
	return func(s *Maintenance) { s.paths = appPaths }
}

// WithTranslationCacheGate 注入翻译缓存的并发门；未注入表示运行期没有翻译服务，
// 清理翻译缓存无需与在途任务互斥（图片缓存始终不设门，与 Rust 一致）。
func WithTranslationCacheGate(gate TranslationCacheGate) MaintenanceOption {
	return func(s *Maintenance) { s.gate = gate }
}

// WithMaintenanceSensitiveValues 注入需要额外按原文抹除的凭据值（如当前翻译
// API Key / 同步口令）。日志写入方本就不应记录凭据，这里作为读取侧兜底。
func WithMaintenanceSensitiveValues(values func() []string) MaintenanceOption {
	return func(s *Maintenance) { s.sensitive = values }
}

// WithLogFlush 注入日志落盘实现的 flush 钩子。Rust 在尾读 / 清空日志前调用
// `log::logger().flush()`；Go 侧 logger 由集成单元持有，这里只负责在正确时机调用，
// 避免尾读漏掉缓冲中的最新行。nil 表示日志实现无缓冲（无需 flush）。
func WithLogFlush(flush func()) MaintenanceOption {
	return func(s *Maintenance) { s.flush = flush }
}

// Maintenance 是维护动作的绑定服务（日志 / 缓存）。
type Maintenance struct {
	paths     paths.Paths
	gate      TranslationCacheGate
	sensitive func() []string
	flush     func()
}

// NewMaintenance 创建维护服务；选项由集成单元注入。
func NewMaintenance(opts ...MaintenanceOption) *Maintenance {
	s := &Maintenance{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ClearLogs 清空日志目录下当前及轮转的 .log 文件，返回 `{"status":"success"}`。
// 采用截断而不是删除，保留活动 logger 的文件句柄（后续日志仍能追加）。
func (s *Maintenance) ClearLogs(ctx context.Context) (json.RawMessage, error) {
	if !s.assembled() {
		return nil, errMaintenanceUnassembled
	}
	s.flushLogs()
	if err := maintClearLogFiles(s.paths); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"status":"success"}`), nil
}

// Info 返回维护信息：翻译 / 图片两个缓存目录与日志目录的路径、占用字节数与文件数。
func (s *Maintenance) Info(ctx context.Context) (json.RawMessage, error) {
	if !s.assembled() {
		return nil, errMaintenanceUnassembled
	}
	info, err := maintInfo(s.paths)
	if err != nil {
		return nil, err
	}
	data, err := jsonv2.Marshal(info)
	if err != nil {
		return nil, fmt.Errorf("维护信息序列化失败: %w", err)
	}
	return json.RawMessage(data), nil
}

// ReadLogs 返回当前日志文件（logs/app.log）尾部文本：最多 64 KiB / 200 行，
// 并做凭据脱敏（Cookie / Authorization / API Key / token / 口令不出现）。
func (s *Maintenance) ReadLogs(ctx context.Context) (string, error) {
	if !s.assembled() {
		return "", errMaintenanceUnassembled
	}
	s.flushLogs()
	tail, err := maintLogTail(s.paths)
	if err != nil {
		return "", err
	}
	var secrets []string
	if s.sensitive != nil {
		secrets = s.sensitive()
	}
	return maintRedactLog(tail, secrets), nil
}

// ClearCache 清理缓存；kind 为 translation 或 images，其它值拒绝。
// 翻译缓存在清理前要求没有在途翻译；图片缓存正被 imgproxy 使用，行为照搬 Rust
// （不设门，Windows 上打开中的文件删除失败会回报「清理缓存失败」）。
func (s *Maintenance) ClearCache(ctx context.Context, kind string) (json.RawMessage, error) {
	if !s.assembled() {
		return nil, errMaintenanceUnassembled
	}
	path, err := maintCachePath(s.paths, kind)
	if err != nil {
		return nil, err
	}
	var release func()
	if kind == "translation" && s.gate != nil {
		if s.gate.ActiveJobs() > 0 {
			return nil, errors.New("小说翻译正在进行，请完成后再清理")
		}
		var ok bool
		release, ok = s.gate.TryBlockMaintenance(ctx)
		if !ok {
			return nil, errors.New("小说翻译正在进行，请完成后再清理")
		}
		if release != nil {
			defer release()
		}
	}
	if err := maintCheckPath(s.paths, path); err != nil {
		return nil, err
	}
	if err := maintClearDirectory(path); err != nil {
		return nil, err
	}
	if kind == "translation" && s.gate != nil {
		s.gate.InvalidateCache()
	}
	return json.RawMessage(`{"status":"success"}`), nil
}

// flushLogs 在读取 / 清空日志前刷新日志实现（未注入时无动作）。
func (s *Maintenance) flushLogs() {
	if s.flush != nil {
		s.flush()
	}
}

// assembled 判断路径依赖是否已注入；零值 Paths 的 DataDir 为空。
func (s *Maintenance) assembled() bool { return s.paths.DataDir != "" }

// maintenanceUsage 是一个受管目录的占用快照（Rust `{"path","bytes","files"}`）。
type maintenanceUsage struct {
	Path  string `json:"path"`
	Bytes uint64 `json:"bytes"`
	Files int64  `json:"files"`
}

// maintenanceInfo 是 maintenance_info 的返回形状（三个受管目录）。
type maintenanceInfo struct {
	Translation maintenanceUsage `json:"translation"`
	Images      maintenanceUsage `json:"images"`
	Logs        maintenanceUsage `json:"logs"`
}

// maintCachePath 把 kind 映射为受管目录；只接受 translation / images。
func maintCachePath(appPaths paths.Paths, kind string) (string, error) {
	switch kind {
	case "translation":
		return filepath.Join(appPaths.DataDir, "translations"), nil
	case "images":
		return filepath.Join(appPaths.DataDir, "cache", "img"), nil
	default:
		return "", errors.New("缓存类型无效")
	}
}

// maintExists 对齐 Rust `Path::exists`：任何 stat 失败都视为不存在。
func maintExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// maintCheckPath 拒绝操作数据目录本身、越界路径与符号链接 / Windows junction；
// 不存在的路径直接放行（后续统计 / 清理会把它按空目录处理）。
func maintCheckPath(appPaths paths.Paths, path string) error {
	if !maintExists(path) {
		return nil
	}
	base, err := filepath.EvalSymlinks(appPaths.DataDir)
	if err != nil {
		return fmt.Errorf("无法读取数据目录：%v", err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("无法读取维护目录：%v", err)
	}
	base = filepath.Clean(base)
	resolved = filepath.Clean(resolved)
	rel, relErr := filepath.Rel(base, resolved)
	if stringEqualFoldPath(rel, ".") || relErr != nil || filepath.IsAbs(rel) ||
		rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("维护目录不是应用内的普通目录，拒绝操作")
	}
	metadata, err := os.Lstat(path)
	if err != nil {
		return errors.New(err.Error())
	}
	if metadata.Mode()&os.ModeSymlink != 0 {
		return errors.New("维护目录不是应用内的普通目录，拒绝操作")
	}
	return nil
}

// stringEqualFoldPath 在 Windows 上按大小写不敏感比较路径分量（Rust 行为在
// Windows 上区分大小写，但实际文件系统不区分；避免把同一目录误判为越界）。
func stringEqualFoldPath(left, right string) bool {
	if left == right {
		return true
	}
	return filepath.Separator == '\\' && strings.EqualFold(left, right)
}

// maintUsage 递归统计目录占用：跳过符号链接，只累计普通文件与子目录。
func maintUsage(path string) (uint64, int64, error) {
	if !maintExists(path) {
		return 0, 0, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return 0, 0, fmt.Errorf("无法统计目录：%v", err)
	}
	var bytes uint64
	var files int64
	for _, entry := range entries {
		entryPath := filepath.Join(path, entry.Name())
		metadata, err := os.Lstat(entryPath)
		if err != nil {
			return 0, 0, errors.New(err.Error())
		}
		if metadata.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if metadata.IsDir() {
			size, count, err := maintUsage(entryPath)
			if err != nil {
				return 0, 0, err
			}
			bytes += size
			files += count
		} else if metadata.Mode().IsRegular() {
			bytes += uint64(metadata.Size())
			files++
		}
	}
	return bytes, files, nil
}

// maintLogFiles 列出日志目录下当前与轮转的 .log 普通文件（扩展名大小写敏感）
// 跳过符号链接；目录不存在返回空。
func maintLogFiles(logsDir string) ([]string, error) {
	if !maintExists(logsDir) {
		return nil, nil
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return nil, errors.New(err.Error())
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		entryPath := filepath.Join(logsDir, entry.Name())
		metadata, err := os.Lstat(entryPath)
		if err != nil {
			return nil, errors.New(err.Error())
		}
		if metadata.Mode().IsRegular() && metadata.Mode()&os.ModeSymlink == 0 &&
			filepath.Ext(entry.Name()) == ".log" {
			files = append(files, entryPath)
		}
	}
	return files, nil
}

// maintInfo 统计三个受管目录；任何越界 / 符号链接都在统计前拒绝。
func maintInfo(appPaths paths.Paths) (maintenanceInfo, error) {
	var result maintenanceInfo
	for _, item := range []string{"translation", "images"} {
		path, err := maintCachePath(appPaths, item)
		if err != nil {
			return maintenanceInfo{}, err
		}
		if err := maintCheckPath(appPaths, path); err != nil {
			return maintenanceInfo{}, err
		}
		bytes, files, err := maintUsage(path)
		if err != nil {
			return maintenanceInfo{}, err
		}
		usage := maintenanceUsage{Path: path, Bytes: bytes, Files: files}
		if item == "translation" {
			result.Translation = usage
		} else {
			result.Images = usage
		}
	}
	if err := maintCheckPath(appPaths, appPaths.LogsDir); err != nil {
		return maintenanceInfo{}, err
	}
	files, err := maintLogFiles(appPaths.LogsDir)
	if err != nil {
		return maintenanceInfo{}, err
	}
	var bytes uint64
	for _, file := range files {
		metadata, err := os.Stat(file)
		if err != nil {
			return maintenanceInfo{}, errors.New(err.Error())
		}
		bytes += uint64(metadata.Size())
	}
	result.Logs = maintenanceUsage{Path: appPaths.LogsDir, Bytes: bytes, Files: int64(len(files))}
	return result, nil
}

// maintClearDirectory 清空目录内容但保留目录本身；遇到符号链接直接拒绝，
// 绝不跟随链接删除目标（Rust 同规则）。
func maintClearDirectory(path string) error {
	if !maintExists(path) {
		return nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return errors.New(err.Error())
	}
	for _, entry := range entries {
		entryPath := filepath.Join(path, entry.Name())
		metadata, err := os.Lstat(entryPath)
		if err != nil {
			return errors.New(err.Error())
		}
		if metadata.Mode()&os.ModeSymlink != 0 {
			return errors.New("缓存包含链接，拒绝清理链接目标")
		}
		if metadata.IsDir() {
			if err := maintClearDirectory(entryPath); err != nil {
				return err
			}
			if err := os.Remove(entryPath); err != nil {
				return fmt.Errorf("清理缓存失败：%v", err)
			}
		} else if metadata.Mode().IsRegular() {
			if err := os.Remove(entryPath); err != nil {
				return fmt.Errorf("清理缓存失败：%v", err)
			}
		}
	}
	return nil
}

// maintClearLogFiles 截断日志目录下所有 .log 文件：保留文件与活动 logger 的
// 追加句柄，后续日志仍能写入。
func maintClearLogFiles(appPaths paths.Paths) error {
	if err := maintCheckPath(appPaths, appPaths.LogsDir); err != nil {
		return err
	}
	files, err := maintLogFiles(appPaths.LogsDir)
	if err != nil {
		return err
	}
	for _, file := range files {
		handle, err := os.OpenFile(file, os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return fmt.Errorf("清理日志失败：%v", err)
		}
		if err := handle.Close(); err != nil {
			return fmt.Errorf("清理日志失败：%v", err)
		}
	}
	return nil
}

// maintLogTail 读取 logs/app.log 尾部：最多末尾 64 KiB、200 行；开头若是从
// 文件中段切入，丢弃第一段残行（Rust `log_tail` 同规则）。
func maintLogTail(appPaths paths.Paths) (string, error) {
	if err := maintCheckPath(appPaths, appPaths.LogsDir); err != nil {
		return "", err
	}
	path := filepath.Join(appPaths.LogsDir, "app.log")
	if !maintExists(path) {
		return "", nil
	}
	if err := maintCheckPath(appPaths, path); err != nil {
		return "", err
	}
	handle, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("读取日志失败：%v", err)
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return "", errors.New(err.Error())
	}
	size := info.Size()
	const tailBytes int64 = 64 * 1024
	start := size - tailBytes
	if start < 0 {
		start = 0
	}
	if _, err := handle.Seek(start, io.SeekStart); err != nil {
		return "", errors.New(err.Error())
	}
	raw, err := io.ReadAll(io.LimitReader(handle, tailBytes))
	if err != nil {
		return "", errors.New(err.Error())
	}
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	if start > 0 {
		if _, rest, found := strings.Cut(text, "\n"); found {
			text = rest
		} else {
			text = ""
		}
	}
	lines := rustLines(text)
	if len(lines) > 200 {
		lines = lines[len(lines)-200:]
	}
	return strings.Join(lines, "\n"), nil
}

// rustLines 复刻 Rust `str::lines`：按 \n 切分、去掉行尾 \r、不产生末尾空行。
func rustLines(text string) []string {
	if text == "" {
		return nil
	}
	parts := strings.Split(text, "\n")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i := range parts {
		parts[i] = strings.TrimSuffix(parts[i], "\r")
	}
	return parts
}

// maintCredentialPattern 匹配常见凭据形态：Authorization / Cookie 头、JSON 敏感
// 键、key=value 查询参数、Bearer / Basic 令牌与 sk- 前缀 API Key。
var maintCredentialPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:"(?:api[_-]?key|apikey|x-api-key|access[_-]?token|refresh[_-]?token|token|passphrase|secret|credential|cookie|set[_-]?cookie|authorization)"\s*:\s*("[^"]*"|[^,}\]\s]+)|(?:authorization|cookie|set-cookie|proxy-authorization|x-api-key|api-key)\s*[=:]\s*[^\r\n]+|(?:bearer\s+|(?:api[_-]?key|apikey|x-api-key|access[_-]?token|refresh[_-]?token|token|passphrase|secret|credential)["']?\s*[=:]\s*["']?)[^\s,;"'}\]]+|sk-[A-Za-z0-9_-]+)`)
})

// maintRedactLog 对日志尾部做读取侧脱敏：先按已知凭据原文替换，再抹掉凭据形态。
// 文本长度与行结构保持不变（不截断、不改写非敏感内容），供前端 200 行尾随展示。
func maintRedactLog(text string, secrets []string) string {
	if len(secrets) > 0 {
		sorted := make([]string, 0, len(secrets))
		for _, secret := range secrets {
			if secret != "" {
				sorted = append(sorted, secret)
			}
		}
		sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
		for _, secret := range sorted {
			text = strings.ReplaceAll(text, secret, "[已脱敏]")
		}
	}
	return maintCredentialPattern().ReplaceAllLiteralString(text, "[已脱敏]")
}
