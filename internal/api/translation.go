package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gbandszxc/pixiv-tool/internal/contract"
)

// errTranslationUnassembled 是契约桩阶段的统一返回；集成单元注入依赖后删除。
var errTranslationUnassembled = errors.New("pixiv-tool：翻译服务尚未装配")

// TranslationOption 配置翻译服务的可选依赖（数据目录、设置、事件目标等）。
type TranslationOption func(*Translation)

// Translation 是整篇小说翻译的绑定服务。
//
// 契约桩阶段不持有任何依赖字段；无参构造合法，方法统一返回「尚未装配」。
type Translation struct{}

// NewTranslation 创建翻译服务；选项由集成单元注入。
func NewTranslation(opts ...TranslationOption) *Translation {
	s := &Translation{}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Start 启动（或加入）整篇翻译；立即返回 Job 快照，后台任务继续执行。
func (s *Translation) Start(ctx context.Context, novel contract.NovelInput, force bool) (contract.StartResponse, error) {
	var zero contract.StartResponse
	return zero, errTranslationUnassembled
}

// Jobs 返回任务列表（内存索引 + 磁盘扫描，含重启后的 interrupted）。
func (s *Translation) Jobs(ctx context.Context) (contract.JobList, error) {
	var zero contract.JobList
	return zero, errTranslationUnassembled
}

// Status 返回单个任务状态快照。
func (s *Translation) Status(ctx context.Context, jobID string) (contract.TranslationJobSnapshot, error) {
	var zero contract.TranslationJobSnapshot
	return zero, errTranslationUnassembled
}

// Result 返回阅读器结果：优先已完成 v2 Job，其次 v1 只读缓存（partial）；都没有时返回 null。
func (s *Translation) Result(ctx context.Context, novelID int64) (*contract.TranslationResult, error) {
	return nil, errTranslationUnassembled
}

// Export 把最新已完成 v2 译文渲染为 txt / md 写入输出目录 novel/，返回写入的文件路径列表。
func (s *Translation) Export(ctx context.Context, novelID int64, formats []string) ([]string, error) {
	return nil, errTranslationUnassembled
}

// ExportSeries 联网取系列目录并校验全系列每话均有同语言已完成译文，按格式拼接整包写入
// novel/。成功返回路径数组；译文不完整时同样走成功通道，返回
// `{"error":{"code":"translation_incomplete","field":"seriesId","message":…}}`。
func (s *Translation) ExportSeries(ctx context.Context, seriesID int64, formats []string) (json.RawMessage, error) {
	return nil, errTranslationUnassembled
}

// Confirm 提交用户对术语与风格的确认，解除 Job 的等待确认状态。
func (s *Translation) Confirm(ctx context.Context, jobID string, terms []contract.ConstraintTermEdit, style string) error {
	return errTranslationUnassembled
}

// Pause 暂停运行中的 Job。
func (s *Translation) Pause(ctx context.Context, jobID string) error {
	return errTranslationUnassembled
}

// Resume 恢复已暂停 / 需要处理的 Job。
func (s *Translation) Resume(ctx context.Context, jobID string) error {
	return errTranslationUnassembled
}

// SkipChunks 跳过指定块（如内容政策被拒），不计入翻译 / 审查目标。
func (s *Translation) SkipChunks(ctx context.Context, jobID string, chunkIDs []string) error {
	return errTranslationUnassembled
}

// GrantBudget 追加手动模型调用预算，返回更新后的预算快照。
func (s *Translation) GrantBudget(ctx context.Context, jobID string, amount uint32) (contract.BudgetSnapshot, error) {
	var zero contract.BudgetSnapshot
	return zero, errTranslationUnassembled
}

// Cancel 取消 Job（终态）。
func (s *Translation) Cancel(ctx context.Context, jobID string) error {
	return errTranslationUnassembled
}

// Delete 删除 Job 及其产物目录。
func (s *Translation) Delete(ctx context.Context, jobID string) error {
	return errTranslationUnassembled
}

// Preview 返回单块原文 / 译文对照（只读）。
func (s *Translation) Preview(ctx context.Context, jobID string, chunkID string) (contract.ChunkPreview, error) {
	var zero contract.ChunkPreview
	return zero, errTranslationUnassembled
}

// Constraints 返回约束浮层的只读视图（不产生副作用，也不阻塞运行中的 Job）。
func (s *Translation) Constraints(ctx context.Context, jobID string) (contract.ConstraintsView, error) {
	var zero contract.ConstraintsView
	return zero, errTranslationUnassembled
}

// Issues 返回全部单块审查问题的汇总。
func (s *Translation) Issues(ctx context.Context, jobID string) (contract.IssuesView, error) {
	var zero contract.IssuesView
	return zero, errTranslationUnassembled
}

// SetDiagnostic 打开 / 关闭会话级详细诊断，返回当前开关状态。
func (s *Translation) SetDiagnostic(ctx context.Context, enabled bool) (bool, error) {
	return false, errTranslationUnassembled
}

// DiagnosticStatus 返回会话级详细诊断开关状态。
func (s *Translation) DiagnosticStatus(ctx context.Context) (bool, error) {
	return false, errTranslationUnassembled
}

// Diagnostics 返回诊断快照（Job 索引 / 世代 / 活跃任务等 JSON）。
func (s *Translation) Diagnostics(ctx context.Context) (json.RawMessage, error) {
	return nil, errTranslationUnassembled
}

// Get 读取 v1 只读译文缓存（bible + pages）。
func (s *Translation) Get(ctx context.Context, novel contract.NovelInput) (contract.TranslationBook, error) {
	var zero contract.TranslationBook
	return zero, errTranslationUnassembled
}

// Models 用设置草稿探测翻译服务，返回可用模型列表。
func (s *Translation) Models(ctx context.Context, probe contract.TranslationProbe) ([]string, error) {
	return nil, errTranslationUnassembled
}

// Test 用设置草稿检测翻译接口是否可用；失败返回中文错误。
func (s *Translation) Test(ctx context.Context, probe contract.TranslationProbe) error {
	return errTranslationUnassembled
}
