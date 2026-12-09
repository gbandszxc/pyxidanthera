# ADR 0058：模型传输与 Agent 内核改为 Go 自写

- 状态：已接受
- 日期：2026-12-09
- 取代：[ADR 0034](0034-rig-agent-kernel-and-rust-toolchain.md) 中「使用 Rig 通用 Agent 内核」的依赖决策
  与 Rust 工具链部分；**保留** [ADR 0035](0035-whole-novel-agent-translation.md)、
  [ADR 0036](0036-translation-runtime-guard-and-continuation.md)、
  [ADR 0038](0038-translation-review-convergence.md)、
  [ADR 0041](0041-ruby-annotation-policy-decoupling.md)、
  [ADR 0043](0043-content-refusal-fast-fail-and-skip.md) 的翻译行为决策
- 关联 ADR：[ADR 0020](0020-translation-api-formats.md)（三协议）、
  [ADR 0021](0021-translation-session-header.md)、
  [ADR 0023](0023-translation-timeout-setting.md)、
  [ADR 0025](0025-translation-streaming.md)、
  [ADR 0030](0030-translation-stream-preview-and-usage.md)、
  [ADR 0032](0032-translation-thinking-params-per-format.md)、
  [ADR 0033](0033-translation-dynamic-output-cap-and-default-thinking.md)、
  [ADR 0037](0037-translation-preview-ownership-and-stability.md)、
  [ADR 0050](0050-aimd-concurrency-and-stream-idle-watchdog.md)、
  [ADR 0051](0051-dispatch-scan-subagent.md)
- 规格：[SPEC](../SPEC.md) §4.3 / §7.3

## 背景

旧 Agent 内核把三协议 wire、工具调用循环与部分运行层能力交给第三方 Rust 框架，
项目只保留 HTTP、凭据、端点、超时、代理与错误脱敏。迁移到 Go 后存在两个选择：

1. 在 Go 生态寻找等价框架，把三协议与工具循环继续外包；
2. 自写三协议 wire 与工具循环，把行为规格固定在自己的测试里。

项目对模型接口的约束非常具体：三种协议的事件形状、思考增量、工具参数增量、推理项
回放、用量落点、结束原因、端点整体重写、opencode 会话头、系统代理、禁重定向、
单请求超时、流间空闲看门狗、失败分类与脱敏文案都必须逐字保持。任何框架都会引入
第二套默认值；而旧实现的 wire 规格已经由协议一致性测试与端到端测试固定，可直接
作为 Go 实现的规格书。

同时，Agent 运行层（调度、预算、压缩、恢复、检查点、事件）本来就是项目自有逻辑，
不应依赖框架的 memory / session 目录。

## 决策

### 1. `internal/llm`：自写三协议 wire

- 支持 **Chat Completions**（默认）、**Responses** 与 **Anthropic Messages**。
- 编码：请求体、系统提示、消息、工具定义、工具结果、思考参数、输出上限、扩展 JSON
  按协议归一化；端点可从基址或当前协议的完整端点推导，等价旧 `completion_url` 规则
  （剥已知后缀、按当前协议拼接、空路径补 `/v1`）。
- 解码：SSE 帧解析、正文 / 思考增量、工具调用分片、tool call ID 与结果配对、
  用量、结束原因、流内错误；Responses 的推理项在下一轮按原样回放；Anthropic 的
  thinking 块在工具循环中重建。
  Command Code Reflection 的 Chat 助手历史消息按网关要求回传 `reasoning_content`。
  Agent 续跑历史保留最终助手消息的推理、签名和协议原生输出项。
- 统一事件流：`internal/llm` 输出协议无关的增量与完成事件，Agent 内核与翻译 Job
  共用；不把任何协议特有字段泄漏到业务层。
- 传输：共享进程级 HTTP 客户端（连接池跨 Job / 块 / 重试复用），系统代理、
  单请求总超时、禁重定向、opencode 会话头、错误正文有界读取与脱敏；
  单请求总超时之外叠加响应体读取空闲看门狗（默认 60s，可配置）。
- 规格固定：三协议一致性测试、双轮工具循环测试、端点重写、会话头、watchdog、
  drop 流后释放连接等用例与旧测试逐项对应。

### 2. `internal/agent`：自建运行层

- 运行层自行实现：模型轮次循环、工具调用解析与结果回填、正常结束判定、调度、
  预算、上下文压缩、有限恢复、检查点、事件与存储。
- 调度器三级闸门：全局并发（AIMD 自适应）、单小说子任务并发、同时活跃小说数；
  等待许可可被取消；压缩摘要同样经全局闸门。
- 预算：累计模型尝试预算（自动公式 `64 + 32 × 初始分块数` 或自定义）、
  手动追加、上下文窗口 / 输出上限 / 压缩阈值 / 近期历史 / 摘要目标。
