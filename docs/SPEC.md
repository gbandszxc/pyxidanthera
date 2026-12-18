# Pyxidanthera · 技术规格书（SPEC）

> **状态**：v1.4 · MyGo 1.0（`github.com/egoist/mygo` v1.0.0-beta.7）+ Go 1.27 · 2026-12-09
> **真相源**：本文档是项目开发的唯一真相源。任何架构变更须先更新本文档（或追加 ADR），再改代码。
> v1.4：宿主与后端迁移到 MyGo 1.0 / Go 1.27；绑定服务、类型化事件、通道与自定义协议取代旧命令 IPC，用户数据布局与产品行为不变（ADR 0057–0060）。
> 应用版本以 `mygo.config.ts` 的 `version` 为准（当前 `1.4.0`），发版时由 `-version` 注入，本文的 v1.4 是规格文档版本。

---

## 1. 项目目标

构建一个本地运行的 **Pixiv 客户端工具**，聚焦 **Pixiv 小说抓取**，支持单篇、系列、用户全集三类来源，配合图形界面与登录态管理。

### 1.1 V1 范围

| 来源 | 说明 |
|---|---|
| 单篇小说 | 含多页小说（`pageCount > 1`） |
| 系列小说 | 整包下载：txt / md / epub 每种格式自动拼接为一个文件（md / epub 含目录），不再逐话独立编号（ADR 0054） |
| 指定用户的全部小说 | 用户名下所有作品（系列内按序号编号 + 散篇），统一存 `novel/` 平铺 |
| 单幅插画 | 单张/多页静态作品按原图（`img-original` 直链）下载，ugoira 动图保存为循环 GIF（ADR 0056） |
| 指定用户的全部插画 | 用户全部插画+漫画作品（`profile/all` 的 illusts+manga），ugoira 动图保存为循环 GIF |

### 1.2 V1 明确不做（延后 V2+）

- 按 tag 批量抓取；「按搜索结果 / 收藏夹批量抓取」。
- 小说内嵌图片**独立落盘**（`[pixivimage:...]` / `[uploadedimage:...]` 只用于 EPUB 内嵌与阅读器显示，不产出独立图片文件；ADR 0054）。
- 自适应限速之外的智能调度（V1 用固定并发 + 429 暂停；翻译侧另有 AIMD，见 §4.3）。
- 任务断点启动弹窗恢复。
- Linux 登录功能的实机验证（实现存在，走 Secret Service；Windows / macOS 已验证）。
- 无人值守静默安装；应用内更新由 `mygo.Updater` 完成下载、验签与写盘，重启后生效（§7.2、ADR 0059）。
- 错误上报（Sentry 等）。

---

## 2. 技术栈

### 2.1 总览

| 层 | 选型 |
|---|---|
| 桌面宿主 + 后端 | **MyGo 1.0**（`v1.0.0-beta.7`，`go.mod` 的 tool 指令固定 CLI）+ **Go 1.27**，单进程 |
| 前端 | **Vue 3.4+ · TypeScript · Vite 6.4.3+ · Vue Router 4（hash） · Pinia · @material/web** |
| UI 组件库 | **@material/web（Material 3）** |
| CSS | 原生 CSS + CSS Variables + Vue `<style scoped>` |
| HTTP 客户端 | **tls-client v1.18.1 + fhttp v0.7.3**，自定义 Chrome 指纹 profile，纯 Go（无 cgo） |
| Agent 运行层 | **自写三协议 wire（`internal/llm`）+ 自建 Agent 内核（`internal/agent`）**（ADR 0058） |
| 数据库 | **modernc.org/sqlite v1.64.0 + database/sql**，schema 与旧数据逐字兼容，单连接 |
| 依赖管理 | 后端 **Go modules** + 前端 **Bun** |
| 打包 | **`go tool mygo build`**（Windows NSIS、macOS DMG、Linux deb/rpm） |

MyGo 只提供宿主能力（窗口、绑定服务、类型化事件、通道、自定义协议、凭据、通知、菜单、更新器）；
业务逻辑全部在 `internal/` 的 Go 包中实现。不引入 MCP、通用聊天页面、外部插件、任意 shell、
本地 HTTP 服务、固定端口或额外后端进程。

### 2.2 不选的替代方案与理由

- **OAuth 逆向 / app-api**：pixiv 风控极严，且需要全新凭据体系；V1 继续使用网页会话（ADR 0055 备选方案）。
- **手动解密浏览器 cookie（Chrome App-Bound Encryption）**：v127+ 已基本不可行。
- **WebSocket / 本地 HTTP 服务**：绑定调用与类型化事件已覆盖全部需求；本地监听面只会扩大攻击面。
- **Tailwind / UnoCSS**：页面数量有限，用不上原子化 CSS 的扩展性。
- **Naive UI / Element Plus / Ant Design Vue**：整库自带一套视觉语言，与「自有 M3 设计系统」冲突；
  `@material/web` 只提供 M3 原语，间距、布局与圆角由 `DESIGN.md` 自持。
- **第三方 Go Agent 框架 / 官方 SDK**：会把三协议行为、流式事件、推理字段与错误脱敏交给第二套默认值；
  自写 wire 的规格由测试固定（ADR 0058）。
- **MCP / 通用聊天 / 第三方编排框架 / 向量库**：超出产品边界，扩大权限与数据面；Agent 只服务小说整篇翻译。
- **CGO SQLite 驱动**：破坏无 cgo 交叉构建；`modernc.org/sqlite` 与 `database/sql` 已满足单连接串行语义。

---

## 3. 系统架构

### 3.1 进程拓扑

```
┌─ Pyxidanthera（单进程）──────────────────────────────────────────┐
│                                                                  │
│  ┌─ MyGo 宿主 ──────────────────────────────────────────────┐    │
│  │  主窗口（WebView，Vue3 SPA）                             │    │
│  │  ↕ Bind 调用 / 事件 / 通道 / 自定义协议                   │    │
│  │  13 个绑定服务 · 4 个类型化事件 · Update.Download 通道     │    │
│  │  登录窗 / reCAPTCHA 铸造窗（临时 Session）                 │    │
│  └──────────────────────────────────────────────────────────┘    │
│                                                                  │
│  ┌─ 领域层（goroutine）─────────────────────────────────────┐    │
│  │  抓取任务：Semaphore(2) + 400ms 间隔 → task:progress/done │    │
│  │  翻译 Job：Agent 内核 / 调度 / 预算 / 压缩 / 检查点        │    │
│  │  → translation:job                                        │    │
│  │  图片代理：CDN 闸门 + 同 URL 在途合并 + 分区淘汰           │    │
│  └──────────────────────────────────────────────────────────┘    │
└──────────────────────────────────────────────────────────────────┘
```

- **无本地 HTTP 服务、无后端进程、无固定端口**。前端经 MyGo 绑定调用直接进入 Go 方法，
  进度经类型化事件推送；`Update.Download` 用通道推送下载进度。
- 唯一的网络监听来自登录期**外部浏览器**的 CDP 调试端口：随机 `127.0.0.1` 端口，
  拿到 Cookie 后立即关闭，不是应用自身的服务。
- 抓取与翻译都在进程内用 goroutine 运行；应用退出前由宿主确认流程协调。

### 3.2 通信协议与前后端契约

- **绑定调用**：`frontend/src/mygo.ts` 由 `go tool mygo generate`（`MYGO_GENERATE` 环境变量路径）
  从 Go 方法签名生成。调用形态为 `Service.method(args)`；Go 方法名 PascalCase，
  TS 侧转小驼峰；参数位置顺序与 Go 一致，可选参数传 `null`。
- **DTO**：所有跨 IPC 的结构体只定义在 `internal/contract`（每领域一个文件），显式
  `json:"snake_case"` tag。`encoding/json/v2` 大小写敏感，无 tag 时只认 Go 字段名，
  因此嵌套对象也必须逐字段标注。
- **原样 JSON**：旧命令返回 `Value` 的方法在 Go 侧声明为 `json.RawMessage`，TS 侧为 `unknown`；
  不得改成强类型结构体，避免丢弃未知字段。
- **可选值**：Go `*T` ↔ TS `T | null`；按旧契约决定是否 `omitempty`。
  `[]T` 的 nil 编码为 `[]`，与旧返回形状一致。
- **业务错误**：沿用旧响应形状，把 `{"error":"…"}` 放进返回值；参数校验与一般失败让方法返回
  `error`，MyGo 以 `CallError{method,message}` reject。
- **结构化错误**：`settings_save` 与 `sync_*` 返回 `*ipcerr.Error`，`Error()` 输出
  `{"code","field","message"}` JSON 文本；前端 `api/host.ts` 是唯一解码点（§10）。
- **事件**：4 个类型化事件（§7.2），只 `Emit` 到主窗口，**禁止 Broadcast**。
  抓取任务按任务序列化控制与收尾。翻译任务在同一临界区分配 `seq` 并向主窗口发送。
- **通道**：仅 `Update.Download` 使用 `Channel<UpdateProgress>`。
- **自定义协议**：4 个 scheme（§3.2），前端由 `protocolUrl()` 生成 URL，不再使用任何
  asset 转换 API。
- **页面能力**：窗口几何用 `mygo-runtime` 的 `currentWindow.isMaximized()` 与 CSS 像素；
  文件拖放用 `onFileDrop`；页面**不得**直接调用 MyGo 宿主 API，统一走 `App` 服务。

### 3.3 装配与依赖注入

`main.go` 是唯一入口，按依赖顺序构造并注入：

1. `paths.AppPaths(dev)` → 日志（`internal/app.NewLogOutput`）→ 版本。
2. 设置：`hostapp.LoadSettings` + `hostapp.NewSettingsStore`；磁盘写入由 `internal/settings.Service`
   负责，内存快照由 `SettingsStore` 原子替换。
3. 凭据：`creds.NewCookieStore` / `NewAccountManager` / `NewSyncKeys` / `NewTranslationKey`。
4. 数据库：`store.Open(<data>/app.db)`。
5. 网络与缓存：`pixiv.NewSessionCache(30min)`、无 Cookie 图片客户端、`imgproxy.New`、
   `ugoira.New`、缓存世代。
6. 领域服务：`translation.WithSink(...)`、`auth.New(...)`、`crawl.NewTaskManager(...)`、
   `sync.NewService(...)`、`saucenao.New(...)`、`update.New(...)`、`hostapp.New(...)`。
7. `mygo.Bind(...)` 13 个服务；每个服务用函数选项注入依赖。
   - 所有 `NewXxx(opts ...XxxOption)` 无参构造合法；依赖未注入时方法返回中文「…服务尚未装配」。
   - `Tasks` 在 `mygo.App.WhenReady` 内第二次绑定：事件目标必须是主窗口，窗口创建后才有。
8. `host.Install()` 注册协议、菜单、主题、退出拦截；`WhenReady` 创建主窗口并启动恢复。
9. `mygo.App.Run()`。

共享实例（不得各自新建）：设置快照、Cookie 存储、账号索引、30 分钟会话缓存、SQLite 句柄、
图片代理、动图管线、翻译服务、更新服务、主窗口。浏览命令每次按当前 Cookie 重建
`pixiv.Client`，但必须复用同一个 `SessionCache`；登录 / 切号 / 登出 / 同步恢复后统一失效。

### 3.4 目录结构与包职责

```
Pyxidanthera/
├─ main.go                     # 唯一入口：装配、Bind、宿主安装、Run
├─ go.mod / go.sum             # module + tool github.com/egoist/mygo/cmd/mygo
├─ mygo.config.ts              # name / slug / identifier / version / bindings / macOS 签名 / updates
├─ dev.ps1 / dev.sh            # 开发、构建、测试、日志入口
├─ internal/
│  ├─ agent/                   # Agent 内核：runtime / scheduler(AIMD) / budget / compaction /
│  │                           # recovery / events / resources / storage / checkpoints
│  │  └─ resources/agent/      # 内置提示词、角色、smart-translator skill（go:embed）
│  ├─ api/                     # 13 个绑定服务（每领域一个文件）+ 4 个事件声明
│  ├─ app/                     # 宿主：主窗口、4 个协议、菜单、退出确认、通知、主题、
│  │                           # 首帧、启动恢复、设置快照、日志轮转
│  ├─ atomicfile/              # 设置、抓取、EPUB、译文导出与图片缓存的同目录临时写入与替换
│  ├─ auth/                    # CDP 登录 / webview 回退 / reCAPTCHA 铸造 / 头像
│  ├─ browse/                  # pixiv 浏览端点（列表 / 详情 / 评论 / 收藏 / 关注）
│  ├─ config/                  # settings.json 加载、归一、校验、旧值迁移
│  ├─ contract/                # 跨 IPC 的纯 DTO（snake_case）
│  ├─ crawl/                   # 来源解析、小说 / 插画爬虫、任务状态机与事件
│  ├─ creds/                   # Cookie / 账号索引 / Secrets / 旧凭据迁移
│  ├─ epub/                    # EPUB 3.0 容器、封面、导出器
│  ├─ filename/                # 文件名模板、净化、默认命名
│  ├─ fingerprint/             # tls-client Chrome profile + 系统代理 dialer
│  ├─ imgproxy/                # 图片缓存代理 + pixiv-img / avatar / download 协议
│  ├─ ipcerr/                  # 结构化错误 {code,field,message}
│  ├─ llm/                     # 三协议 wire、SSE、工具事件、空闲看门狗、探测
│  ├─ paths/                   # data/config/logs 与各类文件落点
│  ├─ pixiv/                   # client（限速/重试/429）/ api / csrf / pximg 白名单
│  ├─ platform/                # 在文件管理器中定位
│  ├─ saucenao/                # 以图识图客户端与历史
│  ├─ settings/                # 设置快照、按需读取凭据状态、补丁校验、保存编排、变更监听
│  ├─ store/                   # SQLite schema、迁移、各表查询
│  ├─ sync/                    # WebDAV 同步：载荷、加密、合并
│  ├─ textutil/                # UTF-8 字符窗口，截短时复制保留部分
│  ├─ translate/               # 分块 / 产物 / 校验 / 发布 / v1 只读兼容
│  ├─ translation/             # 整篇翻译 Job：生命周期、工具、子 Agent、导出
│  ├─ ugoira/                  # 动图帧管线、GIF 编码、pixiv-ugoira 协议
│  └─ update/                  # mygo.Updater 封装 + Update 服务状态机
├─ frontend/                   # Vue3 + TS + Vite + Material Web
│  ├─ src/mygo.ts              # 生成客户端（勿手改）
│  ├─ src/api/host.ts          # 调用封装、错误归一、协议 URL、设置类型
│  ├─ src/api/*.ts             # 领域契约类型与 mock
│  ├─ src/views/               # Tools / Tasks / History / Saucenao / browse/*
│  ├─ src/components/          # 导航、设置、下载、浏览、公共组件
│  ├─ src/stores/              # Pinia（auth/tasks/settings/history/translation/...）
│  ├─ src/locales/             # zh-CN / en-US / ja-JP
│  └─ vite.config.ts           # 9961 + strictPort
├─ docs/                       # 本文档、ADR、PIXIV-API、PACKAGING、发布说明、调研
└─ .github/workflows/release.yml
```

运行时翻译缓存（不随仓库分发）：

```text
<data>/translations/
├─ <novel_id>/<hash>.json          # v1 旧页缓存（只读兼容）
└─ v2/<novel_id>/<job_id>/
   ├─ manifest.json                # 身份、状态、阶段、输入 hash、资源版本、计数、用量、预算
   ├─ settings_snapshot.json       # 不含凭据
   ├─ resources.json               # 资源 ID / 版本 hash
   ├─ source/ preparation/ chunks/ reviews/ output/
   ├─ sessions/journal.jsonl       # 会话与压缩记录（不含正文）
   ├─ checkpoints/                 # 阶段版本、latest.json、reset-notes
   └─ temporary/                   # 原子写入临时文件
```

---

## 4. 核心模块设计

### 4.1 认证与凭据

**方案**：真实 Chromium 独立 profile CDP 登录主导 + 手动粘 PHPSESSID 兜底 + 内嵌 webview
登录窗回退（ADR 0009）。本机没有 Chrome / Edge / Chromium 时回退 webview 登录窗；
`PIXIV_TOOL_FORCE_WEBVIEW_LOGIN=1` 强制走回退路径（测试钩子）。
登录态序列化后的 UTF-8 字节按完整码点划分，分片边界和旧布局迁移见 §5.3。
前端分别跟踪登录状态和账号列表的最近一次读取。切换账号或退出成功后清除旧身份时，
两路在途结果一并失效。旧请求的失败也不能覆盖后续确认的登录状态。

**CDP 登录流程**（`internal/auth/browser.go`）：

```
[用户点"登录"]
      ↓
findLoginBrowser：按平台找首个已安装浏览器
  macOS /Applications Chrome→Edge→Chromium；
  Windows PROGRAMFILES / PROGRAMFILES(X86) / LOCALAPPDATA；
  Linux which 四连
      ↓
spawn 隔离浏览器（stdout/stderr 丢弃）：
  --remote-debugging-port=<随机空闲端口> --remote-debugging-address=127.0.0.1
  --user-data-dir=<config>/login-browser-profile --no-first-run
  --no-default-browser-check --app=about:blank
      ↓
CDP 连接后先重置登录态：
  Storage.getCookies 找 pixiv 域 PHPSESSID → 过期覆盖删除
  （保留 device_token / cf_clearance 等设备态）→
  Target.createTarget 打开 accounts.pixiv.net/login → 关闭 about:blank
      ↓
轮询 127.0.0.1 的 CDP 端点，主循环 ≤300s、每轮 500ms：
  - 浏览器被用户关闭 → cancelled
  - 出现 pixiv 主站 page（host ∈ {pixiv.net, www.pixiv.net}）
  - Storage.getCookies 过滤 pixiv.net 域，拿到非空 PHPSESSID
  - FetchSessionProbe（/ajax/user/self?lang=zh）以非空 userData.id 为权威判据
      ↓
成功 → 补入 x-csrf-token → 系统凭据存储 → 关闭浏览器（3s 宽限后 kill）
```

