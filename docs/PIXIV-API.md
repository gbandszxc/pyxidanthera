# pixiv 接口契约（PIXIV-API）

> **状态**：v2 · 2026-12-09 · 适配 MyGo / Go 实现
> 本文是本项目**所有 pixiv 接口调用的事实源**：端点、参数、登录要求、响应消费字段、分页语义、
> 实现位置与测试映射。抓包证据与字段细节档案在 `docs/research/pixiv-browse-api.md`（下称 research）；
> 两者冲突时**以本文为准**，并把勘误回填 research。
> 相关：`docs/SPEC.md` §4 / §7、ADR 0012（浏览模式）、`AGENTS.md` 硬约束。
> 行号口径：Go 代码会随重构移动，维护矩阵以**符号名**为准，行号只在必要时标注。

## 1. 定位与维护规则

### 1.1 铁律

改任何 pixiv 端点调用 / 参数 / 解析，必须同批完成：

1. 更新本文对应端点小节 + §8 维护矩阵；
2. 更新对应用例：`internal/pixiv/*_test.go`、`internal/browse/*_test.go`、
   `internal/imgproxy/*_test.go`、`internal/ugoira/*_test.go`、`internal/api/browse_test.go`；
3. 端点或分页语义变化 → 回填 `docs/research/pixiv-browse-api.md`；
   方法名 / 参数契约变化 → 同步 `docs/SPEC.md` §7（服务方法表 + 计数）。

涉及文件：

| 层 | 路径 |
|---|---|
| 底层 HTTP / 会话 / 抓取解析 | `internal/pixiv/{client,api,csrf,pximg}.go` |
| 浏览端点请求与解析 | `internal/browse/**` |
| 绑定服务（参数校验 + 登录守卫 + 命令编排） | `internal/api/browse.go`、`internal/api/browsehistory.go` |
| 图片代理与本地图片协议 | `internal/imgproxy/**` |
| ugoira 帧管线与 GIF | `internal/ugoira/**` |
| 指纹传输 / 系统代理 | `internal/fingerprint/**` |

只改代码不改文档（或反之）视为未完成。

### 1.2 如何验证

| 场景 | 命令 | 说明 |
|---|---|---|
| 离线（默认） | `./dev.ps1 test` / `bash ./dev.sh test` | `go test -count=1 ./...`，全离线、不发网络 |
| 实机指纹反射 | `PIXIV_LIVE_FP=1 go test ./internal/fingerprint -run TestLivePeetFingerprint` | 只访问 `tls.peet.ws`，输出 TLS / HTTP2 指纹原文 |
| pixiv 匿名对照 | `PIXIV_LIVE_PIXIV=1 go test ./internal/pixiv -run TestLivePixivAnonymous` | 标准库 vs 指纹客户端各请求匿名端点，观察是否被区别对待；总请求数 4、间隔 1.2s |
| 带登录态实测 | 暂无自动化入口 | 需真实登录态，属于集中验收项；不得在测试中打印 Cookie |

- 两个 `PIXIV_LIVE_*` 开关默认关闭；`./dev.sh test-live` 会同时置 1 并串行执行
  `-run '^TestLive' ./...`（`-p 1 -parallel 1 -timeout 30m`），避免误伤限速。
- 离线用例是当前端点契约的权威回归；实机用例只覆盖匿名可达性与指纹对照，不覆盖写端点。
- Cookie / token 值**不得**写进本文、日志或提交物。

## 2. 通用约定

### 2.1 域名

| 域 | 用途 | 代码 |
|---|---|---|
| `www.pixiv.net` | 全部 ajax 与页面接口（同源） | `pixiv.BaseURL`（`internal/pixiv/client.go`） |
| `i.pximg.net` | 图片原图 / 缩略 / ugoira zip（防盗链） | §5 |
| `s.pximg.net` | 表情贴图、默认占位图（同样走 pixiv-img 代理） | 评论贴图 |
| `embed.pixiv.net` | collection 卡片嵌图（V1 不消费） | — |

### 2.2 响应信封与 `error` 真值语义

- ajax 统一 `{error, message, body}`；`error` 真值判定沿用 Python truthiness：
  `null` / `false` / `0` / `""` / `[]` / `{}` 均为假（`internal/pixiv/errors.go` 的 `jsonTruthy`）。
- `error` 为真值 → `PixivError::Client("API error: {message}")`；否则取 `body`，
  缺 `body` 键返回整个对象（`extractAjaxBody` / `GetJSON`）。
- **例外**：`/ajax/user/self` 是扁平结构（顶层 `userData`/`token`，无信封），body 兜底恰好
  原样返回（`internal/pixiv/csrf.go`）。
- 业务失败时 HTTP 可能仍是 200，必须判 `error`（research §0）。

### 2.3 登录守卫

- 应用侧：浏览方法统一经 `internal/api/browse.go` 的 `checkLogin`——`cookies.Load()` 失败原样
  透传；`PHPSESSID` 缺失 / 空 → `browse.NotLoggedIn`
  （`"未登录或登录态已失效，请先登录"`，`internal/browse/browse.go`）；前端按「登录」关键字
  弹登录窗，文案逐字保留。
- pixiv 侧匿名可用性见各端点小节；「需登录」只描述 pixiv 行为，应用侧浏览方法一律要 PHPSESSID。

### 2.4 请求头

| 头 | 值 / 规则 | 代码 |
|---|---|---|
| `user-agent` | Chrome147 Windows UA（与指纹 profile 配套） | `fingerprint.Chrome147UserAgent` |
| `referer` | `https://www.pixiv.net/`（ajax 与图片下载都带） | `pixiv.Referer` |
| `accept-language` | `zh-CN,zh;q=0.9,en;q=0.8` | `pixiv.AcceptLanguage` |
| `x-csrf-token` | Cookie 里的 `x-csrf-token` 拆出放 ajax 默认头；写操作另取主站 token 覆盖；下载禁用默认头 | `internal/pixiv/client.go` |
| `Cookie` | 其余 cookie 拼 `k=v; k2=v2`（排序稳定），**只在 ajax 请求**携带；图片下载不带 | `buildRequest` / `newDownloadRequest` |

- 项目**不发** `x-user-id` 头；实测 GET 不带也正确。
- 安全纪律：只记录头名与规则，任何 cookie / token 值不入库、不进日志、不进文档。

### 2.5 限速 / 重试 / 超时（`internal/pixiv/client.go` 真实常量）

| 参数 | 值 | 常量 |
|---|---|---|
| 并发 | 2（ajax 信号量） | `Concurrency` |
| 请求间隔 | 400ms，持有信号量期间 sleep，成功与失败路径都执行 | `RequestInterval` |
| 单请求超时 | 15s | `RequestTimeout` |
| 最大尝试次数 | 3（首次 + 退避重试 2 次；退避表 `[1,2,4]` 秒，第 3 位不可达） | `MaxRetries` / `RetryBackoff` |
| 429 | 当次不重试；全客户端暂停闸门置 60s 后自动恢复 | `PauseOn429` |
| 立即终止（不重试） | 401/403 Auth、404 NotFound、429 RateLimit | `runGated` |

`runGated` 管线：取信号量许可 → 等 429 暂停闸门 → 最多 `MaxRetries` 次尝试 → 无论成败在
信号量持有期间 sleep 400ms。图片 CDN 走独立通道（`DownloadBytesUngated`，不经该闸门），
代理层有自己的闸门与重试（§5.3）。

### 2.6 错误分类映射（`internal/pixiv/errors.go` 的 `classifyStatus`）

| HTTP 状态 | `PixivError` | 中文文案 |
|---|---|---|
| 200 | —（成功） | — |
| 401 / 403 | `Auth` | 认证失败：登录态无效或已过期 |
| 404 | `NotFound` | 资源不存在 |
| 429 | `RateLimit` | 请求过于频繁（429），已触发全队列暂停 |
| 500–599 | `Server` | Pixiv 服务端错误 |
| 其余（含其他 2xx） | `Client(msg)` | `客户端错误: HTTP {code}` / `API error: {message}` |
| 网络 / 超时 | `Network(msg)` | 仅输出请求超时或请求/响应读取失败及去查询串、锚点的地址 |

`IsBadRequest` 用于把「关注 / 评论关闭」等 400 语义从普通 Client 错误中分出。

## 3. 端点总览

登录列：匿名可读 / 需登录 / 未验证匿名（实测为登录态）/ 写操作需登录。
「对应方法」为 MyGo 绑定服务方法（`Browse.*` / `Auth.*`）；无方法者为抓取 / 下载管线消费。

