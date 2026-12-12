import { assert, check } from "./assert";
import { createApp, createVNode, nextTick, ref } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import Dialog from "../src/components/settings/SettingsDialog.vue";
import { useSettingsStore } from "../src/stores/settings";
import { installMyGoStub, type MyGoStub } from "./mygo-stub";
import zhCN from "../src/locales/zh-CN";
import enUS from "../src/locales/en-US";
import "../src/styles/main.css";
import "../src/material";

const wait = (ms = 40) => new Promise(resolve => setTimeout(resolve, ms));
const settle = async () => { await nextTick(); await wait(); };
const until = async (check: () => boolean, message: string) => { const end = Date.now() + 5000; while (!check()) { assert(Date.now() < end, message); await wait(20); } };
const pinia = createPinia();
const settings = useSettingsStore(pinia);
const i18n = createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN, "en-US": enUS } });
const info = {
  translation: { path: "D:\\很长的项目目录与用户名\\Pyxidanthera\\data\\translations", bytes: 2048, files: 2 },
  images: { path: "D:\\很长的项目目录与用户名\\Pyxidanthera\\data\\cache\\img", bytes: 1048576, files: 4 },
  logs: { path: "D:\\很长的项目目录与用户名\\Pyxidanthera\\data\\logs", bytes: 8192, files: 2 },
};
let log = '[WARN] 翻译服务流内错误：{"code":"1301","message":"内容审核拒绝"}';
let reads = 0, clears = 0, copies = "", fail = false, cacheBusy = false;
let settingsReads = 0;
let saveGate = Promise.resolve();
const stub: MyGoStub = installMyGoStub(async (method, args) => {
  if (method === "Settings.Get") { settingsReads++; return { ...settings.settings, output_dir: "D:/mock" }; }
  if (method === "Settings.Save") return saveGate;
  if (method === "Maintenance.Info") return structuredClone(info);
  if (method === "Maintenance.ReadLogs") { reads++; if (fail) throw "模拟日志读取失败"; return log; }
  if (method === "Maintenance.ClearCache") { if (cacheBusy) throw "小说翻译正在进行，请完成后再清理"; clears++; const kind = args[0] as "translation" | "images"; info[kind].bytes = 0; info[kind].files = 0; return {}; }
  if (method === "Maintenance.ClearLogs") { clears++; log = ""; info.logs.bytes = 0; return {}; }
  return {};
});
Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: async (path: string) => { copies = path; } } });
const show = ref(false);
createApp({ render: () => createVNode(Dialog, { show: show.value, "onUpdate:show": (value: boolean) => { show.value = value; } }) }).use(pinia).use(i18n).mount("#app");
async function verifySaves() {
  const dialog = document.querySelector<HTMLDialogElement>(".settings-dialog")!;
  const save = dialog.querySelector<HTMLButtonElement>(".settings-dialog-footer md-filled-button")!;
  const cancel = dialog.querySelector<HTMLButtonElement>(".settings-dialog-footer md-text-button")!;
  const saves = () => stub.calls.filter(call => call.method === "Settings.Save");
  const download = [...dialog.querySelectorAll<HTMLElement>(".settings-nav-item")].find(el => el.textContent === "下载")!;
  download.click();
  await nextTick();
  const field = dialog.querySelector<HTMLElement & { value: string; error: boolean }>("#max-wait")!;
  const edit = (value: string) => {
    field.value = value;
    field.dispatchEvent(new Event("input", { bubbles: true }));
  };
  for (const value of ["", "0", "29", "86401", "30.5"]) {
    edit(value);
    save.click();
    await settle();
    assert(field.error && dialog.open && !saves().length, `非法等待秒数 ${value} 应就地报错且不写入`);
  }
  const original = settings.settings.max_wait_seconds;
  for (const [index, seconds] of [30, 86400].entries()) {
    let finish!: () => void;
    saveGate = new Promise((resolve, reject) => {
      finish = () => index ? resolve() : reject(new Error("模拟保存失败"));
    });
    edit(String(seconds));
    // 同步连点时 DOM 尚未来得及禁用，处理器也必须防重入。
    save.click(); save.click(); cancel.click();
    await nextTick();
    dialog.dispatchEvent(new Event("cancel", { cancelable: true }));
    dialog.querySelector<HTMLElement>(".settings-dialog-header md-icon-button")!.click();
    dialog.click();
    await settle();
    assert(dialog.open && !document.querySelector(".unsaved-dialog[open]") && save.disabled && cancel.disabled, "在途保存阻止关闭、回滚与重复提交");
    assert(saves().length === index + 1 && (saves()[index].args[0] as { max_wait_seconds: number }).max_wait_seconds === seconds,
      `${seconds} 秒合法且仅提交一次`);
    finish();
    await settle();
    if (!index) assert(dialog.open && !save.disabled && !cancel.disabled && field.value === String(seconds) && settings.settings.max_wait_seconds === original,
      "失败保留草稿、不污染已保存值，并允许重试");
    else assert(!dialog.open && settings.settings.max_wait_seconds === seconds, "重试成功关闭并提交新值");
  }
}

