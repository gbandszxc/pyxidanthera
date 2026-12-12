# ADR 0060：凭据存储改用 MyGo Secrets 并迁移旧 keyring 布局

- 状态：已接受
- 日期：2026-12-09
- 补充：[ADR 0006](0006-browser-login-keychain.md)（系统凭据存储）、
  [ADR 0009](0009-webview-login-fallback.md)（webview 登录回退）、
  [ADR 0010](0010-multi-account-login.md)（多账号）、
  [ADR 0011](0011-fresh-login-window.md)（登录窗必然未登录）、
  [ADR 0048](0048-webdav-sync-history-and-auth.md) / [ADR 0049](0049-sync-passphrase-optional-and-connection-gate.md)（同步凭据）
- 关联 ADR：[ADR 0017](0017-novel-page-translation.md)（翻译 Key 落点）、
  [ADR 0057](0057-mygo-host-and-build.md)（宿主迁移）
- 规格：[SPEC](../SPEC.md) §4.1 / §5.3 / §10

## 背景

旧实现使用 Rust `keyring` 3.6.3 的系统凭据后端：

- Windows：Credential Manager，target 为 `"{account}.{service}"`；
- macOS：登录钥匙串，`kSecAttrService = service`、`kSecAttrAccount = account`；
- Linux：Secret Service，属性 `service` / `username`，无服务时读写报错。

MyGo Secrets 的物理布局不同：

- Windows：target 为 `"{service}/{account}"`；
- macOS / Linux：同样是 service/account 属性，但由 MyGo 的宿主实现管理；
- 单条上限 2560 字节，超出必须分片；
- 测试进程中不能默认访问真实系统凭据库，否则测试会把用户凭据搬进内存 fake 并删除原件。

迁移后必须保证：

1. 已登录用户升级后仍是登录态，不需要重新输入密码；
2. 已配置的翻译 API Key、WebDAV 密码、同步口令仍可用；
3. 多账号条目与索引不丢失；
4. 旧条目在迁移成功后清理，避免新条目被删除后旧值「复活」；
5. 凭据正文绝不进入日志、错误文案、返回体或 settings.json。

## 决策

### 1. 新布局

统一使用 `mygo.Secrets.Service(...)`，entry 名为 service/account：

| service | account | 内容 |
|---|---|---|
| `pixiv-tool.cookies` | `default` | 当前激活账号的 cookies map 紧凑 JSON |
| `pixiv-tool.cookies` | `u-<user_id>` | 每个已登记账号的 cookies map |
| `pixiv-tool` | `novel-translation-api-key` | 翻译 API Key |
| `pixiv-tool.sync` | `webdav-password` | WebDAV 密码 |
| `pixiv-tool.sync` | `sync-passphrase` | 同步口令 |

- 多账号语义不变：`default` 恒为当前激活账号镜像；每账号条目独立；
  `config/accounts.json` 只存用户元信息，任何 Cookie 不落 config。
- 所有值按 UTF-8 字节存储。超过 2400 字节自动分片：头条目
  `{"v":2,"parts":N}`，分片为 `<account>.p1..pN`；读取时先读头、按分片拼回。
  三平台统一分片，因为 Secrets 单条上限为 2560 字节；旧 Windows 的 1200 UTF-16
  单元分片仍可被解析（按旧 target 读取后合并）。
- 头像文件仍在 `<data>/cache/`，前端经 `pixiv-avatar` 协议读取；头像不是凭据，
  不写入 Secrets。

### 2. 旧布局首次读取迁移

- 所有公开构造函数（含注入式 `NewCookieStoreWith` / `NewSyncKeysWith` /
  `NewTranslationKeyWith`）默认启用旧布局迁移。
- 读取顺序：先读新布局；新条目不存在时，按旧布局读取（Windows
  `{account}.{service}`，macOS / Linux service/account），支持旧分片头；成功后写新条目、
  删除旧条目（含全部分片）。
- 写入 / 删除新条目后，尽力清理旧布局同名条目，防止后续「新条目不存在」时把旧值
  再次迁移回来。
- 迁移失败只记一条不含原文的 warn，并按「未登录 / 未配置」处理，不阻塞启动；
  凭据库不可用时用户仍可重新登录或重新填写。
- 测试进程默认**关闭**真实凭据库旧布局访问：`go test` 二进制会注册 `-test.*` 标志，
  或可执行文件名以 `.test` 结尾；迁移测试显式打开只访问随机测试 service。
  生产二进制恒为开启。

### 3. 登录窗口与临时 Session

- 内嵌 webview 登录窗每次使用 `mygo.NewEphemeralSession()`；窗口销毁即清除，
  不再创建 `config/login-webview-profile`。