- CDP 只绑定随机 `127.0.0.1` 端口；调用最多 10s，关闭 WebSocket 最多 3s；
  错误只显示方法与数字代码，不回显浏览器返回内容。
- Cookie 域只匹配 `pixiv.net` 或以 `.pixiv.net` 为标签后缀的子域，拒绝 `evilpixiv.net`。
- 匿名 `/ajax/user/self` 也返回 200 与 token；必须以非空 `userData.id` 判有效。

**webview 回退**（`internal/auth/webview.go`）：960×720 登录窗加载
`accounts.pixiv.net/login`；每 500ms 轮询页面 URL，跳回 pixiv 主站后才读**该 Session 的
全部 Cookie（含 HttpOnly）**并探测 Session；**必须在销毁窗口前读完 Cookie**（Windows 临时
会话随最后一个 webview 消失）。用户关窗 → cancelled，总超时 → timeout。

**reCAPTCHA 铸造**（`internal/auth/recaptcha.go`，ADR 0055）：关注被 400 拒绝或配置要求时，
打开 420×300、可见但不抢焦点的小窗加载 `https://www.pixiv.net/`，注入 site key 铸
`recaptcha_enterprise_score_token`；脚本经自定义 scheme 导航回传 token/错误，40s 超时，
单飞串行，窗口用完即销毁。token 与含 token 的 URL 一律不写日志。

**临时 Session（取代旧数据目录）**：

- 登录 webview 与 reCAPTCHA 铸造窗每次 `mygo.NewEphemeralSession()`，窗口销毁即消失；
  `config/` 下不再有 `login-webview-profile` / `recaptcha-webview-profile`。
- CDP 路径仍使用隔离的 `config/login-browser-profile`（浏览器引擎自管的持久目录），
  用于积累设备状态；登录前定向清 PHPSESSID，保留设备态（ADR 0011 的语义）。
- 两个认证窗口都设为 `Untrusted`：第三方页面不能调用任何绑定方法；只允许 pixiv 域 https 导航。

**登录状态检查**（`internal/auth.Service.Status`）：2s 超时，以同一指纹客户端调
`/ajax/user/self?lang=zh`；401/403 → 清空本地 Cookie、移除失效账号并失效会话缓存；
其余失败保留 Cookie 仅记日志，UI 显示未登录。

**多账号**（`internal/creds`，ADR 0010）：`default` 条目恒为当前激活账号的镜像；
每账号独立条目 `u-<user_id>`；`config/accounts.json` 只存用户元信息，任何 Cookie 不落
config。登录双写镜像/账号条目，`auth_status` 只刷新索引元信息；登出移除当前账号，有剩余
账号时自动激活首个；切号前检查账号已登记。非终态抓取任务存在时，登出 / 切号响应附带
`warning`（任务沿用创建时账号凭据快照执行）。
应用启动时先校验登录态，再读取账号索引，让账号菜单包含校验时补登记的账号。
仅在未登录且账号列表为空时显示未登录提示。

**会话缓存失效**：登录 / 手动登录 / 登出 / 切换账号 / `auth_status` 失效清理 /
WebDAV 恢复账号后统一调用 `SessionCache.Invalidate()`，清空自 uid 与主站 csrf 上下文
（各 30min TTL）。两类缓存分别按来源和内存中的会话摘要区分。相同会话同类探测只发一次，
  最后一名等待者取消才中止。失效后旧响应只返回给原等待者，不能覆盖新条目。失败不缓存，
  摘要不落盘、不进日志。主站 csrf 的写路径自愈覆盖全部 POST 写方法。

### 4.2 抓取任务模型

#### Source（`internal/crawl/sources.go`）

```go
type NovelSourceKind int  // NovelSingle / NovelSeries / NovelUser
type IllustSourceKind int // IllustSingle / IllustUser
```

- `NovelSource.Resolve`：Single → `[(id, nil)]`；Series → `GetSeriesContentAll` 游标取全部话，
  按 `contentOrder` 升序（缺失用 1-based 遍历序兜底）；User → 先展开每个系列（order = 系列内
  序号，跨系列去重），再补不属任何系列的散篇（order = nil，顺序稳定）。
- `IllustSource.Resolve`：Single → `[id]`；User → `profile/all` 的 illusts + manga
  （illusts 在前、manga 在后）。
- 非法 id（解析失败）在 pixiv 解析层跳过。

#### Crawler 与 TaskManager（`internal/crawl/crawler.go` / `task_manager.go`）

- `CreateTask` 校验（category ∈ {novel, illustration}、source_type 合法、非空 PHPSESSID、
  source_id 为正整数；插画来源仅 single/user）通过后：INSERT tasks(pending) → 注册
  `TaskControls` → 后台 goroutine 跑爬虫 → **立即返回 task_id**；校验失败不落库。
- `TaskControls` 用通道保存暂停状态。恢复时唤醒全部等待者，等待者醒后重新检查是否又暂停。
  开始写入、控制命令与终态判定按任务互斥，启动不能覆盖已发出的暂停或取消。取消解除暂停，
  已在下载的当前项结束后退出。已取消或开始收尾的任务忽略迟到的控制命令，异常和超时仍优先。
- 每项开始前检查取消与暂停（暂停时长不计入超时）；已下载
  （`is_novel_downloaded` / `is_illust_downloaded`）只累计跳过数，不逐项发事件。
  单插画预取到页数时按页计，整件重复下载按原分母累计跳过。全集、失败重试及小说按作品计。
  单项失败 → 计入 `failed_ids` 不中断；每项成功即写库 + 推 `task:progress`。
- `RetryFailed`：读原任务 `failed_ids`，逗号拼接为新任务 `source_id`，逐 id 以 Single 语义
  **串行**抓取，**共用新 task_id 累计计数**。
- 超时：运行时长（扣除暂停）超过 `max_wait_seconds`（默认 180s）→ 终态 failed，
  error = "任务超过最大等待时间（{N}s）"。
- 系列来源整包：txt / md / epub 各产出一个文件；逐话成功即写库，失败话不进整包并计入
  `failed_ids`；EPUB 路径写入 `novels.epub_path`。
  `UpdateNovelPaths` 仅更新该小说的 TXT、Markdown 路径，逐字段保留未传值并允许显式空串，不更新任务表。

#### Task 状态机

```
pending → running ⇄ paused
              ↓
       done / failed / canceled
```

省略 `pausing` 过渡态，pause 即时生效；取消终态写 **canceled**；超时 / 外层异常 → failed。

### 4.3 限速、容错与翻译运行

#### Pixiv 请求管线（`internal/pixiv/client.go`）

| 参数 | 值 |
|---|---|
| 并发 | `Concurrency = 2`（信号量） |
| 请求间隔 | 持有信号量期间 `400ms`，成功与失败路径都执行（≈2.5 req/s 峰值） |
| 单请求超时 | 15s |
| 失败重试 | 最多 3 次（首次 + 2 次退避），退避 1s → 2s（`[1,2,4]s`，末位不可达） |
| 429 处理 | 当次不重试；全客户端暂停闸门 60s 后自动恢复 |
| 立即终止（不重试） | 401/403 → Auth、404 → NotFound、429 → RateLimit |
| 失败队列 | 每任务 `failed_ids` 落库（tasks 表 JSON 数组），任务结束 UI 提示重试 |

请求管线 `runGated`：取信号量许可 → 等 429 暂停闸门 → 最多 3 次尝试 → 无论成败在
信号量持有期间 sleep 400ms。ajax 响应体 `error` 按真值语义判断（`null/false/0/""/[]/{}`
为假）→ Client 错误，否则取 `body` 字段（缺失返回整个对象）。以上参数写死，V1 不暴露给用户。

二进制下载保留共享字节缓冲：原图与头像写盘、ugoira 源 ZIP 解包与转码直接借用字节；
图片代理的单飞等待者只复制共享句柄。下载只允许 `*.pximg.net` HTTPS（443），拒绝 URL 内
凭据和非标准端口；下载请求不发送 Cookie 或 `x-csrf-token`。网络错误只回传类别及去
query/fragment 的地址。

#### 小说翻译 Job（ADR 0035 / 0058）

翻译以**一篇作品一个 Job**为单位：系列内其他作品各自独立，不合并、不共享术语。
Job 身份 = 作品 + 原文版本 + 目标语言；内置资源版本与设置快照（不含凭据）随 Job 记录。
同一作品、同一原文版本、同一目标语言重复启动加入既有 Job，`force` 才新建；
原文已是目标语言且未强制时直接返回「无需翻译」（`already_target_language`），不创建 Job、
不调用模型。

- **阶段**：`prepare_source`（注册整篇原文，建立页 / 行 / 片段映射，按语义边界与字符预算
  切块并生成前后邻接窗口，同一行的片段在窗口内直接相接）→ `prepare_constraints`（按块派发扫描子 Agent `dispatch_scan`
  扫描术语、人物关系、风格与对白，聚合并冻结约束版本，ADR 0051）→ `translate`（按块派发
  翻译子 Agent）→ `review`（独立审查子 Agent 对照原文、译文与冻结约束）→ `repair`
  （局部问题用 `revise_draft` 定点修订，必要时只返工受影响块并复检）→ `global_review`
  （主 Agent 读取摘要与抽样，不把全文塞回上下文）→ `publish`（校验块覆盖、审查结论与
  合并报告后写正式结果）。模型声明完成不构成完成条件，由 Go 工具按实际产物与审查状态校验。
- **状态机**：`queued → running → completed`，运行中可进入 `awaiting_confirmation` /
  `pausing → paused` / `needs_attention` / `cancelling → cancelled` / `interrupted`；
  `deleted` 仅作删除标记。等待确认、暂停、需要处理与中断都可在检查后恢复；应用重启
  只把未结束 Job 改为 `interrupted`，不自动发起付费请求。`awaiting_confirmation` 是持久状态：
  重启后从 manifest 与产物重建上下文，`Translation.Confirm` 仍可确认并继续（ADR 0046）。
  术语与风格抽取完成、首次进入等待确认时，若 `notifications_enabled` 开启则发送一条系统
  通知（标题与正文跟随界面语言，含小说标题；重启后的等待不重复通知）。
- **并发**：模型请求受三级闸门控制——全局并发上限（默认 8，1~16）、单小说子任务并发
  （默认 6，1~16）、同时活跃小说数（默认 2，1~8）；实际并发取全局与单小说的较小值。
  全局闸默认**自适应收敛**（AIMD，ADR 0050）：连续 2 次成功容量倍增爬升逼近上限，
  限流（429 / 5xx）、超时与断流等负信号把容量减半（下限 1），起步为上限的一半；
  鉴权、余额、内容拒绝等与速率无关的错误不收缩。`translation_agent_adaptive_concurrency`
  关闭时全局容量恒等于上限。容量变化记录在应用日志（`AIMD 全局调度容量`）。
  等待子任务、执行工具与暂停期间不持有模型请求许可，压缩摘要请求同样经过全局闸门；
  一本长篇不能占满全部槽位。同一小说仍串行，不同小说可并行；子任务并发不再另设 Job 级闸门。
  三级闸门覆盖全部模型请求（含压缩摘要），等待许可可被取消；传输层不另设进程级在飞上限。
- **流间空闲看门狗**：流式与非流式请求在单请求总超时之外叠加响应体读取空闲超时
  （`translation_stream_idle_seconds`，默认 60，10~300）：响应体两次读取之间超过该时长
  即断开报错，挂死流不再占满总超时；keepalive 字节计为活跃。看门狗错误沿用「请求结果未知」
  归类与恢复路径（ADR 0050）。响应体读取与消费通过无缓冲通道交替交接两个 32 KiB 缓冲区，
  先返回同批字节再传递读取错误，超时和主动关闭共用一次取消和一次响应体关闭。
- **实时预览**：主会话与子任务的正文 / 思考增量只进界面预览，不落盘、不写日志；
  每个角色的预览每轮只保留最近 240 字符，模型调用开始与工具派发时以空占位让出槽位。
  并发子任务按「角色 + 块」分槽，主会话生成时优先，否则粘滞跟随当前焦点块；预览事件
  不改写 Job 阶段 / 错误（ADR 0037）。
- **预算**：整篇维护累计模型尝试预算，未显式配置时按 `64 + 32 × 初始分块数` 自动计算，上限为 `2³²−1`
  （`translation_call_budget = 0`）；父任务、子任务、压缩摘要、传输重试与返工共享。
  预算随检查点与 manifest 持久化，恢复、再次派生或细分都不重置。预算耗尽后用户可经
  `Translation.GrantBudget` 手动追加（1~10000，只增不减，随 manifest 持久化）；
  「继续」不自动补预算（ADR 0042）。清单保存基础上限、已用次数与累计追加。恢复直接装载已用次数，
  包括超出基础上限的部分。磁盘与运行中快照均先饱和相加得到生效上限，再扣除已用次数，最少剩余 0。
  追加按顺序落盘，写入失败时不向运行中任务开放这笔额度。恢复、确认、跳过、追加、取消和删除按 Job 串行化，其他任务不等待该 Job 的凭据读取。
- **单轮工具结果预算**：运行层按「工具名 + 参数」预估每个工具调用的结果 token
  （`read_chunk` 按块字符、邻接窗口与随行约束载荷估算，其余工具不参与）；单轮累计超过
  「可用输入 − 固定开销 − 历史保留」时拒绝执行剩余调用，模型收到跳过原因并在下一轮分批读取。
- **上下文压缩**：只在完整工具批次之间执行，保留 `assistant tool_call + tool result` 配对；
  摘要请求计入预算与用量。摘要失败保留原记录并暂停，不做无限「压缩—重试」；压缩救不回来时
  对较早的成功工具结果正文紧急截断（头尾保留 + 中段标注），作为防 `input_too_large` 的最后防线。
  估算令 ASCII 字符权重为 1，其余 Unicode 码点为 4，按权重和的 `11/40` 向上取整。
  窗口按完整码点截取，截断提示占用同一预算。超限时逐次缩小上限，最小到 64 tokens。
  全量原文、译文、术语与审查记录始终从 Job 产物读取，不依赖有损摘要还原。
- **任务续跑**：一轮运行正常结束但完成校验未通过时，带压缩后历史与续跑指令自动续跑；
  保留最后一轮助手消息的正文、推理和协议回放项，只有推理的响应也保留。
  连续无进展（磁盘产物无增长）达 2 次才转 `needs_attention`；两轮完全没有工具调用时错误码为
  `model_declined`。任务级推进不受单轮轮次上限约束，总量仍受调用预算与模型尝试上限约束。
  续跑指令按磁盘产物给出下一步动作与待办块 ID，并声明「只输出文本不算完成、本轮必须包含
  工具调用」；待办清单与 `job_status` 的 `pending_scan` / `pending_translate` /
  `pending_review` / `pending_rework` 共用同一套磁盘判定。
- **主 Agent 轮次预算与 MaxTurns 续跑**：`translation_agent_max_turns` 是**单个子 Agent**
  的单轮模型轮次上限；主 Agent 的单轮预算至少 48 轮（上限仍 clamp 到 128），
  `max_no_progress` / `max_tool_corrections` 与子 Agent 相同。主 Agent 达到单轮上限时，
  已完成阶段产物均已落盘，自动追加「定位下一步、不要重复已完成阶段」的续跑指令重新拉起，
  最多 2 次（与无进展续跑分开计数），每次记录 `run_turn_limit` 日志；续跑仍受取消 / 暂停 /
  预算与停止令牌约束。续跑用尽后错误码仍为 `max_turns`。子 Agent 的 MaxTurns **不续跑**：
  单块在设置轮次内交不出产物按块失败（ADR 0038）。
- **恢复分类**：明确未发送的连接失败有限重试；限流与暂时性服务错误（如 `429` / 上游容量
  不足）在任务级按设置的 `retry_limit` 与退避策略重跑整轮并尊重 `Retry-After`，用尽才转
  `needs_attention`；鉴权 / 余额 / 模型不存在 / 配置不兼容直接暂停并提示修正；已发送但结果
  未知默认不自动重放；输入超限先压缩或细分；输出截断缩块重做；工具参数 / 结构错误有限纠正；
  质检问题优先 `revise_draft` 定点修订；子 Agent 按内容政策显式拒绝（`content_refused`）
  原样重试 1 次后快速失败，不整批 fatal（ADR 0043）。
- **语言策略与假名校验**：日译目标统一三条：①拟声词必须译成目标语言，不保留假名原文；
  ②专有名词优先目标语言译名，没有合适译名时允许官方英文名或通行罗马字；③颜文字原样保留。
  扫描 / 翻译 / 审查提示词与写入校验共用该口径。提交校验对假名逐片段零容忍
  （`japanese_residue`，`major`），豁免颜文字标点、ruby 标记、URL、inline code 与旧任务已冻结的
  假名锁定术语；新约束在 `submit_scan` / `freeze_constraints` 阶段以 `constraint_policy_conflict`
  拒绝假名锁定与「保留拟声词 / 假名」风格（ADR 0047）。
