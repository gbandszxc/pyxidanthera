# Go 热点与回归验证

本次从 `29dd10f` 出发。目标是减少真实请求链路中的重复计算和 I/O，同时保持 IPC、用户文件布局及已通过译文的可读性。性能结论仅限下列输入。历史修复取自本地 Git，平台交互、外部服务与未经分析的状态没有全称保证。

## 范围与结果

- 分别计算 `main.go` 和 `internal/` 下所有非 `_test.go` 的物理行，含空行和注释。生产 Go 从 50,053 行到 48,420 行，新增 2,308 行、删除 3,941 行，净减 1,633 行（3.26%）。主要合并了任务启停与收尾、版本戳和产物访问、文件替换、字符串窗口及流式处理的重复实现。测试和文档另计，整个仓库未减半。
- 16 个基准中 5 个局部输入的中位数超过百倍。普通 5,000 行合并约 2.67 倍，完整模拟 Agent 流约 3.01 倍。未测整个应用的提速。
- Go 优化阶段的 17 个验收页通过。当时的跨平台验证为 `CGO_ENABLED=0` 下的 Windows amd64、Linux amd64、macOS arm64 与 amd64 主程序编译，未做签名、安装或异机运行。构建仍提示部分前端分块超过 500 kB。
- 后续桌面回归覆盖 19 个验收页。历史索引保留 179 个提交来源，其中 134 条有可重复的行为检查，4 条保留为平台验证，41 条所属实现已退役。

## 复现

在仓库根目录用 PowerShell 执行。离线测试使用合成文本、内存凭据、临时目录和回环测试服务。

```powershell
.\dev.ps1 test
.\dev.ps1 check
.\dev.ps1 test-ui
node frontend/tests/run.mjs
Push-Location frontend
bun --no-env-file x vue-tsc --noEmit -p tests
Pop-Location
bun --no-env-file test ./scripts/release.test.ts
.\scripts\test-dev.ps1
go mod tidy -diff
go mod verify
go vet ./...
go test -race -p 4 -count=1 ./...
go test -p 1 -cpu=4 -run '^$' -bench . -benchmem -benchtime=500ms -count=5 ./internal/agent ./internal/translate ./internal/translation ./internal/creds ./internal/llm
```

