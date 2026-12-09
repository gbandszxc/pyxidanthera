# AGENTS.md

AI agent 动本仓库前的入口。先读本文件，再按「文档地图」取用对应真相源。会话语言用中文。

## 项目

**pixiv-tool**：本地运行的 Pixiv 客户端。V1 = 小说抓取（单篇 / 系列 / 用户全集）+ 插画抓取（单幅 / 用户全集），v1.2 起增加只读浏览模式，翻译为整篇小说一个 Job。

技术栈：MyGo 1.0 宿主（Go 1.27 后端 + 系统 webview 中的 Vue 3 前端）+ 绑定服务 IPC。**无本地 HTTP 服务、无固定端口、无额外后端进程**。绑定契约当前为 13 个服务 / 102 个方法 / 4 个事件。

真相源：`docs/SPEC.md`；领域术语表：根目录 `GLOSSARY.md`。命名领域概念时以 `GLOSSARY.md` 为准，行为规格以 `SPEC.md` 为准。

---

## 硬约束

### 0. 改代码必须同批改文档

**同一次变更里代码与文档一起改，不留「下次再补」。** 高频对照：

| 改动 | 同批更新 |
|---|---|
| 增删 / 改名绑定服务或方法（`internal/api/**`） | `docs/SPEC.md` §7.1（服务与方法）+ §3.4 |
| 改事件名或载荷（`internal/api/events.go`、`internal/contract/events.go`） | §3.2 + §7.2（`translation:job` 载荷 §7.3） |
| 改 SQLite schema（`internal/store/**`） | §5.1 |
| 改 `settings.json` 键或默认值（`internal/config/**`） | §5.2 |
| 增删页面 / 路由（`frontend/src/**`） | §6.1 + §3.4 |
| 改登录、凭据存储、多账号（`internal/auth/**`、`internal/creds/**`） | §4.1 §5.3 + ADR 0010 / 0011 / 0060 |
| 改任务事件 / payload（`internal/crawl/**`、`internal/api/tasks.go`） | §3.2 + §7.2 |
| 改限速 / 超时 / 并发（`internal/pixiv/**`、`internal/llm/**`、`internal/agent/**`） | §4.3 |
| 改 `internal/agent/**`（运行层 / 工具循环 / 压缩 / 调度） | §3 / §4.3 / §7 + ADR 0058 |
| 改 `internal/translation/**` 或 `internal/translate/**`（翻译 Pipeline / 校验 / 缓存） | §3 / §4.3 / §5 / §9 / §10 + ADR 0035；改预览归属 / 事件合并 → 加读 ADR 0037 |
| 改主题、色板、token、组件规则 | §6.3 + `DESIGN.md` **与** `.impeccable/design.json`（同批，三者保持一致） |
| 改构建 / 打包 / 工具链 / 图标 / 更新签名 | §8 + `docs/PACKAGING.md` + ADR 0057 / 0059 |
| 改 `internal/pixiv/**` 或 `internal/browse/**` 的端点调用 / 参数 / 解析 | `docs/PIXIV-API.md` 与 `internal/pixiv`、`internal/browse` 的对应用例同批更新；pixiv 侧行为变化先用 `./dev.ps1 test-live` 定位 |

**推翻或改写任一 ADR 的决策时，新开一条 ADR，只改 SPEC 不算数。** 触发条件：换或加技术栈层、推翻既有 ADR、凭据落点变化、schema 结构变更、登录流程结构性变化、新增外部契约（自定义协议 / 绑定契约 / 第三方 API 代理）、锁死版本敏感依赖、用户可见产物布局变化。反之，参数调优、端点勘误、加个页面、修 bug 只需改 SPEC。

各真相源对应的维护时机见下方「文档地图」。

### 1. 开发规约

- 开始任何修改前：执行 `git pull --rebase` 同步远端。出现冲突时，以双方共同基线为准做语义合并，保留双方有效改动。
- 前端页面禁止使用 emoji
- 他山之石，可以攻玉。需要 svg 前优先从 https://lucide.dev/ 搜索，确认无可用的再自行绘制，svg 的核心原则是风格统一。

### 2. 安全边界（不可协商）