- **注释策略与标记不变量**：ruby 标记（`[rb:原文>读音]`）的数量与结构由提交校验强制保持；
  「注释策略」维度只允许约束读音内容的处理方式。扫描提交与冻结约束时机器归一化
  （`normalize_annotation_policy`）：识别「只取本体 / 不注音 / 删除标记」类冲突表述并改写为
  规范值，记 `annotation_policy_normalized` WARN。审查不得因「存在标记」判违规，也不得提出
  删标记类修法；`revise_draft` 每块限 4 轮，超限以 `revise_limit` 拒绝（ADR 0041）。
- **派发结果与未知块**：`dispatch_scan` / `dispatch_translation` / `dispatch_review` 按块返回
  `ok|permanent|budget_exhausted|unknown_outcome|content_refused|skipped|...`；只有
  `permanent` / `budget_exhausted` 这类全局错误把整批标为 `fatal`，单块 `unknown_outcome`
  与 `content_refused` 只标记该块并继续返回其他块。结果未知且不自动重放的块会被记住，后续
  派发直接短路为 `unknown_outcome`，协调者也不能通过重置阶段使其他块的产物失效；用户手动恢复任务时清空该记忆。
  预览只展示当前阶段版本的草稿和审查结论，过期产物继续保留在磁盘。内容拒绝重试 1 次后记入
  `refused_chunks`（manifest + 内存镜像），后续派发短路且 **resume 不清空**；用户经
  `Translation.SkipChunks` 显式跳过（移入 `skipped_chunks` 并自动继续）或重新发起任务才解除。
  被拒清单与跳过集合整批提交，成功才解除内存标记。跳过块单独计数，不再要求译文和审查，
  产物中回填原文。按完整计划检查片段 ID、页行覆盖与顺序。全部跳过不能发布，其他块及整体验收
  通过后可发布 `complete` 结果，快照保留 `skipped_chunks`（ADR 0043、0065）。
- **审查分级**：`submit_review` 的 `verdict=pass` 允许携带 `minor` 问题；只有
  `major` / `critical` 阻塞。`verdict=needs_fix` 必须至少一条 `major` / `critical`；
  `pass` 含阻塞级问题以 `blocking_issues` 拒绝，`needs_fix` 只有 `minor`（或 issues 为空）
  以 `minor_only` 拒绝，均不落盘。阻塞判定只看当前草稿版本的当前审查版本；`minor` 不进入
  待修清单、不消耗返工额度、不阻止整体复核与发布（ADR 0038）。
- **局部修订**：协调者用 `revise_draft(chunk_id, patches=[{segment_id,text}])` 只替换点名片段，
  未点名片段保持原样（须在约束冻结后调用）；`patches` 非空、`segment_id` 必须属于该块且不
  重复，未知 / 重复 / 跨块片段与空文本整批拒绝，不产生部分写入；提交前重新做覆盖、顺序、
  空值、目标语言与标记保真校验，失败以 `draft_invalid` 拒绝且不写盘。成功后草稿版本 +1、
  旧审查失效，返回 `{chunk_id,version,patched,pending_review:true}`，块回到待审。
- **按块返工额度**：`translation_agent_rework_rounds`（默认 2，0~5）是**每块**额度，按
  `rework_by_chunk` 记录；只有实际重新派发重译的块各自 +1，首次翻译与 `revise_draft` 不计数。
  某块用尽后该块的返工派发以 `rework_limit` 单独失败，其余块照常进行；用户手动 `Resume`
  清空全部块的计数（暂停、取消、限流自动重试与自动续跑不清）。
- **块状态判定**：`chunk_gate` 从磁盘产物计算，记录四个布尔标记，供待办、续跑与收尾共用。
  `draft_valid`（草稿存在、带当前 `translate` 版本戳且结构校验通过；`needs_repair` 只表示
  待返工，不使草稿失效）、`review_current`（审查带当前 `review` 版本戳、对应本版有效草稿，
  包含要求返工的裁决）、`review_pass`（满足 `review_current` 且
  无待修标记，`verdict=pass`，可带 `minor`，不可有 `major` / `critical`）、
  `needs_rework`（有效草稿标了 `needs_repair`，或当前版本审查为 `needs_fix` 或含阻断项）。
  审查与草稿必须属于同一块。`job_status` 与续跑指令的待办按优先级归属：
  `pending_translate` = `!draft_valid`；`pending_rework` = `draft_valid && needs_rework`；
  `pending_review` = `draft_valid && !needs_rework && !review_pass`。进度计数 `translated` =
  `draft_valid`、`reviewed` = `review_pass`、`needs_repair` = `needs_rework`。
  一次状态扫描共用同一份冻结术语和阶段版本。启动时由同一次扫描生成计数、主提示与初始进度，
  每次续跑共用本轮待办和进度。有效扫描、草稿、匹配审查分别计 1、4、2 分，当前冻结约束与带有效戳
  的结果分别计 8、16 分。分数只用于判断有无增长，发布另行校验。目录列表只排除不存在的产物，读取失败时
  回退到逐文件检查。计划中的 ID 在同一 Job 内复用，写盘成功后更新，调用方取得副本。
- **完成判据与收尾**：未跳过的块全部满足 `draft_valid && review_pass`，当前整体复核和
  合并校验通过，正式结果属于本任务、作品和目标语言，状态为 `complete`、未解决数为零，
  正式结果戳与当前整体复核版本匹配，页行与重建的投影一致才完成。`minor` 不阻断。收尾计数从磁盘按 `chunk_gate` 重算并写回
  快照 / manifest，不再沿用在途内存里的陈旧值。收尾与 `needs_attention` 日志记录各块返工轮次、
  返工预算 `used` / `limit`、受影响块 ID、`verdict` 分布与严重度计数（不含正文）。
- **审查 / 返工错误码**：

  | 错误码 | 语义 |
  |---|---|
  | `incomplete_review` | 运行结束仍有块没有有效审查（缺失、版本不匹配或审查未通过） |
  | `rework_exhausted` | 仍有 `major` / `critical` 阻塞，且相关块返工额度已用尽 |
  | `rework_limit` | 工具级拒绝：单块返工额度用尽，其他块仍可继续 |
  | `incomplete_global_review` | 整体复核缺失或未通过，不再用于块级审查失败 |

- **暂停 / 取消 / 确认**：暂停停止派发并停在最近检查点；取消立即传播取消信号并保留已提交
  产物；两者都不清预算与重试记录。`translation_confirm_before_start` 开启时在冻结约束后进入
  `awaiting_confirmation`，浮层可修改术语与风格后「确认并继续」；确认命令在进程内没有句柄时
  （应用重启后）先从磁盘重建任务上下文。进入等待确认时按 `notifications_enabled` 发送系统
  通知（ADR 0046）。只有 `awaiting_confirmation` 接受确认，重复或迟到的确认不得重写约束或
  拉起任务。取消已完成或已取消任务保持原状态，内存与磁盘路径一致。
- **子 Agent 与工具**：默认一层，主 Agent 可派发扫描 / 翻译 / 审查子 Agent，子 Agent 不再派生。
  派发按块分配结果位置，`sync.WaitGroup` 等待本批结束后统一按块 ID 稳定排序。工具按角色白名单注册：
  - 主 Agent 16 个：`load_resource`、`prepare_source`、`read_chunk_summary`、`read_chunk`、
    `submit_scan`、`freeze_constraints`、`dispatch_scan`、`dispatch_translation`、
    `dispatch_review`、`revise_draft`、`read_review_summary`、`merge_drafts`、
    `record_global_review`、`publish`、`reset_phase`、`job_status`；
  - 翻译 3 个：`load_resource`、`read_chunk`、`submit_translation`；
  - 扫描 3 个：`load_resource`、`read_chunk`、`submit_scan`；
  - 审查 4 个：`load_resource`、`read_chunk`、`read_translation`、`submit_review`。

  未注册工具、路径参数与越权调用一律拒绝。协调者系统提示词为基础提示 + 角色契约 + 工具契约
  拼接；翻译 / 审查 / 扫描子 Agent 系统提示词只有基础提示，角色契约与工具契约随首条用户消息
  注入，冻结术语与风格随 `read_chunk` 工具结果返回（约束未冻结时为空）。工具结果设长度 /
  token 上限，超出时由调用方分页或改传产物引用；`read_chunk` 在单块载荷超 token 上限时返回
  `chunk_too_large`，全文超限由派发侧映射为输入超限、交 `split_chunk` 自动细分后重试。
- **模型契约**：三协议（Chat Completions 默认 / Responses / Anthropic Messages，ADR 0020）、
  URL 与端点推导、系统代理、单请求超时（默认 600s，ADR 0023）、禁重定向、
  opencode 会话头（按小说 `pixiv-tool-novel-<novel_id>`，ADR 0021）、思考参数按协议归一化
  （ADR 0032）、输出上限分档与默认思考（ADR 0033）。上限同义字段并存时优先取本协议字段，
  其余依次取 `max_completion_tokens`、`max_tokens`、`max_output_tokens`，最终请求只发一个，
  本次显式运行上限优先。审查子任务只降低已有思考强度（Chat 顶层 / Responses 嵌套降至 `low`，
  Anthropic 压低已启用的预算），不重新开启已关闭的思考，并要求「读完一块就提交
  `submit_review`、不写分析正文、detail ≤ 120 字、issues ≤ 5 条」。生成请求固定流式
  （ADR 0025）；自动重试用于明确未发送的
  连接失败、可重试的限流 / 暂时性错误，以及提供商内容过滤拒绝（`content_filtered`：
  按同一退避策略重发，重试耗尽后转人工更换模型 / 网关）；已发送但结果未知默认不自动重放。
  收到响应后，读取失败归入结果未知，流内错误也不能因网关的连接诊断而归入未发送。
  计算上限和统计用量只转换可表示的非负整数，用量额外兼容整数字符串。
  `internal/llm` 统一解析 SSE 增量：正文 / 思考二分类、工具参数增量、tool call ID 与结果配对、
  推理签名 / 不透明续传字段按协议保留；Responses 的推理项在下一轮按原样回放，Anthropic
  的签名思考块与 `redacted_thinking` 按原生项回放，截断流不交付部分回放项。
  空行结束当前 SSE 事件，裸 JSON 错误单独解码。每个协议内工具序号按首次出现次序编号，
  只发一次结束事件。完整参数优先于同一调用的增量，执行和回放共用最终值。
  Chat Completions 下，Command Code Reflection 的每条助手历史消息都会携带
  `reasoning_content`，保留模型返回的思考原文供工具调用后的下一轮请求使用。
- **持久化与失败不发布**：每个 Job 独占 `data/translations/v2/<novel_id>/<job_id>/` 目录，
  原文、分块、草稿、审查、整体复核、会话、检查点与临时文件全部落在其中；所有产物
  「临时文件 + rename」原子提交。替换失败保留原目标。草稿 / 审查带版本并拒绝版本回退。覆盖、顺序、重复、空值、
  目标语言或标记保真校验失败时不得发布；仍有未解决块则为 `partial` / `needs_attention`，
  已通过块与旧可读版本不被失败结果覆盖。
  同一准备阶段重复执行时按原始块顺序及完整片段序列校验细分计划，匹配则保留叶块。
  合并按页、行、行内序号的数值顺序拼接，重复细分不会使新分配的块 ID 改变正文顺序。
- **v1 兼容**：`internal/translate/legacy.go` 保留旧单页两轮缓存读取，`Translation.Get` 仍可读
  旧页缓存；`Translation.Result` 只把 v2 中状态为 `complete` 的结果投影给阅读器，没有完整 v2
  结果时回退 v1 旧缓存并标记 `partial`，绝不冒充已审查结果；v2 处于 `partial` /
  `needs_attention` 时不发布阅读器投影。旧的单页翻译命令已移除。
- **译文本地导出**（`Translation.Export`）：把最新已完成 v2 Job 的 `result.json` 与
  `source/source.json` 渲染为 txt / md / epub 写入输出目录 `novel/`。纯本地操作：不联网、
  不建抓取任务、不受已下载去重影响；只接受 `manifest.state = completed` 且
  `result.status = complete` 的 Job；v1 旧缓存不支持导出；`source.json` 缺失按损坏跳过。
  渲染沿用发布投影行级规则（缺失译文的行回退原文）；epub 复用下载管线的 EPUB 结构（ADR 0054）。
- **系列译文导出**（`Translation.ExportSeries`，ADR 0054）：要求全系列每一话都已有同语言译文。
  校验：联网取系列目录（游标取全目录），以 contentOrder 最小话的最新可用译文 Job 的目标语言
  为基准，逐话要求存在该语言 `state = completed` 且 `status = complete` 的 Job；任一话缺失
  译文或语言不一致 → 结构化错误 `translation_incomplete`。校验通过后正文全部读本地 Job 产物，
  按所选格式各产出一个整包文件，命名 `{系列词干}_{语言后缀}.{ext}`。
- **下载面板译文可用性预检**：只读现有 IPC，不新增命令。单篇：`Translation.Jobs` 中该小说存在
  `state = completed` 的 Job 即可用；系列：登录后经 `Browse.NovelSeries` 聚合完整目录，以
  contentOrder 最小话的最新 completed Job 目标语言为基准，要求每话都存在同语言 completed Job，
  任一话不满足即禁用并提示缺话数；用户来源不支持译文导出。

| 参数（翻译运行） | 值 |
|---|---|
| 全局 / 单小说请求并发 | 8 / 6（1~16）；全局默认自适应收敛（AIMD，可关） |
| 同时活跃小说 | 2（1~8） |
| 单请求超时 | 600s（30~3600，`translation_timeout_seconds`） |
| 流间空闲看门狗 | 60s（10~300，`translation_stream_idle_seconds`） |
| 自动网络重试 | 2 次（0~5），退避 1s 起、上限 120s，尊重 `Retry-After` |
| 每块质检返工 / 超限细分 | 2 轮（0~5）/ 3 层（0~5） |
| 单子任务轮次 / 主 Agent 无进展上限 | 24（4~128）/ 8 轮（3~32） |
| 分块 | 目标 3000 字符（500~100000）、上限 6000 字符（1000~200000）、邻接前后各 600 字符 |
| 未知模型上下文 / 预算输出上限 | 131072（16384~2097152）/ 16384（1024~262144，且不超过上下文；默认分块下实际请求上限同为 16384）。旧默认 32768 在加载期一次性迁移到 131072 |
| 压缩触发 / 近期历史 / 摘要目标 | 可用输入预算 75%（50~90%）/ 4096 / 2048 tokens |
| 累计调用预算 | 0 = 自动 `64 + 32 × 初始分块数`（1~1000000 可自定义） |

运行参数存 `settings.json`（§5.2），一级设置只显示「推荐 / 已修改 N 项」摘要，完整参数在
二级高级页；保存前做交叉校验（分块目标 ≤ 上限、输出上限 ≤ 上下文窗口、近期历史 + 摘要 ≤
上下文窗口）。

#### 翻译缓存与清理

- 缓存清理沿用翻译服务的运行态检查：只要还有 Job 在运行或收尾中，`Maintenance.ClearCache("translation")`
  直接拒绝；暂停且已到检查点、等待确认、失败与已中断的 Job 允许清理，但清理会**同时删除其
  恢复数据**。
- 清理成功后递增缓存世代并清空后端索引；迟到回调携带旧世代时写入层直接拒绝，不重建已删除
  的 Job 目录。删除单个 Job 走同一拥有者语义，整棵目录（含 chunks / sessions / checkpoints /
  temporary / output）一起删除。

### 4.4 Exporter

导出器按配置选择（`internal/epub/exporter.go`）：`txt`（正文原样写入，`[newpage]` 等标记保留）、
`markdown`（行级标记转换）与 `epub`（EPUB 3.0 容器，ADR 0054）；未知格式忽略、顺序跟随输入、
重复保留。

**文件名净化（`internal/filename`）**：`[<>:"/\\|?*\x00-\x1f]` 全部替换为 `_`，再 strip 两侧的
`'_. '`。

**Markdown 行级规则**（逐行处理，strip 后判断行首）：

| 输入 | 输出 |
|---|---|
| `[chapter:X]`（整行以 `]` 结尾） | `\n## X\n` |
| 整行 `[newpage]` | `\n---\n` |
| `[jump:` 开头行 | 删除 |
| `[pixivimage:` / `[uploadedimage:` 开头行 | `<!-- 图片占位 -->` |
| 行内 `[rb:A>B]` | `A(B)` |
| 其余行 | 原样 |

**EPUB 导出**（`internal/epub`，手写 EPUB 3.0 容器）：

- **容器结构**：`mimetype`（Stored 无压缩、必须为首文件）→ `META-INF/container.xml` →
  `OEBPS/` 下 `content.opf` + `nav.xhtml` + `toc.ncx` + `style.css` + `cover.xhtml` +
  `images/*` + 章节 XHTML。单篇 = 1 个章节文件；系列整包 = 每话 1 个章节文件（按 contentOrder 顺序）。
- **标记转换**：`[chapter:X]` → `<h2>X</h2>`；整行 `[newpage]` → `<div class="page-break">`；
  `[rb:A>B]` → `<ruby>A<rt>B</rt></ruby>`；`[[jumpuri:text > url]]` → `<a href="url">text</a>`；
  `[jump:...]` / `[jumpurl:...]` 删除；图片标记取图成功 → `<img>`，失败 → 文字占位块；
  其余行逐行 `<p>`（空行折叠，全部 HTML 转义）。
