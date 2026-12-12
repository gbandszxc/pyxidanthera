import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmdirSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { updaterChangelog } from "./release-notes";

const root = resolve(import.meta.dir, "..");

test("更新说明只保留一个版本分界，包含全部正文和子章节", () => {
  for (const eol of ["\n", "\r\n"]) {
    const notes = ["本次更新", "", "## 优化", "### 长篇翻译", "- 保留正文中的 ## 和版本号", "## 修复", "- 最后一项"];
    const changelog = updaterChangelog("2.0.1", notes.join(eol));
    expect(changelog.match(/^## .+$/gm)).toEqual(["## 2.0.1"]);
    expect(changelog.trim().split(/\r?\n/).slice(2)).toEqual([
      "本次更新", "", "### 优化", "#### 长篇翻译", "- 保留正文中的 ## 和版本号", "### 修复", "- 最后一项",
    ]);
  }
});

test("发行矩阵中每个目标只构建一次，通用包使用 Intel 运行器", () => {
  const raw = readFileSync(join(root, ".github/workflows/release.yml"), "utf8");
  const { jobs } = Bun.YAML.parse(raw) as {
    jobs: { build: { "runs-on": string; strategy: { matrix: { include: { os: string; targets: string }[] } } } };
  };
  expect(jobs.build["runs-on"]).toBe("${{ matrix.os }}");
  const targets: string[] = [];
  for (const { os, targets: list } of jobs.build.strategy.matrix.include) {
    for (const target of list.split(",")) {
      targets.push(target);
      if (target === "darwin/universal") expect(os).toMatch(/^macos-\d+-intel$/);
      if (target.startsWith("windows/")) expect(os).toStartWith("windows-");
      if (target.startsWith("linux/")) expect(os).toStartWith("ubuntu-");
    }
  }
  expect(targets.sort()).toEqual([
    "darwin/arm64", "darwin/universal", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64",
  ]);
});

test("更新签名只在 Windows 本机且没有显式密钥时使用默认文件", () => {
  // 在隔离进程求值实际配置。子进程只输出两个布尔值，无需读取文件内容或签名。
  const dir = mkdtempSync(join(tmpdir(), "pyxi-config-"));
  const keys = join(dir, "mygo", "update-keys");
  const key = join(keys, "mygo-update.key");
  const probe = `
    import config from "./mygo.config.ts";
    import { join } from "node:path";
    const expected = join(process.env.APPDATA, "mygo", "update-keys", "mygo-update.key");
    console.log(JSON.stringify([!!config.updates, config.updates?.privateKey === expected]));
  `;
  mkdirSync(keys, { recursive: true });
  try {
    for (const kind of ["missing", "directory", "file"]) {
      if (kind === "directory") mkdirSync(key);
      if (kind === "file") writeFileSync(key, "");
      try {
        for (const ci of [false, true]) {
          for (const explicit of [false, true]) {
            const child = Bun.spawnSync([process.execPath, "--no-env-file", "-e", probe], {
              cwd: root,
              env: {
                APPDATA: dir,
                GITHUB_ACTIONS: String(ci),
                MYGO_UPDATER_PRIVATE_KEY: explicit ? "test-only" : "",
              },
            });
            expect(child.exitCode).toBe(0);
            const local = process.platform === "win32" && kind === "file" && !ci && !explicit;
            expect(JSON.parse(child.stdout.toString())).toEqual([explicit || local, local]);
          }
        }
      } finally {
        if (kind === "directory") rmdirSync(key);
        if (kind === "file") unlinkSync(key);
      }
    }
  } finally {
    rmdirSync(keys);
    rmdirSync(join(dir, "mygo"));
    rmdirSync(dir);
  }
}, 20_000);