- reCAPTCHA 铸造窗同样每次使用临时 Session，不再创建
  `config/recaptcha-webview-profile`；因此也不再依赖持久目录积累 reCAPTCHA 信誉，
  这是与旧实现的已知差异（失败仍回退为「浏览器手动关注」）。
- CDP 路径仍使用隔离的 `config/login-browser-profile`：它是 Chromium 的
  `--user-data-dir`，由浏览器引擎自管，用于保留 device_token / cf_clearance 等设备态；
  登录前定向清 PHPSESSID，保留设备态（ADR 0011 语义）。
- 两个认证窗口都设为 `Untrusted`，第三方页面不能调用绑定方法；导航只允许
  pixiv 域 https。

### 4. 凭据访问边界

- 凭据只经登录流程、`Settings.Save` 的凭据参数或同步恢复写入。
- 凭据原文不进入日志、错误文案、返回体、panic 文本或 `settings.json`；
  `Settings.Get` 只返回 `translation_key_saved`、`webdav_password_saved`、
  `sync_passphrase_saved` 等布尔与安全错误文案。
- 同步包内的 Cookie / 密码 / 口令按既有 AES-256-GCM 载荷加密；回执只回是否携带，
  不回显原文。

## 理由

- **升级零感知**：首次读取即迁移，用户不需要重新登录或重填 Key。
- **跨平台单实现**：业务只面向 `SecretStore` 接口，不直接依赖平台 SDK；测试可注入
  内存实现。
- **防复活**：写新删旧，避免清理新条目后旧值被再次迁移。
- **测试安全**：默认禁止测试进程访问真实旧条目，避免误删用户凭据。
- **WebView 隔离**：临时 Session 让每次登录 / 铸造都是干净环境，等价旧「整目录重置」，
  且不留下可被审计的浏览器 profile 目录。

## 后果

### 正面

- macOS 旧钥匙串条目天然可读（service/account 相同），迁移成本最低。
- Windows 用户升级后登录态、翻译 Key、WebDAV 凭据自动迁移。
- 多账号条目、分片与索引语义不变；同步恢复仍走同一套写入路径。
- `config/` 下不再产生 webview 登录 / reCAPTCHA profile 目录，清理面更小。

### 负面 / 风险

- Windows 旧 target 与新 target 不同；迁移只在「新条目不存在」时触发，若新旧条目
  同时存在，以新条目为准，旧条目在写入 / 删除时清理。
- Linux Secret Service 的实现与旧后端行为差异仍需实机验证（无服务时读写报错）。
- reCAPTCHA 不再持久积累浏览器信誉，部分账号的铸造通过率可能低于旧实现；
  失败路径仍回退为浏览器手动关注。
- 所有平台统一 2400 字节分片；旧 Windows 分片可读，但新分片数量可能更多，
  macOS 钥匙串首次读取的授权弹窗可能按条目数增加（沿用旧版已知现象）。
  [ADR 0063](0063-macos-signing-and-keychain.md) 记录按需读取和保持发布签名身份的优化。
- 私钥 / 口令丢失仍不可恢复；同步口令未设置时的默认口令只是混淆级保护（ADR 0049）。

## 替代方案

- **继续使用旧 keyring 库**：需要保留第二语言运行时或额外绑定，违背单进程单工具链
  目标；不采纳。
- **自写三平台系统凭据后端**：重复实现 Credential Manager / Keychain / Secret Service，
  维护与测试成本高；不采纳。
- **明文 / DPAPI 文件**：安全性倒退，且与 macOS / Linux 不一致；不采纳。
- **迁移时只读旧条目不删除**：用户删除新条目后旧值会复活，造成「已退出仍登录」的
  安全与状态问题；不采纳。
- **保留持久 webview profile 目录**：需要额外清理与安全边界，且旧目录会被登录流程
  整目录重置；MyGo 的临时 Session 已能等价满足「必然未登录」；不采纳。

## 验收与证据

2026-12-12 起分片直接切取合法 UTF-8 字符串，每次从 2400 字节上限向前寻找码点边界。与按码点逐个追加的分片结果相同。内存替身测试覆盖边界前后一字节、非 BMP 字符、旧条目迁移、缓存副本、缩短重写和删除。真实系统凭据授权仍属平台验收。

- 真实 Windows 迁移测试 PASS：旧布局 Cookie / 翻译 Key / WebDAV 密码 / 同步口令
  可读、写新删旧；三平台交叉构建通过。
- 测试进程无真实凭据库残留；迁移测试只访问随机测试 service。
- 多账号切换 / 登出 / 回退与同步恢复用例通过；凭据原文不出现在日志与错误文案。
- macOS / Linux 的真实钥匙串 / Secret Service 迁移仍需实机复核（SPEC §13）。
