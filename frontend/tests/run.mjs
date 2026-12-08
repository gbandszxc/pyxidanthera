// 验收页统一跑批：vite build 全部 tests/*.html → 本地 preview → headless Chrome --dump-dom 读取 <output>。
// 与 production-settings.mjs 同一套手法（生产编译 + 无头 Chrome），不启动桌面应用、不访问网络。
import { spawn } from "node:child_process";
import { mkdtemp, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { build, createServer, preview } from "vite";

const root = fileURLToPath(new URL("../", import.meta.url));
const testsDir = path.join(root, "tests");
const dev = process.argv.includes("--dev");
const only = process.argv.slice(2).filter((name) => name !== "--dev");
const pages = (await readdir(testsDir))
  .filter((name) => name.endsWith(".html"))
  .map((name) => name.slice(0, -".html".length))
  .filter((name) => !only.length || only.includes(name));
if (!pages.length) throw new Error("未找到验收页");

const temporary = await mkdtemp(path.join(tmpdir(), "pixiv-tests-"));
const outDir = path.join(temporary, "dist");
const chrome = process.env.CHROME_PATH || path.join(process.env.ProgramFiles || "C:/Program Files", "Google/Chrome/Application/chrome.exe");
let server;
try {
  let port;
  if (dev) {
    // 原验收流程：Vite dev 服务（dev.ps1 frontend）+ 新标签打开 tests/<name>.html。
    server = await createServer({ root, server: { host: "127.0.0.1", port: 0 }, logLevel: "error" });
    await server.listen();
    port = server.config.server.port;
  } else {
    await build({
      root,
      logLevel: "warn",
      build: { outDir, rollupOptions: { input: { index: path.join(root, "index.html"), ...Object.fromEntries(pages.map((name) => [name, path.join(testsDir, `${name}.html`)])) } } },
    });
    server = await preview({ root, build: { outDir }, preview: { host: "127.0.0.1", port: 0 } });
    port = server.httpServer.address().port;
  }
  const results = [];
  for (const name of pages) {
    const html = await new Promise((resolve, reject) => {
      const child = spawn(chrome, ["--headless", "--disable-gpu", "--no-first-run", "--no-sandbox", `--user-data-dir=${path.join(temporary, "chrome")}`, "--dump-dom", "--timeout=60000", "--virtual-time-budget=60000", `http://127.0.0.1:${port}/tests/${name}.html`], { timeout: 90000 });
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