- 登录态只进系统凭据存储（macOS Keychain / Windows Credential Manager / Linux Secret Service）。**绝不入库**；`config/` 下不得出现任何 cookie 文件（豁免：`config/login-browser-profile`、`config/login-webview-profile` 与 `config/recaptcha-webview-profile` 是浏览器 / webview 引擎自管的隔离数据目录，属 ADR 0009/0011/0055 既定设计，登录会话清理时机见 ADR 0011）
- 事件只能 `Emit` 到主窗口，**禁止 `Broadcast`**：登录窗与 reCAPTCHA 窗加载的是 pixiv.net 第三方页面，广播会泄露翻译预览、任务标题与错误码
- 生成客户端 `frontend/src/mygo.ts` 只由 `go tool mygo generate`（或 `dev` / `build` 自动调用）维护，**不手改**
- `data/` 是用户数据（app.db、logs、cache、translations）。**绝不入库**
- 界面、日志、报错中不得出现 Cookie / token / 登录凭据原文
- `resources/icon.png` **必须入库**（`mygo.config.ts` 引用，缺失即构建失败）

### 3. 不做

- 不引入本地 HTTP 服务、后端进程或固定端口（开发期 Vite 的 9961 由脚本管理，不是应用的一部分）
- 不在页面里新增无来源的颜色 / 圆角 / 阴影 / 动效字面值——只用 `DESIGN.md` 的 token 与 M3 颜色角色
- 不引用、复用、索引 `.scratch/` 与 `.archive/` 中已废弃的旧栈内容
- 不同步改文档就改代码，反之亦然

---

## MyGo 参考（自查入口）

本项目锁定 MyGo `v1.0.0-beta.7`：`go.mod` 的 `require` 与 `tool github.com/egoist/mygo/cmd/mygo`，CLI 一律 `go tool mygo`（全局 `mygo` 可能是旧版）。**1.0 仍是预发布**——`@latest` 解析到 `0.11.x`，升级必须写显式版本并跑全仓回归。

### 官方文档（在线）

- 索引：`https://mygo.run/llms.txt`（全部文档页与每页摘要）；全文：`https://mygo.run/llms-full.txt`
- 单页：中文 `https://mygo.run/zh/docs/<page>.md`，英文 `https://mygo.run/docs/<page>.md`
- 中文只覆盖 20 个顶层页（`app` / `bindings` / `frontend` / `windows` / `menus` / `native` / `distribution` / `updates` / `cli` / `configuration` / `github-actions` / `plugins` 等）；`ui/*`（原生 UI）、`plugins/*`、`mobile/*`、`rfc/*` 只有英文。
- 官方仓库 `https://github.com/egoist/mygo`；示例见模块缓存 `examples/`（hello、todo、frameless、native、menus、vibrancy 等 40+）。

### 本机离线参考（模块缓存，clone 后无需联网）

- 根：`C:/Users/gbandszxc/go/pkg/mod/github.com/egoist/mygo@v1.0.0-beta.7/`
- 框架自带的 `AGENTS.md`、`docs/`（英文全量）、`docs-zh/`（中文 20 页）、`examples/`
- 关键源码（行号以 beta.7 为准）：
  - 绑定与 IPC：`ipc.go:111 Bind`、`:122 BindAs`、`:707 BindWindowControls`、`channel.go`、`bridge.go`
  - 窗口与页面：`window.go:64 WindowOptions`、`:601 NewWindow`、`page.go:296 PageOptions`、`session.go:93 NewEphemeralSession`
  - 自定义协议：`protocol.go:32 Protocol`
  - 应用生命周期：`app.go:107 App`（`WhenReady:179` / `Run:120` / `Exit:247` / `SetVersion:436`）、`login.go:102 Relaunch`
  - 更新器：`updater.go:58 Updater`
  - 机密存储：`secrets.go:48 Secrets`（`Set` / `Get` / `Delete`）
  - 对话框：`dialog.go:15 Dialog`（`Open:143` / `Message:249`）
  - 外壳与通知：`modules.go:31 Shell`（`OpenExternal` / `OpenPath` / `ShowItemInFolder`）、`:1196 NewNotification`
  - 系统代理：`netproxy/netproxy.go:66 Proxy`、`:82 Transport`
  - 原生 UI 与插件：`ui/`、`style/`、`plugins/`（sqlite、updater、fetch、websocket、watch、terminal、automation、imagepicker、preferences 等）
