import config from "../mygo.config";

/** MyGo 遇到下一个二级标题就停止读取。保留 GitHub 正文，在更新清单中下移标题层级。 */
export function updaterChangelog(version: string, notes: string): string {
  const body = notes.trim().replace(/^(#{2,5}) /gm, "#$1 ");
  return `## ${version}\n\n${body}\n`;
}

if (import.meta.main) {
  const { VERSION: version, MYGO_UPDATER_CHANGELOG: output } = process.env;
  if (!version || version !== config.version) {
    throw new Error(`发布版本 ${version} 与 mygo.config.ts 中的 ${config.version} 不一致`);
  }
  if (!output) throw new Error("未设置 MYGO_UPDATER_CHANGELOG");
  const source = Bun.file(`docs/releases/${version}.md`);
  // validate 已拒绝缺少发布说明的签名构建。未启用更新时仍允许只发安装程序。
  if (await source.exists()) {
    await Bun.write(output, updaterChangelog(version, await source.text()));
  }
}