- **内嵌图片取材**：`[uploadedimage:id]` → 同响应 `textEmbeddedImages` 的 URL
  （1200x1200 优先，回退 original → 480mw → 240mw → 128x128）；`[pixivimage:id(-N)]` →
  `/ajax/illust/{id}`（第 0 页 `urls.original`）或 `/ajax/illust/{id}/pages`（第 N 项）。
  单图下载失败降级为文字占位块，不中断任务。
- **封面**：pixiv 封面优先——单篇取 `coverUrl`，系列取 `/ajax/novel/series/{id}` 的 `cover`
  （兼容字符串与对象两形态，取 1200x1200 档）；缺失或下载失败 → 后端生成占位封面 PNG
  （1000×1414，色板移植自下载历史宫格，标题自动缩字号最多 3 行 + 作者名 + 「小说」印章）。
  `internal/epub/cover.go` 用 Go 图像库光栅化系统字体；候选全缺失 → 纯色无字封面。

**默认文件命名**：

| 来源 | 文件名 |
|---|---|
| 单篇 | `<title>_<novelId>.txt/.md/.epub` |
| 系列内（user 来源逐篇） | `{zfill(order)}_<title>.txt/.md/.epub`，宽度 = page_count ≤ 99 ? 2 位 : 3 位 |
| 插画单页 | `<title>_<artworkId>_p{N}.<ext>`（多页 p0..pN-1；ext 从 URL 末段取，取不到 → bin） |
| ugoira 动图 | `<title>_<artworkId>_ugoira.gif` |

**ugoira 动图导出**（ADR 0056）：单作品、用户全集和右键保存共用同一路径。下载原始尺寸 ZIP
（`originalSrc` 优先，回退 `zip_urls.original`），按 `frames` 元数据顺序读取 JPEG / PNG 帧并
生成循环 GIF，帧时长四舍五入到 10ms，最短 10ms。编码完成后从同目录临时文件提交 GIF，
再更新下载历史。旧 ZIP 文件保留，重新下载成功后历史指向 GIF。

标题净化后为空：小说文件名只剩 id 后缀（`_12345.md`），插画以 artwork id 兜底。
插画 URL 扩展名仅接受 1–8 位 ASCII 字母数字，其余用 `bin`，防止路径分隔符或 Windows ADS 注入。

**自定义文件名模板**：settings 三键（见 §5.2），任务创建与失败项重试均在创建时刻从设置快照
取值、随任务参数固定，运行中改设置不影响进行中任务。

| settings.json 键 | 默认模板 | 作用于 |
|---|---|---|
| `illust_filename_template` | `{title}_{pid}_p{page}` | 插画普通页与 ugoira 词干 |
| `novel_filename_template` | `{title}_{nid}` | 小说单篇 |
| `novel_series_filename_template` | `{order}_{title}` | user 来源系列各话；series 来源整包词干 |

默认模板产物与现行命名 byte 级一致。模板 = 字面文本 + `{占位符}`：

| 占位符 | 含义 | 取值兜底 |
|---|---|---|
| `{user}` | 作者名 | 空 → `user_{uid}` |
| `{uid}` | 作者 ID | 总有值 |
| `{title}` | 作品名（渲染时统一净化） | 净化后空 → 插画用 pid、小说用 nid |
| `{pid}` | 插画 ID（仅插画模板可用） | — |
| `{page}` / `{page1}` | 页序 0 起 / 1 起（仅插画模板可用） | — |
| `{nid}` | 小说 ID（仅小说 / 系列模板可用） | — |
| `{order}` | 系列话序，零填充宽度沿用现行规则（≤ 99 → 2 位，否则 3 位） | 非系列为空值 |
| `{sid}` | 系列 ID | 非系列为空值 |

渲染规则：占位符替换后整体过净化；空值占位符删除该 token 并从紧邻前导字面段末尾吸收
1 个分隔符（`_` / `-`）；ugoira 先删除全部 `{page}` / `{page1}` 及其前导字面段末尾的分隔符，
净化后固定追加 `_ugoira` 与 `.gif`；渲染结果净化后为空 → 回落现行默认命名。
模板路径下小说空标题以 nid 兜底（默认模板产 `12345_12345.md`），现行 `make_filename` 无兜底
产 `_12345.md`——默认模板仅在空标题场景与现行命名不同。

校验（前后端一致）：非空；≤ 200 字符；禁含 `< > : " / \ | ? *` 与 ASCII 控制字符；
`{}` 必须配对；占位符必须在对应用途白名单内；插画模板必须含 `{page}` 或 `{page1}`；
系列模板必须含 `{order}`。保存时非法模板拒绝且不落盘；手改 settings.json 写入非法模板在
加载期回落默认并记日志。

**译文导出命名**：现行 / 模板词干不变，扩展名前插入 `_<语言后缀>`（`zh-CN` → `_CN`、
`zh-TW` → `_TW`，其余取 `-` / `_` 前主码大写如 `en` → `_EN`，空值回落 `_CN`）。输出与抓取
同目录（`novel/` 子目录），同名覆盖。

**目录布局**：小说统一平铺在输出目录 `novel/` 子目录（系列归属由文件名序号表达，译文导出
文件同目录）；插画在 `pic/` 子目录，用户全集再套一层
`pic/users/<sanitize(作者名)>_<userId>/`（拿不到作者名退回 `user_<userId>`）。
多页原图 URL：登录态 `meta.pages[].image_urls.original` 优先，缺失时从 p0 直链按
`_p0.{ext} → _p{N}.{ext}` 推导兜底。

**系列来源整包**（ADR 0054）：series 来源下载改为整包自动拼接——txt / md / epub 每种格式
各产出一个文件；整包文件名走 `novel_series_filename_template`，渲染为空回落
`sanitize(系列标题)_{sid}`；user 来源仍逐篇落盘、命名不变。EPUB 产物路径写入
`novels.epub_path`（§5.1）。系列目录获取为游标循环聚合，逐话 `GetNovel` 全文，复用既有
限速管线。任务事件沿用 `task:progress` / `task:done`，series 整包 total = 话数、
done = 已完成话数、current_title = 当前话标题。

---

## 5. 数据模型

### 5.1 SQLite Schema

文件位置：`data/app.db`。`internal/store.Open` 设 `PRAGMA journal_mode=WAL`、
`PRAGMA foreign_keys=ON`、`SetMaxOpenConns(1)`，并用包内互斥锁串行化每个方法。

```sql
-- 已抓小说（去重 + 历史浏览 + 更新检测）
CREATE TABLE IF NOT EXISTS novels (
  novel_id          INTEGER PRIMARY KEY,
  title             TEXT NOT NULL,
  series_id         INTEGER,
  series_order      INTEGER,
  author_id         INTEGER NOT NULL,
  author_name       TEXT,
  page_count        INTEGER,
  text_length       INTEGER,
  captured_at       TEXT NOT NULL,         -- ISO8601 UTC
  modification_date TEXT,
  txt_path          TEXT,
  md_path           TEXT,
  epub_path         TEXT,                  -- EPUB 产物路径（ADR 0054）
  status            TEXT NOT NULL DEFAULT 'ok'   -- 'ok' | 'failed' | 'partial'
);
CREATE INDEX IF NOT EXISTS idx_novels_series ON novels(series_id);
CREATE INDEX IF NOT EXISTS idx_novels_author ON novels(author_id);

-- 任务进度（断点续传）
CREATE TABLE IF NOT EXISTS tasks (
  task_id     TEXT PRIMARY KEY,
  source_type TEXT NOT NULL,               -- 'single' | 'series' | 'user'
  source_id   TEXT NOT NULL,
  category    TEXT NOT NULL DEFAULT 'novel',
  status      TEXT NOT NULL DEFAULT 'pending',
  total       INTEGER DEFAULT 0,
  done        INTEGER DEFAULT 0,
  skipped     INTEGER DEFAULT 0,
  failed_ids  TEXT DEFAULT '[]',
  pages       TEXT NOT NULL DEFAULT '[]',
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  error       TEXT
);

-- 已抓插画（去重 + 历史）
CREATE TABLE IF NOT EXISTS illustrations (
  artwork_id  INTEGER PRIMARY KEY,
  title       TEXT NOT NULL,
  author_id   INTEGER NOT NULL,
  author_name TEXT,
  illust_type INTEGER DEFAULT 0,           -- 0=插画 1=漫画 2=ugoira
  page_count  INTEGER DEFAULT 1,
  saved_paths TEXT DEFAULT '[]',
  saved_pages TEXT NOT NULL DEFAULT '[]',
  captured_at TEXT NOT NULL,
  status      TEXT NOT NULL DEFAULT 'ok'
);
CREATE INDEX IF NOT EXISTS idx_illustrations_author ON illustrations(author_id);

-- 浏览访问历史（kind='illust'|'manga'|'novel'）
CREATE TABLE IF NOT EXISTS browse_history (
  work_id     INTEGER NOT NULL,
  kind        TEXT    NOT NULL,
  title       TEXT    NOT NULL DEFAULT '',
  author_id   INTEGER NOT NULL DEFAULT 0,
  author_name TEXT    NOT NULL DEFAULT '',
  cover       TEXT    NOT NULL DEFAULT '',
  page_count  INTEGER NOT NULL DEFAULT 0,
  x_restrict  INTEGER NOT NULL DEFAULT 0,
  visited_at  TEXT    NOT NULL,
  PRIMARY KEY (kind, work_id)
);
CREATE INDEX IF NOT EXISTS idx_browse_history_visited ON browse_history(visited_at DESC);

-- 以图识图搜索历史（成功后自动记录；同 source 覆写，保留最近 200 条）
CREATE TABLE IF NOT EXISTS saucenao_search_history (
  id           INTEGER PRIMARY KEY,
  source_type  TEXT NOT NULL,             -- 'file' | 'url'
  source       TEXT NOT NULL UNIQUE,
  label        TEXT NOT NULL DEFAULT '',
  result_count INTEGER NOT NULL DEFAULT 0,
  searched_at  TEXT NOT NULL              -- RFC3339 UTC
);
CREATE INDEX IF NOT EXISTS idx_saucenao_search_history_searched
  ON saucenao_search_history(searched_at DESC);

-- 浏览搜索历史（六元组去重，保留最近 200 条）
CREATE TABLE IF NOT EXISTS browse_search_history (
  id           INTEGER PRIMARY KEY,
  word         TEXT NOT NULL,
  kind         TEXT NOT NULL,
  "order"      TEXT NOT NULL DEFAULT '',
  mode         TEXT NOT NULL DEFAULT '',
  s_mode       TEXT NOT NULL DEFAULT '',
  users_iri    TEXT NOT NULL DEFAULT '',
  creator_only INTEGER NOT NULL DEFAULT 1,
  searched_at  TEXT NOT NULL,
  UNIQUE(word, kind, "order", mode, s_mode, users_iri)
);
CREATE INDEX IF NOT EXISTS idx_browse_search_history_searched
  ON browse_search_history(searched_at DESC);
```

**轻量迁移**：`initSchema` 先按 `PRAGMA table_info(<表>)` 探测列是否存在，缺失即 `ALTER TABLE`
补齐（旧库升级不需要重建表）：

- `tasks.category`（`TEXT NOT NULL DEFAULT 'novel'`）；
- `tasks.pages`（`TEXT NOT NULL DEFAULT '[]'`）：部分页下载的 0 起页码集合，任务创建时写入、
  失败项重试原样复制，重启后仍可见；
- `illustrations.saved_pages`（`TEXT NOT NULL DEFAULT '[]'`）：已保存页的 0 起页码，与
  `saved_paths` 同序一一对应；旧行该列为空 / 非法 JSON 时按 `saved_paths` 长度推断连续页码
  （ugoira 推断为 `[0]`），只在读取出口归一、不写回；
- `novels.epub_path`（`TEXT`，可空）：旧库探测缺失即补齐，旧行该列为空，仅在产出 EPUB 后写入；
- `browse_search_history.creator_only`（`INTEGER NOT NULL DEFAULT 1`）：旧库补列，用户搜索结果
  的「仅创作者」档位随行持久化。

### 5.2 配置文件

`config/settings.json`（config 目录位置见 §5.4），键为 snake_case，与旧版本逐字段兼容
（`internal/config`）。序列化不省略键：`backend_port` 为 `null`、`translation_models` 为 `[]`。

```json
{
  "output_dir": "C:\\Users\\<user>\\Downloads\\pyxidanthera",
  "output_formats": ["txt", "markdown"],
  "language": "zh-CN",
  "theme": "auto",
  "theme_color": "pixiv",
  "startup_page": "/browse/home",
  "backend_port": null,
  "max_wait_seconds": 180,
  "show_r18": true,
  "thumb_quality_grid": "medium",
  "thumb_quality_detail": "medium",
  "thumb_quality_fullscreen": "large",
  "image_cache_max_mib": 512,
  "image_preload_enabled": true,
  "image_preload_pages": 6,
  "detail_image_scale": 1.0,
  "novel_font_scale": 1.0,
  "novel_bg_color": "",
  "illust_filename_template": "{title}_{pid}_p{page}",
  "novel_filename_template": "{title}_{nid}",
  "novel_series_filename_template": "{order}_{title}",
  "saucenao_api_key": "",
  "translation_api_url": "",
  "translation_api_format": "chat_completions",
  "translation_model": "",
  "translation_models": [],
  "translation_target_language": "",
  "translation_timeout_seconds": 600,
  "translation_stream_idle_seconds": 60,
  "translation_extra": {},
  "translation_agent_global_concurrency": 8,
  "translation_agent_novel_concurrency": 6,
  "translation_agent_active_novels": 2,
  "translation_agent_adaptive_concurrency": true,
  "translation_agent_retry_limit": 2,
  "translation_agent_backoff_base_ms": 1000,
  "translation_agent_backoff_max_seconds": 120,
  "translation_agent_rework_rounds": 2,
  "translation_agent_split_depth": 3,
  "translation_agent_tool_corrections": 2,
  "translation_agent_max_turns": 24,
  "translation_agent_stall_limit": 8,
  "translation_agent_context_window": 131072,
  "translation_agent_output_cap": 16384,
  "translation_agent_compact_percent": 75,
  "translation_agent_recent_history_tokens": 4096,
  "translation_agent_summary_tokens": 2048,
  "translation_agent_chunk_target_chars": 3000,
  "translation_agent_chunk_max_chars": 6000,
  "translation_agent_context_chars": 600,
  "translation_call_budget": 0,
  "translation_agent_replay_unknown": false,
  "translation_confirm_before_start": false,
  "notifications_enabled": true,
  "webdav_url": "",
  "webdav_username": "",
  "sync_scope_history": true,
  "sync_scope_auth": true,
  "sync_scope_saucenao": true
}
```

- `output_dir` 默认 = **系统下载目录/pyxidanthera**（`~/Downloads/pyxidanthera`）；旧默认值字面量
  `"downloads"` 在加载时自动迁移。仍支持绝对路径或相对路径（相对路径锚定 data 目录）。
  JSON 损坏时备份为 `settings.json.corrupt-{mtime_ns}` 后重建默认。
- `max_wait_seconds`：任务最大运行时长（秒），默认 180，合法区间 30~86400；任务运行超过该
  时长自动标记 failed（**不含暂停时间**）。
- `theme` / `theme_color`：主题模式与色板；两个键都在保存白名单内。
- `thumb_quality_*`：三档缩略图设置；详情页 `medium` = 接口 `regular` 原样，不映射 540 段；
  手改非法档位加载期回落默认。
- `image_cache_max_mib`：图片磁盘缓存上限（MiB），默认 512，区间 256~2048；每次写入后实时读取；
  分区淘汰见 ADR 0028。手改越界值加载期回落 512。
- `image_preload_enabled` / `image_preload_pages`：作品查看器图片预加载开关（默认 `true`）与向后
  预读页数（默认 `6`，合法区间 1~20）；手改越界值加载期回落 6，关闭后仅加载当前可见页。
- `show_r18`：全局 R-18 展示开关（默认 `true`）。关闭后列表在渲染期隐藏 `x_restrict >= 1` 的
  作品；详情页仍可访问，仅在关闭时保留模糊遮罩 + 「显示」确认。
- `detail_image_scale`：详情页图片宽度占比（默认 1.0，区间 0.5~1.0，10% 步进）；只由详情页
  缩放控件写入。
- `novel_font_scale`：小说正文字号缩放（默认 1.0，区间 0.75~2.0）；只由阅读器底栏写入。
- `novel_bg_color`：小说阅读背景色语义键（空串 = 跟随主题；`green` / `kraft` / `warm` /
  `mist` / `blush`）；只由阅读器底栏写入。
- 三个文件名模板：规则见 §4.4；保存时非法模板拒绝，加载期非法值回落默认。
- `saucenao_api_key`：以图识图 API Key（默认空），搜索的必填前置；仅保存在本机
  settings.json，不入库、不写日志、不进报错原文；可经 WebDAV 同步（ADR 0053）。
- `translation_api_url` / `_format` / `_model` / `_models` / `_target_language` / `_extra`：
  翻译连接与模型；`translation_models` 是缓存的可用模型列表。URL 按协议推导端点后缀，
  `/models` 同源推导；OpenAI 系 Bearer，Anthropic 走 `x-api-key` + `anthropic-version`。
- `translation_timeout_seconds`：单次模型请求超时（秒，默认 600，区间 30~3600）；超时文案跟随
  该值报出实际秒数；「检测可用」用草稿里的同名字段，「获取模型列表」固定 30 秒。
- `translation_stream_idle_seconds`：流间空闲看门狗（秒，默认 60，区间 10~300）；与单请求总超时
  独立校验（`stream_idle_invalid`）。
