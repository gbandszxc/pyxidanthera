// agent.JobStore → translate.ArtifactIO 的适配（保留世代校验与原子写）。
//
// 产物层只需要四个能力（读 / 原子写 / 存在 / 列目录），存储层的世代、防复活
// 与路径逃逸校验全部由 `agent.JobStore` 负责，本适配不重复实现。

package translation

import (
	"errors"
	"os"
	"path/filepath"
	"sort"

	"github.com/gbandszxc/pyxidanthera/internal/agent"
	"github.com/gbandszxc/pyxidanthera/internal/translate"
)

// StoreIo 把 Job 存储适配为产物访问器。
type StoreIo struct {
	store *agent.JobStore
}

// NewStoreIo 创建适配器；store 为 nil 时所有操作返回「存储不可用」。
func NewStoreIo(store *agent.JobStore) *StoreIo {
	return &StoreIo{store: store}
}

// Store 返回底层 Job 存储（诊断与测试用）。
func (s *StoreIo) Store() *agent.JobStore {
	if s == nil {
		return nil
	}
	return s.store
}

// Read 实现 translate.ArtifactIO：文件不存在返回 (nil, false, nil)。
//
// `agent.JobStore.Read` 对缺失文件返回 (nil, nil)，因此以 nil 判定「未找到」：
// 产物永远是非空 JSON，空内容不可能是合法文件。
func (s *StoreIo) Read(path string) ([]byte, bool, error) {
	if s == nil || s.store == nil {
		return nil, false, errStoreUnavailable
	}
	data, err := s.store.Read(path)
	if err != nil {
		return nil, false, err
	}
	return data, data != nil, nil
}

// WriteAtomic 实现 translate.ArtifactIO：临时文件 + rename，不会留下半截文件。
func (s *StoreIo) WriteAtomic(path string, data []byte) error {
	if s == nil || s.store == nil {
		return errStoreUnavailable
	}
	return s.store.WriteAtomic(path, data)
}

// Exists 实现 translate.ArtifactIO。
func (s *StoreIo) Exists(path string) bool {
	if s == nil || s.store == nil {
		return false
	}
	return s.store.Exists(path)
}

// List 实现 translate.ArtifactIO：返回目录下直接子文件名（升序）。目录不存在
// 视为空（新建 Job 的产物目录可能尚未创建）。
func (s *StoreIo) List(dir string) ([]string, error) {
	if s == nil || s.store == nil {
		return nil, errStoreUnavailable
	}
	root := s.store.Root()
	if root == "" {
		return nil, errStoreUnavailable
	}
	target := filepath.Join(root, filepath.FromSlash(dir))
	entries, err := os.ReadDir(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if info, statErr := entry.Info(); statErr == nil && !info.Mode().IsRegular() {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names, nil
}

// errStoreUnavailable 是未装配 Job 存储时的统一错误。
var errStoreUnavailable = errors.New("任务存储不可用")

// 编译期断言：StoreIo 必须始终实现产物读写抽象。
var _ translate.ArtifactIO = (*StoreIo)(nil)
