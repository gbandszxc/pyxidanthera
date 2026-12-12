# ADR 0059：应用内更新改用 mygo.Updater

- 状态：已接受
- 日期：2026-12-09
- 取代：[ADR 0040](0040-update-install-and-exit.md)（下载 / 安装分离、系统交接后退出）；
  补充 [ADR 0016](0016-in-app-update-installation.md) 的更新交互
- 关联 ADR：[ADR 0044](0044-structured-command-error-payload.md)（错误载荷）、
  [ADR 0057](0057-mygo-host-and-build.md)（构建与产物）
- 规格：[SPEC](../SPEC.md) §7.4 / §8；[PACKAGING](../PACKAGING.md)

## 背景

旧更新流程由应用自写：解析 GitHub Release、匹配平台与包类型、下载文件、校验大小 /
SHA256、记录包路径，然后把安装包交给系统打开。它工作稳定，但有几个长期问题：

- 没有密码学签名：SHA256 来自同一发布通道，能证明「下载完整」，不能证明「发布者
  就是应用作者」。
- 只能整包下载；网络受限时更新体积大、失败重试成本高。
- 安装依赖系统打开 MSI / DMG / deb 包，应用无法判断安装是否真正完成，只能约定
  「系统接受打开请求后退出」。
- 更新器与产品包类型强耦合；产物从 MSI 改为 NSIS 后，旧资产匹配逻辑需要整体重写。

MyGo 1.0 内置更新器提供 Ed25519 签名清单、增量更新、下载校验与磁盘替换；
安装完成后由应用重启生效。它正好覆盖旧流程的下载、验签与「交接」部分。

## 决策

### 1. 契约保持不变

`Update` 服务仍为 5 个方法：

| 方法 | 语义 |
|---|---|
| `Update.Check` | 检查是否有新稳定版；返回 `has_update` / `current_version` / `latest_version` / `release_url` / `platform` / `package_type` |
| `Update.Download` | 下载并安装到磁盘（MyGo 的 `Install` 同时完成下载、验签与写盘）；进度经通道推送 |
| `Update.Install` | 重启应用让已下载版本生效（`mygo.App.Relaunch`） |
| `Update.Cancel` | 取消进行中的下载 |
| `Update.OpenDirectory` | 打开发布页（不再定位本地安装包） |

`package_type` 在 MyGo 下没有对应概念，保持 `null`；前端只用它做开发预览。

### 2. 下载与进度

- `Update.Check` 调 `mygo.Updater.Check`；无更新时 `latest_version = current_version`，
  `release_url` 指向发布列表；有更新时指向该 tag 的发布页。
- `Update.Download` 调用 `(*mygo.Update).Install`：优先增量更新，失败自动回退完整归档；
  校验 Ed25519 签名；把新版本文件写到磁盘。运行中的应用不受影响。
- 进度回调按旧参数推送：`phase = "downloading"`、
  `{file_name, downloaded, total, bytes_per_second}`；200ms 节流 + 2s 滑动窗口算速率；
  增量回退整包时从 0 重新上报，窗口同时清空避免负速率。
- 同一时刻只允许一个下载；同一版本下载成功后重复调用直接返回成功。

### 3. 安装与重启

- `Update.Install` 只做 `mygo.App.Relaunch`：磁盘文件已替换，重启后生效。
- 安装前若存在未完成翻译 Job 或进行中的下载，前端在同一弹窗确认一次退出影响；
  确认后不再触发普通退出确认。
- 不宣称安装已完成，也不自动重启；重启由用户确认的 `Install` 触发。

### 4. 签名密钥与发布

- 仓库 secret `MYGO_UPDATER_PRIVATE_KEY` 存在时，`mygo build` 额外生成签名归档、
  增量更新与 `update-<os>-<arch>.json` 清单，并随 Release 上传。
- Windows 本地构建也可使用该环境变量。变量为空时，MyGo 从
  `%APPDATA%\mygo\update-keys\mygo-update.key` 读取私钥。
- 未配置私钥时发布仍然可用：构建配置不注入更新源，不生成更新清单；已安装应用收到
  「无法识别当前安装包类型」的等价提示，不会执行未签名更新。
- 公钥写在 `mygo.config.ts` 的 `updates.publicKey`；私钥丢失后已有客户端无法验证
  新密钥，泄漏后持钥方可发布客户端接受的更新。私钥文件保存在仓库外并离线备份。
