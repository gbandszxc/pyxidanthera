/**
 * 应用更新检查宿主调用：对应 Update 绑定服务（check / download / cancel / install / openDirectory）。
 */
import { Channel } from "mygo-runtime";
import { Update, type UpdateProgress as UpdateProgressPayload } from "../mygo";

/** check_app_update 返回体（snake_case，与 Go 契约一致）。 */
export interface UpdateCheckInfo {
  has_update: boolean;
  current_version: string;
  latest_version: string;
  release_url: string;
  platform: string;
  package_type: string | null;
}

/** `Update.Download` 通道载荷（即生成客户端导出的 UpdateProgress）。 */
export type UpdateProgress = UpdateProgressPayload;

export interface UpdateDownloadResult {
  path: string;
  package_type: string;
}

/** 检查应用更新；失败时方法 reject，由调用方用 errorMessage() 归一化展示。 */
export async function checkAppUpdate(): Promise<UpdateCheckInfo> {
  return Update.check();
}

export function downloadAppUpdate(version: string, onProgress: (value: UpdateProgress) => void) {
  const progress = new Channel<UpdateProgress>(onProgress);
  return Update.download(version, progress);
}
export function cancelAppUpdate() { return Update.cancel(); }
export function installAppUpdate() { return Update.install(); }
export function openUpdateDirectory() { return Update.openDirectory(); }
