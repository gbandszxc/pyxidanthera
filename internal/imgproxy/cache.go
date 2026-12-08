package imgproxy

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// 缓存分区大小分界：≤1 MiB 小图，≤8 MiB 大图，其余原图（ADR 0028）。
const (
	classSmallLimit int64 = 1 << 20
	classLargeLimit int64 = 8 << 20
)

// classBudgetPercents 是三个分区的预算占上限百分比，合计 100：小图命中率
// 最高留最多，原图单张可达数十 MiB 压到最低（ADR 0028）。
var classBudgetPercents = [3]int64{60, 25, 15}

// cacheClass 是缓存文件按字节划入的三档。
type cacheClass uint8

const (
	classSmall cacheClass = iota
	classLarge
	classOriginal
)

// cacheEntry 是目录扫描得到的一个缓存文件。
type cacheEntry struct {
	path     string
	size     int64
	modified time.Time
}

// trimCache 按默认分界执行分区淘汰。
func trimCache(dir, keep string, maxBytes int64) {
	trimCachePartitioned(dir, keep, maxBytes, classSmallLimit, classLargeLimit)
}

// trimCachePartitioned 实现 ADR 0028：全局未超上限不动任何文件；超限时按档
// 施加预算，只削超预算的档——档内按 mtime 从旧到新删除直至回到预算内。
// keep（本次刚写入的文件）永不被删；单文件大于整档预算时该档只留它自己。
// 失败只记日志，不向上传播。
func trimCachePartitioned(dir, keep string, maxBytes, smallLimit, largeLimit int64) {
	entries, err := collectCacheEntries(dir)
	if err != nil {
		slog.Debug("图片缓存清理跳过（目录不可读）", "err", err)
		return
	}
	var total int64
	for i := range entries {
		total += entries[i].size
	}
	if total <= maxBytes {
		return
	}

	var budgets [3]int64
	for idx, pct := range classBudgetPercents {
		budgets[idx] = maxBytes * pct / 100
	}
	var classTotals [3]int64
	for i := range entries {
		classTotals[cacheClassOf(entries[i].size, smallLimit, largeLimit)] += entries[i].size
	}

	cleanKeep := filepath.Clean(keep)
	var removed [3]int
	for _, class := range []cacheClass{classSmall, classLarge, classOriginal} {
		idx := int(class)
		if classTotals[idx] <= budgets[idx] {
			continue
		}
		victims := make([]*cacheEntry, 0, len(entries))
		for i := range entries {
			entry := &entries[i]
			if filepath.Clean(entry.path) == cleanKeep {
				continue
			}
			if cacheClassOf(entry.size, smallLimit, largeLimit) == class {
				victims = append(victims, entry)
			}
		}
		sort.SliceStable(victims, func(a, b int) bool {
			return victims[a].modified.Before(victims[b].modified)
		})
		for _, victim := range victims {
			if classTotals[idx] <= budgets[idx] {
				break
			}
			if err := os.Remove(victim.path); err != nil {
				slog.Debug("缓存清理删除失败", "path", victim.path, "err", err)
				continue
			}
			classTotals[idx] -= victim.size
			removed[idx]++
		}
	}

	removedTotal := removed[0] + removed[1] + removed[2]
	if removedTotal > 0 {
		remaining := classTotals[0] + classTotals[1] + classTotals[2]
		slog.Info("图片缓存分区清理",
			"删除", removedTotal, "小图", removed[0], "大图", removed[1], "原图", removed[2],
			"剩余字节", remaining, "上限字节", maxBytes)
	}
}

// collectCacheEntries 扫描目录下的普通文件；mtime 缺失按「最新」处理（宁可少删）。
func collectCacheEntries(dir string) ([]cacheEntry, error) {
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	entries := make([]cacheEntry, 0, len(dirEntries))
	for _, dirEntry := range dirEntries {
		info, err := dirEntry.Info()
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			continue
		}
		modified := info.ModTime()
		if modified.IsZero() {
			modified = time.Now()
		}
		entries = append(entries, cacheEntry{
			path:     filepath.Join(dir, dirEntry.Name()),
			size:     info.Size(),
			modified: modified,
		})
	}
	return entries, nil
}

// cacheClassOf 按文件字节划档。
func cacheClassOf(size, smallLimit, largeLimit int64) cacheClass {
	switch {
	case size <= smallLimit:
		return classSmall
	case size <= largeLimit:
		return classLarge
	default:
		return classOriginal
	}
}