- 注意：`.subdriver/research/mygo-framework.md` 是本机调研档案、**不入库**，不要把它当作可引用的真相源。

### 本项目与 MyGo 的对接点

| 能力 | 位置 |
|---|---|
| `mygo.Bind` 绑定 13 个服务 | `main.go`、`internal/api/*.go` |
| 生成 TypeScript 客户端 | `frontend/src/mygo.ts`（`go tool mygo generate`；`main.go` 的 `MYGO_GENERATE` 分支用桩绑定） |
| `mygo.Protocol.Handle` 注册四个协议 | `internal/app/host.go` |
| 窗口 / `OnClose` / `BindWindowControls` / 首帧主题 | `internal/app/host.go` |
| `PageOptions` / `NewEphemeralSession` / `OnWillNavigate` | `internal/auth/**` |
| `mygo.Secrets` | `internal/creds/**` |
| `mygo.Updater` | `internal/update/update.go` |
| `netproxy` 系统代理 | `internal/fingerprint`、`internal/sync`、`internal/saucenao` |
| `mygo.Dialog` 文件选择 | `internal/api/app.go` |
| `mygo.NewNotification` | `internal/app/host.go`、`internal/api/translation.go` |
| 原生菜单 | `internal/app/menu.go` |

### 已知边界（踩过的坑）

- MyGo **不注入 CSP、也没有 CSP 配置项**：页面 CSP 靠 `frontend/index.html` 的 meta；桥接脚本是文档开始注入的 user script，不受页面 meta CSP 约束。
- `WindowOptions.Hidden` 的窗口**永不 Show**，且后台计时器默认被节流（`PageOptions.BackgroundThrottling`）；需要跑定时脚本的窗口不要隐藏，用可见但不抢焦点（`DisableFocus`）+ `ThrottlingOff`。
- `mygo build` 每次都会重新生成 `frontend/src/mygo.ts`：改过 `internal/api` 的方法或注释后要提交重新生成的客户端，否则每次构建都会产生脏文件。
- 安装态不要用 exe 同级目录存数据（NSIS 卸载执行 `RMDir /r "$INSTDIR"`）；本项目由 `internal/paths` 以 `Uninstall.exe` 判定安装态，见 SPEC §5.4。
- 原生 UI 的 1.0 retained 模型与旧 immediate-mode 完全不同：写视图前读 `docs/ui/migration.md` 与 `docs/rfc/retained-ui.md`（仅英文）。

## 文档地图（真相源 + 维护时机）

| 文档 | 定位 | 何时更新 |
|---|---|---|
| `docs/SPEC.md` | 项目规格：范围 / 技术栈 / 架构 / 数据模型 / 绑定契约 / 风险登记 | 任何行为、契约、参数、目录职责变化（对照「硬约束 0」） |
| `GLOSSARY.md` | 领域术语表：固定领域概念的中英名、定义与禁用同义词 | 新增、改名或收窄领域概念时更新；与 SPEC 行为描述出现矛盾时同批对齐两处（命名以 GLOSSARY.md 为准、行为以 SPEC 为准） |
| `DESIGN.md` | 前端视觉与交互规范真相源：色彩 / 字号 / 间距 / 圆角 / 层级 / 动效 / 组件 | 改 token、组件规则或视觉方向时，与 `.impeccable/design.json` 同批更新 |
| `.impeccable/design.json` | `DESIGN.md` 的结构化伴随视图（impeccable 工具消费） | 与 `DESIGN.md` 一一对应，同上 |
| `docs/adr/` | 架构决策记录，当前 `0001` ~ `0060` | 满足「新开 ADR 触发条件」时追加；编号连续，旧档不删 |
| `docs/PACKAGING.md` | 打包 / 分发 / 构建环境 / 更新签名 / 发版 CI / 旧版迁移 | 改构建命令、工具链、产物命名、图标流程、更新或签名策略 |
| `docs/THIRD-PARTY.md` | 第三方依赖、版本与许可署名 | 增删 / 升级依赖时同批更新；`fhttp` 的许可缺失说明不得删除 |
| `docs/PIXIV-API.md` | pixiv 接口契约事实源（端点 / 参数 / 分页 / 实现与测试映射 / 维护矩阵） | 任何 pixiv 端点、参数、响应解析、分页语义变化时，与 `internal/pixiv`、`internal/browse` 的用例同批更新 |
| `docs/research/` | 外部接口调研证据档案（pixiv 只读浏览 API 等） | 补充新的抓包 / 实测证据；契约或分页语义变化改 `docs/PIXIV-API.md` 并回填勘误 |
| `docs/releases/<版本>.md` | 各版本 Release 的更新说明正文（发版 CI 读取后拼上安装包表格） | 每次发版前新建该版本文件；改 CI 正文拼装逻辑时同批更新 |
| `docs/TODO.md` | 迁移后的待办与遗留事项（发版前必做、未实测行为、已知边界差异、可选改进） | 完成一项删除一项；新增已知差异或未验证项时追加 |
| `docs/agents/` | skills 配置：issue tracker / triage 标签 / domain 导航 | 改 issue 路径或编号规则、triage 标签、领域文档布局 |
| `PRODUCT.md` | 产品定位、目标用户、范围边界 | 产品定位或用户可见范围变化 |
| `README.md` / `README.en.md` / `README.ja.md` | 用户入口：安装、构建、数据位置 | 用户可见的安装 / 升级 / 构建方式变化 |
| `.scratch/` | **非项目文档**：本机 issue tracker，被 `.gitignore` 忽略 | 不维护、不索引，换台机器 clone 不到 |

