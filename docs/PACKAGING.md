# 打包与分发

MyGo 1.0 单进程构建：Go 后端与 Vite 前端打进同一个可执行文件，安装包由
`go tool mygo build` 生成。本文覆盖构建命令、产物矩阵、更新签名、发版 CI、
旧版迁移与数据目录；功能与契约见 `docs/SPEC.md`。

## 1. 构建命令

### 1.1 根目录开发脚本

Windows 使用 `.\dev.ps1`（兼容 Windows PowerShell 5.1 / PowerShell 7）；
macOS / Linux / Git Bash 使用 `bash ./dev.sh`。无参数、`-h` 或 `--help`
显示帮助。脚本始终以自身目录定位仓库，不依赖调用者的当前目录。

| 子命令（两份脚本一致） | 行为 |
|---|---|
| `install` | `bun install --frozen-lockfile`（工作目录 `frontend/`） |
| `dev [start\|stop\|restart]` | 管理后台桌面开发服务（默认 `start`）：复用或启动本仓库 Vite（9961，strictPort），再运行 `go tool mygo dev -skip-dev-command`，窗口在 Go 构建完成后出现 |
| `frontend [start\|stop\|restart]` | 只管理后台 Vite 服务（默认 `start`）；普通浏览器没有宿主 IPC，仅供界面调试 |
| `build [release\|debug]` | `go tool mygo build`（debug 模式加 `-debug`），产出安装包 |
| `check` | `bun run build`（vue-tsc + Vite）→ `go tool mygo doctor` → `go tool mygo vet` |
| `test` | `go test -count=1 ./...`（单元与集成测试，全离线） |
| `test-live` | `PIXIV_LIVE_FP=1 PIXIV_LIVE_PIXIV=1 go test -count=1 -p 1 -parallel 1 -timeout 30m -v -run '^TestLive' ./...`（指纹与 pixiv 公开接口匿名对照，当前用例不验证登录） |
| `test-ui` | `node tests/run.mjs --dev`（Vite + 无头 Chrome 跑前端验收页） |
| `logs [app\|COMMAND] [-f\|--follow]` | 默认读取 `data/logs/app.log` 最后 100 行；指定子命令读取 `.dev/logs/<COMMAND>.log`；`-f` 跟随输出 |

- 启动新的 Vite 服务或执行 `build`、`check`、`test-ui` 时，脚本检查本地 Vite 和 vue-tsc 命令。缺失时自动执行 `bun install --frozen-lockfile`，安装失败即停止。服务启动前的安装输出写入 `.dev/logs/install.log`，前台命令的安装输出写入各自的日志。可随时用 `install` 手动按锁文件同步依赖。
- 根目录执行 `node frontend/tests/run.mjs` 验收生产构建。测试入口单独生成到临时目录，
  从构建后的主入口提取 CSP 并应用到预览服务器。可追加页面名，例如 `node frontend/tests/run.mjs maintenance`。
  加 `--dev` 使用开发构建，页面名不存在时报错。两种模式均使用独立浏览器配置，不向发行目录写测试文件。
- 在 `frontend/` 执行 `bun --no-env-file x vue-tsc --noEmit -p tests` 单独检查验收页类型。
  开发期测试入口或直接导入的测试助手变化时，只通知相关验收页面刷新，桌面窗口保留当前操作。
- 每次启动服务或执行前台操作覆盖 `.dev/logs/<子命令>.log`，该目录已忽略、不入库。
- 服务身份保存在 `.dev/pids/`（Windows 为 JSON，Unix 为 PID + 启动时间），停止前核对
  PID、启动时间与命令，拒绝终止无关进程；`start` 幂等，`restart` 先停再起。
- 可接管确认属于本仓库的已运行 Vite，不按端口盲杀；9961 被其他程序占用时明确失败，
  不自动换端口。`dev stop` 只连带停止由它启动的前端；复用的前端保留。
- 未知命令、多余参数、非法构建模式退出码为 2；缺工具或日志不存在为 1；子进程失败
  保留其退出码。前台操作 Ctrl+C 停止；`dev` / `frontend` 后台运行，关闭调用终端不停止。