| 端点 | 方法 | 用途 | 登录 | 对应方法 | 代码位置 |
|---|---|---|---|---|---|
| `/ajax/street/v2/main` | POST | 首页混合推荐流（需 csrf） | 需登录 | `Browse.HomeFeed` | `internal/browse/feed.go` `HomeFeed` |
| `/ajax/top/illust / manga / novel` | GET | 频道仪表盘快照 | 未验证匿名 | `Browse.Channel` | `internal/browse/channel.go` |
| `/ajax/watch_list/manga / novel` | GET | 追更系列列表 | 需登录 | `Browse.Watchlist` | `internal/browse/watchlist.go` |
| `/ajax/discovery/artworks` | GET | 发现推荐 | 未验证匿名 | `Browse.Discover` | `internal/browse/feed.go` |
| `/ajax/follow_latest/illust / novel` | GET | 关注的新作品 | 未验证匿名 | `Browse.FollowLatest` | `internal/browse/feed.go` |
| `/ajax/search/artworks / novels/{word}` | GET | 插画 / 小说搜索 | 匿名基本可用 | `Browse.Search` | `internal/browse/search.go` |
| `/ajax/search/users?nick=` | GET | 用户 / 画师搜索 | 匿名基本可用 | `Browse.UserSearch` | `internal/browse/search.go` |
| `/ajax/illust/{id}` · `/ajax/novel/{id}` | GET | 作品三项计数批量 | 匿名可读 | `Browse.WorkCounts` | `internal/browse/search.go` |
| `/ranking.php?format=json` | GET | 插画 / 漫画 / 动图排行 | 匿名基本可用 | `Browse.Ranking` | `internal/browse/ranking.go` |
| `/ajax/ranking/novel` | GET | 小说排行 | 匿名基本可用 | `Browse.Ranking` | `internal/browse/ranking.go` |
| `/ajax/illust/{id}` | GET | 作品主信息 | 匿名可读 | `Browse.WorkDetail`；抓取 | `internal/browse/detail.go` / `internal/pixiv/api.go` |
| `/ajax/illust/{id}/pages` | GET | 多页图片 URL | 匿名可读 | `Browse.WorkDetail` | `internal/browse/detail.go` |
| `/ajax/illust/{id}/ugoira_meta` | GET | 动图 zip + 帧序列 | 匿名可读 | `Browse.WorkDetail` / `Browse.UgoiraFrames`；抓取 | `internal/browse/detail.go` / `internal/pixiv/api.go` / `internal/ugoira` |
| `/ajax/novel/{id}` | GET | 小说全文 | 匿名可读 | `Browse.WorkDetail`；抓取 | `internal/browse/detail.go` / `internal/pixiv/api.go` |
| `/ajax/illust / novel/{id}/recommend/init` | GET | 相关推荐（一次性池） | 匿名可读 | `Browse.Related` | `internal/browse/detail.go` |
| `/ajax/user/{id}?full=1` | GET | 作者资料 | 匿名可读 | `Browse.UserProfile` | `internal/browse/profile.go` |
| `/ajax/user/{id}/profile/all` | GET | 作者作品 id 全集 | 匿名可读 | `Browse.UserWorks`；抓取 | `internal/browse/profile.go` / `internal/pixiv/api.go` |
| `/ajax/user/{id}/illusts / novels?ids[]=` | GET | 作者作品批量缩略 | 匿名可读 | `Browse.UserWorks` | `internal/browse/profile.go` |
| `/ajax/novel/series/{id}` | GET | 小说系列元数据 | 匿名可读 | `Browse.NovelSeries` | `internal/browse/series.go` |
| `/ajax/novel/series_content/{id}` | GET | 系列目录（游标） | 匿名可读 | `Browse.NovelSeries`；抓取 | `internal/browse/series.go` / `internal/pixiv/api.go` |
| `/ajax/illusts / novels/comments/roots` | GET | 评论根列表（关闭评论区恒 400 → `disabled` 信封） | 匿名可读 | `Browse.WorkComments` | `internal/browse/comments.go` |
| `/ajax/illusts / novels/comments/replies` | GET | 评论回复列表 | 匿名可读 | `Browse.CommentReplies` | `internal/browse/comments.go` |
| `/rpc/post_comment.php` | POST | 发表评论 / 回复 / 官方表情贴图（插画·漫画，需 csrf） | 写操作需登录 | `Browse.CommentAdd` | `internal/browse/comments.go` |
| `/novel/rpc/post_comment.php` | POST | 发表评论 / 回复 / 官方表情贴图（小说，需 csrf） | 写操作需登录 | `Browse.CommentAdd` | `internal/browse/comments.go` |
| `/rpc_delete_comment.php` · `/novel/rpc_delete_comment.php` | POST | 删除评论（仅在线用例清理，无 IPC） | 写操作需登录 | — | `internal/browse/comments.go` `CommentDelete` |
| `/ajax/user/{uid}/illusts / novels/bookmarks` | GET | 收藏列表（自己 / 他人公开收藏） | 需登录 | `Browse.BookmarkList` | `internal/browse/bookmark.go` |
| `/ajax/user/{uid}/illusts / novels/bookmark/tags` | GET | 收藏标签 | 需登录 | `Browse.BookmarkTags` | `internal/browse/bookmark.go` |
| `/ajax/illusts / novels/bookmarks/add` | POST | 添加收藏（需 csrf） | 写操作需登录 | `Browse.BookmarkAdd` | `internal/browse/bookmark.go` |
| `/ajax/illusts/bookmarks/delete` | POST | 取消插画收藏（需 csrf） | 写操作需登录 | `Browse.BookmarkRemove` | `internal/browse/bookmark.go` |
| `/novel/bookmark_setting.php` | POST | 取消小说收藏（旧式表单） | 写操作需登录 | `Browse.BookmarkRemove` | `internal/browse/bookmark.go` |
| `/ajax/user/self` | GET | 登录态探测 / 自 uid / token | 需登录 | `Auth.Status`；浏览自 uid | `internal/pixiv/csrf.go` / `internal/pixiv/api.go` |
| `https://www.pixiv.net/`（`__NEXT_DATA__`） | GET | 主站会话 csrf token + 关注人机验证配置 | 需登录 | street / 收藏 / 评论写操作前置 | `internal/pixiv/csrf.go` |
| `i.pximg.net` 图片 | GET | 图片 CDN（需 Referer） | 无需 Cookie | `pixiv-img` 协议（不走绑定） | `internal/imgproxy/**` / `internal/pixiv/client.go` |

## 4. 逐端点契约

「消费字段」只列代码真正读取的字段（字段全表见 research 对应章节）。
实现文件均在 `internal/` 下；在线用例省略包前缀。

### 4.1 首页 / 频道 / 发现

**POST `/ajax/street/v2/main?lang=zh`** · 实现 `internal/browse/feed.go` `(*API).HomeFeed` /
`parseStreet` · 离线 `feed_test.go::TestParseStreetFlattensKinds`、
`TestParseStreetMissingContents`
- 请求体固定 `{"k":null,"vhi":null,"vhm":null,"vhn":null,"vhc":null}`；头 `x-csrf-token`
  （主站 `__NEXT_DATA__` 取，30min 缓存；Auth/Client 失败自动清缓存自愈）。
- 登录：pixiv 侧明确要求会话（无 token → 400「请重新登录」）；应用侧要 PHPSESSID。
- 消费字段：`contents[].kind`（illust / manga / novel；collection 等跳过）、
  `contents[].thumbnails[]` 逐项走缩略解析（见 4.8 字段清单）。
- 分页：无；前端「换一批」重复调用并按 id 去重。

**GET `/ajax/top/illust / manga / novel?lang=zh[&mode=r18]`** · 实现
`internal/browse/channel.go` `Channel` / `channelPath` / `parseChannel` · 离线
`channel_test.go::TestParseChannelAssemblesSections`、
`TestParseChannelMissingSections`、`TestParseChannelReadsNovelNewNovelsFallback`、
`TestChannelPathSelectsServerR18Mode`
- 参数：kind 白名单 `illust | illustration | manga | novel`（`illustration` 归一到 `illust`）；
  可选 mode 白名单 `all | r18`。省略/all 不附 mode 查询参数；r18 附 `mode=r18`，等价官方
  `/cate_r18.php` 的频道请求。`safe` 在 pixiv 侧报业务错误，因此一般向使用普通快照并本地过滤。
  无翻页，一次性快照。
- **2026-10-03 实测**：同一 Chrome 会话普通插画快照推荐 18 条/排行 100 条均无 R-18，r18 快照
  分别含 18/100 条受限作品，并返回独立 `recommendByTag` 分区；标签名与候选随请求变化，
  不硬编码。漫画与小说亦支持 r18。不能仅从普通快照过滤取得 R-18 推荐/排行/标签。候选偶有
  一般向或未知条目，前端仍按 `x_restrict` 过滤。
- **2026-12-03 三频道最新投稿字段实测**：`page.newPost[]` 仅 `/ajax/top/illust` 返回
  （all/r18 均 36 条）；`/ajax/top/manga` 不含新投稿字段；`/ajax/top/novel` 对应字段为
  `page.newNovels[]`（匿名访问返回 8 条、登录态 all/r18 实测均为空数组 `[]`）。
  `parseChannel` 优先读 `page.newPost`、为空时兜底 `page.newNovels`；前端对空 `new_post`
  板块整体隐藏。
- 消费字段：`page.follow[]`、`page.recommend.ids[]`、`page.ranking.items[]`（对象数组
  `{id,rank}`，非标量；`itemsFromIDs` 兼容两种形态并带回 rank）、`page.ranking.date`、
  `page.newPost[]`（兜底 `page.newNovels[]`）、`page.recommendByTag[].{tag,ids[]}`（实测仅
  illust 频道）、`page.trendingTags[]`（条目键 `{tag,ids,trendingRate}`，无 translatedName /
  illustCount；译名由同响应 `tagTranslation[tag].zh`（回退 `zh_tw`）映射，count 无源字段恒
  缺席；实测仅 illust 频道）、索引表 `thumbnails.illust / novel`、`users{}`。
- 日期归一：`page.ranking.date` 三频道两种形态（illust/manga `20260930`、novel
  `2026-09-30`）统一经 `normalizeYMD` 归一为 `yyyymmdd`。
- 分页：无。

**GET `/ajax/discovery/artworks?mode=all&limit=60&lang=zh`** · 实现
`internal/browse/feed.go` `Discover` / `parseDiscover` · 离线
`feed_test.go::TestParseDiscoverMapsIDsInOrder`
- 参数写死：`mode=all`（其余 400）、`limit=60`（过大 400）。
- 消费字段：`recommendedIllusts[].illustId`（顺序）、`thumbnails.illust`、`users{}`。
- 分页：无服务端翻页；前端重复调用按 id 去重追加。

