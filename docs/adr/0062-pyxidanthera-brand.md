# ADR 0062：应用更名为 Pyxidanthera

- 状态：已接受
- 日期：2026-12-10
- 部分取代：[ADR 0057](0057-mygo-host-and-build.md) 的数据目录、[ADR 0059](0059-mygo-updater.md)
  的旧安装包兼容，以及 [ADR 0060](0060-mygo-secrets-and-legacy-migration.md) 的跨品牌凭据迁移。
  补充 [ADR 0048](0048-webdav-sync-history-and-auth.md) 的 WebDAV 文件命名。

## 决策

- 应用内、Windows 安装程序和 Release 使用全名 **Pyxidanthera**，侧栏使用简称 **Pyxi**。
- MyGo 构建名使用小写 `pyxidanthera`，用于 Windows 可执行文件、默认安装目录和 macOS 应用包。
  Windows 默认安装到 `%LOCALAPPDATA%\Programs\pyxidanthera`。macOS 手动升级时将
  `pyxidanthera.app` 拖入「应用程序」，启动新版后可移除旧的 `Pixiv Tool.app`。
- 发行 slug 为 `pyxidanthera`，系统应用标识为 `com.pyxidanthera.desktop`。更新源指向当前
  GitHub 仓库 `gbandszxc/pyxidanthera`。旧版用户手动安装新版，发行流程只发布新品牌安装包。
- 数据、配置与默认下载目录均使用 `pyxidanthera`。系统凭据使用新命名空间，WebDAV 上传和下载
  使用 `pyxidanthera-sync.bin`。已存放在旧服务名下的凭据继续由旧版使用。
- 首次启动检测旧目录，确认后复制 `app.db`、`settings.json` 和 `translations/`。SQLite 通过
  备份接口获取快照。数据库、设置和译文先放入新版暂存目录，备齐后写入就绪标记，再逐项发布，
  应用中断可从上次发布位置恢复。既有新版数据不会被覆盖。
- 导入仅处理本地设置、元数据与译文。账号登录、凭据和引擎缓存各自留在原位置。旧下载文件也留在
  原位置，导入后的历史继续引用这些文件。跳过导入会直接初始化新目录。
- 侧栏和安装包使用同一张角色图标，发夹采用 Pyxidanthera 的五瓣花形。