- GitHub 源为 `gbandszxc/pyxidanthera`，tag 前缀 `v`；`docs/releases/<版本>.md` 作为
  更新说明（缺失且配置了私钥时发版失败，避免静默发布无说明更新）。

### 5. 产物与旧版迁移

- 新产物：Windows NSIS setup exe、macOS DMG、Linux deb/rpm；不再产出 MSI / AppImage。
- 旧 Windows MSI 用户：旧版应用内更新找不到匹配资产，需手动卸载旧版并安装 NSIS 包；
  数据目录与登录态不受影响。Release 正文必须写明。
- 旧 macOS / Linux 资产名在同一 Release 附副本，保证旧链接继续可用。
- Linux 通过 deb/rpm 包管理器安装的应用，`Updater.Enabled()` 为 false（安装目录不可写），
  应用内更新不可用；继续用系统包管理器升级，界面明确提示。

## 理由

- **密码学信任**：Ed25519 签名清单把「发布者身份」与「下载完整性」分开；下载通道
  被篡改也无法通过验签。
- **增量更新**：减少更新体积与失败重试成本；完整归档仍作为回退。
- **职责收敛**：下载、验签、写盘由宿主更新器负责；应用只保留检查、进度、取消、
  重启与 UI 状态机。
- **产物匹配消失**：不再由应用猜测 MSI / DMG / AppImage 的文件名与包类型；
  安装格式由构建器负责。

## 后果

### 正面

- 更新链路具备签名校验与增量能力；应用内更新与安装包格式解耦。
- `Update` 服务方法集不变，前端更新对话框与状态机基本不改。
- 未配置私钥的本地构建 / 发布仍可正常出安装包，只是没有应用内更新。
- 配置 Developer ID 的 macOS 发版中，DMG 与应用内更新包分发同一份已签名、公证的
  应用包。更新归档继续使用独立的 Ed25519 验签，见 [ADR 0063](0063-macos-signing-and-keychain.md)。
- 2.0.0 的清单及归档使用小写 GitHub 仓库地址，见 [ADR 0064](0064-lowercase-release-names.md)。
- macOS 通用与 ARM64 更新资产由同一构建任务生成，发布前仍逐目标检查完整归档与清单。

### 负面 / 风险

- **私钥成为最高价值资产**：丢失即失去更新能力，泄漏即可发布恶意更新；需要离线
  备份、访问控制与轮换预案。
- 旧 Windows MSI 用户需要一次手动迁移；旧版不会自动更新到新版。
- Linux 包管理器安装的用户无法应用内更新；这是平台安装位置的固有限制。
- 应用不再保留已下载安装包的本地路径；「打开下载目录」改为打开发布页。
- 签名与增量依赖 MyGo 更新器的实现与 GitHub 源；迁移到其它源需要另开 ADR。

## 替代方案

- **保留旧自写更新流程**：没有签名、只能整包、与包类型强耦合；不采纳。
- **只增加 SHA256 / 签名校验，仍交给系统安装器**：仍无法判断安装完成，也无法获得
  增量更新；不采纳。
- **完全静默自动更新**：与「用户明确安装」的产品姿态冲突，且失败恢复复杂；不采纳。
- **Linux 统一改用 AppImage 以支持应用内更新**：MyGo 不再产出 AppImage，且 AppImage
  与现有 deb/rpm 分发不一致；不采纳，改为明确提示包管理器升级。

## 验收与证据

- `internal/update` 单元测试覆盖：版本校验、稳定版语义、检查 / 下载 / 取消 / 安装状态机、
  进度节流与速率窗口、错误映射、无更新与无待下载包、同版本重复下载。
- `go tool mygo build` 在本机产出 NSIS / deb / rpm；未配置私钥时不写更新清单。
- 发版 CI 校验：私钥存在时必须生成 `update-*.json`，否则失败；私钥缺失时只发安装包
  并打印 notice。
- MyGo v1.0.0-beta.7 读取更新说明时在下一个二级标题处结束。自 2.0.1 起，CI 只写入本次
  版本章节，正文二级至五级标题各下移一级，GitHub 正文保持原样。`scripts/release.test.ts`
  覆盖多章节及 LF、CRLF 两种换行。
- 真实签名更新的端到端发布仍需一次带密钥的发版验证（SPEC §13）。
