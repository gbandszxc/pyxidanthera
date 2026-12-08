/**
 * 高级 → 同步（WebDAV）IPC 封装：命令、返回类型与结构化错误。
 *
 * 动作直接使用当前草稿值：`config` 允许覆盖未保存的地址 / 用户名 / 密码 / 同步密码，
 * 不要求先点底部「保存」。凭据只随 config 或 settings_save 上行，永不出现在返回体里。
 */
import { isMyGo } from "./host";
import { Sync, type SyncConfigOverride as SyncConfigOverridePayload } from "../mygo";
import { mockSyncDownload, mockSyncTestConnection, mockSyncUpload } from "./devMock";

/** 同步范围：浏览历史 / 登录状态（含多账户）/ SauceNAO API Key。 */
export type SyncScope = "history" | "auth" | "saucenao";

/** 动作期的草稿覆盖；省略字段表示沿用已保存值，空串表示该动作不使用该凭据。 */
export interface SyncConfig {
  webdavUrl?: string;
  webdavUsername?: string;
  webdavPassword?: string;
  syncPassphrase?: string;
}

/** sync_test_connection：HTTP 状态可能缺失（如非 HTTP 层失败）。 */
export interface SyncTestResult {
  status: string;
  http_status?: number | null;
  /** 云端是否已有同步包（404 = 无备份；探测失败整体走 Err）。 */
  has_backup?: boolean;
  /** 备份时间：远端 Last-Modified 原文（HTTP 日期，可用 `Date` 解析）。 */
  backup_time?: string | null;
}

/** 测试连接成功后的云端备份回显（会话级；`time` 为可被 `Date` 解析的字符串）。 */
export interface SyncBackupInfo {
  has: boolean;
  time: string | null;
}

/** sync_upload：bytes 为上传负载字节数。 */
export interface SyncUploadResult {
  exported_at: string;
  bytes: number;
  history_count: number;
  account_count: number;
  /** 本次上传是否携带 SauceNAO API Key（只回布尔，不回显值）。 */
  saucenao_included: boolean;
}

/** sync_download：导入计数 + 当前账户 / 登录态是否被云端覆盖。 */
export interface SyncDownloadResult {
  exported_at: string;
  history_imported: number;
  accounts_imported: number;
  active_changed: boolean;
  auth_changed: boolean;
  /** 本次恢复是否把云端的 SauceNAO API Key 写入了本机设置（只回布尔，不回显值）。 */
  saucenao_restored: boolean;
}

/**
 * 会话级动作回执（不持久化）：错误文案、成功摘要与发生时间。
 * 由 SettingsPanel 持有，切到二级页 / 返回菜单都保留，关闭设置即复位。
 */
export interface SyncStatus {
  kind: "success" | "error";
  text: string;
  at: number;
}

/** 下载导入历史后广播：浏览历史页监听后回到第 1 页重拉（同维护清理事件模式）。 */
export const HISTORY_RESTORED_EVENT = "pixiv-tool:history-restored";

/** 前端 camelCase 草稿 → 生成客户端要求的 snake_case 覆盖对象；未提供的键省略（= 沿用已保存值）。 */
function toOverride(config?: SyncConfig): SyncConfigOverridePayload | null {
  if (!config) return null;
  const override: SyncConfigOverridePayload = {};
  if (config.webdavUrl !== undefined) override.webdav_url = config.webdavUrl;
  if (config.webdavUsername !== undefined) override.webdav_username = config.webdavUsername;
  if (config.webdavPassword !== undefined) override.webdav_password = config.webdavPassword;
  if (config.syncPassphrase !== undefined) override.sync_passphrase = config.syncPassphrase;
  return override;
}

export async function syncTestConnection(config?: SyncConfig): Promise<SyncTestResult> {
  if (!isMyGo()) return mockSyncTestConnection(config);
  return Sync.testConnection(toOverride(config));
}

export async function syncUpload(scopes: SyncScope[], config?: SyncConfig): Promise<SyncUploadResult> {
  if (!isMyGo()) return mockSyncUpload(scopes, config);
  return Sync.upload(scopes, toOverride(config));
}

export async function syncDownload(scopes: SyncScope[], config?: SyncConfig): Promise<SyncDownloadResult> {
  if (!isMyGo()) return mockSyncDownload(scopes, config);
  return Sync.download(scopes, toOverride(config));
}
