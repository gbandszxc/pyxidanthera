/** 真实 App 与 Material 控件。只有 IPC、账号数据和延迟响应使用测试替身。 */
import { check } from "./assert";
import { createApp, h, nextTick } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import { createMemoryHistory, createRouter } from "vue-router";
import App from "../src/App.vue";
import { OPEN_SETTINGS_EVENT } from "../src/api/saucenao";
import icon from "../src/assets/icon.png";
import { useAuthStore } from "../src/stores/auth";
import { useSettingsStore } from "../src/stores/settings";
import zh from "../src/locales/zh-CN";
import en from "../src/locales/en-US";
import ja from "../src/locales/ja-JP";
import { installMyGoStub } from "./mygo-stub";
import "../src/material";
import "../src/styles/main.css";

function find<T extends HTMLElement = HTMLElement>(selector: string): T {
  const el = document.querySelector<T>(selector);
  if (!el) throw new Error(`缺少 ${selector}`);
  return el;
}
const settle = (ms = 0) => new Promise<void>(resolve => setTimeout(resolve, ms));
const pinia = createPinia();
const auth = useAuthStore(pinia);
const settings = useSettingsStore(pinia);
const i18n = createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zh, "en-US": en, "ja-JP": ja } });
const router = createRouter({ history: createMemoryHistory(), routes: [{ path: "/", component: { render: () => h("div") } }] });
const account = (id: string) => ({ user_id: id, name: "用户" + id, avatar_url: icon + "#" + id });
let active = "1";
let pendingStatus: Promise<unknown> | undefined;
let pendingList: Promise<unknown> | undefined;
const stub = installMyGoStub((method, args) => {
  switch (method) {
    case "Settings.Get": return { ...settings.settings };
    case "Tasks.List": return { items: [] };
    case "Auth.Status": return pendingStatus ?? { is_logged_in: true, ...account(active) };
    case "Auth.AccountsList": return pendingList ?? { active, accounts: [account(active)] };
    case "Auth.AccountSwitch": active = String(args[0]); return {};
    case "App.Version": return "test";
    default: return {};
  }
});

async function accountOrdering() {
  for (const reject of [false, true]) {
    let finishStatus!: () => void, finishList!: () => void;
    const old = active;
    pendingStatus = new Promise((resolve, fail) => {
      finishStatus = () => reject ? fail(new Error("旧身份已失效")) : resolve({ is_logged_in: true, ...account(old) });
    });
    pendingList = new Promise(resolve => { finishList = () => resolve({ active: old, accounts: [account(old)] }); });
    const status = auth.checkStatus(), list = auth.fetchAccounts();
    pendingStatus = pendingList = undefined;
    await auth.switchAccount(reject ? "3" : "2");
    finishStatus();
    finishList();
    await Promise.all([status, list]);
    check(auth.isLoggedIn && auth.userId === active && auth.activeAccountId === active &&
      auth.accounts[0]?.user_id === active && auth.avatarUrl === account(active).avatar_url,
      "切换完成后，迟到的旧状态和账号列表不能覆盖当前身份");
  }
}