发布配置测试在临时目录构造模拟文件，按 [Bun 环境变量说明](https://bun.com/docs/runtime/environment-variables) 禁用环境文件，不签名。开发脚本测试经 PowerShell 语法树提取仓库中的实际函数，替换外部进程、监听者和 HTTP 查询。PowerShell 7 和 Windows PowerShell 5.1 各通过 49 种组合，未终止任何真实监听者。

普通 `go test` 自动执行所有模糊目标的种子。逐个继续搜索可用以下命令，按需调整每个目标时间。

```powershell
foreach ($pkg in 'agent','creds','llm','textutil','translate','translation') {
    $path = "./internal/$pkg"
    $targets = go test -list '^Fuzz' $path
    if ($LASTEXITCODE) { throw "无法枚举 $pkg" }
    foreach ($name in $targets) {
        if ($name -notmatch '^Fuzz\w+$') { continue }
        go test -run '^$' -fuzz ('^' + $name + '$') -fuzztime=60s -parallel=2 $path
        if ($LASTEXITCODE) { throw "$pkg/$name 失败" }
    }
}
```

这次对 12 个目标各运行 60 秒，累计 8,383,288 次执行。对协议分帧、推理历史、流式隐私和预算边界另跑一轮，累计 1,634,557 次执行。这些是运行次数，包含重复或变异输入。另用固定随机源对比基线原文准备和切块逻辑，1,500 个样本未发现差异。差分时通过临时 Go overlay 加入旧函数，未把两份实现同时保留在仓库中。

## 桌面回归（2026-12-12）

Windows x64 上的 19 个验收页在开发构建和带入口 CSP 的生产构建各通过 19/19。Go 离线测试、竞态检测各通过 28 个含测试的包。前端、验收页分别做类型检查。浏览器使用真实 Vue 组件、Material 控件、DOM 和 CSS，接口来自合成数据或可控的 MyGo 调用。只跑部分页面可在 `node frontend/tests/run.mjs` 后传入页面名，开发构建另加 `--dev`。验收页不进入发行包。

| 被反例推翻的假设 | 回归判据 |
|---|---|
| 同一文件路径或记录下标代表同一次操作 | 搜图 A→B→A 只接受最后一次请求。历史重排保留所选记录，删除前的快照不能把它加回来。失败缩略图只在重读后重试。 |
| 页签或进度事件会带回完整的翻译计划 | 进度事件只带计数。已有同块数计划沿用真实 ID，细分后打开预览按需补读计划。只改变跳过计数也要失效缓存，另一篇小说不回源。 |
| 旧请求结束时可以无条件写结果和清忙碌状态 | 模拟账号并发刷新、跨作品评论迟到、预览强制刷新前后成功及失败。只有当前请求能更新对应界面，根评论与回复分开提交。 |
| 重新显示同一图片一定会再收到加载事件 | 重置相同地址时验证图片重新完成解码。双页入口按所属跨页对齐，末页允许单张。 |
| 原生关闭事件一定先于下一次打开 | 取消再打开时主动派发上一轮关闭事件，确认目标不丢失，重复确认只提交一次。 |

- Windows MyGo 开发版用 WebView2 核对菜单唤出和收起、连续退出请求与取消、搜索快捷键及输入。修改验收页时该页重跑，桌面端打开的对话框保持。登录由本机使用者手动确认。在线测试验证指纹和公开接口的匿名对照，不能据此推断账号行为。
- 浏览器还检查了不同窗口下的阅读器、系列底栏与翻译浮层。浮层在 884×625、1184×965 视口中高 500 像素，在 664×465 中高 369 像素。导航与搜索历史两页另连续运行四轮。
- 已合并重复的生产设置测试入口，移除对固定表情总数的断言与无激活的重复挂载。对旧依赖、旧平台脚本和模板写法只保留历史索引。系统菜单、签名授权、安装升级的人工边界见 `TODO.md`。

## 性能测量

在 Windows 11 / amd64、Ryzen 7 7840H、Go 1.27.4 上，按基线、新版、新版、基线顺序运行，每轮每项 5 次。两版使用相同的五个基准文件。下表按每列 10 次样本的中位数统计，偶数个样本取中间两数的均值。加速比为基线时间除以新版时间，另列两次独立对照的加速比，便于观察波动。B/op 是累计分配量，不代表进程峰值。

| Benchmark | ns/op，前 → 后 | 加速比 | 正序 / 反序（倍） | B/op，前 → 后 | allocs/op，前 → 后 |
|---|---:|---:|---:|---:|---:|
| `AgentStream` | 18,855,753 → 6,264,868.5 | 3.01× | 3.00 / 3.00 | 17,149,371.5 → 5,940,504 | 90,293.5 → 73,973.5 |
| `TokenWindows/summary` | 1,872,258.5 → 3,662 | 511.27× | 524.94 / 509.83 | 991,627.5 → 4,096 | 19 → 1 |
| `TokenWindows/history` | 4,373,682 → 57,954.5 | 75.47× | 74.38 / 79.09 | 2,232,837 → 24,576 | 40 → 1 |
| `MergePages/novel` | 2,043,357.5 → 764,297.5 | 2.67× | 2.68 / 2.58 | 1,669,292 → 1,002,105 | 149 → 36 |
| `MergePages/long-line` | 164,853,450 → 321,408.5 | 512.91× | 515.87 / 500.61 | 1,332,089,217 → 3,525,649 | 846.5 → 8 |
| `ValidateDraft/100` | 143,465 → 13,592.5 | 10.55× | 10.71 / 8.02 | 38,103 → 6,696 | 934 → 4 |
| `ValidateDraft/3000` | 29,652,043.5 → 453,753 | 65.35× | 82.13 / 46.83 | 1,170,318.5 → 213,152 | 27,083 → 10 |
| `ValidateDraft/10000` | 384,257,925 → 1,795,196.5 | 214.05× | 261.45 / 160.33 | 4,383,948 → 819,841 | 90,220 → 34 |
| `PrepareSource/novel` | 16,748,912.5 → 5,883,780.5 | 2.85× | 4.28 / 1.96 | 9,734,588.5 → 4,962,005.5 | 70,828 → 45,645 |
| `PrepareSource/short-pages` | 16,964,340.5 → 2,147,241 | 7.90× | 10.30 / 5.25 | 3,319,041 → 1,669,577 | 69,523 → 29,498 |
| `PrepareSource/long-line` | 19,893,371.5 → 5,798,858.5 | 3.43× | 4.48 / 2.39 | 15,638,618.5 → 3,850,152.5 | 1,662.5 → 977 |
| `JobStatus/pending` | 142,021,137.5 → 2,009,252 | 70.68× | 62.76 / 74.54 | 7,668,162 → 142,192 | 47,427.5 → 958 |
| `JobStatus/reviewed` | 264,194,150 → 115,406,222.5 | 2.29× | 2.09 / 2.52 | 9,465,490 → 2,224,496 | 60,934 → 21,626.5 |
| `ChunkPayload/typical` | 10,533 → 15.525 | 678.45× | 671.34 / 665.45 | 5,384 → 16 | 11 → 1 |
| `ChunkPayload/mixed` | 58,126.5 → 48.53 | 1197.74× | 1200.57 / 1209.12 | 50,880 → 96 | 70 → 1 |
| `IdleReader` | 212,622 → 77,224 | 2.75× | 2.53 / 2.85 | 820,287 → 66,247 | 34 → 10 |

- Agent 输入为 4,096 条双字增量加终帧，经过进程内模拟流、协议解码、预览与运行循环。摘要与历史截取同一段重复 8,192 次的混合文本，预算分别为 1,200 与 8,192。
- 合并对照为 5,000 行 × 30 字，以及一行 768 段 × 1,500 字。后者跨 384 块，旧实现反复复制增长中的整行。草稿校验在同一块内使用 100、3,000、10,000 个单字片段。原文准备分别为 5,000 段带注音文本、5,000 个换页符和 40 万字长行。
- Job 状态扫描在真实临时目录读取 64 个块、256 个术语。待译目录能跳过大量缺失文件，已审目录仍需读取并校验。两个场景都在计时内断言计数。
- 凭据分片只截取已有的 1,800 字节 ASCII 或 14,400 字节混合文本，未测系统凭据库。空闲看门狗从内存消费 768 KiB。所有输入均为合成数据，未测外部请求、模型生成、界面帧率或整个任务的提速。

可在独立的临时目录重建对照，不覆盖工作区文件。

```powershell
$bench = @('internal/translate/pipeline_test.go', 'internal/translation/progress_test.go', 'internal/agent/window_test.go', 'internal/creds/shards_test.go', 'internal/llm/stream_properties_test.go')
$base = Join-Path ([IO.Path]::GetTempPath()) ('pyxi-bench-' + [guid]::NewGuid())
git archive --format=zip --output="$base.zip" 29dd10f go.mod go.sum internal
Expand-Archive -LiteralPath "$base.zip" -DestinationPath $base
foreach ($f in $bench) { Copy-Item -LiteralPath $f -Destination (Join-Path $base $f) }
foreach ($root in $base, $PWD.Path, $PWD.Path, $base) {
    go test -C $root -p 1 -cpu=4 -run '^$' -bench . -benchmem -benchtime=500ms -count=5 ./internal/agent ./internal/translate ./internal/translation ./internal/creds ./internal/llm
    if ($LASTEXITCODE) { throw "基准失败 $root" }
}
```

## 不变量与证明范围

下面的推导只适用于列出的模型和前提。穷举能证明有限域上的断言。并发压力、差分和模糊测试只提供观测证据。未使用定理证明器验证整个程序。

### 求解器检查

[SMT-LIB 模型](proofs/go-invariants.smt2) 把估算与截取、自动预算、输入余量、审查分区、任务控制、阶段版本、UTF-8 分片进度和额度追加各写成一个反例公式。Z3 5.5.0 分别检查八个公式及其析取，均得到 `unsat` 并生成证明项。建模时先对旧公式求解，得到 `n=134217726` 的 32 位回绕和 `old=18446744073709551615` 的失效重置反例。阶段版本的证明前提是成功前已排除下游槽溢出，存储失败时不提交状态。测试中保留了这些边界输入。

求解器使用手工转写的模型，未对 Go 源码、磁盘和运行时自动生成验证条件。`unsat` 的含义和断言作用域见 [Z3 Guide](https://microsoft.github.io/z3guide/docs/logic/basiccommands/)。Z3 仅用于单独复核，可用本机 `z3 docs/proofs/go-invariants.smt2` 或运行以下命令。

```powershell
$env:PYTHONUTF8 = '1'
uv run --no-project --with z3-solver python -c '
import z3
z3.set_param(proof=True)
formula, = z3.parse_smt2_file("docs/proofs/go-invariants.smt2")
for i, obligation in enumerate([formula, *formula.children()]):
    solver = z3.Solver()
    solver.add(obligation)
    result = solver.check()
    if result != z3.unsat:
        raise RuntimeError(result)
    print(i, result, solver.proof().decl().name())
'
```

### 长度、预算与分片

1. 对合法 UTF-8 字符串，ASCII 码点权重为 1，其他为 4。记总权重为 `q`，未饱和估算为 `ceil(11q/40)`。在应用允许的输入范围内中间值能以 uint64 表示。对于整数预算 `b`，适配条件等价于 `11q ≤ 40b`，也即 `q ≤ floor(40b/11)`。每个码点成本严格为正，遍历过程中余额单调递减，首个放不下的码点之前即最长前缀。反向扫描对后缀同理。该估算用于窗口管理，不能预测提供商的实际分词。
2. 自动调用上限为 `min(64 + 32n, 2³²−1)`。对 uint32 块数 `n`，加乘结果小于 2³⁸，先在 uint64 内完成，再饱和。函数单调且至少为 64，无法误入 0 表示的无限制分支。`FuzzBudgetBounds` 还比较扣除安全余量后可容纳的输入边界。
3. 登录态序列化产生合法 UTF-8。分片上限 `L ≥ 4`，超长时从第 `L` 个字节偏移回退至码点起点，至多退 3 字节。剩余长度每步至少减少 `L−3`，相邻切片首尾相接且不相交，归纳可知拼接恰为原文。`FuzzShardBoundaries` 同时检查再多放一个码点必超限。真实凭据写入采用 2400 字节，测试替身不会读取系统凭据。
4. 正基础额度 `b`、已用 `u` 和累计追加 `e` 均为 uint32。剩余为 `max(0,min(2³²−1,b+e)−u)`。对非负数，饱和相加满足交换律和结合律。单次追加 `g` 的余额增量在 `[0,g]`，两次成功追加交换顺序不改变余额。该模型假定写入串行且保留实际消耗，未覆盖磁盘故障或进程在检查点间崩溃。`TestBudgetRestartConservation` 另测旧自动上限升级、超额、连续重建和极值。

### 翻译判定与重建

- 记 `D` 为草稿存在、同块、版本有效且校验通过。`R` 表示审查存在、同块、对应当前草稿版本且阶段有效。`M` 表示草稿标记待修，`B` 表示审查要求返工或含阻断项。则 `W = D ∧ (M ∨ (R ∧ B))`，`P = D ∧ R ∧ (verdict=pass) ∧ ¬W`。因此 `P ∧ W` 恒假。对未跳过的块，待翻译 `¬D`、待返工 `W`、待审查 `D ∧ ¬W ∧ ¬P`、通过 `P` 两两互斥且覆盖所有情况。未知裁决不能通过。
- 对任何页，从它所依赖的块集合取“至少一块未通过”的逻辑或。逻辑或可交换、可结合、幂等，所以遍历顺序不会改变结果。`TestReadyPageIntersection` 同时验证两页共享中间块时的 8 种通过组合及反向顺序。
- 原始段 ID 必须唯一、能解析且由规范的页、行、序号组成。切块与细分保留原段 ID。按数值三元组排序后，同一页同一行的部分连续，按序连接即原始顺序。逐段写入总复制字节不超过输出大小的常数倍。`MergePages` 仅负责投影，发布入口另外拒绝无法解析的 ID 和跨块重复段，包括用户跳过的块。完成判定按当前计划、草稿和审查阶段戳、整体复核及正式页行检查，有效冻结术语用于语言校验豁免。
- 对计划锁内的成功写，先持久化再更新内存 ID。读取仅返回副本，失败写不应改变缓存。前提为同一 Job 只使用本实例的计划写入口，外部程序同时改写缓存文件不在证明内。

### 抓取与流式传输

- 对已取消的抓取任务，取消标记单向变化。暂停、恢复、取消与完成在同一个任务锁内更新，取消时解除等待，后续暂停无法重新创建等待通道。唤醒只是复检信号，等待者在锁内读取最新状态。模型不保证外部网络或 SQLite I/O 一定成功。
- 看门狗用无缓冲通道交替传递 A、B 两块内存。读方消费完 A 才会接收 B。B 的接收与发送完成同步，写方在发送 B 返回后才重用 A。因此重用 A 的写发生在读完 A 之后。反向同理。该结论依赖无缓冲通道、串行读取及底层 Reader 遵守缓冲区生命周期。超时与主动关闭经同一 `sync.Once`，取消和关闭最多各一次。
- 每个协议内调用序号首次出现时获得连续索引。开始和结束标志只能从假转为真，结束前补发开始，关闭后忽略重复结束事件。Agent 按归一化索引存放完整参数，因此完成顺序不影响执行顺序。此处模型针对单个流的工具序号，跨请求的外部副作用没有恰好一次保证。

### 可重复的有限检查

| 入口 | 输入域 | 比较对象 |
|---|---|---|
| `TestDraftIDSequences` | 4 种 ID、长度 0 到 5，共 1,365 个序列 | 独立计数、首次出现顺序与问题定位 |
| `TestReviewStateSpace`、`TestReviewGateAgreement` | 256 个布尔组合，另有 27 个裁决、严重度、版本组合 | 单块判定、可读页、发布状态 |
| `TestPhaseResetSequences` | 7 个操作的全部长度 5 序列，共 16,807 个 | 独立的 5 组版本计数器 |
| `TestControlSequences` | 暂停、恢复、取消的全部长度 6 序列，共 729 个 | 每一步的暂停与取消标记 |
| `TestOutputCapPowerSet` | 4 种格式或模型、8 种别名子集、3 档输入，共 96 个 | 输入不变、归一化幂等、显式上限优先且字段唯一 |
| `TestDefaultHeadersRespectOverrides` | 当前 10 个默认字段的 1,024 种覆盖组合 | 大小写、顺序、重复补全、调用方副本 |
| `TestStreamPrefixes` | 三协议六段固定流的全部完整帧前缀 | 完成信号之前不得交付终态与回放项 |
| `TestContinuationActionPriority`、`TestContinuationStopSequences` | 128 种待办 × 两种工具调用状态，另有 4⁶ 个六步前缀 | 下一动作、空转和无增长停止条件 |
| `TestResponsesTerminalCalls` | 3 种索引 × 16 种开始与结束事件子集 | 仅终帧携带调用或重复回放时，每个工具仅执行一次 |
| `TestBoundSubmissionScopes` | 3 种绑定块 × 3 个工具 × 6 个错误 ID | 错块提交应在写入前被拒绝 |
| `TestCancellationAcrossStates`、`TestConfirmRequiresAwaitingState` | 10 种状态 × 内存或磁盘 × 重复取消，9 种非等待状态 | 已完成任务不能改成已取消，迟到确认不能唤醒任务 |
| `TestBudgetGrantsConserveTotal` | 1、4、12 个并发追加，在线与离线两条路径 | 成功额度之和与内存及持久化值一致 |
| `TestSkipChunksCommitsAsOneBatch` | 单块、重复、多块乱序 × 成功或写入失败 | 跳过集合去重，拒绝集合和磁盘一致，失败保留原标记 |

### 从反例到回归

| 原先可触发的输入 | 影响与修正 | 证据 |
|---|---|---|
| 50 个非 ASCII 字符 | 浮点向上舍入得到 56，整数公式为 55 | `FuzzTokenWindows` |
| 134,217,726 块 | 旧公式变为零。此为算术层反例，超过应用输入规模 | `FuzzBudgetBounds` |
| 一条需反复缩短的工具结果或初始上限内的短结果 | 重复计数或过早停止，现按实际节省量和唯一消息计数 | `TestEmergencyTruncateBelowInitialCap` |
| 普通行或章节凭空出现注音 | 旧校验放行，现要求数量及结构一致 | `FuzzRubyConservation` |
| 已细分左块再次细分，新叶编号大于右块 | 按分配编号会把右块排在前面，现按原始行内序号拼接 | `FuzzMergeSplitLine`、`TestPreparePreservesSplitPlan` |
| 审查错放、过期、待修标记与通过裁决并存 | 文件身份和阶段判定统一，阻断项不可发布 | `TestArtifactChunkIdentity`、`TestReviewStateSpace` |
| 结果标成 complete 但页面过期，或分块重叠 | 收尾按当前产物重建投影并检查身份与内容 | `TestCompletionRejectsStaleArtifacts`、`TestPublishRejectsOverlappingChunks` |
| 阶段版本损坏、为零、到达 uint64 上限或无法落盘 | 旧实现覆盖损坏文件或报告重置成功，现拒绝并保留旧文件 | `TestPhasePersistenceFailures`、`TestZeroStampNeverAccepted` |
| 取消后暂停，或被唤醒前已再次暂停 | 旧状态可同时取消和暂停，或错误放行。现统一串行控制并复检 | `TestControlSequences`、`TestWaitIfPausedRechecksAfterResumeAndRepause` |
| Windows 目标是目录，原子替换失败 | 失败重试可能删除原目标。现在保留目标并报告失败 | `TestAtomicWritePreservesDirectoryOnFailure` |
| 删除标记大小写变种、尾随空格或点 | 拒绝路径别名，列目录也逐级检查。无法排除其他进程在检查与打开之间替换文件 | `FuzzJobPaths`、`TestRejectsEscapePaths` |
| SSE 数据后紧跟无前缀 JSON 错误、空事件后跟正常帧 | 分帧后独立识别错误并清除空事件名 | `TestInBandErrorBoundaries`、`TestEventNameEndsAtBlankLine` |
| 超时后调用 Close | 旧读者取消及关闭各两次，现共用一次释放 | `TestIdleReaderLifetime` |
| Anthropic 起始块给出完整 input，Responses 结束帧补足参数或重复到达 | 执行层可收到空值、半截参数或重复事件。现复用解码器终值 | `TestAnthropicToolArguments`、`TestResponsesToolArguments` |
| 同时提供两种输出上限、关闭思考后进入审查 | 去除冲突别名，降低强度时不重新开启思考 | `TestOutputCapPowerSet`、`TestReviewNeverEnablesDisabledThinking` |
| 模型最终回复带合成隐私标记 | 诊断日志旧路径带入内容，现只记长度，历史仍保留完整消息 | `FuzzStreamPrivacyAndReplay` |
| 收到响应后连接重置 | 不再当作请求未发出，避免未知结果自动重放 | `TestResponseErrorsNeverBecomeUnsent` |
| 数值为 1.5、NaN 或 2⁶⁴ | 拒绝非整数和超出范围的协议字段 | `TestUnsignedValuesStayIntegral` |
| 会话失效后旧请求迟到，或多个等待者之一取消 | 旧结果不回填，取消与可变上下文按调用方隔离 | `TestSessionCacheLateResponse`、`TestSharedSessionCancellation`、`TestSessionCacheReturnsIndependentContext` |
| Responses 只在终帧出现调用 | 从终帧补全调用并保持调用标识，重复结束不覆盖已确认参数 | `TestResponsesTerminalCalls`、`TestResponsesToolArguments` |
| 基础上限 64、追加 3、已用 67 次，重启后余额为 3 | 恢复实际消耗，内存和磁盘余额都为 0 | `TestBudgetRestartConservation` |
| 离线并发追加 1、2、3、4，曾只保留 1；清单写失败也会追加 | 同一任务串行，先提交后生效，检查点保留主任务消耗 | `TestBudgetGrantsConserveTotal`、`TestBudgetCommitFailureAndCheckpoint` |
| 约束重置后仍视为冻结，或产物版本到达 uint64 上限 | 按阶段戳开放重扫，保留旧锁定译名，版本不回绕 | `TestConstraintResetAllowsRescanAndKeepsTerms`、`TestArtifactVersionsCannotWrap` |
| 重复段的一侧被跳过，或段 ID 不能投影 | 全计划校验防止缺段仍能发布 | `TestPublishRejectsOverlappingChunks`、`TestMergeCannotLoseUnprojectableSegments` |
| 取消已完成任务、迟到确认、清单提交失败时解除拒绝 | 保持终态，确认只针对等待态，整批跳过提交成功才解除拒绝 | `TestCancellationAcrossStates`、`TestConfirmRequiresAwaitingState`、`TestSkipChunksCommitsAsOneBatch` |
| 默认整件重复下载三页作品，跳过计数为 1、总数为 3 | 预取成功的单作品按页计跳过，用户全集和重试仍按作品计 | `TestIllustSingleDownloadsSelectedPages`、`TestIllustUserAndRetrySkipByWork` |

## 历史修复索引

在基线 `29dd10f` 的 636 条非合并提交中，按提交标题识别 179 条修复。每个短哈希只列一次。一个提交可能修复多个问题，表中按已核对的行为归类，不能按提交数推算缺陷总数或行覆盖率。另有 19 条标题包含“修复、修正、修补、勘误、解决”但不以 fix 开头的候选，含文档与发行说明，未混入分母。

```powershell
git log 29dd10f --no-merges --format='%h%x09%s' | Where-Object { $_ -match '\tfix(\(.*?\))?:' }
```

- **性质** 134 条。原有 95 条加 39 条界面修复。每条至少有一项现行行为可通过参数组合、操作序列、变形或模糊测试复查。浏览器只覆盖所列样本，不代表所有像素和平台均已验证。
- **平台** 4 条。另记真实系统或打包证据，Windows 结果不外推到 macOS。
- **替换** 41 条。相关路径已退出当前技术栈，不再列为待补用例。

### MyGo 迁移后的 20 条修复

以 `63542bd..29dd10f` 为界。Go 测试名可用 `go test ./internal/<包> -run '^测试名$'` 运行。未带目录的 TypeScript 文件位于 `frontend/tests/`。

| 修复提交 | 分类 | 保留语义和边界 |
|---|---|---|
| `29dd10f` `6a7db47` | 性质 | `scripts/release.test.ts` 核对隔离的本地签名来源、CI 配置、更新目标和 Intel 运行器。未签名或实际调度。 |
| `5c58a25` | 性质 | `TestPreferencesDoesNotReadSystemCredentials` 交叉验证凭据组合、可用性、完整读取前后。macOS 真实弹窗次数待验。 |
| `dadddba` `3c9bdf9` | 性质 | `workspace.ts`、`maintenance.ts` 让旧对话框的关闭事件迟到多次，保留新确认目标。 |
| `acac055` | 性质 | `TestLocalImageRegistrationFollowsFileIdentity` 覆盖扩展名、转义和替换。维护目录有 `TestMaintenanceSymlinkBoundary`，原生交互仍需实机验证。 |
| `61f1277` | 性质 | `TestUnknownOutcomePreservesDraftAndPreviewTracksReset` 将未知请求与阶段重置组合，保护未受影响的草稿和预览。 |
| `556352c` `774e199` | 性质 | `FuzzStreamPrivacyAndReplay`、`FuzzChatReasoningHistory` 对比消息历史、推理及日志。 |
| `ce8792b` | 性质 | `security-lifecycle.ts` 控制校验完成次序，分别注入登录、访客、失败。 |
| `d0bd5ce` | 性质 | `scripts/test-dev.ps1` 离线交叉验证单个或重复监听者、命令行、源码、清单和失败文案。 |
| `c05a7c1` | 性质 | `TestInstalledDataIndependentOfExe` 变换安装目录，数据根保持不变。 |
| `fb2171b` | 性质 | `TestLogRotationBoundaries` 覆盖轮转阈值前后和多次写入。 |
| `a2bf826` | 性质 | `TestThirdPartyWindowIsolation` 交叉验证窗口选项，`TestMintWindowOptionsAreVisibleAndNotFocused` 检查实际调用。平台焦点需实机验证。 |
| `99b0a08` | 性质 | `TestControlSequences`、`TestWaitIfPausedRechecksAfterResumeAndRepause`、`TestTaskStateAcrossStartAndFinish` 覆盖命令顺序、唤醒、落库。 |
| `819e192` | 性质 | `TestClientPublication` 交叉验证并发度及初始化成功、失败和注入。 |
| `0079b5a` `7a463e3` | 性质 | `TestOutputCapPowerSet`、`TestStreamPrefixes`、`FuzzStreamPartitions` 和既有多轮回放用例。 |
| `8036929` | 性质 | `TestMigrationShardBoundaries`、`FuzzShardBoundaries` 使用内存凭据。未操作真实账户。 |
| `03107e2` | 性质 | `TestDefaultHeadersRespectOverrides` 穷举已有头子集，验证顺序、幂等和副本。实际线上字节序不在离线范围内。 |

### 迁移前的修复

| 修复提交 | 分类 | 保留语义和边界 |
|---|---|---|
| `4e7919b` `5e070af` | 性质 | `search-history.ts` 以真实 CSS 列数构造单项、整行、多一项、多行加尾项，核对降序前缀和全量展开。`navigation.ts` 在窄窗核对缩略图与顶栏。 |
| `d7459f2` `901ba60` | 性质 | `author-follow.ts` 在两种宽度下展开多行简介，收起按钮与正文首行对齐且不相交，焦点往返。`navigation.ts` 跨来源比较相似度。 |
| `073cb02` `1d702f2` | 性质 | `search-history.ts` 核对实际点击命中、长历史内部滚动、删除与刷新交错、搜索 A→B→A 后旧成功及旧失败、详情往返不重复搜索。 |
| `a96a1ea` `61d2943` | 性质 | `account-settings.ts` 覆盖两个密钥字段的聚焦、不同账号下的菜单键盘循环与多种关闭方式。登录异常另见 `security-lifecycle.ts`。 |
| `830aa83` | 性质 | `navigation.ts` 在 680×1000 与 1000×680 下分别挂载作品页，根容器始终占满视口，作品区仅在竖屏纵排。未模拟系统最大化。 |
| `c84997c` `e962290` `b5c7e1f` `823a70a` | 性质 | `translation.ts` 对照视口高度、侧栏及左右偏移，反复切换四个页签检查顶部、高度与滚动位置。未测所有系统缩放比。 |
| `aa0620d` `1bc3a8e` | 性质 | `navigation.ts` 覆盖深链、来路栈逆序返回及窄屏定位。作者资料的全部尺寸另需验收。 |
| `ae0e2c0` `446e522` | 性质 | `search-counts.ts` 请求中从四列切到五列再到七列，搜索与排行旧响应倒序迟到。 |
| `7edc75d` `c8aa5f9` `391fe24` | 性质 | `workspace.ts` 变换译文状态和作品 ID，核对禁用与提示，覆盖三类任务删除的可达名、取消、迟到关闭与防重。`maintenance.ts` 验证设置保存失败与重试。未逐个核对历史五个弹窗。 |
| `8724b8e` `94e661c` | 性质 | `detail.ts` 验证阅读器在正文、输入框、滑杆、弹窗与组字时的按键归属。`startup-viewer.ts` 验证重试、焦点返回、单页滚轮及全屏切换。 |
| `232d52a` `7d0489f` | 性质 | `account-settings.ts` 在五种色板和明暗模式间切换，核对预览、取消恢复与前景背景对比度。 |
| `c545ea3` | 性质 | `TestBrowseUserFollowOrchestration` 交叉验证关注与取消、配置、模拟失败和后续调用次数。真实第三方验证未运行。 |
| `80065e2` | 性质 | `TestParseDetailSeriesOrderUsesOrderField` 交叉验证两种详情、两种 ID 表示、缺失和冲突的话序字段。 |
| `dc3aea3` | 性质 | `TestConnectionIndependentOfSyncScope` 交叉验证八种同步范围与有无远端备份。`security-lifecycle.ts` 核对连接按钮和探测条件。 |
| `a8aac99` | 性质 | `translation.ts` 改变等待确认时的计数，检查进度条隐藏。 |
| `c667caf` `1abf237` | 性质 | `search-counts.ts` 对七种总数拼接真实组件的所有显示页，比较原始序列及接口页调用。 |
| `c89baf6` | 性质 | `maintenance.ts` 覆盖 30 到 86,400 秒的边界与小数；`translation.ts`、`translation-tasks.ts` 模拟预览失效和逆序返回；`comments.ts` 检查同一评论防重及不同评论并发。 |
| `acf7db0` | 性质 | `search-counts.ts` 变换七种总数检查末页刷新，`security-lifecycle.ts` 另测列表迟到响应。 |
| `9a82aef` | 性质 | `FuzzRubyConservation`、`TestBudgetGrantsConserveTotal`、`TestBudgetCommitFailureAndCheckpoint`。另有 `TestJobE2EContentRefusalFailsFastThenSkipCompletes`。 |
| `5c906fc` `40a7738` `7965599` | 替换 | 旧更新器已由 ADR 0059 取代。`update.ts` 覆盖现行交互，旧网络回退细节不再适用。 |
| `f305e02` `bed3a0c` `a8264a8` | 性质 | `workspace.ts` 枚举三页的已存 × 已选 64 种组合及五种来源，核对按钮、全选和清空。 |
| `e5d2cf5` | 性质 | `security-lifecycle.ts` 让目录文本框呈现四种输入并取消选择，核对初始目录和内容保留。 |
| `7d9a7b1` `6ec930b` | 性质 | `FuzzDispatchIDs`、`TestConcurrentSplitKeepsAllDerivedChunks`、`TestReviewNeverEnablesDisabledThinking`。 |
| `6574c92` `b368a73` | 性质 | `TestCancellationAcrossStates` 与 `TestJobCommandIsolation` 检查内存、磁盘、终态、重复取消和跨任务隔离。排队退出和 panic 另有固定用例。 |
| `4009575` `010416a` `74a4f34` | 性质 | `TestConcurrentEventDelivery`、`FuzzWindows` 及 `translation-tasks.ts` 分别覆盖发送顺序、尾窗和过期事件。 |
| `49526f7` `4c912ce` | 性质 | `translation-tasks.ts` 覆盖两个 Job 的预览缓存、五种计数变化和完成或取消后的计时。 |
| `3d32553` `35a3558` `4dda6ef` `b6970fe` `e9176de` | 性质 | `TestTurnLimitContinuationGateAndMessage`、`TestContinuationStopSequences`、`TestContinuationActionPriority`、`TestProgressSnapshotCountsArtifacts` 覆盖主子轮次、空转、动作优先级与重置后的计数。 |
| `c438bc8` `d12573c` | 性质 | `TestReviewStateSpace`、`TestConcurrentReworkQuotas`、`TestReadyPageIntersection` 覆盖放行、返工、收尾。 |
| `7853a45` `d667975` `7b98c83` | 性质 | `TestBudgetRestartConservation`、`FuzzBudgetBounds`、`FuzzTokenWindows`、`TestEmergencyTruncateBelowInitialCap` 覆盖旧任务上限升级、饱和、删减和截断。 |
| `3dc80df` | 性质 | `TestNextDelayRetryAfterWinsAndOverMaxMeansPause` 穷举重试上限前后与服务等待时间边界，另测 `TestFailureClassRetryability`。未验证底栏未知页码。 |
| `e54e1e7` | 性质 | `search-counts.ts` 遍历三项结果的七个非空缺失子集，比较计数补齐前后的排序及请求批数。 |
| `b340ac7` | 性质 | `TestIncompleteStageLocalizesStuckPhase` 穷举 3 块的 8 种拒绝集合，只有待译块全部被拒才报告内容拒绝。启动合并还有固定测试。 |
| `6faf3af` | 性质 | `translation-tasks.ts` 交叉设置 640、820、1280 像素与短标题、长中文和连续拉丁字符，底栏任务与取消入口不重叠。 |
| `f395832` | 性质 | `TestIssuesViewSortsBySeverityThenChunkOrder` 对比三块的 6 种计划顺序及无计划回退，严重度、诊断内容与未解决集合不变。 |
| `3ca071c` `0365349` `138b012` `7658e1b` `2b83996` `776659b` | 性质 | `TestOutputCapPowerSet`、`FuzzStreamPartitions`、`TestStreamPrefixes` 覆盖输出上限、混合流、完成信号。上游服务超时和文案仍需单独验收。 |
| `b5e5ac4` | 性质 | `workspace.ts` 往返作者与相关推荐，核对插画详情复用。 |
| `36d5889` | 性质 | `loading.ts` 在三种页数和三种分级的组合中检查两类徽标并存。 |
| `19a7615` `caa73a7` `16078f6` | 性质 | `account-settings.ts` 改变账号、头像成败、显示名长度及侧栏开合次序，旧重试不覆盖新头像，头像维持正方形。 |
| `4a19c47` `8bfb594` `c772ef7` | 性质 | `detail.ts` 组合插画与小说系列的空、单条、多条目录和滚动位置，检查阅读器及系列页的底栏与正文交界。 |
| `74a6b28` | 性质 | `detail.ts` 覆盖明暗两种模式 × 五种色板 × 五种纸色，原文和译文均达到 4.5∶1 的最低对比度。 |
| `332355b` | 性质 | `comments.ts` 交叉检查根评论、回复及临界长度时的字数计数、文本表情、贴图与草稿归属。 |
| `4421364` | 性质 | `account-settings.ts` 用三种界面语言展开翻译设置并解析示例。`translation.ts` 与 `maintenance.ts` 均在生产 CSP 下重跑。 |
| `021a96b` | 性质 | `navigation-context.ts` 在页面注入的路由实例和模块实例不同时，验证多层导航与详情加载失败后的返回。 |
| `aef26bb` `0d8c623` | 性质 | `search-history.ts` 在三组分级数据间往返切换全局过滤，检查可见子序列、总量、请求次数和分页与搜索按钮的边界。 |
| `f929b36` `c2e2dbf` `9f5c21b` | 性质 | `startup-viewer.ts` 覆盖明暗占位、同地址重建、加载失败重试、单双页与奇偶尾页、全屏回落和连按导航。 |
| `a4a7b52` | 性质 | `TestSessionCacheLateResponse`、`TestSessionCacheUIDAndInvalidate`、`TestSharedSessionCancellation` 覆盖失效、超时和共享请求的独立取消。 |
| `d5e9938` `c514db4` | 性质 | `TestResponseErrorsNeverBecomeUnsent`、`TestHTTPRetryStatusRange`、`TestSessionHeaderDependsOnlyOnHost` 覆盖错误阶段与地址变换。 |
| `d9b69e4` | 性质 | `TestConstraintResetAllowsRescanAndKeepsTerms`、`TestFreezeConstraintsRequiresCompleteScansAndKeepsExistingTerms` 覆盖多轮重扫与候选译名冲突。 |
| `9be7b84` | 性质 | `security-lifecycle.ts` 核对外链调用次数和 KeepAlive 激活、停用、重新激活及卸载时的监听数，未复现历史依赖版本。 |
| `f98f311` `9dcd640` | 性质 | `detail.ts` 跨三种作品验证标签与计数，`search-counts.ts` 交叉验证四类纯数字直达。 |
| `5776fa8` `e10bd22` | 性质 | `TestChannelPathSelectsServerR18Mode`、`TestCommentsClosedEnvelopeAndBadRequestGate` 覆盖服务端频道模式与错误种类、状态码的组合。 |
| `3ea60f2` | 性质 | `search-counts.ts` 检查取消排序后恢复原始顺序。控件位置仍需视觉验收。 |
| `9ecd2d4` `4fc8f8b` `4ef25e3` `f81a22e` `95c7bfd` `f4f5272` `0e07514` `5b05744` `68ff2cb` `cd30a03` | 替换 | 旧 AppImage、Tauri、MSVC、BoringSSL、插件和打包脚本。 |
| `534b4c8` `b4c672b` | 平台 | 在本机发行产物中核对两个安装文件名与工作流、源图跟踪和两端图标，未发布到 GitHub。 |
| `db545c1` `5ae9393` | 平台 | Windows 开发版实际操作 Alt、Esc、Ctrl+Q。退出确认另用合成事件覆盖，macOS 的 Cmd+Q 和系统退出仍需实机。 |
| `aca051f` | 性质 | `startup-viewer.ts` 双图方向切换的 24 步按键序列，检查布局和当前页。 |
| `0a01efb` | 性质 | `account-settings.ts` 在 1、3、6 次退出请求、取消重开和迟到关闭后，只让明确确认触发宿主退出。 |
| `5892079` | 性质 | `security-lifecycle.ts` 让小说和插画共用数字 ID，在宫格与列表中反转顺序，勾选跟随类别与 ID。旧模板的编译细节不单独固化。 |
| `9063b46` `6202aeb` | 性质 | `TestPathToPximgURLHandlesEncodedAndRaw`、`TestParseNextDataToken` 检查编码层数和状态包装。街卡封面、CDN 重试仍需单独验收。 |
| `78a7565` | 性质 | `TestLogoutFallsBackToFirstRemainingAccount` 在 1、2、3、5 个模拟账号间选择起点并逐次退出，核对默认账号、剩余列表与缓存失效。未使用系统凭据。 |
| `696a8b0` `d4a90e6` `20d1dcb` `99d5928` `eb66c1a` `9f1b023` `f1c7f55` `81e8948` `936522d` `94bc98f` `c6d23b1` `b8ed9d7` `415882f` `307a0ac` `68b33e7` | 替换 | 旧内嵌浏览页的注入、布局、跨窗口同步及深色补丁已退出当前架构。 |
| `f6a1228` | 性质 | `TestPixivSessionCookieKeys` 穷举 256 种键子集。隔离的登录会话筛选不涉及真实浏览器配置。 |
| `7331b1b` `d05a8c2` `7d776cd` `d6d94b5` | 性质 | `FuzzShardBoundaries` 与 `TestInstalledDataIndependentOfExe` 保护仍有意义的分片及安装目录语义。旧安装器和 Python frozen 模式不再构建。 |
| `c6e8b31` | 性质 | `TestIllustSingleDownloadsSelectedPages` 枚举三页的 7 个非空子集和默认全集，核对首次和重复抓取。`TestIllustUserAndRetrySkipByWork` 核对用户全集与重试按作品计数。 |
| `04b3774` | 性质 | `security-lifecycle.ts` 模拟四种宿主终态 × 0、1、5 次额外点击，等待宿主结果且只发起一次登录。宿主实际时限未实机测量。 |
| `bd2a65c` | 性质 | `TestWebviewWaitsForVerifiedMainSession` 模拟登录跳转和验证完成先后，未访问 pixiv。 |
| `45e29e8` `af6aa75` `dcfc5c9` `dad9881` `5809b39` `b5b8f05` `d47624f` `c336111` `1503633` `4ca5a47` `d590c26` `0ffe343` `22554e9` | 替换 | 历史 Python 服务、开发脚本、打包、CDP 原型、Morsel 与 dataclass。 |
| `85a9108` `0353bc2` `6a63677` | 性质 | `TestProfileAndNestedSeriesIDs`、`TestSeriesPageBoundaries` 覆盖嵌套 ID、用户全集、目录路径、分页参数和拼接顺序。 |
| `4d7baf2` `009139f` | 性质 | `TestUpdateNovelPathsPartial` 覆盖 81 个两步序列，分别保留、清空或设置路径，同时核对另一篇小说与同 ID 任务。 |
| `0c709af` | 性质 | `Test429PausesQueueThenRecovers` 以虚拟时钟交叉验证 1、2、5 名等待者和延长暂停期限，核对到期前后请求数。 |
