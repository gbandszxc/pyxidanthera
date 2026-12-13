// 验收页使用同一套发现、运行和清理逻辑。默认验证生产产物与入口 CSP，--dev 使用 Vite 开发服务。
import { spawn } from "node:child_process";
import { mkdtemp, readdir, readFile, rm } from "node:fs/promises";
import { createServer as createNetServer } from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { build, createServer, preview } from "vite";

/** Vite 把 port 0 当作未设置而回落默认端口（dev 5173 / preview 4173），且只在 EADDRINUSE 时换端口。
 *  这两个端口落在 Windows 保留段（netsh excludedportrange）时直接 EACCES，所以先向系统申请空闲端口再显式交给 Vite。 */
async function freePort() {
  const probe = createNetServer();
  await new Promise((resolve, reject) => { probe.once("error", reject); probe.listen(0, "127.0.0.1", resolve); });
  const { port } = probe.address();
  await new Promise((resolve) => probe.close(resolve));
  return port;
}

const root = fileURLToPath(new URL("../", import.meta.url));
const testsDir = path.join(root, "tests");
const dev = process.argv.includes("--dev");
const only = process.argv.slice(2).filter((name) => name !== "--dev");
const pages = (await readdir(testsDir))
  .filter((name) => name.endsWith(".html"))
  .map((name) => name.slice(0, -".html".length))
  .filter((name) => !only.length || only.includes(name));
const missing = only.filter((name) => !pages.includes(name));
if (missing.length) throw new Error(`未知验收页：${missing.join(", ")}`);
if (!pages.length) throw new Error("未找到验收页");

const temporary = await mkdtemp(path.join(tmpdir(), "pixiv-tests-"));
const outDir = path.join(temporary, "dist");
const chrome = process.env.CHROME_PATH || path.join(process.env.ProgramFiles || "C:/Program Files", "Google/Chrome/Application/chrome.exe");
let server;
try {
  if (dev) {
    server = await createServer({ root, server: { host: "127.0.0.1", port: await freePort(), strictPort: true }, logLevel: "error" });
    await server.listen();
  } else {
    await build({
      root,
      logLevel: "warn",
      build: { outDir, rollupOptions: { input: { index: path.join(root, "index.html"), ...Object.fromEntries(pages.map((name) => [name, path.join(testsDir, `${name}.html`)])) } } },
    });
    // 测试入口与正式入口不同，给所有验收页面施加同一策略，尤其是翻译设置中的动态内容。
    const index = await readFile(path.join(outDir, "index.html"), "utf8");
    const policy = index.match(/http-equiv="Content-Security-Policy" content="([^"]+)"/i)?.[1];
    if (!policy) throw new Error("生产入口缺少内容安全策略");
    server = await preview({
      root, build: { outDir },
      preview: { host: "127.0.0.1", port: await freePort(), strictPort: true, headers: { "Content-Security-Policy": policy } },
    });
  }
  const { port } = server.httpServer.address();
  const results = [];
  for (const name of pages) {
    const html = await new Promise((resolve, reject) => {
      const child = spawn(chrome, ["--headless", "--disable-gpu", "--no-first-run", `--user-data-dir=${path.join(temporary, "chrome")}`, "--dump-dom", "--timeout=60000", "--virtual-time-budget=60000", `http://127.0.0.1:${port}/tests/${name}.html`], { timeout: 90000 });
      let output = "";
      child.stdout.on("data", (data) => { output += data; });
      child.stderr.resume();
      child.on("error", reject);
      child.on("close", (code) => code === 0 ? resolve(output) : reject(new Error(`Chrome 退出码 ${code}`)));
    });
    const result = html.match(/<output id="[^"]+"[^>]*>([\s\S]*?)<\/output>/)?.[1]?.replace(/<[^>]+>/g, "") || "无结果";
    results.push({ name, result });
    console.log(`${result.startsWith("PASS") ? "PASS" : "FAIL"}  ${name}: ${result.slice(0, 180)}`);
  }
  const failed = results.filter((item) => !item.result.startsWith("PASS"));
  console.log(`\n汇总：${results.length - failed.length}/${results.length} 通过${failed.length ? `，失败：${failed.map((item) => item.name).join(", ")}` : ""}`);
  if (failed.length) process.exitCode = 1;
} finally {
  if (server) { if (dev) await server.close(); else await new Promise((resolve) => server.httpServer.close(resolve)); }
  if (path.dirname(temporary) !== path.resolve(tmpdir()) || !path.basename(temporary).startsWith("pixiv-tests-")) throw new Error("临时目录越界，拒绝清理");
  await rm(temporary, { recursive: true, force: true });
}
