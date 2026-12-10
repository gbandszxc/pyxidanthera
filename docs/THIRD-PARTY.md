# 第三方许可与署名（Third-Party Notices）

本应用的构建与分发涉及以下第三方组件。本页列出组件、版本、许可证与用途，供分发时
保留署名与许可声明；仅构建期使用、不进入安装包的模块已单独注明。项目自身的源代码
许可不在此页范围内。

- 唯一的版本事实源是仓库根 `go.mod`（Go 模块）与 `frontend/package.json`（前端包）。
- 许可证名称按各模块随源码附带的许可文件识别；完整文本见各模块仓库或本地模块缓存
  （`$(go env GOMODCACHE)/<module>@<version>/`），本页不重复全文。
- `go.mod` 目前把所有非 MyGo 的模块统一记为 `// indirect`，但其中多个模块被应用代码
  直接 import；下表的「用途」按实际引用归类，与该标记无关。

## 1. Go 依赖

### 1.1 应用代码直接使用

| 模块 | 版本 | 许可证 | 用途 |
|---|---|---|---|
| `github.com/egoist/mygo` | v1.0.0-beta.7 | MIT | 桌面宿主：窗口、菜单、系统对话框、通知、自定义协议、凭据存储、系统代理、更新器（`mygo.Updater`） |
| `github.com/bogdanfinn/tls-client` | v1.18.1 | BSD-3-Clause | pixiv 抓取链路的浏览器 TLS / HTTP2 指纹客户端（自定义 profile） |
| `github.com/bogdanfinn/fhttp` | v0.7.3 | **无许可证文件**（源码头为 BSD 风格，版权归 The Go Authors；详见 §2.1） | `tls-client` 的请求 / 响应类型（`net/http` 的 fork） |
| `github.com/coder/websocket` | v1.8.16 | ISC | 本机 CDP 登录（`ws://127.0.0.1`） |
| `modernc.org/sqlite` | v1.64.0 | BSD-3-Clause | SQLite 驱动（纯 Go，无 cgo）；内嵌 SQLite 为公有领域，详见 §2.2 |
| `github.com/soniakeys/quant` | v1.0.0 | MIT | ugoira 导出 GIF 时的中位切分调色板量化 |
| `golang.org/x/image` | v0.48.0 | BSD-3-Clause | EPUB 占位封面的字体解析与绘制（`font/opentype`、`font/sfnt`）、WebP / TIFF / BMP 解码 |
| `golang.org/x/sync` | v0.25.0 | BSD-3-Clause | `errgroup` / 并发闸门 |
| `golang.org/x/net` | v0.59.0 | BSD-3-Clause | 系统代理协议解析（`proxy`） |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause | Windows 平台 API 调用 |

### 1.2 其余依赖（宿主 / 指纹 / SQLite / 构建期）

这些模块不由应用代码直接 import；多数随应用二进制分发，只被 `go tool mygo` 使用的构建期依赖已单独注明。

| 模块 | 版本 | 许可证 | 引入方 / 用途 |
|---|---|---|---|
| `github.com/ProtonMail/go-crypto` | v1.4.1 | BSD-3-Clause | 构建期：`go tool mygo` 的 RPM 打包（OpenPGP） |
| `github.com/andybalholm/brotli` | v1.2.7 | MIT | `fhttp` 的 Brotli 解压 |
| `github.com/bdandy/go-errors` | v1.2.2 | MIT | `tls-client` / `go-socks4` 传递依赖 |
| `github.com/bdandy/go-socks4` | v1.2.3 | MIT | `tls-client` 的 SOCKS4 代理支持 |
| `github.com/bogdanfinn/quic-go-utls` | v1.0.13-utls | MIT | `tls-client` 的 HTTP/3 支持 |
| `github.com/bogdanfinn/utls` | v1.8.2-barnius | BSD-3-Clause | TLS ClientHello 指纹（`tls-client` 的底层实现） |
| `github.com/bogdanfinn/websocket` | v1.5.9-barnius | BSD-3-Clause | `tls-client` 的 WebSocket 支持（Gorilla 派生物） |
| `github.com/cloudflare/circl` | v1.6.2 | BSD-3-Clause | 构建期：`go tool mygo` 的 RPM 打包（OpenPGP 的 ECC） |
| `github.com/dustin/go-humanize` | v1.1.0 | MIT | `modernc.org/sqlite` / `libc` 传递依赖 |
| `github.com/ebitengine/purego` | v0.11.1 | Apache-2.0 | MyGo 在 Linux / macOS 上无 cgo 调用系统库 |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause | `modernc.org/sqlite` / `libc` 传递依赖（UUID 生成） |
| `github.com/klauspost/compress` | v1.20.1 | BSD-3-Clause | `fhttp` 的 flate 解压 |
| `github.com/mattn/go-isatty` | v0.0.24 | MIT | `modernc.org/sqlite` / `libc` 传递依赖 |
| `github.com/molecule-man/go-brrr` | v1.2.0 | MIT | `fhttp` / `utls` 的 Brotli 字典压缩 |
| `github.com/ncruces/go-strftime` | v1.1.0 | MIT | `modernc.org/sqlite` 传递依赖 |
| `github.com/quic-go/qpack` | v0.6.0 | MIT | `quic-go-utls` 的 HTTP/3 头部压缩 |
| `github.com/remyoudompheng/bigfft` | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause | `modernc.org/sqlite` 传递依赖 |
| `github.com/tam7t/hpkp` | v0.0.0-20160821193359-2b70b4024ed5 | MIT | `tls-client` 的 HPKP 支持 |
| `github.com/ulikunitz/xz` | v0.5.15 | BSD-3-Clause | 构建期：`go tool mygo` 的 RPM 打包 |
| `go.digitalxero.dev/rpm` | v0.3.4 | MIT | 构建期：`go tool mygo build` 的 RPM 打包 |
| `modernc.org/libc` | v1.80.1 | BSD-3-Clause | `modernc.org/sqlite` 传递依赖（另含 `LICENSE-3RD-PARTY.md`） |
| `modernc.org/mathutil` | v1.7.1 | BSD-3-Clause | `modernc.org/sqlite` 传递依赖 |
| `modernc.org/memory` | v1.12.1 | BSD-3-Clause | `modernc.org/sqlite` 传递依赖（另含 Go / mmaptable 的许可文件） |
| `golang.org/x/crypto` | v0.57.0 | BSD-3-Clause | `fhttp` / `utls` 传递依赖（chacha20poly1305 等） |
| `golang.org/x/text` | v0.44.0 | BSD-3-Clause | 文本编码传递依赖 |