**ADR 速查**：

| 编号 | 决策 | 状态 |
|---|---|---|
| `0060` | 凭据存储改用 MyGo Secrets 并迁移旧 keyring（补充 0009/0011） | 现行 |
| `0059` | 应用内更新改用 `mygo.Updater`（取代 0040） | 现行 |
| `0058` | 模型传输与 Agent 内核改为 Go 自写（取代 0034 的模型内核依赖） | 现行 |
| `0057` | 宿主与构建迁移到 MyGo（取代 0008/0019/0034 的宿主与工具链部分） | 现行 |
| `0056` | ugoira 下载导出为循环 GIF | 现行 |
| `0055` | 关注人机验证经内置 WebView 铸 token 桥接 | 现行 |
| `0054` | 小说 EPUB 导出与系列整包下载 | 现行 |
| `0053` | 以图识图 API Key 纳入 WebDAV 同步 | 现行 |
| `0052` | 竖屏最大化布局适配 | 现行 |
| `0051` | Pass 1 扫描改并行子 Agent 派发（`dispatch_scan`） | 现行 |
| `0050` | 模型请求并发自适应收敛（AIMD）与流间空闲看门狗 | 现行 |
| `0049` | 同步口令可选与测试连接门控 | 现行 |
| `0048` | WebDAV 同步浏览历史与登录态 | 现行 |
| `0047` | 语言策略收束 | 现行 |
| `0046` | 翻译等待确认持久化与系统通知 | 现行 |
| `0045` | 下载历史宫格与本地已下载图片协议 | 现行 |
| `0044` | 设置保存结构化错误载荷 `{code, field, message}` | 现行 |
| `0043` | 子任务内容拒绝快速失败与被拒块跳过 | 现行 |
| `0042` | 翻译调用预算手动追加 | 现行 |
| `0041` | ruby 注释策略与标记不变量解耦 | 现行 |
| `0040` | 更新下载与安装分离、系统交接成功后退出 | 由 0059 取代 |
| `0039` | ugoira 应用内播放与多 P 按页下载 | 现行（下载产物见 0056） |
| `0038` | 翻译审查收敛与按块返工 | 现行 |
| `0037` | 翻译预览归属、尾窗与稳定展示 | 现行 |
| `0036` | 翻译运行层窗口防护与任务续跑 | 现行 |
| `0035` | 整篇小说 Agent 翻译（Job 化） | 现行 |
| `0034` | 通用 Agent 内核与固定工具链 | 宿主 / 工具链由 0057 取代，模型内核由 0058 取代；运行层语义仍有效 |
| `0033` | 翻译输出上限按输入分档、默认开启思考 | 现行 |
| `0032` | 思考参数按协议归一化 | 现行 |
| `0031` | 多小说并行后台翻译与底栏任务选择 | 现行 |
| `0030` | 翻译浮窗流式思考过程与 token 用量 | 现行 |
| `0029` | v1 单页翻译进度 Channel | 由 0035 的 Job 事件取代 |
| `0028` | 图片缓存上限可配置与分区淘汰 | 现行 |
| `0027` | 缓存与日志维护及脱敏诊断 | 现行 |
| `0026` | 浏览模式官方表情 | 现行 |
| `0025` | 翻译生成请求固定流式 | 现行 |
| `0024` | 翻译设定集冲突保留既有值 | 现行 |
| `0023` | 翻译单请求超时可配置 | 现行 |
| `0022` | 浏览模式发表评论与回复 | 现行 |
| `0021` | 翻译请求对 opencode 网关携带会话标识头 | 现行 |
| `0020` | 翻译支持三种模型接口协议 | 现行（实现由 0058 重写） |

