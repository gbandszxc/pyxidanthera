package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// MaxLogFileSize 是单个日志文件的上限（8 MiB）；超过后轮转为 app.1.log，
// 只保留一份旧文件（对应 Rust tauri-plugin-log 的 KeepOne 策略）。
const MaxLogFileSize int64 = 8 << 20

// LogOutput 是应用日志句柄：logger 由全部领域包共享，Flush 供维护服务在
// 尾读 / 清空日志前刷新，Close 在进程正常退出时关闭文件。
type LogOutput struct {
	// Logger 是写入日志文件的共享 logger（dev 同时写 stdout）。
	Logger *slog.Logger
	// Flush 把文件缓冲刷到磁盘（文件以追加句柄打开，写入本身不经过缓冲）。
	Flush func()
	// Close 关闭日志文件。
	Close func() error

	file    *rotatingFile
	handler *logHandler
}

// NewLogOutput 打开 `<logsDir>/app.log` 并构造应用 logger。
//
// 格式固定为 `2006-01-02 15:04:05.000 [LEVEL] [target] message`，默认 INFO；
// `agent` target 的 DEBUG 记录由 SetAgentDebug 注入的详细诊断开关放行，其余包
// 的 DEBUG 丢弃以减少噪声。dev 构建额外输出到 stdout。
func NewLogOutput(logsDir string, dev bool) (*LogOutput, error) {
	file, err := openRotatingFile(logsDir)
	if err != nil {
		return nil, err
	}
	var writer io.Writer = file
	if dev {
		writer = io.MultiWriter(file, os.Stdout)
	}
	handler := &logHandler{writer: writer, agentDebug: &atomic.Pointer[func() bool]{}}
	output := &LogOutput{
		Logger:  slog.New(handler),
		Flush:   func() { _ = file.Sync() },
		Close:   file.Close,
		file:    file,
		handler: handler,
	}
	return output, nil
}

// rotatingFile 是带单文件轮转的追加写入器；所有写入串行化，一条日志一次 Write。
type rotatingFile struct {
	mu   sync.Mutex
	dir  string
	path string
	file *os.File
}

// openRotatingFile 以追加模式打开（或在轮转后重建）`<dir>/app.log`。
func openRotatingFile(dir string) (*rotatingFile, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建日志目录失败: %w", err)
	}
	path := filepath.Join(dir, "app.log")
	handle, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开日志文件失败: %w", err)
	}
	return &rotatingFile{dir: dir, path: path, file: handle}, nil
}

// Write 追加一条日志；当前文件加上本条超过上限时先轮转。
func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if info, err := r.file.Stat(); err == nil && info.Size() > 0 && info.Size()+int64(len(p)) > MaxLogFileSize {
		// 轮转失败时继续写当前文件：日志不能因磁盘细节而丢失。
		_ = r.rotateLocked()
	}
	return r.file.Write(p)
}

// rotateLocked 把当前日志改名为 app.1.log（替换旧文件）并重建 app.log。
// 调用方必须持有 mu。
func (r *rotatingFile) rotateLocked() error {
	if err := r.file.Close(); err != nil {
		return err
	}
	rotated := filepath.Join(r.dir, "app.1.log")
	_ = os.Remove(rotated)
	renameErr := os.Rename(r.path, rotated)
	handle, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	r.file = handle
	return renameErr
}

// Sync 把文件内容刷到磁盘。
func (r *rotatingFile) Sync() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.file.Sync()
}

// Close 关闭日志文件。
func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.file.Close()
}

// SetAgentDebug 注入「详细诊断是否开启」的来源。`agent` target 的 DEBUG 记录
// 只在来源返回 true 时写入，对应 Rust `set_diagnostic` 在 Info / Debug 之间切换；
// 未注入时视为关闭。
func (o *LogOutput) SetAgentDebug(source func() bool) {
	if o == nil || o.handler == nil {
		return
	}
	if source == nil {
		o.handler.agentDebug.Store(nil)
		return
	}
	o.handler.agentDebug.Store(&source)
}

