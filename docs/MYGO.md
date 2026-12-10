# MyGo 集成参考

> `AGENTS.md` 只保留入口；本文件承载本项目使用 MyGo 的对接点、关键源码位置与已踩边界。
> 版本 `v1.0.0-beta.7`（`go.mod` 的 `require` 与 `tool github.com/egoist/mygo/cmd/mygo`）。**1.0 仍是预发布**：`@latest` 解析到 `0.11.x`，升级必须写显式版本并跑全仓回归。

## 官方资料

- 文档索引：`https://mygo.run/llms.txt`（每页摘要）；全文：`https://mygo.run/llms-full.txt`
- 单页：中文 `https://mygo.run/zh/docs/<page>.md`，英文 `https://mygo.run/docs/<page>.md`
- 中文只覆盖 20 个顶层页（`app` / `bindings` / `frontend` / `windows` / `menus` / `native` / `distribution` / `updates` / `cli` / `configuration` / `github-actions` / `plugins` 等）；`ui/*`（原生 UI）、`plugins/*`、`mobile/*`、`rfc/*` 只有英文。
- 生态与示例：`https://awesomemygo.dev/`、`https://github.com/egoist/mygo`、模块缓存 `examples/`（hello、todo、frameless、native、menus、vibrancy 等 40+）

## 离线参考（模块缓存）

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
- `.subdriver/research/mygo-framework.md` 是本机调研档案、**不入库**，不要当作可引用的真相源。

## 本项目对接点

| 能力 | 位置 |
|---|---|
| `mygo.Bind` 绑定 13 个服务 | `main.go`、`internal/api/*.go` |
| 生成 TypeScript 客户端 | `frontend/src/mygo.ts`（`go tool mygo generate`；`main.go` 的 `MYGO_GENERATE` 分支用桩绑定） |
| `mygo.Protocol.Handle` 注册四个协议 | `internal/app/host.go` |
| `pixiv-download` 主窗口检查与原生拖放 | `mygo.CallerPage` / `Window.OnFileDrop`，见 ADR 0061 |
| 窗口 / `OnClose` / `BindWindowControls` / 首帧主题 | `internal/app/host.go` |
| `PageOptions` / `NewEphemeralSession` / `OnWillNavigate` | `internal/auth/**` |
| `mygo.Secrets` | `internal/creds/**` |
| `mygo.Updater` | `internal/update/update.go` |
| `netproxy` 系统代理 | `internal/fingerprint`、`internal/sync`、`internal/saucenao` |
| `mygo.Dialog` 文件选择 | `internal/api/app.go` |
| 首次启动导入 | `main.go` 在 `App.WhenReady` 后启动初始化，正式版请求单实例锁；`internal/app/legacy_import.go` 用原生对话框确认后再打开新版数据库 |
| `mygo.NewNotification` | `internal/app/host.go`、`internal/api/translation.go` |
| 原生菜单 | `internal/app/menu.go` |

## 已知边界（踩过的坑）

- MyGo **不注入 CSP、也没有 CSP 配置项**：页面 CSP 靠 `frontend/index.html` 的 meta；桥接脚本是文档开始注入的 user script，不受页面 meta CSP 约束。
- `WindowOptions.Hidden` 的窗口**永不 Show**，且后台计时器默认被节流（`PageOptions.BackgroundThrottling`）；需要跑定时脚本的窗口不要隐藏，用可见但不抢焦点（`DisableFocus`）+ `ThrottlingOff`。
- `mygo build` 每次都会重新生成 `frontend/src/mygo.ts`：改过 `internal/api` 的方法或注释后要提交重新生成的客户端，否则每次构建都会产生脏文件。
- 安装态不要用 exe 同级目录存数据（NSIS 卸载执行 `RMDir /r "$INSTDIR"`）；本项目由 `internal/paths` 以 `Uninstall.exe` 判定安装态，见 SPEC §5.4。
- 原生 UI 的 1.0 retained 模型与旧 immediate-mode 完全不同：写视图前读 `docs/ui/migration.md` 与 `docs/rfc/retained-ui.md`（仅英文）。