### 4.2 关注动态 / 搜索 / 排行榜

**GET `/ajax/follow_latest/illust / novel?p={p}&mode={mode}&lang=zh`** · 实现
`internal/browse/feed.go` `FollowLatest` / `parseFollowLatest` · 离线
`feed_test.go::TestParseFollowLatestPaginationSemantics`、`TestParseFollowLatestNovelIndex`、
`TestFollowLatestValidation`
- 参数：`p` ≥ 1（`max(1)` 兜底）；`mode` 白名单 `all | safe | r18`。
- 消费字段：`page.ids[]`、`page.isLastPage`、`thumbnails.illust / novel`、`users{}`。
- 分页：`next_page = isLastPage ? null : p+1`；`isLastPage` 缺失时按每页 60 条估算。

**GET `/ajax/search/artworks / novels/{word}?order=&mode=&s_mode=&type=&p=&lang=zh`** · 实现
`internal/browse/search.go` `Search` / `searchPath` / `parseSearch` · 离线
`search_test.go::TestSearchPathBuildsArtworksAndNovels`、
`TestSearchPathPercentEncodesNonASCII`、`TestSearchPathUsersIRITierFilter`、
`TestSanitizeSearchWordRules`、`TestParseSearchArtworksAndNovels`、
`TestParseSearchPreservesAvailableCounts`
- word 在路径段：先清理 `?` `#` 与控制字符、trim（`sanitizeSearchWord`），空 → 报错，
  长度 > 200 字符 → 报错；随后**必须 percent-encode**（`percentEncode`）——非 ASCII 直拼
  路径实测 **HTTP 400**（2026-10-01 修复）。
- 参数白名单：`order` = `date_d`(默认) / `date` / `date_asc` / `popular_d`；
  `mode` = `all`(默认) / `safe` / `r18`；`s_mode` = `s_tag_full` / `s_tag` / `s_tc`（可选）；
  `type` = `illust` / `manga` / `ugoira`（仅 artworks，默认取 kind）；`users_iri` =
  `100` / `500` / `1000` / `5000` / `10000`（可选）；`p` ≥ 1；artworks 固定带 `ai_type=0`；
  `lang=zh`。**每页条数按端点区分：artworks 60 条、novels 30 条**（`limit` / `per_page` 无效）。
- **users_iri 收藏数档位过滤**：启用时在 sanitize 之后、percent-encode 之前把搜索词拼为
  `{word} {N}users入り`（单空格分隔）——借社区评价标签实现收藏数**下限过滤**（非排序，
  服务端顺序仍由 `order` 决定）；artworks 与 novels 均生效；白名单外取值（含空串）→
  中文错误；与 `s_tag_full` 组合 → 中文错误。
- 消费字段：`illustManga.data[]` 或 `novel.data[]`（缩略字段见 4.8）、`total`、`lastPage`。
- **已有计数优先复用**：artworks 项无 `likeCount` / `bookmarkCount` / `viewCount`；novels 项自带
  `bookmarkCount`。`parseWorkThumb` 保留实际存在的三项字段，输出可选
  `like_count` / `bookmark_count` / `view_count`；零值保留，缺失或 null 不冒充零。前端本页排序
  先使用详情计数缓存，缺失字段才经 `Browse.WorkCounts` 补取整页计数。
- 分页：`next_page = page < lastPage ? page+1 : null`；`last_page` 原样回传（artworks 60 条/页、
  novels 30 条/页；前端插画/漫画 60 条切 3 个显示页 × 20 条；小说 30 条即 1 个显示页 × 30 条）。

**GET `/ajax/search/users?nick={词}&s_mode={s_usr|s_usr_full}&p={页}&i={0|1}&lang=zh`** · 实现
`internal/browse/search.go` `UserSearch` / `userSearchPath` / `parseUserSearch` · 离线
`search_test.go::TestUserSearchPathBuildsAndValidates`、
`TestParseUserSearchMapsUsersWorksPages`、`TestParseUserSearchMissingBody`
- 旧 `/ajax/search/users/{word}` 与 `/search/user` 已整体 404（2026-11-17 实机验证）；现行端点
  为查询参数式。
- 参数：`nick` 搜索词（与作品搜索同规则清理 + percent-encode，空/超 200 字符报错）；
  `s_mode` = `s_usr`（部分一致，默认）/ `s_usr_full`（昵称完全一致）；`i` = `1` 仅创作者
  （官方默认）/ `0` 全部用户；`p` ≥ 1；`lang=zh`。
- 消费字段：`page.{userIds, workIds, total}`、`users[]`（`userId`/`name`/`pixivId`/
  `image`+`imageBig`/`comment`/`isFollowed`）、`thumbnails.illust|novel`（按 `page.workIds`
  组装最近作品缩略，缺项跳过）。
- 分页：每页固定 10 人，无 `lastPage`——`next_page = page < ceil(total/10) ? page+1 : null`。
- 返回 `BrowseUserSearch { items, total, next_page, is_last_page }`；条目 `BrowseUserItem`
  `works` **恒序列化**（无投稿为空数组；省略键会让前端卡片模板抛错）。

**GET `/ranking.php?format=json&mode={mode}&content={kind}&p={p}&lang=zh[&date=]`**
（illust / manga / ugoira） · 实现 `internal/browse/ranking.go` `Ranking` /
`parseRankingIllust` · 离线 `ranking_test.go::TestValidateRankingModesTable`、
`TestParseRankingIllustNextSemantics`、`TestParseRankingIllustReadsR18Flag`、
`TestParseRankingDatesNormalizedToYYYMMDD`
- mode 白名单：`daily / weekly / monthly / rookie / daily_r18 / weekly_r18`（Premium 限定榜不收录）；
  `date` 可选、必须 8 位数字 `yyyymmdd`。
- 消费字段：`contents[].{illust_id,illust_type,rank,title,user_id,user_name,profile_img,url,
  illust_page_count,tags[],date}`、`illust_content_type.sexual`（R-18 判据，回退顶层
  `x_restrict`；`is_masked` 不用）、`next`、`date / prev_date / next_date`（均归一为 `yyyymmdd`）。
- 分页：每页 50；`next` 为数字 → `next_page`，`false` → 到底，键缺失按 50 条估算。

**GET `/ajax/ranking/novel?mode={mode}&p={p}&format=json&lang=zh[&date=]`** · 实现
`internal/browse/ranking.go` `Ranking` / `parseRankingNovel` · 离线
`ranking_test.go::TestParseRankingNovelShapeAndLastPage`、`TestParseRankingEmptyOrMissingContents`
- mode 白名单：`daily / weekly / monthly / male / female / daily_r18`。
- 消费字段：`display_a.rank_a[].{id,rank,title,user_id,user_name,profile_img,url,x_restrict,
  tag_a[],create_date,character_count,series_id,series_title,bookmark_count}`、`date`。
- 日期形态勘误：该端点 `date` 实测是日文展示串（`2026年9月30日`），`prev_date`/`next_date`
  恒 `null`；后端 `normalizeYMD` 统一归一为 `yyyymmdd`。
- 分页：每页 50，无 next 字段 → 满 50 条则估算有下一页。

### 4.3 作品详情（插画 / 漫画 / 动图 / 小说）

**GET `/ajax/illust/{id}`** · 实现 `internal/browse/detail.go` `WorkDetailIllust` /
`parseIllustDetail`；抓取 `internal/pixiv/api.go` `GetIllust` · 离线
`detail_test.go::TestParseIllustDetailFields`、`TestParseDetailMetadataNestedTagsAndCounts`、
`TestParseDetailSeriesRequiresPositiveID`、`TestParseDetailSeriesOrderUsesOrderField`
- 参数：路径 id（正整数，绑定层 `validateBrowseID`）。pixiv 匿名可读，`bookmarkData` 匿名恒 null。
- 浏览消费字段：`illustId, illustType, title, userId, userName, urls.regular, pageCount, xRestrict,
  tags.tags[].tag（详情为嵌套对象，列表仍兼容直接数组）, createDate, illustComment, width,
  height, viewCount, likeCount, bookmarkCount, bookmarkData, seriesNavData.{seriesId,title,order}`。
  **`order` 是当前话序**（`prev`/`next` 内亦为 `order`；兼容旧名 `orderNumber` 兜底、缺省回退 1）。
  `seriesNavData` 解析带 `seriesId > 0` 守卫：缺失 / 非数字 / 0 视为无系列。
- 抓取消费字段：`urls.original`（p0 原图）、`meta.pages[].image_urls.original`（匿名掩码时为空，
  由 `collect_page_urls` 从 p0 直链推导 `_p0 → _pN`）、`illustType, pageCount, userId,
  userName, title`。
- 分页：无。

**GET `/ajax/illust/{id}/pages`** · 实现 `internal/browse/detail.go` `WorkDetailIllust` /
`parseIllustPages` · 离线 `detail_test.go::TestParseIllustPagesURLsAndFallback`
- 消费字段：数组每项 `urls.small / urls.regular（→ medium）/ urls.original`（original 缺失回退
  regular / small，三档皆空跳过该页）、`width, height`。
- 分页：无。

**GET `/ajax/illust/{id}/ugoira_meta`** · 实现 `internal/browse/detail.go` `WorkDetailIllust` /
`parseUgoira`（仅 illustType=2 调用，失败降级 None）；下载 `internal/pixiv/api.go`
`GetUgoiraMeta`；播放/导出 `internal/ugoira` · 离线
`detail_test.go::TestParseUgoiraFramesAndMissingSrc`、`ugoira/ugoira_test.go::TestParsePlaybackURLPriority`、
`TestParsePlaybackFrameDelayFallback`、`ugoira/gif_test.go::TestEncodeGIFFromZipUsesFrameOrderDelaysAndDisposal`
- 浏览消费字段：`src`（600×600 zip，播放侧优先）+ `frames[].{file,delay}`（delay 毫秒）。
- 下载侧读取 `originalSrc`（回退 `zip_urls.original`）和非空 `frames`（`file` / 非负整数
  `delay`，毫秒），按帧表顺序把原始尺寸 ZIP 转成循环 GIF（ADR 0056）。
