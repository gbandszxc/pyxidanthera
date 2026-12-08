import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";

export default defineConfig({
  plugins: [vue({ template: { compilerOptions: { isCustomElement: (tag) => tag.startsWith("md-") } } })],

  // 不吞掉宿主侧日志输出；环境变量只暴露 VITE_ 前缀（默认行为）。
  clearScreen: false,

  server: {
    // 固定端口：MyGo 窗口的 devUrl 指向这里，被占用时直接失败而非换端口。
    port: 9961,
    strictPort: true,
  },
});