## 2. 需要特别说明的条目

### 2.1 `bogdanfinn/fhttp` 缺少许可证文件

- `github.com/bogdanfinn/fhttp@v0.7.3` 的模块压缩包与源码目录中**没有 LICENSE / COPYING 文件**，
  上游仓库的许可元数据也没有给出许可证。这与它在 `go.mod` 中的存在不矛盾：模块可以被
  正常构建和使用，但再分发时的授权依据无法从上游文件直接确认。
- 该模块的每个 Go 源文件头保留 `Copyright 2009 The Go Authors` 与 Go 项目的 BSD 风格
  许可措辞（它是 `net/http` 的 fork），因此实际条款应为 BSD-3-Clause；在获得上游明确
  许可文件之前，本页按「BSD-3-Clause（源码头推定），上游未附许可文件」记录。
- 若分发场景要求许可证文件完整可审计，替代方案是 `github.com/Noooste/azuretls-client`
  （MIT，但 HTTP/2 指纹不可按 profile 精细配置）。更换该依赖属于传输层决策，
  需新开 ADR 并按 `docs/PACKAGING.md` 的更新流程重新验证 pixiv 风控。

### 2.2 SQLite 与 `modernc.org/sqlite`

- `modernc.org/sqlite` 本身是 BSD-3-Clause；它转译并内嵌的 SQLite amalgamation 由
  SQLite 作者声明为公有领域（`LICENSE-SQLITE`），另有 `sqlite-vec` 扩展为 MIT
  （`LICENSE-SQLITE_VEC`）。
- 应用只通过 `database/sql` 使用该驱动；数据库文件格式由 SQLite 决定，与本项目的
  代码许可无关。

### 2.3 字体与图片

- EPUB 占位封面使用操作系统字体（Windows 的 `msyh.ttc` / `simhei.ttf` / `simsun.ttc`
  等候选），不随应用分发任何字体文件，因此不产生字体许可义务。
- 应用不内置第三方图标集；界面图标为项目自绘或来自许可兼容的图标源，见 `DESIGN.md`。

### 2.4 Apache-2.0 组件的附加要求

`github.com/ebitengine/purego`、`typescript`、`@material/web` 使用 Apache-2.0：分发时需随产物
附上其许可证文本与版权声明；若上游提供 NOTICE 文件，也需一并保留（当前三者均未附带
额外的 NOTICE）。这些声明可放在安装包内的第三方许可文件中，或指向本页与上游仓库。

## 3. 前端依赖

前端源码经 Vite 打包进安装包，以下包随之分发。

| 包 | 版本范围 | 许可证 | 用途 |
|---|---|---|---|
| `vue` | ^3.4.0 | MIT | 视图层 |
| `vue-router` | ^4.0.0 | MIT | 路由 |
| `pinia` | ^2.2.0 | MIT | 状态管理 |
| `vue-i18n` | ^10.0.8 | MIT | 界面国际化 |
| `@material/web` | ^2.5.0 | Apache-2.0 | Material 3 组件原语 |
| `mygo-runtime` | 1.0.0-beta.7 | MIT | 前端 IPC 运行时（MyGo 的一部分） |
| `mygo-cli` | 1.0.0-beta.7 | MIT | 构建 / 生成 CLI（仅开发与构建期） |
| `vite` | ^6.4.3 | MIT | 构建工具（仅构建期） |
| `typescript` | ^5.5.0 | Apache-2.0 | 类型检查（仅构建期） |
| `vue-tsc` | ^2.1.0 | MIT | Vue 类型检查（仅构建期） |
| `@vitejs/plugin-vue` | ^5.2.4 | MIT | Vite 的 Vue 插件（仅构建期） |

`@material/web` 的许可证文件为 Apache-2.0，模块内没有额外 NOTICE 文件；打包产物中保留
其版权与许可声明即可。

## 4. 标准库与工具链

- Go 标准库：BSD-3-Clause（Copyright 2009 The Go Authors）。
- MyGo CLI（`go tool mygo`）在构建期运行，不随应用分发；其模块为 MIT，依赖见 §1.2。
- Bun 与 Vite 只在开发 / 构建期使用，不随应用分发。

## 5. 获取完整许可文本

```bash
# Go 模块源码与许可文件
go mod download
ls "$(go env GOMODCACHE)/github.com/bogdanfinn/tls-client@v1.18.1"

# 构建产物中记录的模块版本
go version -m build/<os>-<arch>/pyxidanthera
```

发布新版本时，如新增或升级依赖，请同批更新本页的版本号与许可证列；许可证发生变化
（尤其是新增 Apache-2.0 / MPL 等带额外义务的组件）时，在发版说明中单独注明。
