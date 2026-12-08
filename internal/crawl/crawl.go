// Package crawl 实现 pixiv 抓取子系统：来源解析、小说 / 插画抓取主循环、
// 任务状态机与 task:progress / task:done 事件。
//
// 行为以 Rust `src-tauri/src/core/{sources,crawler,illust_crawler,task_manager}.rs`
// 为规格，逐条保持：校验文案、暂停 / 取消 / 超时语义、失败项收集与重试、
// 系列整包输出、按页保存、文件名模板（渲染为空回落现行命名）与目录布局。
//
// 依赖边界：
//   - 数据库、pixiv API、设置快照与事件出口全部通过参数 / 选项注入；
//   - 事件只经 Emitter 接缝抛出，由绑定层实现为「Emit 到主窗口」；
//   - 任务 goroutine 使用独立的后台 context，不随创建命令的调用返回而取消。
package crawl

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
)

// ugoiraType 是 pixiv 动图（ugoira）的 illustType。
const ugoiraType int64 = 2

// newTaskID 生成 UUID v4 字符串（Rust 用 uuid::Uuid::new_v4）。
//
// 不引入第三方 uuid 依赖：16 字节系统随机数按 RFC 4122 设置版本 / 变体位。
func newTaskID() string {
	var b [16]byte
	// crypto/rand.Read 永不返回错误且总是填满（Go 文档保证）。
	rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// writeFileAtomic 以「同目录临时文件 + rename」写文件，避免进程中断留下半截产物。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pixiv-tool-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// fileExists 对齐 Rust `Path::exists`：任何 stat 失败都视为不存在。
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