// logHandler 是固定文本格式的 slog.Handler。
type logHandler struct {
	writer     io.Writer
	attrs      []slog.Attr
	groups     []string
	agentDebug *atomic.Pointer[func() bool]
}

// Enabled 允许 DEBUG 进入 Handle：是否需要由 target 决定（agent 单独放宽）。
func (h *logHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelDebug
}

// Handle 按 `时间 [级别] [target] 消息` 写出；非 agent 的 DEBUG 丢弃，agent
// 的 DEBUG 仅在详细诊断开启时写出。
func (h *logHandler) Handle(_ context.Context, record slog.Record) error {
	target := h.target(record)
	if record.Level < slog.LevelInfo {
		if target != "agent" {
			return nil
		}
		debug := h.agentDebug
		if debug == nil {
			return nil
		}
		enabled := debug.Load()
		if enabled == nil || !(*enabled)() {
			return nil
		}
	}
	var builder strings.Builder
	builder.Grow(128 + len(record.Message))
	builder.WriteString(record.Time.Format("2006-01-02 15:04:05.000"))
	builder.WriteString(" [")
	builder.WriteString(record.Level.String())
	builder.WriteString("] [")
	builder.WriteString(target)
	builder.WriteString("] ")
	builder.WriteString(record.Message)
	for _, attr := range h.attrs {
		appendLogAttr(&builder, h.groups, attr)
	}
	record.Attrs(func(attr slog.Attr) bool {
		appendLogAttr(&builder, h.groups, attr)
		return true
	})
	builder.WriteByte('\n')
	_, err := io.WriteString(h.writer, builder.String())
	return err
}

// WithAttrs 返回携带固定属性的副本。
func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := h.clone()
	clone.attrs = append(clone.attrs, attrs...)
	return clone
}

// WithGroup 返回附加分组的副本。
func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	clone := h.clone()
	clone.groups = append(clone.groups, name)
	return clone
}

func (h *logHandler) clone() *logHandler {
	clone := *h
	clone.attrs = append([]slog.Attr(nil), h.attrs...)
	clone.groups = append([]string(nil), h.groups...)
	return &clone
}

// target 推导 Rust 风格的日志 target：agent 事件固定为 `agent`（消息以
// `novel=` 开头），其余取调用方包名最后一段，取不到时用 `app`。
func (h *logHandler) target(record slog.Record) string {
	if strings.HasPrefix(record.Message, "novel=") {
		return "agent"
	}
	var explicit string
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "target" && attr.Value.String() != "" {
			explicit = attr.Value.String()
			return false
		}
		return true
	})
	if explicit != "" {
		return explicit
	}
	if pkg := callerPackage(record.PC); pkg != "" {
		return pkg
	}
	return "app"
}

// callerPackage 从调用点函数名取包的最后一段，例如
// `.../internal/imgproxy.(*ImageProxy).ServeHTTP` → `imgproxy`。
func callerPackage(pc uintptr) string {
	if pc == 0 {
		return ""
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	frame, _ := frames.Next()
	name := frame.Function
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	return name
}

// appendLogAttr 把一个属性写成 ` key=value`；分组属性展开为 `group.key=value`。
func appendLogAttr(builder *strings.Builder, groups []string, attr slog.Attr) {
	attr.Value = attr.Value.Resolve()
	if attr.Equal(slog.Attr{}) {
		return
	}
	if attr.Value.Kind() == slog.KindGroup {
		nested := groups
		if attr.Key != "" {
			nested = append(append([]string(nil), groups...), attr.Key)
		}
		for _, child := range attr.Value.Group() {
			appendLogAttr(builder, nested, child)
		}
		return
	}
	if attr.Key == "target" {
		return
	}
	builder.WriteByte(' ')
	if len(groups) > 0 {
		builder.WriteString(strings.Join(groups, "."))
		builder.WriteByte('.')
	}
	builder.WriteString(attr.Key)
	builder.WriteByte('=')
	builder.WriteString(attr.Value.String())
}