- `dev start/restart` 等待工具链初始化完成后才报告成功；失败原因写入 `.dev/logs/dev.log`。
  `dev` 首次需要构建，窗口稍后出现，进度用 `logs dev -f` 查看。

```powershell
.\dev.ps1 install
.\dev.ps1 dev start
.\dev.ps1 dev restart
.\dev.ps1 dev stop
.\dev.ps1 check
.\dev.ps1 build
.\dev.ps1 logs dev -f
# 如果当前执行策略禁止脚本：
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\dev.ps1 -h
```

Bash 调用只需替换前缀，例如 `bash ./dev.sh build debug`。Windows 的 Git Bash 入口
委托同目录 `dev.ps1`，工具链行为一致。

### 1.2 直接调用 MyGo CLI

CLI 由 `go.mod` 的 `tool` 指令固定版本，无需全局安装：

```bash
go tool mygo dev          # 开发（脚本另管 Vite 时加 -skip-dev-command）
go tool mygo generate     # 只重新生成 frontend/src/mygo.ts
go tool mygo build        # 本机平台安装包
go tool mygo build -platform "windows/amd64,linux/amd64" -version 2.0.1
go tool mygo doctor       # 检查 Go / Bun / NSIS / 平台 webview
go tool mygo vet          # MyGo 侧的配置与绑定检查
```

`mygo build` 常用标志：

| 标志 | 作用 |
|---|---|
| `-platform` | 逗号分隔的 `GOOS/GOARCH` 目标，支持 `darwin/universal`；默认本机 |
| `-version` | 覆盖配置里的 `version`（发版 CI 用输入版本）；标签前缀按 `updates.tagPrefix` |
| `-debug` | 保留开发功能（检查器等），仍按发布版签名 |
| `-skip-build-command` | 不运行 `buildCommand` |
| `-skip-dmg` | 不制作 macOS 磁盘映像 |
| `-skip-notarize` | 不公证 |
| `-skip-installer` | 不制作 Windows 安装程序，也不下载 NSIS |
| `-o` | 输出目录，默认配置的 `out` |
| `-upload` | 用 `gh` 上传到对应 GitHub 发布草稿（或 `updates.s3`） |

产物目录为 `build/<os>-<arch>/`（`out` 配置为 `build`）；macOS 的 universal 目标为
`build/darwin-universal/`。

## 2. 构建前置

| 条件 | 说明 |
|---|---|
| Go 1.27+ | `go.mod` 要求 `go 1.27.3`；MyGo 不使用 cgo，无需 C 工具链 |
| Bun | 前端依赖安装与 Vite 构建（仓库已有 `frontend/bun.lock`） |
| macOS | 常规 MyGo 交叉构建跳过系统签名与 DMG。正式 Developer ID 签名和公证仍由 macOS 运行器执行 |
| Windows | 安装程序由 NSIS 制作：`mygo build` 发现已安装则直接使用，否则首次下载官方 NSIS 3.13 并校验 SHA-256，缓存在 `%LOCALAPPDATA%\mygo` |
| Linux 运行环境 | GTK 4.14+ 与 WebKitGTK 6.0（Debian / Ubuntu：`libwebkitgtk-6.0-4`），不需要开发头文件也能构建 |

`go tool mygo doctor` 会检查 Go、Bun、平台 webview，以及 NSIS、`signtool` /
`osslsigncode`、`gh` 等可选工具。

### Windows 上核验 macOS 本地测试包

MyGo v1.0.0-beta.7 在 Windows 上从文件系统推导 TAR 权限，可能把 Mac 主程序归档为
`0666`。检查 DMG、ZIP 与更新归档内的 `pyxidanthera.app/Contents/MacOS/pyxidanthera`
均可执行，目录和主程序应为 `0755`，普通资源为 `0644`。修正归档内容必须发生在更新签名之前。