- **翻译运行参数（23 个键）**：`TRANSLATION_AGENT_INT_RULES` 是区间与默认值的唯一真相源，
  布尔键见 `TRANSLATION_AGENT_BOOL_KEYS`。一级「小说翻译」只放连接与常用项，下列参数收在
  「高级设置」二级页：

  | 键 | 默认 | 区间 | 含义 |
  |---|---|---|---|
  | `translation_agent_global_concurrency` | 8 | 1~16 | 全局模型请求并发上限（所有小说共用） |
  | `translation_agent_novel_concurrency` | 6 | 1~16 | 单小说子任务并发（受全局上限约束） |
  | `translation_agent_active_novels` | 2 | 1~8 | 同时活跃小说数，其余排队 |
  | `translation_agent_retry_limit` | 2 | 0~5 | 自动网络重试次数（不含首次） |
  | `translation_agent_backoff_base_ms` | 1000 | 500~30000 | 自动退避基础延迟（毫秒） |
  | `translation_agent_backoff_max_seconds` | 120 | 10~600 | 自动退避上限（秒） |
  | `translation_agent_rework_rounds` | 2 | 0~5 | 每块质检返工轮数（按块独立计数） |
  | `translation_agent_split_depth` | 3 | 0~5 | 超限细分深度 |
  | `translation_agent_tool_corrections` | 2 | 0~3 | 工具参数 / 结构纠正次数 |
  | `translation_agent_max_turns` | 24 | 4~128 | 单个子 Agent 的单轮模型轮次 |
  | `translation_agent_stall_limit` | 8 | 3~32 | 主 Agent 无进展上限（轮） |
  | `translation_agent_context_window` | 131072 | 16384~2097152 | 未知模型上下文窗口 |
  | `translation_agent_output_cap` | 16384 | 1024~262144 | 预算器使用的单请求输出上限 |
  | `translation_agent_compact_percent` | 75 | 50~90 | 自动压缩触发（可用输入预算百分比） |
  | `translation_agent_recent_history_tokens` | 4096 | 512~131072 | 保留近期历史（token） |
  | `translation_agent_summary_tokens` | 2048 | 256~65536 | 摘要目标（token） |
  | `translation_agent_chunk_target_chars` | 3000 | 500~100000 | 分块目标字符数 |
  | `translation_agent_chunk_max_chars` | 6000 | 1000~200000 | 分块字符上限 |
  | `translation_agent_context_chars` | 600 | 0~20000 | 邻接参考窗口（前后各多少字符） |
  | `translation_call_budget` | 0 | 0~1000000 | 整篇累计模型调用预算；0 = 自动公式 |
  | `translation_agent_replay_unknown` | false | 布尔 | 请求结果未知时是否自动重放 |
  | `translation_agent_adaptive_concurrency` | true | 布尔 | 全局并发自适应收敛（AIMD） |
  | `translation_confirm_before_start` | false | 布尔 | 启动前确认术语与风格 |

  保存前交叉校验：分块目标 ≤ 上限、输出上限 ≤ 上下文窗口、近期历史 + 摘要目标 ≤ 上下文窗口；
  越界或冲突拒绝保存并定位到二级分类字段。非法值在加载期回落到默认。
- `notifications_enabled`：系统通知开关，默认 `true`（ADR 0046）。当前只在术语与风格抽取完成、
  任务进入 `awaiting_confirmation` 时发送一条系统通知；文案跟随界面语言，正文带小说标题。
- `webdav_url` / `webdav_username`：WebDAV 地址与用户名（默认空串 = 未配置 / 匿名）。
  同步动作解析地址时要求 `http` / `https`、有 host，拒绝 query、fragment 与 URL 内嵌凭据
  （`sync_url_invalid`），并 trim、去掉尾部 `/`。远端文件固定为
  `<目录>/pyxidanthera-sync.bin`。用户名非空时必须有 WebDAV 密码，否则报
  `sync_config_incomplete`。
- `sync_scope_history` / `sync_scope_auth` / `sync_scope_saucenao`：同步范围开关，默认均 `true`；
  命令 `scopes` 只接受 `history` / `auth` / `saucenao`，空集或未知值 → `sync_no_scope`。
- 同步凭据**不进** `settings.json`：WebDAV 密码与同步口令分别在系统凭据库 service
  `pyxidanthera.sync` 的 `webdav-password` / `sync-passphrase` 条目（§5.3）。
  同步口令可选；未配置时用内置默认口令派生加密密钥（ADR 0049，保护强度为混淆级）。
- 以上各键在 `settings_save` 白名单内（`internal/settings/patch.go` 共 59 个键，含兼容保留的
  `backend_port`）；`translation_api_key` 是补丁里的独立写入键，不进 Settings 结构或文件。
  `Settings.Get` 额外返回 `translation_key_configured` 布尔、`translation_key_error` 安全文案，以及
  `webdav_password_configured` / `sync_passphrase_configured` 两个布尔（凭据库不可用按未配置降级，
  不返回任何原文）。
- `Settings.Save(settings, webdavPassword?, syncPassphrase?)`：后两个可选参数是同步凭据的独立
  写入通道——省略 = 保持既有条目，空串 = 删除条目。同步口令只 trim、不再校验长度（ADR 0049）；
  WebDAV 密码不 trim。凭据写入失败返回 `sync_credential_save_failed`（`field` 为对应参数名），
  配置回滚，内存设置不更新。
- `Settings.Save` 校验 / 保存失败返回结构化错误 `{code, field, message}`（ADR 0044）：
  `code` 是稳定错误码（前端 i18n 键 `settings.errors.<code>` 的依据）、`field` 是触发键名
  （整体性错误为 `null`）、`message` 是中文兜底文案。错误码对照：

  | code | field |
  |---|---|
  | `output_dir_empty` / `output_dir_invalid` / `output_dir_create_failed` | `output_dir` |
  | `max_wait_invalid` | `max_wait_seconds` |
  | `translation_timeout_invalid` | `translation_timeout_seconds` |
  | `image_cache_max_invalid` | `image_cache_max_mib` |
  | `image_preload_enabled_invalid` | `image_preload_enabled` |
  | `image_preload_pages_invalid` | `image_preload_pages` |
  | `detail_image_scale_invalid` | `detail_image_scale` |
  | `novel_font_scale_invalid` | `novel_font_scale` |
  | `novel_bg_color_invalid` | `novel_bg_color` |
  | `palette_invalid` | `theme_color` |
  | `startup_page_invalid` | `startup_page` |
  | `thumb_tier_invalid` | `thumb_quality_grid` / `thumb_quality_detail` / `thumb_quality_fullscreen` |
  | `filename_template_invalid` | 三个模板键 |
  | `translation_models_invalid` | `translation_models` |
  | `agent_int_invalid` / `agent_bool_invalid` | 对应运行参数键 |
  | `settings_bool_invalid` | `notifications_enabled` / 同步范围键 |
  | `agent_settings_invalid` | `null`（交叉约束冲突） |
  | `show_r18_invalid` | `show_r18` |
  | `saucenao_key_invalid` | `saucenao_api_key` |
  | `translation_key_invalid` / `credential_save_failed` | `translation_api_key`（回滚失败为 `null`） |
  | `sync_credential_save_failed` | `sync_passphrase` / `webdav_password`（回滚失败为 `null`） |
  | `translation_settings_invalid` / `settings_invalid` / `save_failed` / `internal` | `null` |

  同步命令（`Sync.TestConnection` / `Sync.Upload` / `Sync.Download`）另有独立的
  `SyncError {code, field, message}`，码表见 §7；`sync_decrypt_failed` 的 `field` 为
  `sync_passphrase`，`sync_config_incomplete` 的 `field` 为 `webdav_url` 或 `webdav_password`，
  `sync_network_error` 的 `field` 为 `webdav_url`。

### 5.3 凭据存储

统一使用 **MyGo Secrets**（`mygo.Secrets.Service(...)`），entry 名为 service/account：

| service | account | 内容 |
|---|---|---|
| `pyxidanthera.cookies` | `default` | 当前激活账号的 cookies map 紧凑 JSON（含 PHPSESSID / x-csrf-token） |
| `pyxidanthera.cookies` | `u-<user_id>` | 每个已登记账号的 cookies map；分片头 + 分片条目 `u-<id>.pN` |
| `pyxidanthera` | `novel-translation-api-key` | 翻译 API Key |
| `pyxidanthera.sync` | `webdav-password` | WebDAV 密码 |
| `pyxidanthera.sync` | `sync-passphrase` | 同步口令 |

- 所有值按 UTF-8 字节存储；超过 2400 字节自动分片（头条目 `{"v":2,"parts":N}`，分片
  `.p1..pN`；三平台统一，因为 Secrets 单条上限 2560 字节）。读取时先读头、按分片拼回。
  登录态分片选取不超过 2400 字节的最长完整 UTF-8 前缀。新写入和迁移走相同路径，
  只在边界处回退到码点起始字节，保留原有分片头和系统凭据条目名称。
- **品牌迁移**：新版仅使用表中的凭据服务名。旧数据导入后需要重新登录，并补填翻译 API Key、
  WebDAV 密码与同步口令。旧版凭据条目保留在原服务名下（ADR 0062）。
- **多账号**（ADR 0010）：`default` 恒为当前激活账号镜像；每账号条目独立；账号索引
  `config/accounts.json` 只存 `user_id` / `pixiv_id` / `name` / `profile_img` / `avatar_file` /
  `saved_at`，**任何 cookie 都不落 config**。头像文件在 `<data>/cache/`，前端经
  `pixiv-avatar` 协议读取。
- 凭据只经 `Settings.Save` 的凭据参数或登录流程写入；任何返回体、日志、错误文案都不出现原文。
  登录 webview 与 reCAPTCHA 铸造窗使用临时 Session，不在 `config/` 下留浏览器 profile。

### 5.4 数据与配置目录

- dev（`mygo.IsDev()`）：`<repo>/data`、`<repo>/config`，与旧开发数据无缝衔接。
- release + Windows：
  - **安装态**（exe 同级存在 `Uninstall.exe`，MyGo NSIS 必写）→ 固定
    `%LOCALAPPDATA%\pyxidanthera\{data,config}`。目录位于安装位置之外，卸载时保留。
  - **便携态**（无 `Uninstall.exe`，如 zip 解压）→ exe 同级 `pyxidanthera/{data,config}`；
    目录不可写时回退上述固定目录。
- release + macOS：`~/Library/Application Support/pyxidanthera/{data,config}`。
- release + Linux：`$XDG_DATA_HOME/pyxidanthera/data` 与 `$XDG_CONFIG_HOME/pyxidanthera/config`。
- 首次启动且新目录未初始化时，检查旧目录中的设置、数据库和译文。检测到时，在打开新版数据库前
  弹出原生对话框，默认「跳过」。确认导入后复制这些内容并保留旧目录，数据库通过 SQLite
  备份接口复制已提交的 WAL 数据。导入不覆盖已经初始化的新目录，且可继续发布中断前已备齐的文件。
- 新版下载目录默认为系统下载目录下的 `pyxidanthera`。导入会保留配置的下载目录值，
  其中相对路径按新版数据目录解析，已下载文件继续留在原处。
- 目录创建失败只记日志不中断；后续真正读写会再次报错。
- 设置、下载、EPUB、译文导出和图片缓存经 `internal/atomicfile` 在目标目录独占创建临时文件，
  写入和关闭成功后才替换目标，失败只删除本次临时文件。设置和 EPUB 尝试设置 `0644` 权限。
  Job 存储独立使用 `temporary/`，清单更新回调返回后复检缓存世代，临时文件使用 `CreateTemp` 的私有权限并在替换前同步。
- v2 翻译目录沿用既有信封和阶段版本格式。分块、扫描、草稿和审查文件中的块 ID 必须与
  请求 ID、文件名一致。文件错放按 `artifact_invalid` 处理，禁止用于进度或发布。
  仅缺失阶段版本文件时按旧任务默认值 1 初始化。损坏、零版本、重置溢出或写盘失败时不报告成功。
  单个产物与其版本戳分别原子写入，版本戳写失败必须报错。零版本不匹配任何戳。
  约束准备阶段版本为 1 时兼容旧冻结文件。阶段重置后（版本大于 1）要求匹配
  `checkpoints/constraints-frozen.meta.json`。缺戳的旧重置任务需重新冻结，旧锁定译名仍参与聚合。

```text
<data>/
├─ app.db
├─ logs/app.log
├─ cache/
│  ├─ img/                 # 图片代理缓存 + 头像原图
│  └─ img/ugoira/<id>/     # 动图帧与 manifest（最多保留 12 个作品）
└─ translations/
   ├─ <novel_id>/<hash>.json   # v1 旧页缓存（只读）
   └─ v2/<novel_id>/<job_id>/  # v2 Job

<config>/
├─ settings.json
├─ accounts.json
└─ login-browser-profile/      # 仅 CDP 登录使用，浏览器引擎自管
```

`config/` 下不再有 webview 登录 / reCAPTCHA 的 profile 目录；两者使用临时 Session（§4.1）。

---

## 6. 前端

### 6.1 页面与路由

应用无参数启动默认进入「发现」推荐首页（`/browse/home`）；可在设置中更换启动入口
（§5.2 `startup_page`）。路由使用 hash 模式，无服务端 fallback。

| 页面 | 路由 | 必需 |
|---|---|---|
| 小说下载表单 | 全局非模态面板（旧 `/tools/novel` 兼容返填到任务页面板） | ✅ |
| 插画下载表单 | 全局非模态面板（旧 `/tools/illustration` 兼容返填到任务页面板） | ✅ |
| 工具-任务 | `/tools/tasks`（页签「任务」） | ✅ |
| 工具-历史 | `/tools/history`（页签「历史」） | ✅ |
| 浏览-首页 | `/browse/home`（推荐流，触底无限滚动，全部/插画/漫画/小说筛选，本地首屏缓存） | ✅ |
| 浏览-频道 | `/browse/illustration` `/browse/manga` `/browse/novel`（关注新作/推荐/排行/热门标签 + R-18 快捷筛选） | ✅ |
| 浏览-发现 | `/browse/discover`（已并入首页；重定向到 `/browse/home`） | ✅ |
| 浏览-动态 | `/browse/feed`（关注的新作品：插画/小说 × 全部/全年龄/R-18） | ✅ |
| 浏览-搜索 | `/browse/search`（插画/漫画/小说/用户 + 排序/对象/匹配 + ID/链接直达） | ✅ |
| 浏览-排行榜 | `/browse/ranking`（插画/漫画/动图/小说 × 周期 + 日期导航） | ✅ |
| 浏览-收藏 | `/browse/bookmark`（插画·漫画/小说 × 公开/私密 + 标签筛选） | ✅ |
| 浏览-历史 | `/browse/history`（浏览访问历史 + 类别筛选 + 一键清空） | ✅ |
| 浏览-主页 | `/browse/me`（当前账号作者页复用；资料 + 作品 + 公开收藏） | ✅ |
| 作品查看器 | `/browse/work/:kind/:id`（`kind` 仅 `illust` / `manga`；多页渐进加载、全屏翻页、右键菜单、R-18 遮罩、相关/评论） | ✅ |
| 小说阅读器 | `/browse/work/novel/:id`（标记渲染、分页、系列导航、整篇翻译浮层、原文/译文/双语） | ✅ |
| 系列目录 | `/browse/series/:id`（游标加载） | ✅ |
| 作者页 | `/browse/user/:id`（吸顶页头、关注、简介、作品/收藏 tab） | ✅ |
| 以图识图 | `/saucenao`（拖拽/文件/URL 三态、结果宫格、历史回显） | ✅ |

**侧边栏**：发现 / 关注 / 我的 / 下载四个核心入口；二级入口在各页面内展开；展开 256px、
折叠 72px。展开时页头显示应用图标和简称 Pyxi。窗口逻辑宽度 < 1200（横屏基准宽）或处于
竖屏最大化布局时自动折叠为 72px rail（ADR 0052 / 0066）；头部行的折叠按钮可覆盖自动决策，
手动选择按自动折叠档 / 展开档在会话内分别记忆，不持久化。侧栏底部为头像 chip + 账号菜单（账号列表 /
添加账号 / 设置 / 检查更新 / 版本回显 / GitHub 入口 / 退出登录）。设置弹窗 `SettingsDialog` 为 M3 原生 dialog，分组：通用 / 外观 /
下载 / 浏览与图片 / 小说翻译 / 高级 / 维护；底部常驻取消 / 保存；脏检查、错误字段定位、
「恢复本组推荐值」等行为不变。设置入口、更新入口、检查更新菜单由宿主 `internal/app/menu.go`
与前端 `pyxi:open-settings` 事件协作。翻译最大等待时间只接受 30 至 86,400 的整数秒。
连续触发退出时只展示一个原生确认框。取消后重开，上一轮的关闭事件不影响当前确认。

**下载页**：页签壳 `ToolsView`（默认 `/tools/tasks`）；任务卡片两行紧凑布局。下载面板在
覆盖手动编辑的来源前弹出确认框。取消保留原草稿，前一次关闭事件即使晚到也不影响新的确认。
任务删除确认只允许在当前弹窗打开时执行一次，旧关闭事件不清除新目标。
下载历史支持列表 / 宫格双模式，本地已下载图片经 `pixiv-download` 协议回显，小说呈现立体书本封面；
本地文件被移走时显示「图片已被移除」空态。偏好经 localStorage 持久化。
`pixiv-download` 仅向主窗口回显本次会话已登记的图片。路径来自下载历史封面、以图识图历史、
原生文件选择或拖放。回显时核对文件身份，响应不缓存（ADR 0061）。
底部 32px 状态栏常驻，展示活跃任务与代表进度；共享 `task:progress` / `task:done` 订阅，
保留 2s 轮询兜底。