async function run() {
  await settle();
  assert(settingsReads === 0, "设置弹窗未打开时不应读系统凭据");
  show.value = true; await settle();
  await until(() => settingsReads === 1, "打开设置后读取凭据状态");
  await verifySaves();
  show.value = true; await settle();
  [...document.querySelectorAll<HTMLElement>(".settings-nav-item")].find(el => el.textContent === "维护")!.click(); await settle();
  const panel = () => document.querySelector<HTMLElement>(".maintenance-storage")!;
  const click = async (root: Element, label: string) => { const button = [...root.querySelectorAll<HTMLElement>("md-text-button,md-filled-button")].find(el => el.textContent?.trim() === label); assert(button, `找到 ${label}`); button.click(); await settle(); };
  assert(panel().textContent?.includes("1 MiB") && panel().textContent?.includes("8 KiB"), "分类及日志大小显示");
  // CopyPathButton 是图标按钮（aria-label = settings.copyPath），页面顺序：翻译缓存 / 图片缓存 / 日志。
  const copyButtons = [...panel().querySelectorAll<HTMLButtonElement>(".copy-trigger")];
  assert(copyButtons.length === 3, "三处复制路径按钮存在");
  for (const [index, kind] of (["translation", "images", "logs"] as const).entries()) {
    copyButtons[index].click();
    await settle();
    assert(copies === info[kind].path, "复制对应路径");
  }
  assert(panel().querySelector("pre")?.textContent?.includes("1301"), "原始错误说明呈现");
  // 日志读取有 10s 节流（98e5c76），自动轮询要等节流窗口过去才回源。
  log = "[INFO] 新日志自动出现"; await wait(10_500); assert(panel().querySelector("pre")?.textContent === log, "自动轮询读取新日志");
  fail = true; await wait(10_500); document.dispatchEvent(new Event("visibilitychange")); await settle();
  assert(panel().querySelector('[role="alert"]')?.textContent?.includes("模拟日志读取失败") && panel().querySelector("pre")?.textContent === log, "失败保留旧快照");
  fail = false; await click(panel(), "重试"); assert(!panel().querySelector('[role="alert"]'), "手动重试恢复");
  const translation = panel().querySelector(".maintenance-resource")!;
  const confirm = panel().querySelector<HTMLDialogElement>("dialog")!;
  // 打开 / 确认两个动作都等到对话框状态就位。
  const askClear = async (root: Element, label = "清除") => {
    const trigger = [...root.querySelectorAll<HTMLElement>("md-text-button")].find(el => el.textContent?.trim() === label);
    assert(trigger, `找到 ${label}`);
    // busy 期间按钮为 disabled；等到它可用再点，否则点上去没有反应。
    await until(() => !trigger.hasAttribute("disabled"), `清理入口恢复可用 ${label}`);
    trigger.click();
    await until(() => confirm.open, "清理确认框打开");
  };
  const confirmClear = async () => {
    const action = [...confirm.querySelectorAll<HTMLElement>("md-filled-button")].find(el => el.textContent?.trim() === "清除");
    assert(action, "找到确认框的 清除");
    action.click();
    await until(() => !confirm.open, "清理确认框关闭");
  };
  for (const late of [0, 1, 3]) {
    await askClear(translation);
    for (let n = 0; n < late; n++) confirm.dispatchEvent(new Event("close"));
    await settle();
    assert(confirm.open && confirm.textContent?.includes("共享设定集"), "迟到的关闭事件不得改变译文清理目标");
    await click(confirm, "取消");
    await until(() => !confirm.open, "取消后关闭确认框");
    check(clears === 0 && info.translation.bytes === 2048 && info.logs.bytes === 8192, "每次取消均保留所有缓存和日志");
  }
  cacheBusy = true; await askClear(translation); await confirmClear();
  check(clears === 0 && panel().textContent?.includes("2 KiB"), "进行中拒绝不丢失统计");
  // 失败分支的 finally 会再刷新一次信息；等 busy 释放后按钮才能再次打开确认框。
  await until(() => !translation.querySelector("md-text-button")?.hasAttribute("disabled"), "清理失败后按钮恢复可用");
  cacheBusy = false; let cacheCleared = false;
  window.addEventListener("pyxi:translation-cache-cleared", () => { cacheCleared = true; }, { once: true });
  await askClear(translation); await confirmClear();
  await until(() => cacheCleared && info.translation.bytes === 0, "清理成功刷新大小并通知阅读器");
  assert(translation.querySelector("md-text-button")?.hasAttribute("disabled"), "空缓存清理禁用");
  await askClear(panel(), "清除日志");
  // 上一次确认的 close 事件可能在下一次打开后才派发。
  for (let n = 0; n < 3; n++) confirm.dispatchEvent(new Event("close"));
  await settle();
  assert(confirm.open && info.images.bytes === 1048576, "旧事件不得提早执行清理");
  await confirmClear();
  await until(() => document.querySelector(".maintenance-log")?.textContent === "暂无日志" && info.logs.bytes === 0, "清日志后显示空态");
  assert(document.querySelector<HTMLElement>(".maintenance-log")?.textContent === "暂无日志", "清日志后显示空态");
  assert(panel().textContent?.includes("0 B"), "清日志后大小归零");
  check(clears === 2 && info.images.bytes === 1048576, "两次明确确认只分别清理译文和日志");
  show.value = false; await settle(); const stoppedReads = reads; await wait(2100); assert(reads === stoppedReads, "关闭弹窗停止轮询");
  // 重新打开时 SettingsDialog 会按打开方意图回到「通用」分区，需要再次点「维护」。
  show.value = true; await settle(); await settle();
  [...document.querySelectorAll<HTMLElement>(".settings-nav-item")].find(el => el.textContent === "维护")!.click(); await settle();
  i18n.global.locale.value = "en-US"; await settle();
  // 「复制路径」是 CopyPathButton 的图标按钮 aria-label，英文文案在 title/aria 上。
  await until(() => document.querySelector(".copy-trigger")?.getAttribute("aria-label") === "Copy path", "英文文案齐全");
  i18n.global.locale.value = "zh-CN";
  Object.assign(window, { __maintenancePreview: (mode: string) => { document.documentElement.classList.toggle("dark", mode === "dark"); }, __maintenanceLoading: () => { show.value = false; } });
  document.querySelector("#maintenance-result")!.textContent = "PASS：最大等待边界、保存防重与失败重试、大小统计、三处路径复制、原始错误展示、轮询更新与关闭停止、读取失败及重试、取消/任务互斥/清缓存通知、清日志空态、中英文";
}
run().catch(error => { document.querySelector("#maintenance-result")!.textContent = `FAIL: ${error instanceof Error ? error.stack : String(error)}`; console.error(error); }).finally(() => stub.uninstall());
