# 待办与遗留事项

> 迁移到 MyGo 1.0 后的收尾清单。完成一项删除一项；不在此记录已完成的实现细节（见 `docs/SPEC.md` 与 `docs/adr/`）。

## 发版前必须完成

- [ ] **签名密钥**：`go tool mygo keygen` 生成密钥对；把 `mygo-update.pub` 的内容填入 `mygo.config.ts` 的 `UPDATER_PUBLIC_KEY`（当前为占位值）；私钥用 `gh secret set MYGO_UPDATER_PRIVATE_KEY < mygo-update.key` 存入仓库 secret。**私钥丢失会导致已安装版本永远无法再自动更新**，需离线保管。
- [ ] **版本号**：把 `mygo.config.ts` 的 `version` 从 `1.3.11` 改为 `1.4.0`，并确认 `docs/releases/1.4.0.md` 内容。
- [ ] **发布说明**：签名发版前 `docs/releases/<版本>.md` 必须存在（CI 在配置了 `MYGO_UPDATER_PRIVATE_KEY` 时会强制校验）。
- [ ] **Windows 旧版迁移**：旧版是 MSI、新版是 NSIS，旧版无法自动更新；README 与发版说明已写明「卸载旧版后安装新包，数据与登录态自动沿用」。发布后手动走一遍该路径（安装态数据固定在 `%LOCALAPPDATA%\pixiv-tool`）。
- [ ] **发布后验证更新链路**：用测试签名 key 发一个版本，确认「检查更新 → 下载（签名校验、增量）→ 重启」全流程；确认无密钥发布的包提示「不支持应用内更新」。

## 尚未实测的行为

- [ ] macOS 与 Linux 实机启动（开发机仅有 Windows）。
- [ ] Windows 原生菜单：Alt 唤出、设置 / 检查更新 / 退出各项点击。
- [ ] 系统通知内容（翻译等待确认提醒）。
- [ ] 目录选择框与图片选择框（`App.PickDirectory` / `App.PickImageFile`）。
- [ ] 关注流程的 reCAPTCHA 铸 token（铸造窗已改为可见且不抢焦点，需真实触发一次）。
- [ ] 真实模型端点的三协议对话（本机端点当时返回 404；需在可用端点验证 Chat Completions / Responses / Anthropic 各一轮工具调用）。
- [ ] `dev` 模式的 HMR（9961 被另一份 checkout 占用，未实测）。

## 已知边界差异与风险（相对 Rust 版）

- [ ] **维护页对 junction 子路径解析失败**：`internal/api/maintenance.go` 用 `filepath.EvalSymlinks`，当用户把 `data` 做成目录联接时对其子路径报「找不到路径」；Rust 的 `canonicalize` 经句柄解析可成功。仅影响手动 junction 场景，正常安装不复现。评估改用 Windows 句柄解析（`GetFinalPathNameByHandle`）。
- [ ] **`pixiv-download` 协议无根目录限制**：与 Rust 行为一致（仅扩展名白名单），受信页面可读取任意本地 jpg/png/webp/gif；未受信页面无法外泄（无 CORS、响应只能是图片）。纵深防御建议：收紧为「输出目录或数据库已登记路径」。
- [ ] **孤儿凭据条目**：`accounts.json` 未登记的 `u-<id>.pixiv-tool.cookies`（本机 28 条）不会被迁移或清理（Rust 同样如此）。如需清理可加维护入口。
- [ ] **`startup-viewer` 验收页失败（迁移前既有）**：`ImageViewer.vue` 在 `ctrlKey` 判断之前无条件 `preventDefault()`，与测试「Ctrl 滚轮不抢占缩放」冲突。属既有产品行为变更，单独评估。
- [ ] **`help-tooltips` 验收页在无头 Chrome 下偶发失败（迁移前既有）**：popover 时序 flaky，产品与测试相对基线零 diff。

## 可选改进

- [ ] 设置界面按需改为 MyGo 原生绘制（当前设置仍为 Web，原生仅菜单）。
- [ ] `internal/api` 的 `MYGO_GENERATE` 桩绑定分支与 `WithTasksWindowSource(func() *mygo.Window)`：降低生成绑定客户端时的窗口时序耦合。

## 评估记录

### LLM 客户端选型（2026-12-09）

- **结论：暂时保持自写，不替换。**
- 现状：`internal/llm` 自写三协议请求编码、SSE 流式解码、工具调用分片合并、空闲看门狗、错误分类与脱敏，并与 Rust/Rig 的行为逐字对齐（`max_tokens` 按模型择一、Responses 推理项回放、Anthropic `redacted_thinking` / `pause_turn`、opencode 会话头）。
- 候选与判断：
  - 官方 `openai/openai-go`（Chat Completions + Responses + 流式）与 `anthropics/anthropic-sdk-go`（Messages + thinking blocks）成熟，可替换传输与 SSE 解析。
  - `cloudwego/eino`、`tmc/langchaingo` 等框架自带事件模型与生命周期，与现有 Agent 运行层冲突。
  - 网关类 Go 项目（如 `Wei-Shaw/sub2api`，Gin + PostgreSQL + Redis，LGPL-3.0）是服务端网关而非客户端 SDK，许可与裁剪成本都不合适。
- 保持自写的理由：
  1. 三协议统一事件流是前后端与 Agent 内核的契约，任何 SDK 都不提供，适配层仍需自写。
  2. 与 Rig 0.45 对齐的方言（输出上限字段按模型择一、Responses `include: reasoning.encrypted_content` 与推理项回放、无签名 thinking 归一、停止原因映射）官方 SDK 不覆盖。
  3. 空闲看门狗、脱敏、opencode 会话头与非标准网关容错都是项目特有需求。
  4. 替换需重跑并对齐 80 个 `internal/llm` 测试、26 包全仓测试与 14 个翻译端到端用例，收益不足以抵消回归风险。
- 若将来要替换：采用混合方案——先用 httptest 夹具锁定 wire 行为，再仅用官方 SDK 替换请求构造与 SSE 帧解析，事件归一与方言层保留自写；届时新开 ADR 修订 0058。