2026-12-12 的本地测试包使用隔离的打包工具副本设置归档权限，应用仍链接仓库锁定的 MyGo。
应用用 `rcodesign` 做 ad hoc 签名，另行封装 HFS+ DMG 和 ZIP。此流程仅用于本机交叉验证。
更新归档的 Ed25519 验签与操作系统的代码签名、公证互相独立，正式发布继续使用 §7 的 macOS 作业。

## 3. 版本与配置

`mygo.config.ts` 是构建配置的唯一入口：

| 字段 | 当前值 / 约束 |
|---|---|
| `name` | `pyxidanthera`：用于 `pyxidanthera.exe`、`pyxidanthera.app` 与应用包内的可执行文件 |
| `windows.displayName` | `Pyxidanthera`：Windows 安装程序、快捷方式和应用列表中的显示名 |
| `slug` | `pyxidanthera`：安装包、归档与更新文件名的 ASCII 前缀；**发布后不要修改**，否则 Linux 更新会留下旧可执行文件 |
| `identifier` | `com.pyxidanthera.desktop`：系统记录偏好、权限与注册信息；发布后不要修改 |
| `version` | 当前 `2.0.1`。应用显示与更新比较共用该版本。发版时 CI 核对输入与此值一致，再将版本传给 `-version` |
| `icon` | `resources/icon.png`（1024×1024 正方形 PNG） |
| `out` | `build` |
| `bindings` | `frontend/src/mygo.ts`：`mygo generate` / `dev` / `build` 维护的生成客户端 |
| `devUrl` / `devCommand` / `buildCommand` / `frontendDist` | `http://localhost:9961` / `bun run --cwd frontend dev` / `bun run --cwd frontend build` / `frontend/dist` |
| `updates.publicKey` | 更新签名公钥（Ed25519，base64）；必须是 `go tool mygo keygen` 的实际输出 |
| `updates.github` | `gbandszxc/pyxidanthera`：更新清单与安装包所在仓库 |
| `updates.privateKey` | Windows 本地构建自动使用存在的 `%APPDATA%\mygo\update-keys\mygo-update.key`；`MYGO_UPDATER_PRIVATE_KEY` 有值时优先使用其内容 |
| `updates.changelog` | CI 通过 `MYGO_UPDATER_CHANGELOG` 指向仅含本版本的 `.dev/CHANGELOG.md`。本地不设时读仓库根的 `CHANGELOG.md`（不存在就不带发布说明） |

GitHub Actions 使用仓库 secret `MYGO_UPDATER_PRIVATE_KEY`。Windows 本地执行
`./dev.ps1 build release` 时，若未设置该环境变量则尝试上述默认文件。私钥未配置时构建照常
产出安装包，客户端不请求更新清单。签名构建会校验私钥与 `updates.publicKey` 配对。

应用更名后的发行标识与兼容约束见 [ADR 0062](adr/0062-pyxidanthera-brand.md)。

## 4. 产物矩阵与命名

发版 CI 的六个目标与产物：

| 目标 | Runner | 产物 |
|---|---|---|
| `windows/amd64` | `windows-latest` | `pyxidanthera-setup-<版本>-amd64.exe`（NSIS，当前用户安装） |
| `windows/arm64` | `windows-latest` | `pyxidanthera-setup-<版本>-arm64.exe` |
| `darwin/universal` | `macos-15-intel` | `pyxidanthera-<版本>.dmg`（Intel + Apple Silicon） |
| `darwin/arm64` | `macos-15-intel`（与通用包同一任务） | `pyxidanthera-<版本>-arm64.dmg` |
| `linux/amd64` | `ubuntu-22.04` | `pyxidanthera_<版本>_amd64.deb`、`pyxidanthera-<版本>-1.x86_64.rpm` |
| `linux/arm64` | `ubuntu-22.04-arm` | `pyxidanthera_<版本>_arm64.deb`、`pyxidanthera-<版本>-1.aarch64.rpm` |

- Windows 的 NSIS 安装程序和 Linux 的 deb / rpm 按 x64、ARM64 分别构建。
  macOS 的通用 DMG 包含 Intel 与 Apple Silicon 两种原生架构。
  两种 macOS 包在同一 Intel runner 上交叉编译，复用依赖安装、绑定生成和前端构建。