`0001`–`0019` 作为历史保留：`0003` 任务模型、`0006` 真实 Chromium 登录 + 钥匙串、`0007` 插画抓取、`0009` 登录回退窗、`0010` 多账号、`0011` 登录窗未登录态、`0012` / `0013` 浏览模式、`0014` 浏览历史、`0015` 导航与下载工作区、`0016` 作者关注、`0018` 翻译目标语言仍然有效；`0001` / `0002` / `0004` / `0005`（旧栈与凭据方案）、`0008`（旧桌面宿主）、`0017`（单页两轮翻译）、`0019`（固定构建工具链）已被取代；另一条 `0016`（应用内更新安装引导）已由 `0040` → `0059` 取代。

---

## 技术栈

| 层 | 选型 |
|---|---|
| 桌面宿主 + 构建 | MyGo 1.0（`github.com/egoist/mygo` v1.0.0-beta.7）；CLI 由 `go.mod` 的 `tool` 指令固定，统一用 `go tool mygo` |
| 后端 | Go 1.27（`go.mod` 要求 1.27.3；**无 cgo**，可交叉编译三平台） |
| 前端 | Vue 3.4+ · TypeScript · Vite 6.4.3+ · Vue Router 4 · Pinia · @material/web（Material 3）· Bun 管理依赖 |
| IPC | MyGo 绑定服务（`mygo.Bind`）+ 带类型事件（`mygo.NewEvent[T]`）+ 通道（`mygo.Channel[T]`）；无本地 HTTP 服务、无端口 |
| 抓取 HTTP | `bogdanfinn/tls-client` 自定义 Chrome profile（TLS + HTTP/2 SETTINGS / 伪头序）+ `fhttp` + MyGo `netproxy` 系统代理 dialer |
| 模型传输 / Agent | 自写三协议 wire（Chat Completions / Responses / Anthropic Messages）+ 流式 tool loop + AIMD / 看门狗（ADR 0058） |
| 数据库 | SQLite（`modernc.org/sqlite` + `database/sql`，单连接，schema 兼容旧版） |
| 凭据 | `mygo.Secrets`（系统凭据库）+ 旧 keyring 一次性迁移（ADR 0060） |
| 应用内更新 | `mygo.Updater`（Ed25519 签名 + 增量，ADR 0059） |
| 打包 | `go tool mygo build`（Windows NSIS、macOS DMG、Linux deb / rpm） |

锁定版本：MyGo `v1.0.0-beta.7`、`tls-client` `v1.18.1`、`fhttp` `v0.7.3`、`modernc.org/sqlite` `v1.64.0`；完整依赖与许可证见 `go.mod` 与 `docs/THIRD-PARTY.md`。

> 本仓库**不用 Naive UI**。「Material 3」指 `--md-sys-color-*` 颜色角色体系，详见 `DESIGN.md`。

## 代码目录职责

