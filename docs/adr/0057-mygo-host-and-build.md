# ADR 0057：宿主与构建迁移到 MyGo 1.0

- 状态：已接受
- 日期：2026-12-09
- 取代：[ADR 0008](0008-tauri-rewrite.md)（桌面外壳、IPC 与打包选型）；
  部分取代 [ADR 0019](0019-security-patched-toolchain.md) 的 Rust 工具链承诺，
  以及 [ADR 0034](0034-rig-agent-kernel-and-rust-toolchain.md) 的 Rust / 构建基线部分
- 关联 ADR：[ADR 0001](0001-pywebview-fastapi-vue.md)（Vue3 前端选型仍有效）、
  [ADR 0009](0009-webview-login-fallback.md)、[ADR 0011](0011-fresh-login-window.md)、
  [ADR 0019](0019-security-patched-toolchain.md)、[ADR 0034](0034-rig-agent-kernel-and-rust-toolchain.md)、
  [ADR 0044](0044-structured-command-error-payload.md)、
  [ADR 0058](0058-go-llm-wire-and-agent-kernel.md)、
  [ADR 0059](0059-mygo-updater.md)、[ADR 0060](0060-mygo-secrets-and-legacy-migration.md)
- 规格：[SPEC](../SPEC.md) §2 / §3 / §7 / §8；[PACKAGING](../PACKAGING.md)

## 背景

旧架构以单进程桌面壳 + 第二语言后端运行：宿主、IPC、窗口、协议与打包由桌面框架提供，
业务逻辑在另一门语言的运行时里。它解决了早期双运行时分发与本地 HTTP 服务的复杂度，
但也带来新的长期成本：

- 两套工具链、两套依赖锁、两套安全补丁节奏；发版 CI 需要额外的系统依赖与编译环境。
- 宿主 API 与业务 DTO 分属两套类型系统，契约靠生成器与手写对齐，迁移与升级容易漂移。
- 指纹 HTTP、SQLite、更新、凭据等能力分别绑定具体库，替换其中一层会牵动构建链。
- 前端已经稳定为 Vue 3 + Material 3；产品需要的是「单进程、无本地 HTTP 服务、
  无固定端口、可离线构建」的宿主，而不是更换 UI 技术栈。

MyGo 1.0 提供了本项目正好需要的宿主原语：网页窗口、绑定服务、类型化事件、通道、
自定义协议、系统凭据、通知、菜单与更新器；Go 1.27 的纯 Go 工具链可以在无 cgo 的
前提下覆盖三平台构建。

## 决策

### 1. 宿主与语言

- 桌面宿主与后端统一为 **MyGo 1.0**（`github.com/egoist/mygo`）**v1.0.0-beta.7**，
  由 `go.mod` 的 `tool github.com/egoist/mygo/cmd/mygo` 固定 CLI 版本；命令一律
  `go tool mygo …`，不使用 PATH 里的其他 MyGo 版本。
- 后端语言为 **Go 1.27**，`go.mod` 的 `go` 指令与 CI 的 `setup-go` 同源。
- 单进程、单一入口 `main.go`；不保留本地 HTTP 服务、固定端口或额外后端进程。

### 2. 前端与 UI

- 保留 **Vue 3 + TypeScript + Vite + @material/web（M3）**；hash 路由、Pinia、
  vue-i18n 与现有页面/组件结构不变。
- 前端只经生成的 `frontend/src/mygo.ts` 调用绑定服务；该文件由
  `go tool mygo generate` 从 Go 方法签名生成，禁止手改。
- 页面不直接调用宿主 API：版本、外链、目录/图片选择、主题与退出收敛为 `App` 服务；
  窗口几何与文件拖放使用 `mygo-runtime`。

### 3. 通信

- 命令类改为 **13 个绑定服务 / 102 个方法**（97 个原命令 + 5 个宿主桥接），
  每领域一个 `internal/api/<domain>.go`；方法名 PascalCase，TS 侧小驼峰。
- 进度推送改为 **4 个类型化事件**：`translation:job`、`task:progress`、`task:done`、
  `app:confirm-exit`；只 `Emit` 到主窗口，禁止 `Broadcast`。
- 更新下载进度使用 `Channel<UpdateProgress>`。
- 跨 IPC 的数据类型集中在 `internal/contract`，显式 snake_case tag；
  `encoding/json/v2` 的大小写敏感规则由测试约束。
- 错误契约沿用 [ADR 0044](0044-structured-command-error-payload.md)：普通失败返回
  `error`，`settings_save` / `sync_*` 返回 `*ipcerr.Error` 的 `{code,field,message}`
  JSON 文本。

### 4. 自定义协议与页面加载

- 保留 4 个 scheme：`pixiv-img`、`pixiv-avatar`、`pixiv-ugoira`、`pixiv-download`；
  Windows 形态为 `http://<scheme>.localhost/`，其它平台为 `<scheme>://localhost/`。
- 协议必须在创建使用它们的窗口之前注册；响应头与 Tauri 时代保持一致
  （图片长缓存、头像/帧/本地文件按各自语义）。
- 宿主页面经 `mygo://localhost` 加载（Windows 为 `http://mygo.localhost`）。
- 宿主不注入 CSP；页面在 `index.html` 用 meta 保留脚本仅自身、禁 object/表单、
  样式允许内联、图片允许 https/data/blob/四协议两种形态。该降级在 SPEC 风险登记中记录。

### 5. 构建与产物

- 构建命令为 `go tool mygo build`（`-debug` 生成调试产物）；前端由 `mygo.config.ts`
  的 `buildCommand` 调用 Bun + Vite。
- 产物矩阵：Windows amd64 / arm64 **NSIS setup exe**；macOS universal / arm64 **DMG**；
  Linux amd64 / arm64 **deb + rpm**。**不再产出 MSI / AppImage**。
