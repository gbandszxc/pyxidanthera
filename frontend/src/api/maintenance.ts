import { Maintenance } from "../mygo";
import { isMyGo } from "./host";

export type CacheKind = "translation" | "images";
export interface StorageUsage { path: string; bytes: number; files: number }
export interface MaintenanceInfo { translation: StorageUsage; images: StorageUsage; logs: StorageUsage }
// 浏览器验收只用内存数据，不接触用户文件。
const mock: MaintenanceInfo = {
  translation: { path: "D:\\Pyxidanthera\\data\\translations", bytes: 2097152, files: 12 },
  images: { path: "D:\\Pyxidanthera\\data\\cache\\img", bytes: 132120576, files: 240 },
  logs: { path: "D:\\Pyxidanthera\\data\\logs", bytes: 8388608, files: 2 },
};
let mockLogs = '[WARN] 翻译服务错误：{"code":"1301","message":"内容审核拒绝"}';
export async function getMaintenanceInfo(): Promise<MaintenanceInfo> {
  return isMyGo() ? (Maintenance.info() as Promise<MaintenanceInfo>) : structuredClone(mock);
}
export async function readLogs(): Promise<string> { return isMyGo() ? Maintenance.readLogs() : mockLogs; }
export async function clearCache(kind: CacheKind): Promise<void> {
  if (isMyGo()) await Maintenance.clearCache(kind);
  else { mock[kind].bytes = 0; mock[kind].files = 0; }
  if (kind === "translation") window.dispatchEvent(new Event("pyxi:translation-cache-cleared"));
}
export async function clearLogs(): Promise<void> {
  if (isMyGo()) await Maintenance.clearLogs();
  else { mock.logs.bytes = 0; mock.logs.files = 0; mockLogs = ""; }
}