**搜索与以图识图**共用历史刷新和单条删除逻辑。只接收最后一次读取，删除成功后
丢弃更早的读取结果。键盘高亮按记录 ID 跟随重排，输入法组字或控件已消费的按键不触发搜索。
搜图中途换图立即作废旧请求，即使之后又选回同一文件，旧结果与错误也不回显。切回缓存页面
保留输入和结果，不自动重搜。历史缩略图失败时保持占位，删除其他行不触发重试。

**返回堆栈**：跨页面跳转使用 `router.push`，按实际来路逐层返回，保留 query/hash；
筛选同步、表单预填与旧路径重定向使用 `replace`。返回控件统一 40×40 `md-icon-button`，
无有效上游时 replace 回所属核心入口，核心入口再回推荐首页。

**R-18**：全局 `show_r18` 关闭后列表渲染期过滤 `x_restrict >= 1`；`x_restrict` 缺失按
fail-closed（仅在「全部」档可见）。详情页仍可访问，仅在关闭时显示模糊遮罩 + 「显示」确认。
频道页另有 R-18 快捷筛选（全部 / 一般向 / R18），手动选择只覆盖当前频道页，不改写设置。

### 6.2 i18n

继续使用 `vue-i18n`，语言文件 `frontend/src/locales/{zh-CN,en-US,ja-JP}.ts`；界面语言
`settings.language`，翻译目标语言空串时跟随界面语言。菜单、通知、原生信息框文案由 Go 侧
按同一语言代码选择。

### 6.3 设计系统

帮助说明浮层在迟到的滚动事件到达而锚点未移动时保持打开。触发器保留键盘焦点时，
浮层随滚动重新定位。

- UI 层为 `@material/web`（M3 原语），视觉规范的真相源是根目录 `DESIGN.md`，
  `.impeccable/design.json` 与其保持同步。
- 主题：浅色 / 深色 / 跟随系统（`settings.theme`）；`frontend/src/styles/main.css` 定义
  `--md-sys-color-*` 与 `--surface` / `--ink` / `--space-*` / `--radius-*` 别名；
  `dark` 或 `auto` + 系统深色时给 `<html>` 加 `.dark`，并通过 `App.SetTheme` 同步原生窗口。
- 色板 `theme_color` 五档（pixiv / indigo / jade / violet / amber）经 `html[data-palette]`
  覆盖 primary / secondary 及其 on/container 角色；深色有配对值。
- 小说阅读背景色为语义键，纸面 + 墨色配对与派生规则见 `DESIGN.md`「小说阅读背景色板」。
- 列表页页头吸顶、统一 184px 缩略图网格、40px 图标按钮、8px 间距、唯一轻阴影等配方见
  `DESIGN.md`；不在 SPEC 重复视觉细节。
- 竖屏最大化布局按 ADR 0052：侧栏自动折叠为 72px rail、详情上下堆叠；非最大化窗口沿用横屏。
- 侧栏自动折叠按 ADR 0066：窗口逻辑宽度 < 1200（横屏基准宽）时同样折叠为 72px rail，与
  竖屏最大化合并为一个自动决策；只动外壳侧栏，不引入新的页面布局模式。

### 6.4 浏览模式（ADR 0012）

自有 UI 只读浏览 pixiv：列表页 + 作品查看器 / 小说阅读器 / 系列目录 / 作者页。

- **接口**：全部走 `www.pixiv.net/ajax/*` 同源 GET + 指纹客户端限速；端点与响应结构的契约
  事实源为 `docs/PIXIV-API.md`。唯一例外是首页 street 流（POST，需 csrf token）。
- **IPC 契约**：浏览端点 24 个方法 + 浏览访问历史 6 个方法（§7）。返回体统一
  `BrowseWorkItem` 卡片结构；用户搜索返回 `BrowseUserItem`；前端契约类型与 mock 层在
  `frontend/src/api/browse.ts`（非 MyGo 环境返回确定性样例，供浏览器视觉验收）。
- **列表刷新与返回缓存**：首页、频道、发现、动态、追更、搜索、排行榜、收藏、作者作品与系列
  目录均提供刷新；保留当前筛选；`Ctrl+R` / `Cmd+R` 只作用于当前激活列表。`App.vue` 以路由
  path 为键用 KeepAlive 缓存浏览列表、作者与系列目录、插画/漫画详情，最多 20 页、LRU 淘汰；
  登录 / 退出 / 账号变更立即清空。首页另以已确认 user_id 隔离 localStorage 卡片快照
  （24h、每账号最多 120 条、仅展示字段、不含凭据）。
- **图片**：`<img>` 一律经 `pixiv-img` 协议；磁盘缓存 `<data>/cache/img/`，上限由
  `image_cache_max_mib` 决定（分区淘汰见 ADR 0028）。封面 URL 经
  `frontend/src/utils/thumb.ts` 按档位改写：只替换路径里已有的 `/c/<尺寸段>/` 段，或给
  `/img-master/img/` 前缀插入 `/c/<尺寸段>/`；`/img-original/`、`/img-zip-ugoira/`、
  `/user-profile/` 等其它路径与 `original` 档原样返回。绝不构造 `{datePath}` 与文件名。
- **作品查看器**：多页纵向渐进加载；详情页顶栏图片宽度缩放（`detail_image_scale`）；
  全屏浮层支持单页 / 双图 / 方向切换 / 竖屏模式、胶卷缩略图、键盘与 PgUp/PgDn；
  Ctrl / Command 加滚轮交由 WebView 处理缩放。
  右键菜单保存单张 / 复制地址；R-18 遮罩。
  支持可配置图片预加载（`image_preload_enabled` 默认 `true`，`image_preload_pages` 默认 6、范围 1~20）：
  普通舞台、全屏翻页（单页 / 双图）与全屏竖屏三模式统一在当前可见页落定后以受限并发按序预载后续页
  并复用 `pixiv-img` 磁盘缓存；R-18 遮罩与 KeepAlive 停用期不预载，关闭开关后仅加载当前可见页。
  查看器重置即重新挂载同地址图片，避免沿用已解码节点而收不到加载事件。双页全屏从舞台
  或胶卷进入都对齐到所属跨页的第一张，奇数末页单独显示。
- **ugoira 播放**：`Browse.UgoiraFrames` 取帧（`src` 600×600 优先，回退 `originalSrc`、
  `zip_urls.original`），白名单解包到 `<data>/cache/img/ugoira/<id>/`，返回
  `pixiv-ugoira` 协议 URL（Windows `http://pixiv-ugoira.localhost/...`，其它平台
  `pixiv-ugoira://localhost/...`，`Cache-Control: no-store`）。前端单 `<img>` 换 src、
  逐帧预载、按 delay 递归调度（下限 20ms），提供播放/暂停与帧计数；失败退回封面帧。
- **小说阅读器**：整页固定 100vh 三行 flex；正文 16px × `novel_font_scale`；内嵌图
  `[uploadedimage:id]` 经 `pixiv-img` 显示，取不到 URL 渲染占位块；底栏字号、背景色块、
  阅读进度条；←/→ 翻页。输入框、可编辑区、滑杆、输入法组字、模态窗和已处理的按键优先，
  包括 Shadow DOM 内的控件。
- **详情信息**：点赞 / 收藏 / 浏览计数、发布时间（JST）、标签、系列胶囊、简介纯文本、
  pid 复制。描述与评论中的链接经 `utils/pixivLinks.ts` 统一识别；站内页面走路由跳转，
  外部链接走 `App.OpenExternal`。根评论与回复各自拥有文本、表情、贴图和发送状态。
  回复发送期间锁定目标，切换作品即作废旧提交的结果与收尾，避免误清当前草稿。
- **多 P 按页下载选择器**：下载侧栏按 350ms 防抖拉详情；默认全选，任务侧按页差集只下缺页；
  已下载页来自 `Library.IllustSavedPages`；提交 `Tasks.Create` 带 0 起 `pages`。
- **写操作边界**：支持作品收藏、作者关注、评论 / 回复 / 官方表情；无点赞。浏览端点全部
  先做参数粗校验，再做登录守卫；未登录文案逐字透传 `未登录或登录态已失效，请先登录`。

---

## 7. IPC 命令设计

绑定服务集中在 `internal/api`，每领域一个文件；13 个服务 / **103 个方法** =
97 个原命令 + 6 个新增方法。前端调用名为小驼峰方法，参数按位置传递；下表「旧命令」是
迁移前的命令名，便于维护与检索。
全部服务在创建主窗口前绑定，抓取任务事件在运行期取主窗口作为发送目标。

### 7.1 服务与方法

#### Translation（22）

| 旧命令 | 新方法 | 参数 / 返回 |
|---|---|---|
| `novel_translation_start` | `Translation.Start` | `(novel NovelInput, force bool) → StartResponse`；立即返回快照，后台继续 |
| `novel_translation_jobs` | `Translation.Jobs` | `() → JobList`（内存索引 + 磁盘扫描） |
| `novel_translation_status` | `Translation.Status` | `(jobID) → TranslationJobSnapshot` |
| `novel_translation_result` | `Translation.Result` | `(novelID) → *TranslationResult`；无结果返回 null |
| `novel_translation_export` | `Translation.Export` | `(novelID, formats []string) → []string` |
| `novel_translation_export_series` | `Translation.ExportSeries` | `(seriesID, formats) → json.RawMessage`；不完整时返回结构化错误 |
| `novel_translation_confirm` | `Translation.Confirm` | `(jobID, terms []ConstraintTermEdit, style string) → void` |
| `novel_translation_pause` | `Translation.Pause` | `(jobID) → void` |
| `novel_translation_resume` | `Translation.Resume` | `(jobID) → void` |
| `novel_translation_skip_chunks` | `Translation.SkipChunks` | `(jobID, chunkIDs []string) → void` |
| `novel_translation_grant_budget` | `Translation.GrantBudget` | `(jobID, amount uint32) → BudgetSnapshot` |
| `novel_translation_cancel` | `Translation.Cancel` | `(jobID) → void` |
| `novel_translation_delete` | `Translation.Delete` | `(jobID) → void` |
| `novel_translation_preview` | `Translation.Preview` | `(jobID, chunkID) → ChunkPreview` |
| `novel_translation_constraints` | `Translation.Constraints` | `(jobID) → ConstraintsView` |
| `novel_translation_issues` | `Translation.Issues` | `(jobID) → IssuesView` |
| `translation_set_diagnostic` | `Translation.SetDiagnostic` | `(enabled bool) → bool` |
| `translation_diagnostic_status` | `Translation.DiagnosticStatus` | `() → bool` |
| `novel_translation_diagnostics` | `Translation.Diagnostics` | `() → json.RawMessage`（generation / active / jobs / by_state） |
| `novel_translation_get` | `Translation.Get` | `(novel NovelInput) → TranslationBook`（v1 只读兼容） |
| `translation_models` | `Translation.Models` | `(probe TranslationProbe) → []string` |
| `translation_test` | `Translation.Test` | `(probe TranslationProbe) → void` |

#### Auth（6）

| 旧命令 | 新方法 | 说明 |
|---|---|---|
| `auth_status` | `Auth.Status` | 登录态探测（2s；401/403 清 cookie 并移除死账号 + 会话缓存失效） |
| `auth_login` | `Auth.Login` | CDP 登录，无浏览器回退 webview；`PIXIV_TOOL_FORCE_WEBVIEW_LOGIN=1` 强制回退 |
| `auth_login_manual` | `Auth.LoginManual` | `(phpsessid)` 规范化 → 探测 → 存储 |
| `auth_logout` | `Auth.Logout` | 清 default + 移除当前账号；有剩余账号自动激活首个；返回 `warning?` |
| `auth_accounts_list` | `Auth.AccountsList` | `{active, accounts:[{user_id,pixiv_id,name,profile_img,avatar_file,avatar_url?,saved_at}]}` |
| `auth_account_switch` | `Auth.AccountSwitch` | `(userID)` 写 default → 激活索引 → 会话缓存失效；返回 `warning?` |

#### Browse（24，全部返回 `json.RawMessage`）

| 旧命令 | 新方法 | 参数 |
|---|---|---|
| `browse_home_feed` | `Browse.HomeFeed` | — |
| `browse_channel` | `Browse.Channel` | `(kind, mode *string)` |
| `browse_watchlist` | `Browse.Watchlist` | `(kind)` |
| `browse_discover` | `Browse.Discover` | — |
| `browse_follow_latest` | `Browse.FollowLatest` | `(kind, mode, page)` |
| `browse_search` | `Browse.Search` | `(kind, word, order, mode, sMode, searchType *string, page, usersIRI *string)` |
| `browse_user_search` | `Browse.UserSearch` | `(word, sMode *string, creatorOnly *bool, page)` |
| `browse_work_counts` | `Browse.WorkCounts` | `(kind, ids []int64)` |
| `browse_ranking` | `Browse.Ranking` | `(kind, mode, page, date *string)` |
| `browse_work_detail` | `Browse.WorkDetail` | `(kind, id)` |
| `browse_related` | `Browse.Related` | `(kind, id, limit *int64)` |
| `browse_user_profile` | `Browse.UserProfile` | `(id)` |
| `browse_user_follow` | `Browse.UserFollow` | `(id, followed bool)`；关注含 reCAPTCHA 编排 |
| `browse_user_works` | `Browse.UserWorks` | `(id, kind, page, order *string)`；先排序后切片 |
| `browse_novel_series` | `Browse.NovelSeries` | `(id, lastOrder *int64)` |
| `browse_illust_series` | `Browse.IllustSeries` | `(id, page)` |
| `browse_work_comments` | `Browse.WorkComments` | `(kind, id, offset)` |
| `browse_comment_replies` | `Browse.CommentReplies` | `(kind, commentID, page)` |
| `browse_comment_add` | `Browse.CommentAdd` | `(kind, id, authorID, comment *string, stampID *string, parentID *string)` |
| `browse_bookmark_list` | `Browse.BookmarkList` | `(kind, rest, tag *string, offset, limit *int64, userID *int64)` |
| `browse_bookmark_tags` | `Browse.BookmarkTags` | `(kind)` |
| `browse_bookmark_add` | `Browse.BookmarkAdd` | `(kind, id, restrict, tags []string)` |
| `browse_bookmark_remove` | `Browse.BookmarkRemove` | `(kind, id, bookmarkID)` |
| `browse_ugoira_frames` | `Browse.UgoiraFrames` | `(artworkID)`；返回帧序列 + 协议 URL |

#### Tasks（9，全部返回 `json.RawMessage`）

| 旧命令 | 新方法 | 参数 |
|---|---|---|
| `tasks_list` | `Tasks.List` | `(category *string)` |
| `task_create` | `Tasks.Create` | `(sourceType, sourceID, formats []string, category *string, pages []int64)` |
| `task_pause` | `Tasks.Pause` | `(taskID)` |
| `task_resume` | `Tasks.Resume` | `(taskID)` |
| `task_cancel` | `Tasks.Cancel` | `(taskID)` |
| `task_retry_failed` | `Tasks.RetryFailed` | `(taskID)` |
| `task_delete` | `Tasks.Delete` | `(taskID)` |
| `tasks_delete` | `Tasks.DeleteMany` | `(taskIDs []string)` |
| `tasks_delete_completed` | `Tasks.DeleteCompleted` | — |

#### Settings（3）· Maintenance（4）

| 旧命令 | 新方法 | 参数 / 返回 |
|---|---|---|
| `settings_get` | `Settings.Get` | `() → json.RawMessage`（设置 + 凭据派生标志，首次打开设置弹窗时读取） |
| — | `Settings.Preferences` | `() → json.RawMessage`（设置快照，应用启动及以图识图读取，不访问系统凭据库） |
| `settings_save` | `Settings.Save` | `(settings, webdavPassword *string, syncPassphrase *string) → json.RawMessage`（`{"status":"success"}`）；失败返回 `*ipcerr.Error` |
| `clear_logs` | `Maintenance.ClearLogs` | `() → json.RawMessage` |
| `maintenance_info` | `Maintenance.Info` | `() → json.RawMessage`（缓存 / 日志路径、字节数、文件数） |
| `read_logs` | `Maintenance.ReadLogs` | `() → string`（尾部 64 KiB / 200 行，脱敏） |
| `clear_cache` | `Maintenance.ClearCache` | `(kind)`；`translation` / `images` |

#### Sync（3）· Saucenao（4）

| 旧命令 | 新方法 | 参数 / 返回 |
|---|---|---|
| `sync_test_connection` | `Sync.TestConnection` | `(config *SyncConfigOverride) → SyncTestResult` |
| `sync_upload` | `Sync.Upload` | `(scopes []string, config *SyncConfigOverride) → UploadSummary` |
| `sync_download` | `Sync.Download` | `(scopes []string, config *SyncConfigOverride) → DownloadSummary` |
| `saucenao_search` | `Saucenao.Search` | `(sourceType, source, numres *int64) → json.RawMessage` |
| `saucenao_history_list` | `Saucenao.HistoryList` | `(limit *uint32) → []SaucenaoSearchHistoryRow` |
| `saucenao_history_delete` | `Saucenao.HistoryDelete` | `(id) → json.RawMessage` |
| `saucenao_history_clear` | `Saucenao.HistoryClear` | `() → json.RawMessage` |

#### History（1）· BrowseHistory（6）· Library（10）