- 播放侧帧管线：`src` 缺失回退 `originalSrc`、再回退 `zip_urls.original` → 按 frames 白名单
  解包到 `<data>/cache/img/ugoira/<id>/`（manifest 记 zip URL 与帧表）→ 返回
  `pixiv-ugoira` 协议 URL（SPEC §6.4、ADR 0039）。
- 分页：无。注意路径是 `ugoira_meta`，不是 `/ugoira`（见 §6）。

**GET `/ajax/novel/{id}`** · 实现 `internal/browse/detail.go` `WorkDetailNovel` /
`parseNovelDetail`；抓取 `internal/pixiv/api.go` `GetNovel` · 离线
`detail_test.go::TestParseNovelDetailFields`、`TestParseNovelEmbeddedImagesPrefersDisplayTier`、
`TestParseDetailSeriesRequiresPositiveID`
- 浏览消费字段：`id, title, userId, userName, coverUrl, pageCount, xRestrict, tags.tags[].tag,
  createDate, description, characterCount, likeCount, bookmarkCount, viewCount, readingTime,
  content, bookmarkData, seriesNavData.{seriesId,title,order,next.id}`。**`order` 是该篇在系列中
  的第几话**；`seriesNavData` 同样带 `seriesId > 0` 守卫。
  - **`readingTime` 单位为秒**（16,474 字作品返回 1,976，网页端显示「32分」）；后端原样透传，
    展示换算在前端（`/60` 向下取整，不足 1 分钟按 1 分钟）。
  - `createDate` 为带时区 ISO 时间，前端固定按 JST（`Asia/Tokyo`）格式化。
- 抓取消费字段：`title, userId, userName, pageCount, updateDate, content,
  seriesNavData.{seriesId,title}`；EPUB 扩展：`coverUrl`、`textEmbeddedImages`
  （`[uploadedimage:id]` 内嵌图，解析见 `internal/pixiv/api.go` `parseNovelEmbeddedImages`）。
- 分页：无；全文一次返回，多页由 `content` 内 `[newpage]` 标记，前端切分。
- **正文内嵌图**：`textEmbeddedImages` 为 `图片 id → {novelImageId, sl, urls}` 索引表；`urls`
  有 `1200x1200 / 128x128 / 240mw / 480mw / original` 五档，浏览取 `1200x1200`（缺失按
  `original → 480mw → 240mw → 128x128` 回退），组装为契约 `embedded_images`（`id → URL`），
  前端经 `pixiv-img` 显示。现行编辑器只产出 `[uploadedimage:]`；`[pixivimage:illustId]`
  （含 `-N` 页号）需另查 `/ajax/illust/{id}` 或 `/pages`，V1 不解析、前端走占位块。

### 4.4 相关推荐 / 作者页

**GET `/ajax/{illust / novel}/{id}/recommend/init?limit={limit}&lang=zh`** · 实现
`internal/browse/detail.go` `Related` / `parseRelated` · 离线
`detail_test.go::TestParseRelatedAcceptsIllustsAndNovelsKeys`
- kind：`novel` → novel 段；`illust / manga / ugoira` → illust 段。`limit` 默认 30、clamp 1..30。
- 消费字段：`illusts[]` 或 `novels[]`（缩略字段见 4.8）。
- 分页：无（一次性池；`nextIds` 未接入，见 §7）。

**GET `/ajax/user/{id}?full=1&lang=zh`** · 实现 `internal/browse/profile.go` `UserProfile` /
`parseUserProfile` · 离线 `profile_test.go::TestParseUserProfileFields`
- 消费字段：`userId, name, imageBig（回退 image）, commentHtml, background, following, mypixivCount`。
- **`pixiv_id` 恒为空串**：实测响应没有 `account` 键（他人/自己 × full=1/0 四种组合）；
  不是解析 bug，也没有替代端点可取他人 handle。前端为空时隐藏 @handle 行。
- 分页：无。

**GET `/ajax/user/{id}/profile/all?sensitiveFilterMode=userSetting&lang=zh`** · 实现
`internal/browse/profile.go` `UserWorks` 第一步 / `parseProfileAllIDs`；抓取
`internal/pixiv/api.go` `GetUserProfileAll` · 离线 `profile_test.go::TestParseProfileAllIDs`、
`internal/pixiv/api_test.go::TestParseProfileAll`、`TestProfileAndNestedSeriesIDs`
- 消费字段：`illusts{}` / `manga{}` / `novels{}`（键即 id，非法键跳过）、
  `novelSeries[].{id,title}`（抓取用）。
- 分页：无（一次拿全 id）。**本地排序**：`Browse.UserWorks` 的 `order` 参数（asc/desc，
  缺省/非法回落 desc）只影响本端点所得 id 全集的排序与切片（先排序后切片），端点请求串不变。

**GET `/ajax/user/{id}/illusts / novels?ids[]={id}&ids[]={id}...&lang=zh`** · 实现
`internal/browse/profile.go` `UserWorks` 第二步 / `parseUserWorksBatch` · 离线
`profile_test.go::TestParseUserWorksBatchShapes`、`TestOrderUserWorksBatch`、
`TestUserWorksPagesSortedBeforeSlicing`
- 参数：kind `illust` / `manga` / `novel`；每批固定 60 个 id，id 全集按 `order` 排序后切片；
  `ids[]` 重复参数。
- 消费字段：响应对象形 / 数组形条目（缩略字段见 4.8；此端点**不**回退 users 索引）。
  **批内条目由客户端按请求的 id 顺序重排**：对象形响应按键迭代，直接渲染会得到「正序」观感。
- 分页：`page` 即批序号（≥1）；`total` = id 全集数；`next_page = 还有剩余批 ? page+1 : null`。

### 4.5 小说系列 / 评论

**GET `/ajax/novel/series/{id}?lang=zh`** · 实现 `internal/browse/series.go` `NovelSeries`
第一步 / `parseNovelSeriesDetail`；抓取 `internal/pixiv/api.go` `GetSeriesContentAll` 首步
（取 `title/userName/userId/cover`——cover 兼容字符串与 `{urls:{...}}` 对象两形态取 1200x1200 档）
· 离线 `series_test.go::TestParseNovelSeriesDetailCursorSemantics`、
`internal/pixiv/api_test.go::TestParseSeriesCover`
- 消费字段：`id, title, userId, userName, caption, cover, total, isConcluded`。
- 分页：无（目录走 `series_content`）。

**GET `/ajax/novel/series_content/{id}?limit=30&last_order={n}&order_by=asc&lang=zh`** · 实现
`internal/browse/series.go` `NovelSeries` / `parseSeriesContents`；抓取
`internal/pixiv/api.go` `GetSeriesContent`（单批）与 `GetSeriesContentAll`（游标循环取全部话）
· 离线 `series_test.go::TestParseNovelSeriesDetailCursorSemantics`、
`internal/pixiv/api_test.go::TestParseSeriesContent`、`TestMergeSeriesBatches`、`TestSeriesPageBoundaries`
- 参数：`limit=30`（写死）、`last_order` 缺省 0（`max(0)`）、`order_by=asc`。
- 消费字段：`page.seriesContents[].{id,title,series.contentOrder,textLength,uploadTimestamp,xRestrict}`。
- 分页：游标 `next_last_order` = 末条 `contentOrder`；空批或条数 < limit 或已覆盖 total → null。
  抓取侧整包语义以此游标循环为目录来源，废除「≤30 话」假设。

**GET `/ajax/illusts / novels/comments/roots?{illust_id|novel_id}={id}&offset={n}&limit=10&lang=zh`**
· 实现 `internal/browse/comments.go` `WorkComments` / `parseCommentsRoots` · 离线
`comments_test.go::TestParseCommentsNextCursorSemantics`、
`TestParseCommentMapsFieldsAndCompletesImgProtocol`、
`TestParseCommentStampAndHasRepliesForms`、`TestCommentsClosedEnvelopeAndBadRequestGate`
- kind：`illust / manga` → illusts + `illust_id`；`novel` → novels + `novel_id`。`offset` ≥ 0，
  `limit=10` 写死。
- 消费字段：`comments[].{id,userId,userName,img,comment,stampId,commentDate,hasReplies,
  replyToUserName}`、`hasNext`。
- 分页：`next = hasNext ? offset + len : null`（无 total）。
- **关闭评论区**：作者关闭评论的作品该端点恒 **400**，body `{"error":true,"message":"不正确的请求。",
  "body":[]}`——泛化文案、无专属标志，且详情无评论关闭标志。实现捕获 400
  （`PixivError` + `IsBadRequest`）返回 `{"comments":[],"disabled":true}` 空信封而非报错。

**GET `/ajax/illusts / novels/comments/replies?comment_id={id}&page={n}&lang=zh`** · 实现
`internal/browse/comments.go` `CommentReplies` / `parseCommentsReplies` · 离线
`comments_test.go::TestParseCommentsNextCursorSemantics`
- 参数：`comment_id` 非空；`page` ≥ 1；无 `limit`。
- 消费字段：同 roots；`hasReplies` 兼容 bool 与 `"true"/"false"` 字符串。
- 分页：`next = hasNext ? page+1 : null`。

