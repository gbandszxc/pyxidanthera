# ADR 0065 跳过块的发布状态与整篇覆盖校验

- 状态为已接受，补充 [ADR 0035](0035-whole-novel-agent-translation.md)，修正 [ADR 0043](0043-content-refusal-fast-fail-and-skip.md) 中跳过后的结果状态与校验范围。
- 日期为 2026-12-12。

## 背景

ADR 0043 写明跳过后结果为 `partial`。迁移前的 `compute_merge` 已按未跳过的块计算发布状态，再将跳过块回填原文。Go 端到端测试 `TestJobE2EContentRefusalFailsFastThenSkipCompletes` 也要求阅读器得到 `complete`。现有阅读器和导出入口只接受已完成的 v2 结果。若一律改为 `partial`，用户确认跳过后仍无法取得已通过的译文。

只检查活跃块的合并报告还有一个漏洞。若计划里两个块使用同一个片段 ID，跳过任一块就会让另一块通过校验，投影却只能保留其中一段。

## 决策

- 保留现有 IPC 和结果状态的语义。用户明确跳过的被拒块以原文回填，不需要模型译文和审查。任务快照的 `skipped_chunks` 和跳过计数保留这项区别。未处理的拒绝仍阻塞相应块。
- 跳过前必须存在于计划和拒绝清单。整批 ID 用一次清单替换移入跳过集合，持久化成功才解除内存标记。提交失败可以重试。所有块都跳过时拒绝发布。
- 译文质量和审查只针对未跳过的块。回填后按完整计划执行片段去重、可解析性、页行覆盖与顺序校验。仍有无效片段时禁止发布。
- 其余块全部通过、整体复核和合并校验通过，才能写入 `complete` 的正式结果。这里的完成指用户选定的翻译范围已通过。回填的原文没有经过翻译。v1 缓存的 `partial` 回退规则不变。

## 验证

`TestSkipChunksCommitsAsOneBatch` 检查重复选择、提交失败与重试条件。`TestPublishRejectsOverlappingChunks` 分别跳过前块、后块或不跳过，三种情况都必须报告同一重复 ID。`TestMergeCannotLoseUnprojectableSegments` 检查无法投影的 ID。现有整篇端到端用例继续覆盖原文回填和阅读器结果。