| 旧命令 | 新方法 | 参数 / 返回 |
|---|---|---|
| `history_list` | `History.List` | `(category, page, pageSize, keyword *string) → json.RawMessage` |
| `browse_history_record` | `BrowseHistory.Record` | `(kind, workID, title, authorID, authorName, cover *string, pageCount, xRestrict) → json.RawMessage` |
| `browse_history_list` | `BrowseHistory.List` | `(page, pageSize uint32, kind *string) → json.RawMessage` |
| `browse_history_clear` | `BrowseHistory.Clear` | `() → json.RawMessage` |
| `browse_search_history_list` | `BrowseHistory.SearchList` | `(limit *uint32) → []BrowseSearchHistoryRow` |
| `browse_search_history_delete` | `BrowseHistory.SearchDelete` | `(id) → json.RawMessage` |
| `browse_search_history_clear` | `BrowseHistory.SearchClear` | `() → json.RawMessage` |
| `novel_delete` | `Library.NovelDelete` | `(novelID, deleteFile) → json.RawMessage` |
| `novels_batch_delete` | `Library.NovelsBatchDelete` | `(novelIDs []int64, deleteFile) → json.RawMessage` |
| `novels_delete_all` | `Library.NovelsDeleteAll` | `(deleteFile) → json.RawMessage` |
| `illustration_delete` | `Library.IllustrationDelete` | `(artworkID, deleteFile) → json.RawMessage` |
| `illustrations_batch_delete` | `Library.IllustrationsBatchDelete` | `(artworkIDs []int64, deleteFile) → json.RawMessage` |
| `illustrations_delete_all` | `Library.IllustrationsDeleteAll` | `(deleteFile) → json.RawMessage` |
| `open_novel_file` | `Library.OpenNovelFile` | `(novelID, kind *string) → json.RawMessage` |
| `open_illustration_folder` | `Library.OpenIllustrationFolder` | `(artworkID) → json.RawMessage` |
| `illust_saved_pages` | `Library.IllustSavedPages` | `(artworkID) → json.RawMessage` |
| `illust_save_page` | `Library.IllustSavePage` | `(artworkID, page) → json.RawMessage` |

#### App（6）· Update（5）

| 旧命令 / 来源 | 新方法 | 参数 / 返回 |
|---|---|---|
| `app_exit` | `App.Exit` | `() → void`；已确认退出后刷新日志并立即结束 |
| 宿主桥接 `getVersion()` | `App.Version` | `() → string`（应用版本） |
| 宿主桥接 `openUrl()` | `App.OpenExternal` | `(url)`；仅 http/https，禁用户信息 |
| 宿主桥接 dialog `open({directory:true})` | `App.PickDirectory` | `(defaultPath *string) → string`；取消返回空串 |
| 宿主桥接 dialog `open({filters})` | `App.PickImageFile` | `() → string`；png/jpg/jpeg/gif/webp；取消返回空串 |
| 宿主桥接 `getCurrentWindow().setTheme` | `App.SetTheme` | `(source)`；light / dark / auto |
| `check_app_update` | `Update.Check` | `() → UpdateCheckInfo` |
| `download_app_update` | `Update.Download` | `(version, progress *Channel[UpdateProgress]) → UpdateDownloadResult` |
| `install_app_update` | `Update.Install` | `() → void`；写盘已完成，重启生效 |
| `cancel_app_update` | `Update.Cancel` | `() → void` |
| `open_update_directory` | `Update.OpenDirectory` | `() → void`；打开发布页 |

> 5 个宿主桥接是 `App` 中除 `Exit` 外的 5 个方法；窗口几何与文件拖放走 `mygo-runtime`，
> 不新增绑定方法。

### 7.2 事件

只 `Emit` 到主窗口，**禁止 Broadcast**：登录窗 / reCAPTCHA 窗加载第三方页面，
Broadcast 会把翻译预览、任务标题与错误码泄露给第三方页面 JS。前端自行按 id 过滤。

| 旧名 | 新名 | TS 访问 | 载荷 |
|---|---|---|---|
| `translation://job` | `translation:job` | `events.translationJob` | `JobEvent`（§7.3） |
| `task://progress` | `task:progress` | `events.taskProgress` | `{task_id,status:"running",done,total,skipped,current_title?,failed_item?}` |
| `task://done` | `task:done` | `events.taskDone` | `{task_id,status,done,total,skipped,failed}` |
| `app://confirm-exit` | `app:confirm-exit` | `events.appConfirmExit` | 无负载 |

- `translation:job` 的 `seq` 必须在同一把互斥锁内分配并下发；前端按 seq 去重，乱序会被
  永久丢弃。普通进度按 ≥5s 合并，预览按「≥150ms 或累计新增 ≥1024B」节流；阶段切换、
  状态变化、错误与终态立即发送。
- `task:progress` 在任务开始与项目推进时发送，整件跳过时由终态汇总。单插画的分母和跳过数按页，
  用户全集和失败重试按作品。`task:done` 每个终态发送一次，TasksView 另保留 2s 轮询兜底。
  控制命令本身不生成终态事件。等待被取消的任务由抓取循环统一收尾，`task:done` 只发一次。
- 事件无流控、无大小上限；节流参数照搬旧行为。

### 7.3 `translation:job` 载荷

```
{
  seq, job_id, novel_id,
  state, phase,
  counts{pages,chunks,translated,reviewed,needs_repair,terms,skipped},
  current{page?,chunk_id?,role} | null,
  usage{input,output,total}, elapsed_ms,
  preview{summary,reasoning,owner{page?,chunk_id?,role}?},
  message, error_code?
}
```

`current` / `error_code` 空闲时为 `null`；`preview.owner` / `current.page` / `current.chunk_id`
缺省不出现。事件与 `Translation.Status` 快照同构，但快照额外含
`constraint_version` / `budget` / `target_language` / `already_target_language` / `chunk_ids` /
`pending_rework` / `rework_by_chunk` / `rework_rounds` / `refused_chunks` / `skipped_chunks`；
前端由既有快照补齐。`message` 与 `error_code` 只含安全摘要，不含原文、译文、提示词或凭据。
同一轮的正文与推理各自累积。运行层仅在发预览事件时截取各自末尾至多 240 个字符，
普通增量间隔至少 120 ms。新请求和工具派发前清空预览，事件字段与归属规则不变。

块预览按 Job 和块 ID 共享在途读取，缓存最多 120 项。事件未携带计划时保留同块数的
`chunk_ids`，打开预览时如缺少计划则按需用 `Translation.Status` 补齐，保持细分后的实际顺序。
块计划、约束版本、已译、已审、待修、跳过计数变化或进入发布和定稿状态时，只失效对应
Job 的缓存。浮层批量预取最多三个并发，同一批切换页签不重启，进度密集时尾随合并 2 秒，
终态立即处理挂起的刷新。面板关闭或离开预览时按需失效，旧响应不能覆盖下一批。

### 7.4 应用内更新

启动 3s 后静默检查一次，仅新版弹确认；手动检查沿用账号菜单。用户确认后进入
`UpdateDialog`：available → downloading → ready；下载失败进入 error（重新下载 / 打开发布页），
取消进入 cancelled。下载中可关闭弹窗继续后台下载；取消只由显式按钮触发；后台完成/失败通过
通知提示。ready 显示「退出并安装更新」与「稍后安装」；存在活跃下载 / 非终态翻译 Job 时，
安装前确认一次退出影响。

`Update.Check` 调 `mygo.Updater.Check`；`Update.Download` 调 `(*mygo.Update).Install`
（优先增量、失败自动回退完整归档、Ed25519 验签、写盘），进度经通道推送
`{phase:"downloading",file_name,downloaded,total,bytes_per_second}`，200ms 节流 + 2s 滑动窗口；
`Update.Install` 调 `mygo.App.Relaunch`，重启后生效；`Update.OpenDirectory` 打开发布页。
构建未找到更新签名私钥时仍可分发安装包，应用内检查更新会提示「无法识别当前安装包类型」。
旧版 Windows MSI 用户需手动卸载并安装 NSIS 包；Linux deb/rpm 由包管理器安装的应用
`Updater.Enabled()` 为 false，应用内更新不可用（ADR 0059）。详见 `docs/PACKAGING.md`。

---

## 8. 开发与构建

构建基线：**Go 1.27 + MyGo 1.0 beta.7**（`go.mod` 的 tool 指令固定 CLI，命令一律
`go tool mygo`）。无 cgo；Windows 不需要 MSVC / LLVM / cmake，Linux 运行依赖
GTK 4.14+ 与 WebKitGTK 6.0。前端 Vite 使用 **6.4.3+**，Bun 安装依赖。

### 8.1 开发模式

```bash
# 推荐入口（Windows 替换为 .\dev.ps1；无参数或 -h 显示帮助）
bash ./dev.sh dev start  # 后台 Vite + go tool mygo dev + 窗口
```

- 开发脚本管理 Vite（9961，strictPort），`mygo dev -skip-dev-command` 复用该服务。
- 启动新 Vite 服务或执行 `build`、`check`、`test-ui` 前，若缺少本地 Vite 或 vue-tsc，脚本按锁文件自动安装前端依赖。安装失败时停止当前命令。
- dev 数据目录为 `<repo>/data`、`<repo>/config`，与旧开发数据无缝衔接。
- `./dev.sh test` → `go test -count=1 ./...`（离线单测 + 集成测试）。
- `./dev.sh test-live` → `PIXIV_LIVE_FP=1 PIXIV_LIVE_PIXIV=1 go test -count=1 -p 1 -parallel 1
  -timeout 30m -v -run '^TestLive' ./...`：实机指纹反射 + pixiv 匿名对照；默认跳过。
- `./dev.sh test-ui` → 前端验收页批跑（独立的 Vite dev + 无头 Chrome）。开发期改动验收页
  TypeScript 只重载对应测试页面，不打断桌面登录。测试进程可以使用空闲端口，宿主开发端口仍固定。
- `node frontend/tests/run.mjs` 以生产构建和入口 CSP 批跑相同页面，两种模式均可按页名筛选。
  验收页使用独立的 `tests/tsconfig.json`，构建配置的类型检查目标与前端同为 ES2020。
- `./dev.sh check` → 前端 `bun run build`（vue-tsc + vite）+ `go tool mygo doctor` +
  `go tool mygo vet`。
- 服务状态 `.dev/pids/`、日志 `.dev/logs/<命令>.log`；应用日志见 §9。完整用法见
  `docs/PACKAGING.md` §1。

### 8.2 依赖管理

- 后端：Go modules；`go.mod` / `go.sum` 入库。MyGo 锁 `v1.0.0-beta.7`；
  tls-client `v1.18.1` / fhttp `v0.7.3`；modernc.org/sqlite `v1.64.0`；
  coder/websocket `v1.8.16`；golang.org/x/image、x/net、x/sys 按 `go.mod`。
- 前端：Bun（`frontend/bun.lock` 入库）；Vue 3、Vite 6.4.3+、@material/web 2.5+。
- 系统依赖：macOS / Linux 运行需 GTK 4.14+ 与 WebKitGTK 6.0；Windows 使用系统 WebView2。
  构建本身无 cgo、无本地 TLS 编译依赖。

### 8.3 构建与打包

1. `go tool mygo build`：生成当前平台安装包；`-debug` 生成调试产物。
2. `go tool mygo dev`：开发热重载；`-skip-dev-command` 由开发脚本复用 Vite。
3. 品牌：窗口、Windows 安装程序和 Release 标题使用 Pyxidanthera，侧栏使用 Pyxi。
   安装包、应用包与平台可执行文件均使用小写 `pyxidanthera` 命名。图标由
   `mygo.config.ts` 引用 `resources/icon.png`。发行 slug 和系统应用标识见 ADR 0062。
4. 产物：Windows NSIS setup exe；macOS DMG（universal / arm64）；Linux deb / rpm。
   **不再产出 MSI / AppImage**。
5. 手动触发 `.github/workflows/release.yml` 发版，输入的 semver 须与 `mygo.config.ts` 一致。
   更新清单使用当前版本的完整说明，临时文件仅以版本号作二级标题，GitHub Release 保留原文。五路并行构建
   Windows amd64/arm64、macOS universal/arm64、Linux amd64/arm64 共六个目标；
   两种 macOS 包由同一 Intel runner 构建。幂等覆盖
   `v<版本>` Release。配置 `MYGO_UPDATER_PRIVATE_KEY` 时额外生成签名归档、增量更新与
   `update-<os>-<arch>.json` 清单；未配置时只发布安装程序。
   Windows 本地构建在该环境变量为空时尝试读取 MyGo 默认目录的私钥文件。
6. 旧版用户从 Release 手动安装 Pyxidanthera。新版发布 `pyxidanthera` 安装包与更新资产，
   首次启动可导入旧数据（§5.4）。
7. macOS 发布可配置 Apple Developer ID 签名与公证。DMG 内的应用和自动更新包使用同一
   发布身份，既有钥匙串授权可在同一 Team ID 和应用标识的版本之间沿用（ADR 0063）。

打包前置、CI 细节、签名与系统通知要求以 `docs/PACKAGING.md` 为准，本文不重复。

---

## 9. 日志

- **位置**：`<data>/logs/app.log`。
- **级别**：INFO；dev（debug 构建）同时输出 stdout + 文件，release 仅文件。
- **格式**：`2006-01-02 15:04:05.000 [LEVEL] [target] message`（本地时间）。
- **编码**：UTF-8。
- **滚动**：单文件 8 MiB（`MaxLogFileSize`）；超过后删除当前文件并重建（KeepOne，不保留备份）。
- **维护**：设置维护组显示日志总大小、目录复制和确认后清理；清理截断当前及遗留轮转普通
  `.log` 文件，保留活动 logger 句柄；最近 200 行 / 64 KiB 轮询读取，读取前 `Flush` 并脱敏。
  缓存显示翻译 / 图片分类与总大小，翻译运行时禁止清理译文（ADR 0027）。
  Windows 支持把数据根目录放在目录联接后面，受管子路径中的联接和符号链接不参与清理。
  前一次清理对话框的关闭事件不影响后续清理的确认目标。
- **诊断**：HTTP 错误正文读取上限 64 KiB，仅记录 code/type/message/param/request_id；
  流内错误保留同样诊断，截断 / 提前结束 / 超时 / 连接失败记录成因。Key、Cookie 等凭据与
  URL 脱敏，字符串限 4096 字并压平控制字符。非 JSON 错误正文只记格式与大小；模型 JSON
  解析错误只记类别 / 行列 / 字节数；不记录请求、小说原文、生成正文或完整响应。
- **Agent 日志固定键**：`novel=<id> job=<job_id> agent=<main|translator|reviewer|scanner>
  phase=<prepare_source|prepare_constraints|translate|review|repair|global_review|publish>
  chunk=<c0001|-> event=<事件> k=v…`。字段值经安全清洗、限长，只放计数、耗时、原因码与状态；
  标题不作主键，默认不记录小说标题或内容。
- **级别与密度**：INFO 记录排队 / 启动 / 终态、阶段起止与统计、子任务批次、确认 / 暂停 /
  恢复 / 取消、缓存清理与压缩起止；执行中按小说至多每 5 秒聚合一次进展摘要；WARN 记录重试、
  截断、缩块、返工、预算临近 / 耗尽、结果未知与压缩失败；ERROR 记录不可恢复的运行 / 存储
  失败；DEBUG 仅在详细诊断开启时输出单个工具 / 请求 / 子任务的起止、耗时与长度。
- **诊断开关**：`Translation.SetDiagnostic` 只对本次运行生效，不写 settings.json，重启复位；
  开启时只把 `agent` target 的日志门限放到 DEBUG，不放大依赖库噪声。
- **禁止记录**：原文、译文、提示词、压缩摘要正文、API Key、Cookie、完整请求头或工具原始参数；
  压缩记录只含估算计数、耗时、保留范围与结果。最终回复只记录字符数，禁止向日志写入回复片段。

---

## 10. 错误契约与安全隐私

### 10.1 错误契约

- 普通方法失败 → Go `error`，MyGo 以 `CallError{method,message}` reject；`message` 是中文
  自由文案，照搬旧文案，前端以关键字（如「登录」）识别的文案必须逐字一致。普通错误文本
  不得以 `{` 开头。
- 业务错误（旧 200+`{error}`）→ 返回值内的 `error` 字段，前端 `errorMessage()` 归一。
- 结构化错误 → `*ipcerr.Error`：

  ```go
  type Error struct {
      Code    string  `json:"code"`
      Field   *string `json:"field,omitempty"`
      Message string  `json:"message"`
  }
  ```

  `Error()` 返回该对象的 JSON 文本；`settings_save` 与 `sync_*` 使用。前端
  `frontend/src/api/host.ts` 的 `errorPayload()` 是唯一解码点：`CallError.message` 以 `{`
  开头且能解析出 `code`/`message` 时还原为 `StructuredError`，否则按普通字符串处理。
- 错误码逐字沿用旧码表（`output_dir_empty` … `sync_decrypt_failed`），不新增、不改名。
- 日志与报错不得出现 Cookie / token / API Key / 密码 / 口令原文。

### 10.2 安全与隐私