**POST `/rpc/post_comment.php`（插画·漫画）· POST `/novel/rpc/post_comment.php`（小说）** · 实现
`internal/browse/comments.go` `PostComment` / `PostStampComment` / `commentAddRequest` /
`commentStampRequest` / `parsePublishedComment`；绑定 `Browse.CommentAdd` · 离线
`comments_test.go::TestCommentAddRequestShapesAndEncoding`、
`TestCommentStampRequestShapesAndReply`、`TestParsePublishedCommentReadsBodyAndRequiresID`、
`TestPostCommentValidation`
- 参数（form，`application/x-www-form-urlencoded`）：
  - 插画 / 漫画：`type=comment&illust_id={作品 id}&author_user_id={作品作者 userId}&comment={正文}`；
  - 小说：同形状但路径带 `/novel` 前缀、键为 `novel_id`；
  - 表情贴图：`type=stamp&{illust_id|novel_id}&author_user_id={作品作者}&stamp_id={贴图 id}`，
    **不带 `comment` 字段**；
  - 回复他人评论：追加 `&parent_id={被回复评论 id}`（根评论不带该字段）；
  - 正文 percent-encode；`author_user_id` 是**作品作者**的用户 id，不是评论者自身 id。
- 头：`x-csrf-token` = 主站 `__NEXT_DATA__` 的 `api.token`（复用 `webCSRFToken` 缓存；失败自愈
  同收藏写）。
- 消费字段：`body.{comment_id,user_id,user_name,stamp_id,parent_id}`；契约输出 `comment_id`
  （字符串，数字形态兼容）、`user_id`、`user_name`、`parent_id`（根评论响应为 null → 省略）、
  `stamp_id`（文本评论为 null → 省略）。缺 `comment_id` → Err（不因 HTTP 200 回显成功）。
- 入参二选一：`comment` 与 `stamp_id` **有且仅有一个**；都给 / 都不给 / 贴图 id 非纯数字
  → 中文错误。正文按字符校验，上限 140。
- 分页：无。

**POST `/rpc_delete_comment.php`（插画·漫画）· POST `/novel/rpc_delete_comment.php`（小说）** ·
实现 `internal/browse/comments.go` `CommentDelete` / `commentDeleteRequest`，**未暴露绑定方法**
· 离线 `comments_test.go::TestCommentDeleteRequestShapes`
- form：`i_id={作品 id}&del_id={评论 id}`，同 csrf 头；响应 `{"error":false,"message":"ok","body":[]}`。
- 用途：在线用例在本人作品发评论后立刻删除，避免留下测试垃圾；产品侧暂无删除入口。

### 4.6 收藏 / 追更

**GET `/ajax/user/{uid}/illusts / novels/bookmarks?tag=&offset=&limit=&rest=&order=desc&mode=all&lang=zh`**
· 实现 `internal/browse/bookmark.go` `BookmarkList` / `bookmarkListPath` / `parseBookmarkList` ·
离线 `bookmark_test.go::TestParseBookmarkListTotalAndNextSemantics`、
`TestBookmarkRequestEncodingAndForms`
- uid：缺省由 `/ajax/user/self` 探测并 30min 缓存（`SessionCache.SelfUID`）；显式传 `userId` =
  该作者的他人公开收藏（路径直接用传入 uid、仅支持 rest=show，绑定层拒绝 hide 与非正整数）。
- 参数：`rest` = `show`(公开) / `hide`(非公开)；`tag` 可选（percent-encode，缺省空串）；
  `offset` ≥ 0；`limit` 默认 illust 48 / novel 30、clamp 1..100；`order=desc`、`mode=all` 写死。
- 消费字段：`works[]`（缩略字段见 4.8 + `bookmarkData.{id,private}`）、`total`。
- 分页：`next = offset + works.len()`（`works.len() < limit` 或 `offset+len >= total` 时 null）。

**GET `/ajax/user/{uid}/illusts / novels/bookmark/tags?lang=zh`** · 实现
`internal/browse/bookmark.go` `BookmarkTags` / `parseBookmarkTags` · 离线
`bookmark_test.go::TestParseBookmarkTagsGroupsAndEmptyNameKept`
- 路径是 `bookmark/tags` 单数子路径，无 `rest` 参数；一次返回两组。
- 消费字段：`public[].{tag,cnt}`、`private[].{tag,cnt}`（空 tag 名 = 「未分类」聚合标签）。
- 分页：无。

**POST `/ajax/illusts / novels/bookmarks/add`** · 实现 `internal/browse/bookmark.go`
`BookmarkAdd` / `bookmarkAddPayload` / `parseBookmarkAddID` · 离线
`bookmark_test.go::TestParseBookmarkAddIDBothResponseShapes`、
`TestBookmarkWireFieldNamesCamelCase`
- 头：`x-csrf-token`（主站 token）；体 JSON：`{illust_id|novel_id: "字符串 id", restrict: 0|1,
  comment: "", tags: []}`。
- 消费字段：插画 `body.last_bookmark_id`；小说 `body` 即 id 字符串；返回 `{bookmarkId}`。
- 分页：无。

**POST `/ajax/illusts/bookmarks/delete`**（form：`bookmark_id={id}`，带 `x-csrf-token`） ·
实现 `internal/browse/bookmark.go` `BookmarkRemove` / `illustDeleteForm` · 离线
`bookmark_test.go::TestBookmarkRequestEncodingAndForms`
- 消费字段：响应信封 `{error,body}`（`error` 真值报错），成功即忽略 body。

**POST `/novel/bookmark_setting.php`**（form：`tt={csrf}&p=1&untagged=0&rest=show&
book_id[]={bookmarkId}&del=1`，**不加** csrf 头） · 实现 `internal/browse/bookmark.go`
`BookmarkRemove` / `novelDeleteForm` · 离线 `bookmark_test.go::TestBookmarkRequestEncodingAndForms`
- 成功 = 302 跳转（客户端自动跟随，`PostForm` 对 2xx/3xx 放行）；新式
  `/ajax/novels/bookmarks/delete` 参数形状未破解，不用（§6）。

**GET `/ajax/watch_list/manga / novel?p={p}&lang=zh`** · 实现 `internal/browse/watchlist.go`
`Watchlist` / `parseWatchlist` · 离线 `watchlist_test.go::TestParseWatchlistMangaMapsThumbsAndOrder`、
`TestParseWatchlistNovelUsesSeriesFields`、`TestParseWatchlistMissingOrEmpty`、`TestWatchlistValidation`
- 参数：kind `manga / novel`（无 illust 变体）；`p` 从 1；后端按 `page.maxPage` 聚合至多 20 页
  （`WatchlistMaxPages`），空页提前收尾，前端无需翻页。
- 消费字段：`page.total`（字符串数字）、`page.maxPage`、`page.watchedSeriesIds[]`、
  `illustSeries[] / novelSeries[].{id,userId,userName,profileImageUrl,title,total,
  publishedContentCount,updateDate,latestIllustId|latestNovelId,xRestrict,cover.urls.240mw}`、
  `thumbnails.illust`（漫画最新话封面）、`users[]`（数组形状，作者回退）。
- 分页：服务端 `p` + `maxPage`，后端一次聚合。

### 4.7 自身信息 / 会话

`SessionCache` 的自 uid 和主站上下文分别保留 30 分钟。缓存按来源与会话区分，
同一会话的并发探测共享结果，等待者独立取消。失效即断开当前条目，迟到响应不能回填，
失败不缓存。仅在进程内比较会话摘要。请求路径、参数、响应解析与上游限速保持不变。
离线回归见 `internal/pixiv/csrf_test.go` 的 `TestSessionCache*` 与 `internal/browse` 的会话用例。

**GET `/ajax/user/self?lang=zh`** · 实现 `internal/pixiv/csrf.go` `FetchSessionProbe` /
`SessionCache.SelfUID`；`internal/pixiv/api.go` `GetUserSelf` · 离线
`internal/pixiv/csrf_test.go::TestParseSelfSuccess`、`TestParseSelfAnonymousAndStatus`、
`TestParseSelfBadJSONAndMissingToken`、`TestSessionCacheUIDAndInvalidate`、
`TestSessionCacheClassifiesProbeErrors`
- 扁平结构：`userData.id` 才是登录有效的证明（匿名 self 同样 200 + token）；`userData` 缺失/
  非对象 → Invalid；缺 `token` → Csrf。
- 消费字段：`userData.{id,pixivId,name,profileImg,profileImgBig}`、`token`；抓取侧只用
  `userData` + `token`。
- 分页：无。

**GET `https://www.pixiv.net/` → `__NEXT_DATA__`** · 实现 `internal/pixiv/csrf.go`
`ParseNextDataPreloadedState` / `ParseNextDataToken` / `ParseRecaptchaPageConfig` /
`FetchWebSessionContext` · 离线 `internal/pixiv/csrf_test.go::TestParseNextDataToken`、
`TestParseRecaptchaPageConfig`
- 定位 `id="__NEXT_DATA__"` script → `props.pageProps.serverSerializedPreloadedState`
  （**JSON 字符串需二次 parse**，对象形态兼容）→ `api.token`；失败 →
  `Client("无法获取会话令牌，请重新登录")`。token 值不写日志。
- 同一份 HTML 解析关注人机验证配置（`misc.grecaptcha.recaptchaEnterpriseScoreSiteKey` 与
  `test.ab.recaptcha_follow_user`），随 csrf 上下文 30min 缓存（ADR 0055）。

### 4.8 缩略条目消费字段

`internal/browse/work.go` 的 `parseWorkThumb`，列表类端点共用：

