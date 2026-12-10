package app

import (
	"context"

	"github.com/gbandszxc/pyxidanthera/internal/translation"
)

// TranslationCacheGate 把翻译服务适配为维护服务的清理门。
//
// Rust 的维护写锁与翻译任务读取锁由 AppState 统一持有；Go 侧的翻译服务没有
// 暴露等价的读写门，因此这里以「没有活跃 / 收尾中的任务」为条件放行，并在
// 清理成功后调用 InvalidateCache。竞态窗口（判定通过后新任务立即启动）只会
// 让迟到写入被世代递增拒绝，不会重建已删除的 Job 目录。
type TranslationCacheGate struct {
	// Service 是共享的翻译服务；nil 表示运行期没有翻译服务。
	Service *translation.TranslationService
}

// ActiveJobs 返回运行中 / 收尾中的翻译任务数。
func (g TranslationCacheGate) ActiveJobs() int {
	if g.Service == nil {
		return 0
	}
	return g.Service.ActiveJobs()
}

// TryBlockMaintenance 在无活跃任务时返回空的释放函数。
func (g TranslationCacheGate) TryBlockMaintenance(_ context.Context) (func(), bool) {
	if g.ActiveJobs() > 0 {
		return nil, false
	}
	return func() {}, true
}

// InvalidateCache 递增缓存世代并取消在途任务。
func (g TranslationCacheGate) InvalidateCache() {
	if g.Service != nil {
		g.Service.InvalidateCache()
	}
}
