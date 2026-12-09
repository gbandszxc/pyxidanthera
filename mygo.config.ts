import type { Config } from "mygo-cli";

// mygo.config.ts 位于仓库根，而 mygo-cli 装在 frontend/ 下；这里只用类型导入
//（Bun 求值配置时会擦除它），避免根目录解析不到运行时包。

// 自动更新的发布位置：tag 形如 v<版本>，更新清单放在该 Release 的资产里。
const UPDATER_GITHUB = "gbandszxc/pixiv-tool";

// updates.publicKey 必须是合法的 Ed25519 公钥（base64 的 32 字节）：mygo 在加载
// 配置时就校验它，占位值也必须能解析，否则没有私钥的构建会直接失败。
//
// 待办（用户操作）：在本机执行 `go tool mygo keygen`，把生成的 mygo-update.pub
// 内容替换到这里；私钥 mygo-update.key 存进 CI secret MYGO_UPDATER_PRIVATE_KEY。
// 在替换之前，构建仍可正常产出安装包，只是不写更新归档/清单（没有私钥时
// `mygo build` 本来就不签名更新）；一旦 CI 里注入了私钥而这里的公钥还是占位值，
// 构建会以「签名密钥与 updates.publicKey 不匹配」失败——这正是提醒你填公钥。
const UPDATER_PUBLIC_KEY = "cGl4aXYtdG9vbC11cGRhdGVyLXBsYWNlaG9sZGVyISE=";

// CI 用 docs/releases/*.md 临时拼出单文件 CHANGELOG.md（MyGo 的 updates.changelog
// 只认单文件多章节），通过该环境变量把路径传进来；本地构建不设置时保持默认：
// 只读仓库根的 CHANGELOG.md（不存在就不带发布说明）。
const updaterChangelog = process.env.MYGO_UPDATER_CHANGELOG;

const config = {
  name: "Pixiv Tool",
  // 已发布的文件以 slug 命名；发布后不要再改，否则 Linux 更新会留下旧可执行文件。
  slug: "pixiv-tool",
  identifier: "com.pixivtool.desktop",
  version: "1.3.11",
  icon: "resources/icon.png",
  main: ".",
  out: "build",
  // 前端源码在 frontend/ 子目录，生成的客户端显式指到它的 src 下。
  bindings: "frontend/src/mygo.ts",
  devUrl: "http://localhost:9961",
  devCommand: "bun run --cwd frontend dev",
  buildCommand: "bun run --cwd frontend build",
  frontendDist: "frontend/dist",
  updates: {
    publicKey: UPDATER_PUBLIC_KEY,
    github: UPDATER_GITHUB,
    ...(updaterChangelog ? { changelog: updaterChangelog } : {}),
  },
} satisfies Config;

export default config;