- **不再产出 MSI 与 AppImage**：Windows 只有 NSIS 安装程序，Linux 只有 deb / rpm
  （另有更新用的 tar.gz 归档）。安装到系统目录的 deb / rpm 不支持应用内更新。
- 配置了更新签名时，每个目标还会生成：
  - 应用归档 `pyxidanthera-<版本>-<os>-<arch>.tar.gz`；
  - 更新清单 `update-<os>-<arch>.json`（版本、发布说明、日期、归档与增量的 URL / 大小 / 签名）；
  - 增量包 `pyxidanthera-<旧版本>-to-<新版本>-<os>-<arch>.delta`。
- 未配置签名私钥时只发布安装程序（Linux 另有应用归档），不生成清单，已安装应用收不到更新。
- macOS 可用 Apple Developer ID 签名并公证，设置见 §7.1。未配置 Apple 发布凭据时
  继续使用 ad hoc 签名。Windows 安装包未签名，可能出现 SmartScreen 提示。

## 5. 更新签名密钥

应用内更新使用 Ed25519 签名。私钥为完整更新归档和增量包签名，更新清单记录这些签名，
客户端用 `updates.publicKey` 验证下载内容。

1. 在本机生成密钥对：

   ```bash
   go tool mygo keygen
   # 默认写到配置目录的 mygo/update-keys/：mygo-update.key（私钥）、mygo-update.pub（公钥）
   # 用 -o 指定其他目录
   ```

2. 把 `mygo-update.pub` 的内容填进 `mygo.config.ts` 的 `updates.publicKey`（base64 的
   32 字节；MyGo 在加载配置时就校验格式）。
3. 把 `mygo-update.key` 的内容保存为仓库机密 `MYGO_UPDATER_PRIVATE_KEY`：

   ```bash
   gh secret set MYGO_UPDATER_PRIVATE_KEY < path/to/mygo-update.key
   ```

4. 私钥离线备份（密码管理器 / 硬件介质），不提交仓库，不随构建产物分发。

### 私钥丢失后的恢复

- 如果原私钥的备份仍在，可以恢复原密钥。如果仓库的 Actions secret 仍能使用，
  该工作流也可以继续生成已安装客户端能验证的更新。
- 彻底失去原私钥时，用 `go tool mygo keygen` 生成新密钥对，更新构建配置中的公钥和仓库
  的 Actions secret，再发一个更高版本。用户从可信发布渠道手动安装一次同平台、同架构的新版，
  后续应用内更新由新版内置的公钥验证。继续使用现有应用标识和数据目录，手动更新沿用用户数据。
- 如果私钥疑似泄漏，应停止使用旧密钥。持有旧密钥的一方能够生成旧客户端可验证的更新，
  应通过可信发布渠道提供换钥安装包。

## 6. 应用内更新

- 更新源为 `updates.github` 的最新正式发布（`tagPrefix` 默认 `v`）；应用经 GitHub API
  定位该发布，读取其中与当前平台对应的 `update-<os>-<arch>.json` 清单。
- 下载优先使用增量包：`mygo build` 会读取最近 3 个已发布目标的清单与归档
  （`updates.deltas`，默认 3，`0` 表示不生成），按文件生成 bsdiff 补丁；增量失败或
  本地文件被修改时自动回退完整归档。
- 安装前校验签名与文件大小 / SHA-256；运行中的应用不受影响，`App.Relaunch()` 后
  新版本生效（macOS 在退出后替换应用包，Windows / Linux 替换应用目录中的文件，
  删除新版本不再有的文件，保留 `.mygo-files` 之外的数据）。
- 以下情况 `Updater.Enabled()` 为 false，检查更新会提示「无法识别当前安装包类型」：
  开发构建、未配置更新源、安装目录不可写，以及通过 deb / rpm 安装到系统目录。
  此时 `Update.OpenDirectory` 退化为打开 GitHub 发布页，供用户手动下载。
- 更新只删除 `.mygo-files` 列出的旧程序文件；安装版的 `%LOCALAPPDATA%\pyxidanthera` 与便携副本中的 `pyxidanthera/{data,config}` 都不会被删除。