- `internal/contract`：跨绑定契约的 DTO 与常量（只含标准库依赖），是 Go 与 TypeScript 的共同形状来源。
- 领域包：`internal/agent`（运行层 / 预算 / 压缩 / 恢复 / 工具循环）、`internal/llm`（三协议 wire / 流式解码 / 看门狗）、`internal/translation` + `internal/translate`（整篇翻译 Job / 工具 / 校验 / 缓存）、`internal/pixiv` + `internal/browse`（pixiv 接口与解析）、`internal/crawl`（任务状态机）、`internal/store`（SQLite 仓储）、`internal/config` + `internal/settings`（设置）、`internal/creds` + `internal/auth`（凭据与登录）、`internal/sync`、`internal/saucenao`、`internal/imgproxy`、`internal/ugoira`、`internal/epub`、`internal/filename`、`internal/update`。
- `internal/api`：绑定服务薄壳，每领域一个文件，`NewXxx(opts ...XxxOption)` 注入依赖；**只有这里和 `main.go` 定义 / 装配对前端可见的 API**。
- `internal/app`：宿主层（主窗口、菜单、自定义协议、通知、退出确认、日志）；领域包不依赖它。
- `internal/platform`：平台差异（路径、系统能力）。
- `internal/ipcerr`：结构化 IPC 错误（基础层）。
- `main.go`：唯一装配点；`MYGO_GENERATE` 路径只绑定契约桩以生成客户端。
- `internal/agent/resources/agent/**`：系统提示词、角色契约与 skill（`//go:embed` 编译嵌入，没有运行时资源目录）。
- `frontend/src/mygo.ts`：`mygo generate` 生成的客户端（服务、方法、类型、事件）。

分层方向：`internal/contract` ← 领域包 ← `internal/api` ← `main.go`；`internal/app` 与 `internal/platform` 只被装配层使用。领域包可以使用 MyGo 的基础能力（`netproxy`、`Secrets` 等），但**不得调用 `mygo.Bind` / `mygo.NewEvent`**。

## 开发命令

开发操作优先使用仓库根目录的 `dev.ps1`（Windows）或 `dev.sh`（Bash）。AI 开始开发操作前，先在仓库根运行 `.\dev.ps1 -h` 或 `bash ./dev.sh -h`，获取当前命令用法；完整用法以脚本帮助为准。

| 子命令 | 用途 |
|---|---|
| `install` | `bun install --frozen-lockfile`（`frontend/`） |
| `dev [start\|stop\|restart]` | 后台桌面开发服务：脚本管 Vite（9961，strictPort），`go tool mygo dev` 构建并启动窗口 |
| `frontend [start\|stop\|restart]` | 只启动 / 停止 Vite |
| `build [release\|debug]` | `go tool mygo build`（debug 加 `-debug`） |
| `check` | 前端类型检查 + 构建，再 `go tool mygo doctor` + `go tool mygo vet` |
| `test` | `go test -count=1 ./...`（全离线） |
| `test-live` | 真实 pixiv 在线接口测试（`PIXIV_LIVE_FP=1` / `PIXIV_LIVE_PIXIV=1`，串行） |
| `test-ui` | 前端验收页批跑（Vite dev + 无头 Chrome） |
| `logs [app\|子命令] [-f]` | 应用日志或脚本控制台日志；`-f` 跟随 |

- 工具链：Go 1.27+ 与 Bun；MyGo CLI 来自 `go.mod` 的 `tool` 指令（`go tool mygo`），不需要全局安装。**不需要 C / C++ 工具链或平台 SDK**。
- 直接调用 CLI：`go tool mygo dev`、`go tool mygo generate`、`go tool mygo build -platform <目标>`、`go tool mygo doctor`、`go tool mygo vet`。
- Vite 仅 dev 期占用 9961（strictPort）；由脚本管理，启动 / 停止不要绕过脚本按端口操作。
- 需要真实登录态的 pixiv 在线接口实测用 `.\dev.ps1 test-live`（Git Bash：`bash ./dev.sh test-live`）：真实访问 pixiv、串行执行，前置条件是本机已有登录态；默认 `test` 保持全离线。
- 配置文件 `mygo.config.ts`：改 `version` 同步发版说明；`slug` / `identifier` 发布后不可改。

## 工程约定

### 分层与装配

- 新领域能力先落领域包，再在 `internal/api` 写薄壳（参数校验、DTO 映射、`*ipcerr.Error`），最后在 `main.go` 装配；`internal/api` 不写业务算法。
- 领域包之间通过 `internal/contract` 的类型与接口协作；改契约类型会影响生成客户端，必须同批 `go tool mygo generate`。
- 依赖注入用 `NewXxx(opts ...XxxOption)`，无参构造必须合法（`MYGO_GENERATE` 以无参桩绑定 13 个服务）。
- 新增 / 修改绑定方法后，`main.go` 的两条装配路径（生成路径与生产路径）必须保持同一方法集。