async function avatarAndMenu() {
  const chip = find(".account-chip");
  auth.isLoggedIn = true;
  for (const name of ["a", "中文".repeat(60)]) {
    auth.name = name;
    auth.avatarUrl = "";
    await nextTick();
    const size = find(".account-chip .avatar").getBoundingClientRect().width;
    for (let i = 0; i < 2; i++) {
      find(".sider-header .collapse").click();
      await nextTick();
      const box = chip.getBoundingClientRect(), avatar = find(".account-chip .avatar").getBoundingClientRect();
      const collapsed = chip.classList.contains("collapsed");
      check(avatar.width === size && avatar.width === avatar.height && size > 0, "折叠或长名称不得压扁头像");
      check(Boolean(chip.querySelector(".account-name")) !== collapsed, "名称只在展开时显示");
      if (collapsed) check(Math.abs(box.left + box.right - avatar.left - avatar.right) < 1, "折叠时头像居中");
    }
  }
  const image = () => find<HTMLImageElement>(".account-chip img");
  for (const switched of [true, false]) {
    auth.avatarUrl = account("4").avatar_url;
    await nextTick();
    image().dispatchEvent(new Event("error"));
    if (switched) auth.avatarUrl = account("5").avatar_url;
    await settle(350);
    if (switched) {
      check(image().getAttribute("src") === auth.avatarUrl, "旧账号的重试不得更改新头像");
    } else {
      check(image().getAttribute("src") !== auth.avatarUrl, "第一次失败后必须换地址重试");
      image().dispatchEvent(new Event("error"));
      await nextTick();
      check(chip.querySelector(".avatar")?.textContent === auth.name[0], "重试失败回退首字母");
      auth.avatarUrl = account("6").avatar_url;
      await nextTick();
      check(image().getAttribute("src") === auth.avatarUrl, "切换后必须恢复头像");
    }
  }

  auth.accounts = ["1", "2", "3"].map(account);
  const key = (value: string) => document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: value, bubbles: true, cancelable: true }));
  for (const [id, close] of [["1", "Escape"], ["2", "Tab"], ["3", "backdrop"]]) {
    auth.activeAccountId = id;
    chip.click();
    await settle();
    const buttons = [...find('[role="menu"]').querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
    check(buttons[Number(id) - 1].disabled, "当前账号不可切换到自身");
    const enabled = buttons.filter(b => !b.disabled);
    check(document.activeElement === enabled[0], "打开菜单应聚焦首个可用选项");
    for (const [i, button] of enabled.entries()) {
      for (const [input, next] of [["ArrowUp", (i + enabled.length - 1) % enabled.length], ["ArrowDown", (i + 1) % enabled.length], ["Home", 0], ["End", enabled.length - 1]] as const) {
        button.focus();
        key(input);
        check(document.activeElement === enabled[next], `${input} 需循环并跳过禁用项`);
      }
    }
    if (close === "backdrop") find(".menu-backdrop").click();
    else key(close);
    await nextTick();
    check(chip.getAttribute("aria-expanded") === "false" && document.activeElement === chip, `${close} 关闭菜单后回焦头像`);
  }
}

async function settingsDialog(section: string, focusField?: string) {
  window.dispatchEvent(new CustomEvent(OPEN_SETTINGS_EVENT, { detail: { section, focusField } }));
  await settle();
  check(find<HTMLDialogElement>(".settings-dialog").open, "设置直达入口未打开");
}

async function cancelSettings() {
  find(".settings-dialog-footer md-text-button").click();
  await settle();
}