`id`（缺失整条跳过）、`illustType`（0/1/2 → illust/manga/ugoira；`type` 字符串兜底；再兜底
调用方 kind）、`title`（空回退 id 字符串）、`userId, userName, profileImageUrl`、封面兜底链
`url` → `urls.square` → `urls.medium` → `pages[0].urls["540x540"|"360x360"|"1200x1200_standard"|
任一]`、`pageCount`、`xRestrict`、`tags[].name | .tag`、`createDate`（回退 `updateDate`）、
novel 字数 `textCount | characterCount | wordCount`、`seriesId`（0 视为无）、`seriesTitle`、
`bookmarkData.{id,private}`、`rank`、可选 `likeCount / bookmarkCount / viewCount`（分别透传为
snake_case，缺失省略、零值保留）。

### 4.9 离线单测索引

| 文件 | 覆盖 |
|---|---|
| `internal/pixiv/client_test.go` | `TestClassifyStatus`、`TestExtractAjaxBodyAndTruthiness`、`TestCookieSplitAndHeaderSafety`、`TestRunGatedRetriesThenSucceeds`、`TestRunGatedAbortAndExhaustion`、`Test429PausesQueueThenRecovers`、`TestPostFormOnceDoesNotRetry`、`TestDownloadDoesNotForwardCredentials`、`TestDownloadWhitelist`、`TestAntiRiskConstants` |
| `internal/pixiv/csrf_test.go` | PHPSESSID 规范化、self 解析与错误分类、`__NEXT_DATA__` token、人机验证配置、Cookie 域、会话缓存与失效 |
| `internal/pixiv/api_test.go` | 小说 / 系列 / profile/all / 插画 / ugoira 解析、端点路径、系列游标全量聚合 |
| `internal/browse/feed_test.go` | street 展平与缺块、discover 顺序、follow_latest 分页 |
| `internal/browse/channel_test.go` | 频道四板块、日期归一、r18 路径、newPost/newNovels 兜底 |
| `internal/browse/search_test.go` | 搜索路径 / 编码 / users_iri、作品与用户搜索解析、计数透传 |
| `internal/browse/ranking_test.go` | 排行榜模式白名单、illust/novel 解析与分页、日期归一 |
| `internal/browse/detail_test.go` | 插画 / 小说详情、系列话序、pages、ugoira、内嵌图、相关推荐、wire 形状 |
| `internal/browse/profile_test.go` | 作者排序 / 切片 / 批内重排、作者资料、profile/all 解析 |
| `internal/browse/series_test.go` | 小说系列游标、插画系列分页 |
| `internal/browse/comments_test.go` | 评论解析、回复、关闭评论区、发布 / 删除表单 |
| `internal/browse/bookmark_test.go` | 收藏列表 / 标签 / 添加 / 删除、表单编码 |
| `internal/browse/watchlist_test.go` | 追更漫画 / 小说、缺失与空响应 |
| `internal/browse/work_test.go` | 缩略字段、标签解析、id 映射、空列表 wire 形状 |
| `internal/browse/follow_test.go` | 关注表单 / 成功信标 / 人机验证引导 |
| `internal/api/browse_test.go` | 绑定层参数校验、登录守卫、关注 8 分支状态机、搜索历史、动图帧 |
| `internal/imgproxy/*_test.go` | 白名单、缓存命中、404/502、并发单飞、分区淘汰、协议处理器 |
| `internal/ugoira/*_test.go` | 帧解包白名单与穿越拒绝、GIF 编码、URL 优先级、协议处理器 |

### 4.10 作者关注 / 取消关注

作者资料 `/ajax/user/{id}?full=1` 消费布尔 `isFollowed` → 可选 `is_followed`；缺失保留未知，
前端禁用写操作。绑定方法 `Browse.UserFollow(id, followed)`，正整数 ID 和登录守卫前置；
公开关注，返回 `{is_followed}`。复用 web 会话上下文（csrf token + 关注人机验证配置，30min
缓存）与 `PostFormOnce` 的 Cookie、并发、限速，不增凭据落点。

- 关注：POST `/bookmark_add.php`，form `mode=add&type=user&user_id={id}&tag=&restrict=0&format=json`，
  `x-csrf-token`；成功原始 JSON 为 `[]`。需人机验证时追加
  `recaptcha_enterprise_score_token={token}` 字段。内部 API 的 restrict=1 仅供获准在线往返用例
  私密关注取样。
- 取消：POST `/rpc_group_setting.php`，form `mode=del&type=bookuser&id={id}`，同 CSRF 头；
  成功响应 `type=bookuser`。
- 两端点 4xx 均为确定性失败 → `PostFormOnce` 不退避重试。`error` 信标复用既有解析；非 JSON、
  意外对象、非空错误数组均失败，不因 HTTP 200 就回显成功。Auth 错误失效 CSRF 缓存。
- **人机验证（ADR 0055）**：pixiv 对部分账号（`test.ab.recaptcha_follow_user` 实验开关 / 风控
  命中）关注强制要求 reCAPTCHA Enterprise score token，**缺 token 恒 400**。命令层编排：
  ① 主页配置 `FollowRequiresToken=true` 时铸 token 前置直发；② 否则先直发，`IsBadRequest`
  时打开内置 WebView（420×300 可见、不抢焦点、临时 Session）铸 token 重试一次；
  ③ 仍 400 或铸造失败 → 统一回退「请点击作者页右上角按钮在浏览器中手动关注」文案。
  `PIXIV_TOOL_FORCE_RECAPTCHA_MINT=1` 是测试钩子（跳过首次直发）。
- 离线：`internal/browse/follow_test.go`、`internal/api/browse_test.go`；`internal/auth/recaptcha_test.go`
  覆盖导航回传解析与 JS 字面量转义。

## 5. 图片 CDN 与 Referer

### 5.1 URL 模式（只读接口给出的形态，**绝不自行构造** `{datePath}` 与文件名）

| 类型 | 模式 |
|---|---|
| 方形缩略 | `https://i.pximg.net/c/{尺寸段}/img-master/img/{datePath}/{id}_p{n}_square1200.jpg` |
| 大图 | `https://i.pximg.net/img-master/img/{datePath}/{id}_p{n}_master1200.jpg` |
| 原图 | `https://i.pximg.net/img-original/img/{datePath}/{id}_p{n}.{jpg/png/gif}` |
| 动图 zip | `https://i.pximg.net/img-zip-ugoira/img/{datePath}/{id}_ugoira600x600.zip` / `_ugoira1920x1080.zip` |
| 小说封面 | `https://i.pximg.net/c/{尺寸段}/novel-cover-master/img/{datePath}/{specifier}_master1200.jpg` |
| 用户头像 | `https://i.pximg.net/user-profile/img/{datePath}/{userId}_{hash}_{size}.{jpg/png}` |
| 表情 / 占位 | `https://s.pximg.net/common/images/stamp/generated-stamps/{stampId}_s.jpg`、`.../no_profile_s.png` |

尺寸段改写由前端 `frontend/src/utils/thumb.ts` 负责（只替换 / 插入 `/c/` 段；
`/img-original/`、`/img-zip-ugoira/`、`/user-profile/` 与 `original` 档原样），细节见
SPEC §6.4。

### 5.2 防盗链规则

- 不带 `Referer` 或非 pixiv Referer → **403**；`Referer: https://www.pixiv.net/` 固定值即可。
- 不需要 Cookie；`DownloadBytes` / `sendDownload` 只接受 pximg HTTPS 白名单，下载请求禁用
  客户端默认头，只显式携带 UA、Referer、Accept-Language，Cookie 与 x-csrf-token 均不携带。
- CDN 响应自带长缓存（`cache-control: max-age=31536000`），代理层据此做磁盘缓存。

### 5.3 代理层（`internal/imgproxy/**`）

- 入口 `(*ImageProxy).ServeHTTP`；前端由 `protocolUrl("pixiv-img", url)` 生成
  `pixiv-img` 协议 URL。
- 白名单 `pixiv.IsAllowedPximgURL`：仅 `https` 且 host 以 `.pximg.net` 结尾，拒绝用户信息、
  authority 的 percent 编码与非 443 端口；路径兼容 percent-encoded 与未编码。白名单外 → 403；
  抓取下载同样复用此校验。
- 缓存：键 = `SHA-256(完整 URL)` + 原扩展名（`cacheKey`）；目录 `<data>/cache/img/`；上限由
  `image_cache_max_mib` 决定（默认 512 MiB，区间 256~2048，每次写入后实时读取，ADR 0028）。
  淘汰为三档分区：按字节数划 小图 ≤1MiB（预算 60%）/ 大图 ≤8MiB（25%）/ 原图（15%），
  全局未超上限不动，超限只削超预算档、档内按 mtime 从旧到新删除，本次刚写入的文件受保护。
- 回源：进程级共享的无 cookie 客户端；全局并发默认 10（`WithCDNConcurrency`）；同一 URL 并发
  冷启动单飞合并（`coalesce`）。下载完成即回传，后台串行缓存写入临时文件后原子重命名，
  目录扫描与淘汰在独立 goroutine；最多 10 份响应在后台等待/执行缓存维护，满载时只跳过该次
  缓存，仍完整返回图片。写盘维护结束前在途条目保留共享字节，避免重复回源。缓存失败不影响
  图片响应。
- 重试：`downloadWithRetry`——首次 + `[200,500]ms` 两次重试，总预算 15s；404 / 401 / 403 / 429
  为终止态不重试，CDN 的 429 立即 502、无跨请求退避。
- 响应：成功 200 + 按扩展名 Content-Type + `Cache-Control: public, max-age=31536000, immutable`；
  CDN 404 → 404，其余失败 → 502。

## 6. 已失效端点与勘误

