# 待办与遗留事项

> 迁移到 MyGo 1.0 后的收尾清单。完成一项删除一项；不在此记录已完成的实现细节（见 `docs/SPEC.md` 与 `docs/adr/`）。

## 发版前必须完成

- [ ] **离线备份签名私钥**：维护者备份 `%APPDATA%\mygo\update-keys\mygo-update.key`；公钥和 GitHub Actions Secret `MYGO_UPDATER_PRIVATE_KEY` 已配置。
- [ ] **关注流程的 reCAPTCHA 验收**：使用测试作者真实触发一次，验证可见窗口不抢焦点、挑战完成后正常继续关注。

## 发布后验证

- [ ] **Windows 旧版迁移**：在隔离环境中卸载旧 MSI、安装 1.4.0 NSIS，验证历史、译文、设置与登录态沿用。数据目录固定在 `%LOCALAPPDATA%\pixiv-tool`。
- [ ] **GitHub 更新链路**：用已发布的签名版本验证「检查更新 → 下载安装 → 重启」。首个 MyGo 签名版本只有完整归档，增量要用两个签名版本验证。Windows 已完成本地构建验签及无签名包提示检查，增量和完整归档回退已有 MyGo 离线测试覆盖。

## 尚未实测的行为

- [ ] macOS 与 Linux 实机启动。Windows 已交叉构建 macOS arm64 应用与 Linux amd64 deb / rpm。
- [ ] 翻译等待确认的系统通知横幅展示。端到端用例已核对触发和文案，Windows 已接受对应测试通知。
- [ ] 可用模型端点的 Responses / Anthropic 工具往返。本机端点已通过 Chat Completions，Responses 请求遭遇传输错误，Anthropic 遭遇协议错误。

## 已知边界差异与风险（相对 Rust 版）

- [ ] **旧版未登记凭据条目**：系统凭据库可能由多个工作区共用，当前 `accounts.json` 无法证明条目已无主。人工清理前需核对其他工作区与安装版的账号索引。

## 可选改进

- [ ] 设置界面按需改为 MyGo 原生绘制（当前设置仍为 Web，原生仅菜单）。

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