// 读取浏览器实际解析出的相对亮度，避免在测试里再维护一份色板。
function luminance(color: string) {
  const rgb = color.match(/[\d.]+/g)?.map(part => Number(part) / 255);
  if (!rgb || rgb.length !== 3) throw new Error(`缺少不透明的颜色角色 ${color}`);
  const [r, g, b] = rgb.map(c => c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

async function appearancePreview() {
  const root = document.documentElement;
  const before = [root.classList.contains("dark"), root.dataset.palette];
  await settingsDialog("appearance");
  const options = [...document.querySelectorAll<HTMLElement>(".palette-option")];
  const swatches = new Set<string>();
  const probe = document.createElement("span");
  find(".palette-options").append(probe);
  for (const theme of ["light", "dark"]) {
    const mode = find<HTMLSelectElement>("#theme");
    mode.value = theme;
    mode.dispatchEvent(new Event("change"));
    for (const option of options) {
      const radio = option.querySelector<HTMLInputElement>("md-radio")!;
      radio.dispatchEvent(new Event("change"));
      await nextTick();
      check(root.dataset.palette === radio.value && root.classList.contains("dark") === (theme === "dark"), "预览必须跟随当前选择");
      probe.style.color = "var(--md-sys-color-primary)";
      if (theme === "light") {
        const swatch = getComputedStyle(option.querySelector(".palette-swatch")!).backgroundColor;
        check(swatch === getComputedStyle(probe).color, `${radio.value} 的预览色块须匹配实际亮色主色`);
        swatches.add(swatch);
      }
      for (const [bg, fg] of [
        ["md-sys-color-secondary-container", "md-sys-color-on-secondary-container"],
        ["md-sys-color-inverse-surface", "md-sys-color-inverse-on-surface"],
        ["md-sys-color-error-container", "md-sys-color-on-error-container"],
        ["state-success-container", "state-success-ink"], ["state-warning-container", "state-warning-ink"],
      ]) {
        probe.style.backgroundColor = `var(--${bg})`;
        probe.style.color = `var(--${fg})`;
        const style = getComputedStyle(probe);
        const a = luminance(style.backgroundColor), b = luminance(style.color);
        check((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05) >= 4.5, `${theme}/${radio.value}/${fg} 对比度不足`);
      }
    }
  }
  check(swatches.size === options.length && options.length > 1, "不同色板的预览必须可区分");
  probe.remove();
  await cancelSettings();
  check(root.classList.contains("dark") === before[0] && root.dataset.palette === before[1], "取消设置还原进入前的明暗与色板");
}

async function keyFocusAndLocale() {
  for (const [section, id] of [["images", "saucenao-api-key"], ["translation", "translation-key"]]) {
    await settingsDialog(section, id);
    const input = find(`#${id}`);
    check(input === document.activeElement && input.getAttribute("type") === "password", `${id} 须直接聚焦密码字段`);
    check(!input.getAnimations().length && getComputedStyle(input).outlineStyle === "none", "已有控件聚焦提示时不能再叠加外圈动画");
    await cancelSettings();
  }
  await settingsDialog("translation");
  find(".translation-advanced-entry").click();
  await nextTick();
  const title = i18n.global.t("translation.agent.categories.extra.title");
  [...document.querySelectorAll<HTMLElement>(".advanced-index-title")].find(el => el.textContent?.trim() === title)!.click();
  for (const locale of ["zh-CN", "en-US", "ja-JP"] as const) {
    i18n.global.locale.value = locale;
    await settle();
    const label = find('label[for="translation-agent-extra"]');
    const examples = label.parentElement!.textContent?.match(/\{[^{}]+\}/g) ?? [];
    check(find("#translation-agent-extra") && examples.length && examples.every(example => Object.keys(JSON.parse(example)).length > 0),
      `${locale} 下高级设置的每个示例都应显示为可解析的 JSON`);
  }
  i18n.global.locale.value = "zh-CN";
  await cancelSettings();
}

async function exitConfirmation() {
  const dialog = find<HTMLDialogElement>(".exit-dialog");
  const request = () => stub.emit("app:confirm-exit", {});
  for (const count of [1, 3, 6]) {
    for (let i = 0; i < count; i++) request();
    await nextTick();
    check(dialog.open, "重复退出请求只打开当前确认框");
    find(".exit-dialog md-text-button").click();
    await nextTick();
    check(!dialog.open, "取消应关闭退出确认");
    request();
    await nextTick();
    dialog.dispatchEvent(new Event("close"));
    await nextTick();
    check(dialog.open, "上一轮的 close 不能关闭新退出确认");
    dialog.close();
    await settle();
  }
  check(!stub.calls.some(c => c.method === "App.Exit"), "取消、关闭或重开不退出");
  request();
  await nextTick();
  find(".exit-dialog md-filled-button").click();
  check(stub.calls.filter(c => c.method === "App.Exit").length === 1, "仅确认后请求一次宿主退出");
  dialog.close();
}

async function run() {
  await router.push("/");
  const app = createApp(App).use(pinia).use(i18n).use(router);
  app.mount("#app");
  await settle();
  const failures: string[] = [];
  for (const test of [accountOrdering, avatarAndMenu, exitConfirmation, appearancePreview, keyFocusAndLocale]) {
    try { await test(); } catch (error) { failures.push(String(error)); }
  }
  app.unmount();
  if (failures.length) throw new Error(failures.join(" / "));
}

const output = find("#account-result");
run().then(() => { output.textContent = "PASS：账号状态、头像重试、菜单键盘、退出确认、主题预览、字段聚焦与三语设置"; })
  .catch(error => { output.textContent = `FAIL：${String(error)}`; console.error(error); })
  .finally(() => stub.uninstall());