### 绑定契约与生成客户端

- 服务名 = Go 类型名，方法名转 lowerCamel；参数按位置传递，`context.Context` 不计入参数。
- 生成的 `frontend/src/mygo.ts` 是前端唯一入口；跨 IPC 的结构体字段一律显式写 `json:"snake_case"`（`encoding/json/v2` 大小写敏感，无 tag 就按 Go 字段名）。
- 返回 `unknown` 的方法在前端手写契约类型（`frontend/src/api/**`），不要依赖生成类型。
- nil slice 在线上是 `[]` 而不是 `null`；`omitempty` / `omitzero` 字段在 TS 中变为可选。

### 事件与通道

- 事件用 `mygo.NewEvent[T]` 声明在 `internal/api/events.go`，名称固定为 `translation:job` / `task:progress` / `task:done` / `app:confirm-exit`。
- **只 `Emit` 到主窗口，禁止 `Broadcast`**；窗口未就绪或已关闭时静默丢弃。
- 一次调用内的流式回传用 `*mygo.Channel[T]` 参数（更新下载进度等）；页面停止监听会取消调用上下文，Go 侧必须尊重 `ctx.Done()`。

### 错误契约

- 普通错误：`errors.New` / `fmt.Errorf` 的中文文案，经 `CallError` 以字符串 reject。
- 结构化错误：`*ipcerr.Error`（`{code, field?, message}`），`Error()` 返回 JSON 文本；前端唯一解码点是 `frontend/src/api/host.ts`。**普通错误文案不得以 `{` 开头**，否则会被误判为结构化错误。
- 业务失败优先按返回体表达（`{error}` 字段）；只有基础设施 / 编程错误才走 reject。

### JSON、日志与隐私

- 全仓使用 `encoding/json/v2`；新增结构体逐字段写 tag，ID 与时间字段保持既有形状。
- 日志写 `data/logs/app.log`（8 MiB 单文件轮转，`时间 [LEVEL] [target] message`），不得包含正文、凭据或完整 URL 查询串；模型错误按 ADR 0027 脱敏。
- 新平台差异放 `internal/platform` 或构建标签文件，不在业务代码里散落 `runtime.GOOS` 分支。

### Git

- 任何修改任务前，请先同步远端最新代码。如发生冲突，rebase 并详细对比双方代码进行语义合并。
- 提交信息：`<类型>([<范围>]): <中文说明>`。前缀取 `feat` / `fix` / `refactor` / `docs` / `style` / `chore` / `perf` / `test`，范围可选。示例：`feat: 增加图片全屏预览`
- 每完成一个 ticket 至少一次提交

### 设计系统

- 优先复用 `DESIGN.md` 已定义的 token 与 Material Web 组件；调整 token 必须回写 `DESIGN.md` + `.impeccable/design.json`
- 大幅刷新规范用 `$impeccable:impeccable document`；已有 `DESIGN.md` 不得静默覆盖，先确认刷新范围
- 视觉验收至少覆盖 default / hover / focus / disabled / loading / error，并检查长文本、窄窗口与 `prefers-reduced-motion`

### Issue tracker 与 triage

- ticket 存 `.scratch/pixiv-tool-v1/issues/<NN>-<slug>.md`，新 ticket 递增编号（当前至 `33`）；`.scratch/` 不入库
- triage 五个 role 写在 issue 顶部 `Status:` 行：`needs-triage` / `needs-info` / `ready-for-agent` / `ready-for-human` / `wontfix`
- 详见 `docs/agents/issue-tracker.md`、`docs/agents/triage-labels.md`

### 应用图标

① 换源图 `docs/icon/raw_icon.png`（非正方形会居中裁方）→ ② `bash scripts/make_icon.sh` 一次产出并同步 1024×1024 的 `frontend/src/assets/icon.png`（界面侧栏图标）与 `resources/icon.png`（`mygo.config.ts` 的 `icon`，`go tool mygo build` 由此生成 `.icns`、Windows 可执行文件图标与 Linux 图标）；脚本仅 macOS 可直接跑，依赖自带 `sips`。可选的 `resources/icon-dev.png` 只用于 `mygo dev`，不随应用发布。