## 7. 发版 CI（`.github/workflows/release.yml`）

1. 把 `mygo.config.ts` 的 `version` 改为目标版本，新建 `docs/releases/<版本>.md`，
   提交后到 **Actions → Release → Run workflow** 输入版本号（semver）。
2. `validate`：校验 semver；有 `docs/releases/<版本>.md` 则作为发布说明；配置了
   `MYGO_UPDATER_PRIVATE_KEY` 时缺少发布说明会直接失败（签名更新需要该章节）。
3. `build`：五路并行构建六个目标，macOS 一次调用生成两个目标。Windows 缓存 NSIS。
   构建前用 `bun --no-env-file scripts/release-notes.ts` 核对输入版本与 `mygo.config.ts`，
   不一致时停止。脚本读取 `docs/releases/<版本>.md`，在临时的 `.dev/CHANGELOG.md` 中
   只保留一个 `## <版本>` 分界，将正文的二级至五级标题下移一级，防止应用内更新说明被截断。
   GitHub Release 使用原文。运行 `bun --no-env-file test ./scripts/release.test.ts` 验证标题、构建矩阵和密钥来源。
   逐目标确认安装包存在，有私钥时还需生成更新归档和清单，再收集可用的增量包。
4. `release`：幂等覆盖——先删除同名 `v<版本>` Release 与 Tag 再重建；先按发布说明
   创建 Release，再读回平台实际存储的资产名生成安装包表格（缺某种格式显示 `—`，
   不产生死链），最后用 `gh release edit` 回写正文。
5. 同版本号重复执行只适用于发版当天的补救；已有人安装后，后续修复必须升版本号，
   否则已安装应用不会收到提示。

### 7.1 macOS 发布签名与公证

