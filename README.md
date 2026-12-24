<div align="center">

<img src="resources/icon.png" width="128" alt="Pyxidanthera 图标" />

# Pyxidanthera (Pyxi)

[![Version](https://img.shields.io/github/v/release/gbandszxc/pyxidanthera?label=version)](../../releases)
[![License: MITNC-1.0](https://img.shields.io/badge/license-MITNC--1.0-red)](LICENSE)
![Platform](https://img.shields.io/badge/platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey)
![MyGo](https://img.shields.io/badge/MyGo-1.0-EE7C3C)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![Vue](https://img.shields.io/badge/Vue-3-42B883?logo=vuedotjs&logoColor=white)

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/pyxidanthera)

**简体中文** | [English](README.en.md) | [日本語](README.ja.md)

</div>

---

Pyxidanthera 是一款跨平台 PC 端第三方 Pixiv 客户端。支持插画、漫画、小说的浏览与批量下载，同时精心设计了小说与漫画模式的阅读器，并加入大模型小说翻译等高级功能。

![Pyxidanthera 发现页，展示推荐的插画、漫画和小说](docs/screenshots/discover.jpg)

## 项目来源

故事的开始是我设计了一套小说翻译的工作流 skill，为了验证效果于是写了个批量扒 pixiv 小说的脚本。由于嫌终端操作麻烦索性又让 AI 封装了个 GUI，但还是觉得查看和下载太脱节了。

于是，早期版本还有过直接 webview 嵌入整个 pixiv 的网页版的时候。但是视觉割裂 + 资源占用过高，始终难以让自己满意。国庆节放假便一步到位把常用页面都做了封装。并重新设计了漫画和小说的阅读器。

最后，想着都做到这个地步了，索性后台直接把 Agent 也做了，彻底实现了翻译阅读的一站式体验，闭环了最初的使用场景……

## ✨ 功能特性

### 🌐 浏览模式

以自有界面代理 pixiv 的只读浏览，覆盖日常刷站的主要场景：

- **首页推荐流**：混合推荐与探索画廊，触底无限滚动，支持插画 / 漫画 / 小说分类筛选
- **频道页**：插画 / 漫画 / 小说的新作、推荐、排行榜与热门标签，顶部 R-18 快捷筛选
- **关注动态**：关注作者的新作品（插画 / 小说 × 全年龄 / R-18）
- **搜索**：关键词搜索与多维排序；纯数字 ID 与 pixiv 链接直达对应作品、作者、系列；Google 风格搜索历史下拉
- **排行榜 / 收藏 / 浏览历史**：多周期排行榜；公开与私密收藏（含标签筛选）；本地浏览访问历史（可一键清空，支持 WebDAV 同步）
- **作品查看器**：多页渐进加载、全屏翻页 + 胶卷缩略图、相关推荐与评论面板、R-18 遮罩
- **小说阅读器**：章节 / 分页 / 注音（ruby）标记渲染、系列导航、相关推荐与评论
- **社交动作**：收藏与取消收藏、公开关注与取关、发表评论与回复（文本、官方表情与贴图）
- **以图识图**：SauceNAO 反搜——拖拽或粘贴图片 / URL，一键定位 pixiv 来源作品，支持搜索历史

### 📥 内容下载

| 来源 | 产物 |
|---|---|
| 单篇小说 / 用户全部小说 | TXT / Markdown / EPUB（EPUB 内嵌正文插图与封面） |
| 系列小说 | 整包下载：自动拼接为 TXT / Markdown / EPUB，Markdown 与 EPUB 含目录 |
| 单幅 / 多页插画、用户全部插画与漫画 | 原图直链下载（`img-original`） |
| ugoira 动图 | 原始尺寸循环 GIF |

### 📖 整篇小说翻译

- **自带模型服务**：配置你自己的 API 即可使用，支持 OpenAI Chat Completions / Responses 与 Anthropic Messages 三种协议，Key 存系统凭据库
- **共享术语设定集**：翻译前先维护全篇共享的专名、别名与文风设定，多章译名保持一致
- **Agent 内核驱动**：多角色协作（协调 / 翻译 / 审查），审查分级（轻微问题不阻塞、严重问题按块返工），保证交付质量
- **体验完整**：原文 / 译文 / 双语对照随时切换，实时流式预览与思考过程、token 用量可视化，多本小说并行后台翻译，等待确认跨重启可恢复，并可导出译文文件

### 🔐 账号、数据与更新

- **多账号**：登录优先使用独立 Chrome / Edge 窗口提取 Cookie，未安装时回退内置登录窗；随时切换与退出
- **凭据安全**：Cookie 与 API Key 只进系统凭据存储（Windows Credential Manager / macOS Keychain / Linux Secret Service），绝不落库、绝不出现在界面与日志中
- **WebDAV 同步**：浏览历史、登录态与 SauceNAO Key 加密同步到你的网盘，手动触发、端到端加密
- **应用内更新**：检查更新后下载签名增量包，校验通过后重启生效，无需手动重装（deb / rpm 安装由系统包管理器升级）

## 📦 安装

前往 [Releases](../../releases) 下载对应平台的安装包：

| 平台 | 安装包 |
|---|---|
| Windows x64 / arm64 | `.exe`（当前用户安装，无需管理员权限） |
| macOS universal / Apple Silicon | `.dmg` |
| Linux x64 / arm64 | `.deb` / `.rpm` |

> 系统要求：Windows 10 / 11（需要 WebView2 Runtime，Windows 11 已内置）；macOS 12 或更高版本；Linux 需要 GTK 4.14+ 与 WebKitGTK 6.0（Ubuntu / Debian：`sudo apt install libwebkitgtk-6.0-4`）。Linux 的登录流程尚未实机验证。

> **从旧版升级**：请先退出旧版，再从 Release 安装 Pyxidanthera。首次启动检测到旧数据时，可选择一键复制设置、历史记录和译文。确认导入后再卸载旧版。新版使用独立的系统凭据项，需重新登录并填写 API Key 和同步凭据。

## 🔨 从源码构建

**前置条件**：Go 1.27+ 与 [Bun](https://bun.sh)。MyGo 不使用 cgo，无需 C / C++ 工具链；MyGo CLI 由 `go.mod` 的 `tool` 指令固定版本（`go tool mygo`），不需要全局安装。

```bash
# Windows（PowerShell）
.\dev.ps1 install      # 安装前端依赖
.\dev.ps1 dev start    # 启动开发服务：Vite + mygo dev + 应用窗口

# macOS / Linux（Bash）
bash ./dev.sh install
bash ./dev.sh dev start
```

其余常用操作：

```bash
.\dev.ps1 check        # 前端类型检查/构建 + mygo doctor/vet
.\dev.ps1 test         # Go 单元与集成测试（全离线）
.\dev.ps1 build        # 打包 release 安装包
.\dev.ps1 logs dev -f  # 跟踪开发日志
```

脚本子命令：`install` / `dev` / `frontend` / `build` / `check` / `test` / `test-live` / `test-ui` / `logs`。也可以直接调用由 `go.mod` 固定版本的 CLI：`go tool mygo dev`、`go tool mygo build`、`go tool mygo generate`、`go tool mygo doctor`、`go tool mygo vet`。完整脚本用法以 `.\dev.ps1 -h` / `bash ./dev.sh -h` 输出为准；打包、更新签名与发版流程见 [docs/PACKAGING.md](docs/PACKAGING.md)。

## 🏗️ 技术架构

MyGo 1.0 单进程应用：Go 1.27 后端与 Vue 3 / TypeScript / @material/web 前端经绑定服务直连，前端依赖与构建由 Bun 管理，**无本地 HTTP 服务、无固定端口、无额外后端进程**。pixiv 抓取链路使用 `tls-client` 复刻浏览器的 TLS / HTTP2 指纹；数据存在 SQLite；小说翻译运行在自写的三协议 wire 与 Agent 内核上；应用内更新由 `mygo.Updater` 提供签名与增量支持。

详细的架构设计、数据模型与绑定契约不在 README 重复展开，请直接阅读真相源 [docs/SPEC.md](docs/SPEC.md)。

## 🗂️ 数据与凭据

| 平台 | 数据 / 配置 |
|---|---|
| Windows 安装版 | `%LOCALAPPDATA%\pyxidanthera\{data,config}` |
| Windows 便携版（zip） | `<exe>/pyxidanthera/{data,config}` |
| macOS | `~/Library/Application Support/pyxidanthera/{data,config}` |
| Linux | `$XDG_DATA_HOME/pyxidanthera/data`、`$XDG_CONFIG_HOME/pyxidanthera/config` |
| 开发模式 | 仓库根 `data/`、`config/` |

登录态、翻译 API Key、WebDAV 密码与同步口令保存在系统凭据库中。卸载 Pyxidanthera 或应用内更新时，用户数据目录会保留。

## 📚 文档

| 文档 | 内容 |
|---|---|
| [docs/SPEC.md](docs/SPEC.md) | 项目规格唯一真相源：范围 / 架构 / 数据模型 / IPC 契约 / 风险登记 |
| [GLOSSARY.md](GLOSSARY.md) | 领域术语表 |
| [DESIGN.md](DESIGN.md) | 前端视觉与交互规范（Material 3 token 体系） |
| [docs/PIXIV-API.md](docs/PIXIV-API.md) | pixiv 接口契约事实源 |
| [docs/PACKAGING.md](docs/PACKAGING.md) | 打包 / 分发 / 构建环境 / 更新签名 / 发版流程 |
| [docs/THIRD-PARTY.md](docs/THIRD-PARTY.md) | 第三方依赖与许可署名 |
| [docs/adr/](docs/adr/) | 架构决策记录（ADR 0001 – 0060） |
| [docs/research/](docs/research/) | 外部接口调研证据档案 |
| [AGENTS.md](AGENTS.md) | AI 协作入口（agent 改动前必读） |

## ⚠️ 免责声明

- 本工具仅供个人在本地整理**自己有权访问**的内容，请遵守 pixiv 用户协议与你所在地的法律法规；不得用于批量抓取、二次分发或商业用途
- 项目与 pixiv（pixiv Inc.）官方无任何关联
- 本地优先、隐私默认：不集成错误上报与遥测，登录凭据仅保存在本机系统凭据存储中

## 📄 许可证

本项目源代码采用 [MIT + NO CLAUDE License (MITNC-1.0)](LICENSE) 许可发布；第三方依赖与许可署名见 [docs/THIRD-PARTY.md](docs/THIRD-PARTY.md)。