| 旧端点 / 旧形态 | 现状 | 现行替代 | 依据 |
|---|---|---|---|
| `stacc.php`（动态页） | 404，新版导航无入口 | `/ajax/follow_latest/illust` + `/bookmark_new_illust.php`（页面） | research §0/§4 |
| `/ajax/illust/{id}/ugoira` | 404 | `/ajax/illust/{id}/ugoira_meta` | research §7.1 |
| `/ajax/illust/{id}/comments` | 404 | `/ajax/illusts/comments/roots`（`novels` 同理） | research §7.1/§10 |
| `/ajax/ranking/illust` | 404 | `/ranking.php?format=json&mode=&content=` | research §6/§10 |
| `/ajax/user/{id}/profile/illusts` / `profile/novels` | 400「不正确的请求」 | `/ajax/user/{id}/illusts / novels?ids[]=` | research §8/§10 |
| `/ajax/illust/{id}/bookmark/add`、`/ajax/novel/{id}/bookmark/add` | 不存在 | 全局端点 `/ajax/illusts / novels/bookmarks/add`（JSON 体，非 form） | research §11.4 |
| `/ajax/illust/{id}/bookmark/delete` | 404 | `/ajax/illusts/bookmarks/delete`（form `bookmark_id=`） | research §11.5 |
| `/ajax/user/{uid}/illust-bookmark-tags` | 404 | `/ajax/user/{uid}/illusts / novels/bookmark/tags` | research §11.2 |
| `/ajax/novels/bookmarks/delete` | 端点存在但 5 种参数形状全失败 | `/novel/bookmark_setting.php` 旧式表单 | research §11.6 |
| 首页静态 HTML 的 `pixiv.context.token` / `global-data` meta | 不存在 | `__NEXT_DATA__.props.pageProps.serverSerializedPreloadedState` → `api.token` | research §10 |
| 小说 `totalPages` / `pageNo` 字段 | 不存在 | `pageCount` + `content` 内 `[newpage]` 切分 | research §7.2 |
| `profile/all` 的 `works` / `works_count` | 不存在 | `Object.keys(illusts / manga / novels).length` | research §8 |
| 收藏 add 旧 form 形态 | 过时 | JSON 体 + `x-csrf-token` | research §11.4 |
| `page.trendingTags[].translatedName` / `.illustCount` | 不存在（实测键仅 `{tag,ids,trendingRate}`） | 译名取同响应 `tagTranslation[tag].zh`；`count` 无源字段，契约保留但恒缺席 | 2026-10-01 实机 |
| `/ajax/user/{id}?full=1` 的 `account` | 不存在（四种组合均无） | 无替代端点取他人 handle；`pixiv_id` 恒空串，前端隐藏 @handle 行 | 2026-10-01 实机 |
| `/ajax/ranking/novel` 的 `date` | 日文展示串，`prev_date`/`next_date` 恒 null | 后端 `normalizeYMD` 归一为 `yyyymmdd` | 2026-10-01 实机 |
| 搜索 `{word}` 直拼原文 | 非 ASCII → **HTTP 400** | `searchPath` 先 `percentEncode` 再拼路径 | 2026-10-01 实机 |
| `/ajax/search/users/{word}`（词在路径段） | 整体 **404** | 查询参数式 `/ajax/search/users?nick=&s_mode=&p=&i=` | 2026-11-17 实机 |
| 用户搜索页 `/search/user?word=` | **404** | 页面 URL 形态 `/search/users?nick=...`，数据走 ajax | 2026-11-17 实机 |
| `page.ranking.items[]` 为标量 id 数组 | 实为 `{id,rank}` 对象数组 | `itemsFromIDs` 兼容两种形态并带回 `rank` | 2026-10-01 实机 |
| `/ajax/top/manga` · `/ajax/top/novel` 含 `page.newPost` | manga 无新投稿字段；novel 字段名为 `page.newNovels` | `parseChannel` 优先 `newPost` 并兜底 `newNovels`；前端空板块隐藏 | 2026-12-03 实机 |

## 7. 已调研但未接入的端点

以代码 grep 为准（`internal/**` 无调用）。原因均为 V1 只读范围不需要；接入时补本文小节 + 用例。

| 端点 | 用途 | 未接入原因（V1） |
|---|---|---|
| `/ajax/user/{id}/profile/top` | 作者主页置顶 / 代表作 | 作者页只做资料 + 作品 tab，无置顶板块 |
| `/ajax/novel/series/{id}/content_titles` | 系列全部章节轻量目录 | 系列目录用 `series_content` 游标（自带标题 / 字数 / 时间），无需再调 |
| `/ajax/user/extra` | 登录用户菜单计数 | 自身信息走 `/ajax/user/self`；这些计数 V1 不展示 |
| `/ajax/user/{id}/novels/tags` | 作者的小说标签列表 | 作者页无标签筛选 |
| `/ajax/user/{uid}/bookmarks/sync_status` | 收藏同步状态 | 收藏列表直接读接口，无本地同步概念 |
| `/ajax/illusts / novels/bookmarks/rename_tag_progress` | 批量改收藏标签进度轮询 | V1 无改标签写操作 |
| `/ajax/street/access` | street 曝光上报 | 第三方客户端不做埋点 |
| `/rpc/index.php?mode=message_thread_unread_count`、`/rpc/notify_count.php?op=count_unread` | 通知未读角标 | V1 无通知 UI |
| `bookmark_new_illust.php`（页面） | 官方「已关注用户的新作品」 | 等价数据走 `/ajax/follow_latest/*` |
| `recommend/init` 的 `nextIds`（字段非端点） | 推荐后续候选池 | 相关推荐只取首批，不续取 |

## 8. 维护矩阵与排查流程

### 8.1 维护矩阵

「代码函数」为端点发起与解析的入口；「离线用例」为 Go 测试函数（§4.9 为文件级索引）；
「前端消费点」为 `frontend/src/api/browse.ts` 等封装（抓取管线消费点另注）。

