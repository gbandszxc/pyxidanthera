import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";

export default defineConfig({
  plugins: [
    vue({ template: { compilerOptions: { isCustomElement: (tag) => tag.startsWith("md-") } } }),
    {
      name: "pyxi-test-reload",
      // 测试入口不是 HMR 边界。Vite 默认会刷新所有客户端，打断桌面端正在等待的登录。
      handleHotUpdate({ file, modules, server }) {
        if (!file.startsWith(server.config.root + "/tests/") || !file.endsWith(".ts")) return;
        const pages = new Set<string>();
        for (const mod of modules) {
          server.moduleGraph.invalidateModule(mod);
          // 入口与页面同名；共享的 MyGo 桩由多个入口直接导入。
          for (const entry of [mod, ...mod.importers]) {
            const path = entry.url.split("?", 1)[0];
            if (/^\/tests\/[^/]+\.ts$/.test(path)) pages.add(path.replace(/\.ts$/, ".html"));
          }
        }
        for (const path of pages) server.ws.send({ type: "full-reload", path });
        return [];
      },
    },
  ],

  // 不吞掉宿主侧日志输出；环境变量只暴露 VITE_ 前缀（默认行为）。
  clearScreen: false,

  server: {
    // 固定端口：MyGo 窗口的 devUrl 指向这里，被占用时直接失败而非换端口。
    port: 9961,
    strictPort: true,
  },
});
