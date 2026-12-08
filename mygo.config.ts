import type { Config } from "mygo-cli";

// mygo.config.ts 位于仓库根，而 mygo-cli 装在 frontend/ 下；这里只用类型导入
//（Bun 求值配置时会擦除它），避免根目录解析不到运行时包。
const config = {
  name: "Pixiv Tool",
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
} satisfies Config;

export default config;