| 端点 | 代码函数 | 离线用例 | 前端消费点 / 其它消费 |
|---|---|---|---|
| `/ajax/street/v2/main` | `feed.go` `HomeFeed`；`csrf.go` `WebContext` | `feed_test.go::TestParseStreetFlattensKinds` / `TestParseStreetMissingContents` | `browse.ts` `browseHomeFeed` |
| `/ajax/top/*`（含 mode=r18） | `channel.go` `Channel` / `channelPath` / `parseChannel` | `channel_test.go::TestParseChannelAssemblesSections` / `TestChannelPathSelectsServerR18Mode` / `TestParseChannelNormalizesNovelRankingDate` / `TestParseChannelReadsNovelNewNovelsFallback` | `browseChannel` / `BrowseChannelView`；`/tests/channel.html` |
| `/ajax/watch_list/*` | `watchlist.go` `Watchlist` / `parseWatchlist` | `watchlist_test.go::TestParseWatchlistMangaMapsThumbsAndOrder` / `TestParseWatchlistNovelUsesSeriesFields` / `TestParseWatchlistMissingOrEmpty` | `browse.ts` `browseWatchlist` |
| `/ajax/discovery/artworks` | `feed.go` `Discover` / `parseDiscover` | `feed_test.go::TestParseDiscoverMapsIDsInOrder` | `browse.ts` `browseDiscover` |
| `/ajax/follow_latest/*` | `feed.go` `FollowLatest` / `parseFollowLatest` | `feed_test.go::TestParseFollowLatestPaginationSemantics` / `TestParseFollowLatestNovelIndex` | `browse.ts` `browseFollowLatest` |
| `/ajax/search/artworks / novels/{word}` | `search.go` `Search` / `searchPath` / `parseSearch` | `search_test.go::TestSearchPathBuildsArtworksAndNovels` / `TestSearchPathPercentEncodesNonASCII` / `TestSearchPathUsersIRITierFilter` / `TestParseSearchArtworksAndNovels` / `TestParseSearchPreservesAvailableCounts` | `browse.ts`；`/tests/search-counts.html` |
| `/ajax/search/users?nick=` | `search.go` `UserSearch` / `userSearchPath` / `parseUserSearch`；绑定 `api/browse.go` `UserSearch` | `search_test.go::TestUserSearchPathBuildsAndValidates` / `TestParseUserSearchMapsUsersWorksPages` / `TestParseUserSearchMissingBody` | `browse.ts` `browseUserSearch` |
| `/ajax/illust/{id}` · `/ajax/novel/{id}`（计数批量） | `search.go` `WorkCounts` / `parseWorkCounts`（`work.go`） | `search_test.go::TestParseWorkCountsReadsThreeFields` | `browse.ts` `browseWorkCounts` |
| `/ranking.php?format=json` | `ranking.go` `Ranking` / `parseRankingIllust` | `ranking_test.go::TestValidateRankingModesTable` / `TestParseRankingIllustNextSemantics` / `TestParseRankingIllustReadsR18Flag` / `TestParseRankingDatesNormalizedToYYYMMDD` | `browse.ts` `browseRanking` |
| `/ajax/ranking/novel` | `ranking.go` `Ranking` / `parseRankingNovel` | `ranking_test.go::TestParseRankingNovelShapeAndLastPage` / `TestParseRankingEmptyOrMissingContents` | `browse.ts` `browseRanking` |
| `/ajax/illust/{id}` | `detail.go` `WorkDetailIllust`；`pixiv/api.go` `GetIllust` | `detail_test.go::TestParseIllustDetailFields` / `TestParseDetailMetadataNestedTagsAndCounts` / `TestParseDetailSeriesOrderUsesOrderField` | `browse.ts` `browseWorkDetail`；`internal/crawl` |
| `/ajax/illust/{id}/pages` | `detail.go` `WorkDetailIllust` / `parseIllustPages` | `detail_test.go::TestParseIllustPagesURLsAndFallback` | `browse.ts` `browseWorkDetail` |
| `/ajax/illust/{id}/ugoira_meta` | `detail.go` `parseUgoira`；`pixiv/api.go` `GetUgoiraMeta`；`ugoira` 管线 | `detail_test.go::TestParseUgoiraFramesAndMissingSrc` / `ugoira/ugoira_test.go::TestParsePlaybackURLPriority` / `ugoira/gif_test.go::TestEncodeGIFFromZipUsesFrameOrderDelaysAndDisposal` | `browse.ts` `browseUgoiraFrames` / `ImageViewer`；`internal/crawl` |
| `/ajax/novel/{id}` | `detail.go` `WorkDetailNovel`；`pixiv/api.go` `GetNovel` | `detail_test.go::TestParseNovelDetailFields` / `TestParseNovelEmbeddedImagesPrefersDisplayTier` | `browse.ts` `browseWorkDetail`；`internal/crawl` |
| `/ajax/illust / novel/{id}/recommend/init` | `detail.go` `Related` / `parseRelated` | `detail_test.go::TestParseRelatedAcceptsIllustsAndNovelsKeys` | `browse.ts` `browseRelated` |
| `/ajax/user/{id}?full=1` | `profile.go` `UserProfile` / `parseUserProfile` | `profile_test.go::TestParseUserProfileFields` | `browse.ts` `browseUserProfile` |
| `/ajax/user/{id}/profile/all` | `profile.go` `UserWorks`；`pixiv/api.go` `GetUserProfileAll` | `profile_test.go::TestParseProfileAllIDs` / `pixiv/api_test.go::TestParseProfileAll` / `TestProfileAndNestedSeriesIDs` | `browse.ts` `browseUserWorks`；`internal/crawl` |
| `/ajax/user/{id}/illusts / novels?ids[]=` | `profile.go` `UserWorks` / `parseUserWorksBatch` | `profile_test.go::TestParseUserWorksBatchShapes` / `TestOrderUserWorksBatch` / `TestUserWorksPagesSortedBeforeSlicing` | `browse.ts` `browseUserWorks`；本地 `order` 只影响排序/切片 |
| `/ajax/novel/series/{id}` | `series.go` `NovelSeries` / `parseNovelSeriesDetail`；`pixiv/api.go` `GetSeriesContentAll` | `series_test.go::TestParseNovelSeriesDetailCursorSemantics` / `pixiv/api_test.go::TestParseSeriesCover` | `browse.ts` `browseNovelSeries`；`internal/crawl` |
| `/ajax/novel/series_content/{id}` | `series.go` `NovelSeries` / `parseSeriesContents`；`pixiv/api.go` `GetSeriesContent` / `GetSeriesContentAll` | `series_test.go::TestParseNovelSeriesDetailCursorSemantics` / `pixiv/api_test.go::TestParseSeriesContent` / `TestMergeSeriesBatches` / `TestSeriesPageBoundaries` | `browse.ts` `browseNovelSeries`；`internal/crawl` |
| `/ajax/illusts / novels/comments/roots` | `comments.go` `WorkComments` / `parseCommentsRoots` | `comments_test.go::TestParseCommentsNextCursorSemantics` / `TestCommentsClosedEnvelopeAndBadRequestGate` | `browse.ts` `browseWorkComments` / `CommentsSection` |
| `/ajax/illusts / novels/comments/replies` | `comments.go` `CommentReplies` / `parseCommentsReplies` | `comments_test.go::TestParseCommentsNextCursorSemantics` | `browse.ts` `browseCommentReplies` |
| `/rpc/post_comment.php` · `/novel/rpc/post_comment.php` | `comments.go` `PostComment` / `PostStampComment` / `parsePublishedComment`；绑定 `Browse.CommentAdd` | `comments_test.go::TestCommentAddRequestShapesAndEncoding` / `TestCommentStampRequestShapesAndReply` / `TestParsePublishedCommentReadsBodyAndRequiresID` | `browse.ts` `browseCommentAdd` / `CommentsSection` / `CommentEmojiPicker`；`/tests/comments.html` |
| `/rpc_delete_comment.php` · `/novel/rpc_delete_comment.php` | `comments.go` `CommentDelete` / `commentDeleteRequest` | `comments_test.go::TestCommentDeleteRequestShapes` | —（无绑定方法，仅供在线用例清理） |
| `/ajax/user/{uid}/illusts / novels/bookmarks` | `bookmark.go` `BookmarkList` / `bookmarkListPath` | `bookmark_test.go::TestParseBookmarkListTotalAndNextSemantics` / `TestBookmarkRequestEncodingAndForms` | `browse.ts` `browseBookmarkList` / `BrowseAuthorView` |
| `/ajax/user/{uid}/illusts / novels/bookmark/tags` | `bookmark.go` `BookmarkTags` / `parseBookmarkTags` | `bookmark_test.go::TestParseBookmarkTagsGroupsAndEmptyNameKept` | `browse.ts` `browseBookmarkTags` |
| `/ajax/illusts / novels/bookmarks/add` | `bookmark.go` `BookmarkAdd` / `parseBookmarkAddID` | `bookmark_test.go::TestParseBookmarkAddIDBothResponseShapes` / `TestBookmarkWireFieldNamesCamelCase` | `browse.ts` `browseBookmarkAdd` |
| `/ajax/illusts/bookmarks/delete` | `bookmark.go` `BookmarkRemove` / `illustDeleteForm` | `bookmark_test.go::TestBookmarkRequestEncodingAndForms` | `browse.ts` `browseBookmarkRemove` |
| `/novel/bookmark_setting.php` | `bookmark.go` `BookmarkRemove` / `novelDeleteForm` | `bookmark_test.go::TestBookmarkRequestEncodingAndForms` | `browse.ts` `browseBookmarkRemove` |
| `/ajax/user/self` | `pixiv/csrf.go` `FetchSessionProbe` / `SessionCache.SelfUID`；`pixiv/api.go` `GetUserSelf` | `pixiv/csrf_test.go::TestParseSelfSuccess` / `TestParseSelfAnonymousAndStatus` / `TestSessionCacheUIDAndInvalidate` | 登录流程；浏览自 uid |
| `https://www.pixiv.net/`（`__NEXT_DATA__`） | `pixiv/csrf.go` `ParseNextDataToken` / `ParseRecaptchaPageConfig` / `FetchWebSessionContext` | `pixiv/csrf_test.go::TestParseNextDataToken` / `TestParseRecaptchaPageConfig` | street / 收藏 / 评论写操作；ADR 0055 |
| `i.pximg.net` 图片 | `imgproxy` `ServeHTTP` / `downloadWithRetry`；`pixiv/client.go` `DownloadBytes` | `imgproxy/*_test.go`；`pixiv/client_test.go::TestDownloadDoesNotForwardCredentials` / `TestDownloadWhitelist` | `pixiv-img` 协议（全前端 `<img>`） |
| `/bookmark_add.php` / `/rpc_group_setting.php` | `browse/follow.go` `SetUserFollow` / `userFollowRequest` / `validateUserFollowResponse`；`api/browse.go` `UserFollow` | `follow_test.go::TestUserFollowFormAndSuccessSignals` / `TestUserFollowRecaptchaGuidanceError` / `TestSetUserFollowValidation` / `api/browse_test.go` 关注分支 | `BrowseAuthorView` / `browseUserFollow` |

### 8.2 pixiv 侧变了怎么定位（5 步）

1. `./dev.ps1 test` 先跑离线套件；实机问题再用 `PIXIV_LIVE_PIXIV=1` 单独跑匿名对照。
2. 按 §8.1 矩阵跳到代码函数（发起 + 解析），确认失败发生在请求、状态码还是解析。
3. 用 research 文档对应章节核对响应字段与分页语义；必要时在浏览器 DevTools 复调一次端点
   （保持低频率）。
4. 修 `internal/pixiv/**` 或 `internal/browse/**` 的调用或解析（保持字段级容错：能兜底就兜底，
   不能兜底才报 Client 错误）。
5. 同批更新：本文对应小节 + §8.1 矩阵 + 对应用例；端点失效 / 参数语义变化回填 research，
   方法契约变化同步 SPEC §7。

## 契约变更（仅保留影响当前行为的记录）

| 日期 | 变更 | 依据 |
|---|---|---|
| 2026-10-01 | 搜索词必须 percent-encode（非 ASCII 直拼路径 400）；频道 `ranking.items` 为 `{id,rank}` 对象数组；热门标签译名取 `tagTranslation`；排行榜日期统一归一 `yyyymmdd` | 实机 |
| 2026-10-02 | 关闭评论区的作品 roots 恒 400（泛化文案、无专属标志）→ `{"comments":[],"disabled":true}` 信封 | 在线探针 |
| 2026-10-03 | 列表项不含点赞/收藏/浏览计数（novels 仅 `bookmarkCount`）；新增 `Browse.WorkCounts` 补取；频道 R-18 走独立 `mode=r18` 快照 | 实机 |
| 2026-10-06 | `Browse.UserWorks` 新增本地 `order`（asc/desc）与批内重排；端点请求串不变 | 实机 |
| 2026-10-19 | `readingTime` 单位为秒；小说详情展示发布时间（JST） | 实机 |
| 2026-10-30 | 搜索每页条数按端点区分（artworks 60 / novels 30）；新增 `users_iri` 收藏数档位过滤 | 实机 |
| 2026-11-15 | `seriesNavData` 话序字段是 `order`（非 `orderNumber`）；`seriesId > 0` 守卫 | 实机 |
| 2026-11-17 | 用户搜索改为查询参数式 `/ajax/search/users?nick=&s_mode=&p=&i=`；每页 10 人、页数由 total 推导；`works` 恒序列化 | 实机 + web bundle |
| 2026-12-03 | 频道最新投稿：manga 无字段，novel 为 `page.newNovels`；`newPost → newNovels` 兜底 | 实机 |