| 项 | 策略 |
|---|---|
| Cookie 存储 | MyGo Secrets（Windows Credential Manager / macOS Keychain / Linux Secret Service） |
| WebDAV 同步 | 同步包为密文（AES-256-GCM，AAD 绑定包头），WebDAV 密码与同步口令只进系统凭据库；同步口令可选，未设置时用内置默认口令（混淆级保护，ADR 0049）；包内 Cookie 与 API Key 同档加密；回执与日志只回是否携带 |
| 网络监听 | **无应用监听面**；IPC 仅限本窗口；登录期外部浏览器 CDP 端口随机且随登录关闭 |
| 错误上报 | **不集成**（隐私优先） |
| 鉴权 | 不需要（无网络面） |
| CSP | 宿主不注入 CSP；页面 `index.html` 的 meta 保留脚本仅自身、禁 object / 表单、样式允许内联、图片允许 https/data/blob/四协议两种形态 |
| 日志脱敏 | 不记录任何 Cookie 值；URL 记录去 query；Agent 日志不记录原文、译文、提示词或工具原始参数 |
| 翻译缓存 | 清理会同时删除 v1 旧译文与 v2 的原文、分块、会话、压缩记录、检查点与临时文件；暂停 / 待确认 / 已中断任务清理后不可恢复 |
| 翻译文件访问 | 读取、目录枚举与写入逐级检查重解析点。拒绝非本地路径、保留删除标记及大小写变体、尾随点或空格的路径组件。枚举不能替代实际读取时的校验 |
| 凭据窗口 | 登录 webview / reCAPTCHA 窗使用临时 Session，`Untrusted`，只允许 pixiv 域 https 导航 |

Session 与 API Key 输入使用密码遮罩；翻译 Key 与同步凭据使用系统凭据库，Saucenao Key 的
本机 settings.json 落点沿用现有契约。Git 忽略整个 `/data/` 和 `/config/`。

---

## 11. 风险登记

[Go 热点与回归验证](GO-VERIFICATION.md) 记录测量输入、反例、模型前提与历史修复索引。外部服务与异机运行仍按下表单独验收。

| # | 风险 | 等级 | 缓解 |
|---|---|---|---|
| R1 | pixiv 接口变动或加强风控 | 中 | 限速 2 并发 + 0.4s；429 暂停 60s；CDN 独立闸门；实机 live 验证 |
| R2 | WebView2 runtime 未预装（少数 Win10） | 低 | NSIS 安装包按系统要求处理；README / PACKAGING 注明 |
| R3 | Linux WebKitGTK 6.0 / GTK 4.14 缺失或版本过旧 | 中 | README 与 Release 正文注明系统依赖；deb/rpm 声明依赖 |
| R4 | 长任务断点续传数据一致性 | 中 | 每篇抓完即写库（单条 INSERT 原子）；任务进度逐项落库 |
| R5 | 登录探测依赖 `/ajax/user/self` 扁平结构 | 低 | 双分类错误 + 非空 `userData.id` 权威判据；改版时重新探测 |
| R6 | CDP 登录依赖本机浏览器 | 低 | 支持 Chrome/Edge/Chromium；缺失时回退 webview（ADR 0009）；手动 Cookie 兜底 |
| R7 | tls-client 指纹 profile 与 Chrome 版本漂移 | 中 | 自定义 profile 固定 8 项 SETTINGS / 窗口 / 头序；升级需重新实机验证；无 cgo |
| R8 | 自写三协议 wire 与提供商私有字段漂移 | 中 | 三协议一致性测试 + 双轮工具循环测试；推理项及 Anthropic `redacted_thinking` 回放，真实供应商验收仍待完成 |
| R9 | 翻译运行参数尚未用真实长篇校准 | 中 | 计划值只作起点；真实付费模型下校准分块、预算与默认并发，费用不进离线测试 |
| R10 | 整篇 Job 的模型调用量显著高于单页 | 中 | 累计调用预算、三级并发闸门、暂停 / 取消；界面不承诺固定费用 |
| R11 | WebDAV 第三方兼容性与凭据可用性 | 中 | 固定文件 + 标准 MKCOL/PUT/GET；30s 超时、8 MiB 上限、网络错误直连重试一次；真实服务端补测 |
| R12 | EPUB 内嵌图 / 封面下载失败 | 中 | 内嵌图文字占位、封面占位 PNG；单项失败不中断整包 |
| R13 | 关注人机验证桥随 pixiv 页面变化 | 中 | 400 回退兜底恒在；site key / action 变化只回退「浏览器手动关注」文案 |
| R14 | 更新签名私钥丢失 / 泄漏 | 高 | 私钥离线保管并配入 CI secret；丢失 = 已安装版本无法再更新；泄漏 = 可发布恶意更新 |
| R15 | 旧 Windows MSI 用户无法应用内升级 | 中 | Release 正文写明手动卸载并安装 NSIS；数据与登录态不受影响（ADR 0059） |
| R16 | Linux deb/rpm 安装的应用内更新不可用 | 中 | 明确提示继续用包管理器升级；`Updater.Enabled()` 返回 false |
| R17 | 宿主级 CSP 降级为页面 meta | 低 | `index.html` meta 覆盖脚本 / object / 表单；验收检查无 CSP 违规 |
| R18 | 安装包缺少发布签名 | 低 | macOS 可配置 Developer ID 签名与公证，缺少 Apple 凭据时沿用 ad hoc；Windows 仍可能出现 SmartScreen |
| R19 | 翻译缓存 v1 只读兼容的保留期限未定 | 低 | 当前不设自动迁移 / 删除时间点，只由维护入口统一清理 |
| R20 | 设置界面仍是 Web（M3），未做原生设置窗口 | 低 | 本轮明确保持 Web；菜单 / 对话框 / 通知用原生 |

---

## 12. ADR 索引

| # | 标题 | 文件 |
|---|---|---|
| 0001 | 选 pywebview + FastAPI + Vue3 | [adr/0001-pywebview-fastapi-vue.md](adr/0001-pywebview-fastapi-vue.md) |
| 0002 | 嵌入式 WebView 登录主导 + 手动 cookie 兜底 | [adr/0002-login-strategy.md](adr/0002-login-strategy.md) |
| 0003 | Source + Crawler + Task 任务模型 | [adr/0003-task-model.md](adr/0003-task-model.md) |
| 0004 | Windows DPAPI 加密 cookie，跨平台接口预留 | [adr/0004-cookie-storage.md](adr/0004-cookie-storage.md) |
| 0005 | Spike：pywebview cookie 探测可行性 | [adr/0005-cookie-probe-result.md](adr/0005-cookie-probe-result.md) |
| 0006 | 真实 Chromium 登录 + macOS Keychain | [adr/0006-browser-login-keychain.md](adr/0006-browser-login-keychain.md) |
| 0007 | 插画抓取（原图/ugoira） | [adr/0007-illustration-crawling.md](adr/0007-illustration-crawling.md) |
| 0008 | 全量重构为单进程桌面架构（已被 0057 取代） | 历史归档（`docs/adr/` 下 0008 文件） |
| 0009 | 恢复 Webview 登录回退窗 | [adr/0009-webview-login-fallback.md](adr/0009-webview-login-fallback.md) |
| 0010 | 多账号登录态存储与切换 | [adr/0010-multi-account-login.md](adr/0010-multi-account-login.md) |
| 0011 | 登录窗必然以未登录态打开 | [adr/0011-fresh-login-window.md](adr/0011-fresh-login-window.md) |
| 0012 | 浏览模式：自有 UI 代理 pixiv 只读接口 | [adr/0012-browse-mode-own-ui.md](adr/0012-browse-mode-own-ui.md) |
| 0013 | 移除内嵌 Pixiv 浏览器 | [adr/0013-remove-embedded-browser.md](adr/0013-remove-embedded-browser.md) |
| 0014 | 浏览访问历史持久化 | [adr/0014-browse-history-persistence.md](adr/0014-browse-history-persistence.md) |
| 0015 | 核心导航与非模态下载工作区 | [adr/0015-navigation-download-workspace.md](adr/0015-navigation-download-workspace.md) |
| 0016 | 应用内更新下载与安装引导 | [adr/0016-in-app-update-installation.md](adr/0016-in-app-update-installation.md) |
| 0016 | 作者关注与浏览写操作边界 | [adr/0016-author-follow.md](adr/0016-author-follow.md) |
| 0017 | 小说单页两轮翻译（部分被 0035 取代） | [adr/0017-novel-page-translation.md](adr/0017-novel-page-translation.md) |
| 0018 | 小说翻译目标语言与语言一致的快速返回 | [adr/0018-novel-translation-target-language.md](adr/0018-novel-translation-target-language.md) |
| 0019 | 安全补丁驱动的构建工具链升级（部分被 0057 取代） | [adr/0019-security-patched-toolchain.md](adr/0019-security-patched-toolchain.md) |
| 0020 | 小说翻译支持三种模型接口协议 | [adr/0020-translation-api-formats.md](adr/0020-translation-api-formats.md) |
| 0021 | 翻译请求对 opencode 网关携带会话标识头 | [adr/0021-translation-session-header.md](adr/0021-translation-session-header.md) |
| 0022 | 浏览模式发表评论与回复 | [adr/0022-browse-comment-posting.md](adr/0022-browse-comment-posting.md) |
| 0023 | 小说翻译单请求超时可配置 | [adr/0023-translation-timeout-setting.md](adr/0023-translation-timeout-setting.md) |
| 0024 | 翻译设定集冲突保留既有值 | [adr/0024-translation-bible-conflict.md](adr/0024-translation-bible-conflict.md) |
| 0025 | 翻译生成请求改用流式 | [adr/0025-translation-streaming.md](adr/0025-translation-streaming.md) |
| 0026 | 浏览模式发表官方表情 | [adr/0026-browse-comment-emojis.md](adr/0026-browse-comment-emojis.md) |
| 0027 | 缓存与日志维护及模型错误诊断 | [adr/0027-storage-maintenance-diagnostics.md](adr/0027-storage-maintenance-diagnostics.md) |
| 0028 | 图片缓存上限可配置 + 三档分区淘汰 | [adr/0028-image-cache-limit-and-partitioned-eviction.md](adr/0028-image-cache-limit-and-partitioned-eviction.md) |
| 0029 | 小说翻译实时进度与后台续跑 | [adr/0029-translation-progress-events.md](adr/0029-translation-progress-events.md) |
| 0030 | 翻译浮窗流式展示思考过程与 token 用量 | [adr/0030-translation-stream-preview-and-usage.md](adr/0030-translation-stream-preview-and-usage.md) |
| 0031 | 多小说并行后台翻译与底栏任务选择 | [adr/0031-parallel-novel-translation-and-status-bar-picker.md](adr/0031-parallel-novel-translation-and-status-bar-picker.md) |
| 0032 | 思考参数按协议归一化 | [adr/0032-translation-thinking-params-per-format.md](adr/0032-translation-thinking-params-per-format.md) |
| 0033 | 翻译输出上限按输入分档、默认开启思考 | [adr/0033-translation-dynamic-output-cap-and-default-thinking.md](adr/0033-translation-dynamic-output-cap-and-default-thinking.md) |
| 0034 | 通用 Agent 内核与工具链基线（部分被 0057/0058 取代） | [adr/0034-rig-agent-kernel-and-rust-toolchain.md](adr/0034-rig-agent-kernel-and-rust-toolchain.md) |
| 0035 | 整篇小说 Agent 翻译（Job 化） | [adr/0035-whole-novel-agent-translation.md](adr/0035-whole-novel-agent-translation.md) |
| 0036 | 翻译运行层窗口防护与任务续跑 | [adr/0036-translation-runtime-guard-and-continuation.md](adr/0036-translation-runtime-guard-and-continuation.md) |
| 0037 | 翻译预览的归属、尾窗与稳定展示 | [adr/0037-translation-preview-ownership-and-stability.md](adr/0037-translation-preview-ownership-and-stability.md) |
| 0038 | 翻译审查收敛与按块返工 | [adr/0038-translation-review-convergence.md](adr/0038-translation-review-convergence.md) |
| 0039 | ugoira 应用内播放与多 P 按页下载 | [adr/0039-ugoira-playback-and-page-download.md](adr/0039-ugoira-playback-and-page-download.md) |
| 0040 | 更新下载与安装分离（已被 0059 取代） | [adr/0040-update-install-and-exit.md](adr/0040-update-install-and-exit.md) |
| 0041 | ruby 注释策略与标记不变量解耦 | [adr/0041-ruby-annotation-policy-decoupling.md](adr/0041-ruby-annotation-policy-decoupling.md) |
| 0042 | 翻译调用预算手动追加 | [adr/0042-translation-budget-manual-grant.md](adr/0042-translation-budget-manual-grant.md) |
| 0043 | 子任务内容拒绝快速失败与被拒块跳过 | [adr/0043-content-refusal-fast-fail-and-skip.md](adr/0043-content-refusal-fast-fail-and-skip.md) |
| 0044 | 设置保存错误改结构化载荷 | [adr/0044-structured-command-error-payload.md](adr/0044-structured-command-error-payload.md) |
| 0045 | 下载历史宫格模式与本地已下载图片协议 | [adr/0045-download-grid-view-and-local-image-protocol.md](adr/0045-download-grid-view-and-local-image-protocol.md) |
| 0046 | 翻译等待确认跨重启可确认与系统通知 | [adr/0046-translation-confirmation-persistence-and-notifications.md](adr/0046-translation-confirmation-persistence-and-notifications.md) |
| 0047 | 日译语言策略收束与校验口径统一 | [adr/0047-language-policy-convergence.md](adr/0047-language-policy-convergence.md) |
| 0048 | WebDAV 同步浏览历史与登录态 | [adr/0048-webdav-sync-history-and-auth.md](adr/0048-webdav-sync-history-and-auth.md) |
| 0049 | 同步口令可选与内置默认密钥 | [adr/0049-sync-passphrase-optional-and-connection-gate.md](adr/0049-sync-passphrase-optional-and-connection-gate.md) |
| 0050 | 模型请求并发自适应收敛（AIMD）与流间空闲看门狗 | [adr/0050-aimd-concurrency-and-stream-idle-watchdog.md](adr/0050-aimd-concurrency-and-stream-idle-watchdog.md) |
| 0051 | Pass 1 扫描改并行子 Agent 派发 | [adr/0051-dispatch-scan-subagent.md](adr/0051-dispatch-scan-subagent.md) |
| 0052 | 竖屏最大化布局适配 | [adr/0052-portrait-maximized-layout.md](adr/0052-portrait-maximized-layout.md) |
| 0053 | Saucenao API Key 纳入 WebDAV 同步 | [adr/0053-saucenao-key-webdav-sync.md](adr/0053-saucenao-key-webdav-sync.md) |
| 0054 | 小说 EPUB 导出与系列整包下载 | [adr/0054-novel-epub-export-and-series-bundle.md](adr/0054-novel-epub-export-and-series-bundle.md) |
| 0055 | 关注人机验证经内置 WebView 铸 token 桥接 | [adr/0055-recaptcha-webview-bridge-user-follow.md](adr/0055-recaptcha-webview-bridge-user-follow.md) |
| 0056 | ugoira 下载导出为循环 GIF | [adr/0056-ugoira-gif-download.md](adr/0056-ugoira-gif-download.md) |
| 0057 | 宿主与构建迁移到 MyGo（取代 0008，部分取代 0019 / 0034） | [adr/0057-mygo-host-and-build.md](adr/0057-mygo-host-and-build.md) |
| 0058 | 模型传输与 Agent 内核改为 Go 自写（取代 0034 的框架依赖） | [adr/0058-go-llm-wire-and-agent-kernel.md](adr/0058-go-llm-wire-and-agent-kernel.md) |
| 0059 | 应用内更新改用 mygo.Updater（取代 0040） | [adr/0059-mygo-updater.md](adr/0059-mygo-updater.md) |
| 0060 | 凭据存储改用 MyGo Secrets（旧条目迁移由 0062 调整） | [adr/0060-mygo-secrets-and-legacy-migration.md](adr/0060-mygo-secrets-and-legacy-migration.md) |
| 0061 | 本地图片协议限定主窗口与已登记文件 | [adr/0061-local-image-protocol-access.md](adr/0061-local-image-protocol-access.md) |
| 0062 | 更名为 Pyxidanthera，并在首次启动时询问是否导入旧数据 | [adr/0062-pyxidanthera-brand.md](adr/0062-pyxidanthera-brand.md) |
| 0063 | macOS 发布身份与按需读取系统凭据 | [adr/0063-macos-signing-and-keychain.md](adr/0063-macos-signing-and-keychain.md) |
| 0064 | 仓库地址与发行文件名统一小写 | [adr/0064-lowercase-release-names.md](adr/0064-lowercase-release-names.md) |
| 0065 | 跳过块的发布状态与整篇覆盖校验 | [adr/0065-skipped-chunk-publication.md](adr/0065-skipped-chunk-publication.md) |
| 0066 | 窄窗口自动折叠侧栏 | [adr/0066-narrow-window-sidebar-auto-collapse.md](adr/0066-narrow-window-sidebar-auto-collapse.md) |

ADR 按需追加，不强制一次性写完。

---

## 13. 开放问题（V2 待定）

- Linux Secret Service 凭据后端的实机验证（登录、迁移、读写错误路径）。
- 任务启动弹窗恢复（"上次任务进行到 80/200，是否继续"）。
- 带签名的无人值守静默安装（应用内更新已落地，见 §7.4）。
- 搜索 / 收藏夹浏览与浏览态写操作的进一步扩展。
- 整篇翻译的跨平台实机验证：macOS / Linux 的 Agent 运行、原子提交与安装包；
  Windows 已通过离线与集成测试。
- 翻译运行参数的真实长篇校准：并发、分块、压缩与预算默认值只作起点。
- 真实付费模型的三协议与两轮工具循环验收，含 `redacted_thinking` 的跨轮回放。
- v1 旧翻译缓存只读兼容的保留期限：当前不设自动迁移或删除时间点。
- 旧 Windows MSI 用户的迁移体验与发布说明模板（由发布文档单元维护）。