- 压缩只在完整工具批次之间执行，保留 `assistant tool_call + tool result` 配对；
  摘要失败保留原记录并暂停；紧急截断只作为最后防线。
- 恢复：阶段检查点、`manifest.json`、资源版本、输入 hash、会话 journal；
  重启只把未结束 Job 标记为 `interrupted`，不自动发起付费请求。
- 资源：提示词、coordinator / translator / reviewer / scanner 角色、
  smart-translator skill 与参考资料通过 `go:embed` 编译期嵌入，运行时不依赖源码树。

### 3. `internal/translation`：整篇 Job 与工具集

- 保留 ADR 0035 的 Job 化模型、阶段、状态机、审查 / 返工 / 发布语义。
- 工具按角色白名单：
  - 主 Agent 16 个（加载资源、准备原文、读取块摘要 / 内容、提交扫描、冻结约束、
    派发扫描 / 翻译 / 审查、局部修订、读取审查摘要、合并草稿、记录整体复核、发布、
    重置阶段、查询任务状态）；
  - 翻译 3 个；扫描 3 个；审查 4 个。
- 子 Agent 默认一层；主 Agent 可派发扫描 / 翻译 / 审查，子 Agent 不再派生。
- 工具结果预算、`chunk_gate`、按块返工额度、内容拒绝快速失败与跳过、
  ruby 注释策略、语言策略与审查分级均沿用既有 ADR。
- 模型配置、API Key、高级 JSON、超时与端点由 `internal/translation` 组装后交给
  `internal/llm`；Key 不进入日志、错误文案或可序列化结构。

### 4. 明确不引入

- MCP 服务或客户端、自由聊天页面、外部插件、任意 shell。
- 向量库、嵌入模型、图片 / 音频 / PDF 处理能力。
- 第三方模型 SDK 的默认端点、重试、代理或会话目录。
- 本地 HTTP 服务、固定端口或额外后端进程。

## 理由

- **行为单一真相源**：三协议与运行层规格已由旧测试固定，自写实现可以逐项对照，
  不依赖框架版本节奏。
- **传输与凭据不分叉**：模型请求与 pixiv 请求共享系统代理、超时、脱敏与错误文案；
  框架自带的 HTTP 栈不会混入第二套语义。
- **持久化可控**：Job 目录、检查点、清理与防复活语义由业务拥有，适配「暂停 / 恢复 /
  清理 / 删除整棵目录」的产品行为。
- **语言统一**：迁移后不再需要为 Agent 保留第二套工具链或跨语言桥。

## 后果

### 正面

- 三种协议、工具循环、推理项回放、看门狗与用量解析全部在 Go 内可测试、可审计。
- 运行层与业务共享同一调度器、预算与事件模型；翻译行为决策保持不变。
- 无第三方 Agent 依赖，构建与发版不再受其 breaking change 影响。

### 负面 / 风险

- 自写 wire 需要长期跟随提供商字段变化；以协议一致性测试与真实端点验收兜底。
- Anthropic `redacted_thinking` 暂未建模；遇到该字段时按未知内容忽略，不影响主流程，
  但不等价于完整回放。
- 自写工具循环的边界（取消、预算耗尽、压缩失败、重复非法工具调用）需要持续回归；
  现有端到端用例覆盖主要路径。
- 旧框架的部分高级能力（若未来需要）不能直接复用，需要自行实现或另开 ADR。

## 替代方案

- **使用 Go 生态的通用 Agent 框架**：仍会引入第二套协议默认值、重试/代理/会话目录，
  且需要重新验证全部既有行为；不采纳。
- **只自写传输、继续使用框架的工具循环**：工具循环与运行层耦合最深，跨语言/跨框架
  边界反而增加状态同步成本；不采纳。
- **保留旧 Agent 内核作为边车进程**：重新引入第二进程、第二运行时与 IPC，违背单进程
  目标；不采纳。
- **直接调用各提供商官方 SDK**：端点、代理、错误脱敏与会话头仍要重写，且多套 SDK
  的流式事件形状不一致；不采纳。

## 验收与证据

- `internal/llm` 三协议一致性测试：同一请求在 Chat / Responses / Anthropic 下产生
  逐字段相同的事件序列；端点重写、opencode 会话头、watchdog、错误脱敏覆盖。
- `internal/agent` 运行时测试：工具调用后文本收尾、取消、预算耗尽、压缩保留配对、
  重复非法工具调用、AIMD 爬升 / 收缩、检查点恢复。
- `internal/translation` 端到端测试：整篇 Job 完成、暂停恢复、确认后继续、取消保留
  检查点、缓存清理递增世代、损坏 manifest 不发起请求、删除整棵目录、断线不冒充完成、
  输出截断缩块、两本小说并发与取消隔离。
- 真实模型端点与长篇参数校准仍属集中验收项（SPEC §13）。