对外发布使用同一 Apple Developer Team 的 **Developer ID Application** 证书签名，
并保持 `com.pyxidanthera.desktop` 不变。macOS 可以将已经选择「始终允许」的钥匙串条目
授权沿用到同一发布身份的后续版本。临时签名会随构建变化，更新重开后可能再次弹窗。
首次从临时签名版升级到 Developer ID 版，旧条目仍可能各要求一次授权。
[Apple 代码签名与身份](https://developer.apple.com/documentation/technotes/tn3127-inside-code-signing-requirements)

将以下五项设为仓库的 GitHub Actions secrets。全部缺省时 CI 使用 ad hoc 签名，配置不全或
签名 / 公证失败则终止发布。启用后为后续发布保留同一 Team ID，续期证书可继续用同一团队。

| Secret | 内容 |
|---|---|
| `MACOS_CERTIFICATE` | Developer ID Application 证书及私钥导出的密码保护 `.p12`，以 Base64 保存 |
| `MACOS_CERTIFICATE_PASSWORD` | 导出 `.p12` 时设置的密码 |
| `MACOS_NOTARY_KEY` | App Store Connect 团队 API 密钥的 `.p8` 原文 |
| `MACOS_NOTARY_KEY_ID` | 团队 API 密钥的 Key ID |
| `MACOS_NOTARY_ISSUER` | App Store Connect API 的 Issuer ID |

CI 将凭据导入本次 macOS job 的临时钥匙串。MyGo 为应用包与 DMG 签名、公证并附加票据，
再用同一份应用包生成自动更新归档。CI 校验应用签名和两种票据后收集产物。本地 macOS
签名构建可通过 `PYXI_MACOS_SIGNING_IDENTITY` 指定已安装的签名身份，
`PYXI_MACOS_NOTARY_PROFILE` 指定 `notarytool store-credentials` 保存的公证配置，
使用独立钥匙串时另设 `PYXI_MACOS_NOTARY_KEYCHAIN` 路径。
更新归档仍以 §5 的 `MYGO_UPDATER_PRIVATE_KEY` 签名。
[Apple 签名证书](https://developer.apple.com/help/account/certificates/create-developer-id-certificates/) ·
[Apple 公证工具](https://developer.apple.com/documentation/technotes/tn3147-migrating-to-the-latest-notarization-tool)

## 8. 旧版迁移

- 退出旧版后手动安装 Pyxidanthera。Windows 运行 NSIS EXE，默认安装到
  `%LOCALAPPDATA%\Programs\pyxidanthera`。macOS 将 `pyxidanthera.app` 拖入「应用程序」。
  Linux 使用包管理器安装新的 `pyxidanthera` 包。
- 首次启动检测旧品牌目录，Windows 也检查新版可执行文件同级的旧便携目录与常见旧安装位置。
  确认导入后复制设置、数据库和译文，旧目录与下载文件保留在原处。
- 如旧便携版位于自定义目录，可将旧的 `data` 和 `config` 复制到新版便携可执行文件同级，
  首次启动时从该位置导入。确认数据已导入后，再卸载旧应用。
- 新版使用独立的系统凭据名。导入后需要重新登录，并补填翻译 API Key、WebDAV 密码和同步口令。

## 9. 图标

1. 源图：`docs/icon/raw_icon.png`（非正方形会居中裁方），角色发夹为五瓣 Pyxidanthera 花。
2. `bash scripts/make_icon.sh` 一次产出 1024×1024 的 `frontend/src/assets/icon.png`
   （界面侧栏图标）并同步复制为 `resources/icon.png`（`mygo.config.ts` 的 `icon`）；
   脚本依赖 macOS 自带 `sips`，其他平台可用 ImageMagick 等价处理。
3. `go tool mygo build` 从 `resources/icon.png` 生成各平台图标（`.icns`、Windows 可执行
   文件图标、Linux 桌面条目图标）。可选的 `resources/icon-dev.png` 只用于 `mygo dev`，
   不随应用发布。

## 10. 数据与凭据位置

| 平台 | 数据 / 配置 |
|---|---|
| Windows 安装版（NSIS，目录内有 `Uninstall.exe`） | `%LOCALAPPDATA%\pyxidanthera\{data,config}`；卸载程序保留该目录 |
| Windows 便携版（zip，无 `Uninstall.exe`） | 可执行文件同级 `pyxidanthera/{data,config}`；目录不可写时回退 `%LOCALAPPDATA%\pyxidanthera` |
| macOS | `~/Library/Application Support/pyxidanthera/{data,config}` |
| Linux | `$XDG_DATA_HOME/pyxidanthera/data`、`$XDG_CONFIG_HOME/pyxidanthera/config`（默认 `~/.local/share`、`~/.config`） |
| 开发模式 | 仓库根 `data/`、`config/`（`mygo dev` 构建） |

- 数据目录包含 `app.db`、`logs/`、`cache/`、`translations/`；配置目录包含
  `settings.json`、`accounts.json`、登录 profile。
- 登录态、翻译 API Key、WebDAV 密码与同步口令只存系统凭据库（Windows Credential
  Manager / macOS Keychain / Linux Secret Service），不落 `data/` 与 `config/`。
- 卸载程序保留应用数据；应用内更新只替换应用文件，不删除 `data` / `config`。

## 11. 常见问题

| 现象 | 处理 |
|---|---|
| `mygo build` 找不到 NSIS | Windows 上会自动下载；其他系统需 `brew install makensis` / `apt install nsis`，或加 `-skip-installer` |
| Linux 启动报缺少 webview | 安装 GTK 4.14+ 与 WebKitGTK 6.0；`go tool mygo doctor` 会给出缺失项 |
| 应用内更新提示不支持 | 确认是安装版而非开发构建；deb / rpm 安装请用系统包管理器升级 |
| 更新签名校验失败 | 核对 CI 的 `MYGO_UPDATER_PRIVATE_KEY` 与 `updates.publicKey` 是否配对；密钥丢失见 §5 |
| 9961 被占用 | 如果是另一个工作区的 Vite，从其所属工作区执行 `frontend stop` 后再重试。脚本不会自动换端口。 |
| 日志在哪 | 应用日志 `data/logs/app.log`；脚本控制台日志 `.dev/logs/<子命令>.log` |