- 发版 CI 为 `.github/workflows/release.yml` 六路矩阵，手动触发、幂等覆盖 `v<版本>`；
  macOS DMG 与 Linux deb 的旧版资产名在同一 Release 附副本（rpm 命名已一致），Windows 旧 MSI
  无等效副本（见 ADR 0059 / PACKAGING）。
- 无 cgo：Windows 不再需要 MSVC / LLVM / cmake；Linux 构建不依赖本地 webkit 开发包，
  运行时要求 GTK 4.14+ 与 WebKitGTK 6.0。
- 迁移期间版本号保持 `1.3.11`；发版前更新 `mygo.config.ts`，CI 再通过 `-version` 注入目标版本。

### 6. 保持不变

- 用户数据与配置目录落点不变：dev 为仓库 `data` / `config`；release 按平台规则——
  Windows 安装态（exe 同级有 `Uninstall.exe`）固定 `%LOCALAPPDATA%\pixiv-tool\{data,config}`
  （与旧 MSI 版同名，自动复用数据）；便携态用 exe 同级 `data` / `config`，不可写时回退固定
  目录；macOS `Application Support`，Linux XDG。
- 登录凭据、账号索引、设置键、SQLite schema、文件命名与下载目录布局不变。
- 前端页面、路由、设计系统与 M3 视觉不变；仅替换宿主调用层。

## 理由

- **单一工具链**：Go modules 一处锁定宿主、HTTP、SQLite 与构建 CLI；CI 不再需要
  第二套系统依赖。
- **无 cgo**：三平台交叉构建与 Linux 旧基线可复现；不需要为本地 TLS / 数据库安装
  编译环境。
- **宿主原语覆盖需求**：窗口、绑定、事件、通道、协议、凭据、通知、菜单、更新器
  都是一等能力，业务代码不再自建 IPC 与窗口管理。
- **前端零重写**：保留已经验证的 Vue/M3 与页面行为，只把 `invoke/listen` 换成生成的
  类型化客户端。
- **数据兼容优先**：沿用旧目录、schema 与设置键，升级不迁移用户数据，只迁移凭据
  （ADR 0060）。

## 后果

### 正面

- 单二进制、单进程、无本地 HTTP 服务与固定端口；分发与调试面更小。
- 三平台构建与发版流程统一；Windows 构建机不再需要 C++ 工具链。
- 前后端契约由 Go 方法签名生成，方法集与 TS 客户端逐项可核对。
- 事件目标强制为主窗口，第三方登录页面无法通过 Broadcast 收到翻译预览。

### 负面 / 风险

- MyGo 锁在 `v1.0.0-beta.7` 预发布版本；升级需要重新跑绑定、事件、协议与窗口验收。
- 产物改为 NSIS / DMG / deb / rpm；旧 Windows MSI 用户无法应用内升级，需要手动迁移。
- 2.0.0 起发行文件名统一为小写，见 [ADR 0064](0064-lowercase-release-names.md)。
- Linux 运行依赖 GTK 4.14+ / WebKitGTK 6.0；旧发行版需要用户自行升级系统库。
- 宿主级 CSP 降级为页面 meta，防护面比宿主注入略窄；以 `index.html` 策略与验收兜底。
- 初始发布使用 macOS ad hoc 签名。现行 Developer ID 签名与公证配置见
  [ADR 0063](0063-macos-signing-and-keychain.md)；Windows 仍可能出现 SmartScreen 提示。

## 替代方案

- **继续使用旧桌面壳 + 第二语言后端**：需要继续维护两套工具链与编译环境，且无法
  收敛到无 cgo 构建；不采纳。
- **Electron / 其它 WebView 壳**：体积、进程模型与权限面更大，且仍需自建 IPC 与
  类型契约；不采纳。
- **纯 Web + 本地 HTTP 服务**：重新引入端口、监听面与浏览器安全边界；与「桌面工具、
  无网络面」的定位冲突；不采纳。
- **保留旧打包器只换语言**：仍会产出 MSI / AppImage 与旧更新流程，无法获得
  `mygo.Updater` 的签名与增量更新；不采纳（更新决策见 ADR 0059）。

## 验收与证据

- `go build ./...`、`go vet ./...`、`go test ./...` 全绿；五目标交叉构建通过。
- 本机 `go tool mygo build` 产出 Windows amd64/arm64 NSIS、Linux deb/rpm/tar.gz；
  macOS 由 CI 矩阵验证。两种 macOS 包在同一 Intel runner 生成，复用前端构建和依赖安装。
- 实际启动：原生窗口 1200×800、`window.mygo` 存在、`App.Version` / `Maintenance.Info` /
  `Tasks.List` 调用成功、四个协议图片加载、关闭确认事件到达。
- 前端 `bun run build`（vue-tsc + vite）通过；Tauri 残留扫描为零。
- 根目录开发脚本在启动新 Vite 服务或执行 `build`、`check`、`test-ui` 前补齐缺失的前端工具，安装仍使用 `bun install --frozen-lockfile`。
- 2026-12-12 补充验证。开发与生产共用 `frontend/tests/run.mjs`，生产验收沿用主入口 CSP。
  测试脚本改动仅通知相关验收页刷新，避免打断开发版的登录与对话框。Windows 交叉打包的
  macOS 归档权限及临时签名边界见 `docs/PACKAGING.md` §2，正式发布仍由 macOS 作业处理。
- 2.0.1 起，CI 在运行 MyGo 构建前比对手动输入的版本与仓库配置，避免标签与应用版本不一致。
  `scripts/release-notes.ts` 生成当次构建的更新说明，分节规则见 ADR 0059。
