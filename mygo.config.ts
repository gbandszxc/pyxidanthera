import type { Config } from "mygo-cli";
import { statSync } from "node:fs";
import { join } from "node:path";

// mygo.config.ts 位于仓库根，而 mygo-cli 装在 frontend/ 下；这里只用类型导入
//（Bun 求值配置时会擦除它），避免根目录解析不到运行时包。

// 自动更新的发布位置：tag 形如 v<版本>，更新清单放在该 Release 的资产里。
const UPDATER_GITHUB = "gbandszxc/pyxidanthera";

// Ed25519 公钥随应用分发。MyGo 优先从环境变量取私钥，本机 Windows 可直接用 keygen 的默认文件。
const UPDATER_PUBLIC_KEY = "Lyl9YTCm7ZlYRrmcZ8AWrawLcwmtbjzUmF2NixIvG/I=";
const updaterKeyFromEnv = Boolean(process.env.MYGO_UPDATER_PRIVATE_KEY);
const defaultLocalUpdaterKey = process.platform === "win32" && process.env.APPDATA
  ? join(process.env.APPDATA, "mygo", "update-keys", "mygo-update.key")
  : undefined;
const localUpdaterKey = !updaterKeyFromEnv && process.env.GITHUB_ACTIONS !== "true" && defaultLocalUpdaterKey
  && statSync(defaultLocalUpdaterKey, { throwIfNoEntry: false })?.isFile()
  ? defaultLocalUpdaterKey
  : undefined;

// CI 用 docs/releases/*.md 临时拼出单文件 CHANGELOG.md（MyGo 的 updates.changelog
// 只认单文件多章节），通过该环境变量把路径传进来；本地构建不设置时保持默认：
// 只读仓库根的 CHANGELOG.md（不存在就不带发布说明）。
const updaterChangelog = process.env.MYGO_UPDATER_CHANGELOG;
const macosSigningIdentity = process.env.PYXI_MACOS_SIGNING_IDENTITY;
const macosNotaryProfile = process.env.PYXI_MACOS_NOTARY_PROFILE;
const macosNotaryKeychain = process.env.PYXI_MACOS_NOTARY_KEYCHAIN;

const config = {
  name: "pyxidanthera",
  windows: { displayName: "Pyxidanthera" },
  // 新版使用独立的发行 slug 与系统标识，旧数据由首次启动导入（ADR 0062）。
  slug: "pyxidanthera",
  identifier: "com.pyxidanthera.desktop",
  version: "2.0.0",
  icon: "resources/icon.png",
  main: ".",
  out: "build",
  // 前端源码在 frontend/ 子目录，生成的客户端显式指到它的 src 下。
  bindings: "frontend/src/mygo.ts",
  devUrl: "http://localhost:9961",
  devCommand: "bun run --cwd frontend dev",
  buildCommand: "bun run --cwd frontend build",
  frontendDist: "frontend/dist",
  ...(macosSigningIdentity ? {
    macos: {
      signingIdentity: macosSigningIdentity,
      ...(macosNotaryProfile ? {
        notarize: { keychainProfile: macosNotaryProfile, keychain: macosNotaryKeychain },
      } : {}),
    },
  } : {}),
  // 无签名归档的构建不注入更新源，否则更新器会去请求不存在的清单。
  ...(updaterKeyFromEnv || localUpdaterKey ? {
    updates: {
      publicKey: UPDATER_PUBLIC_KEY,
      github: UPDATER_GITHUB,
      ...(localUpdaterKey ? { privateKey: localUpdaterKey } : {}),
      ...(updaterChangelog ? { changelog: updaterChangelog } : {}),
    },
  } : {}),
} satisfies Config;

export default config;
