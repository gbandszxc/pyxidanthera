/** 使用合成凭据与可控 IPC，验证迟到响应及监听器生命周期；不访问真实账号。 */
import { assert, check } from "./assert";
import { createApp, effectScope, h, KeepAlive, nextTick, ref, type Component } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import { createMemoryHistory, createRouter } from "vue-router";
import App from "../src/App.vue";
import LoginDialog from "../src/components/auth/LoginDialog.vue";
import SettingsPanel from "../src/components/settings/SettingsPanel.vue";
import SyncPanel from "../src/components/settings/SyncPanel.vue";
import SaucenaoView from "../src/views/SaucenaoView.vue";
import BrowseDiscoverView from "../src/views/browse/BrowseDiscoverView.vue";
import HistoryView from "../src/views/HistoryView.vue";
import { useInfiniteList, type PagedList } from "../src/composables/useInfiniteList";
import { useSettingsStore } from "../src/stores/settings";
import { useHistoryStore } from "../src/stores/history";
import { LoginError, useAuthStore } from "../src/stores/auth";
import { openInBrowser } from "../src/utils/pixivHooks";
import { installMyGoStub, type MyGoStub } from "./mygo-stub";
import zhCN from "../src/locales/zh-CN";
import "../src/material";

const settle = async () => { await nextTick(); await new Promise(resolve => setTimeout(resolve, 0)); };
const pinia = createPinia();
const settings = useSettingsStore(pinia);
const i18n = createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN } });
const router = createRouter({ history: createMemoryHistory(), routes: [{ path: "/", component: { render: () => h("div") } }] });
let pendingStatus: Promise<unknown> | undefined;
let pendingLogin: Promise<unknown> | undefined;
let discoverCalls = 0;
let resolveDiscover: (data: unknown) => void = () => {};
const stub: MyGoStub = installMyGoStub(async (method) => {
  if (method === "Browse.Discover") {
    discoverCalls++;
    return new Promise(resolve => { resolveDiscover = resolve; });
  }
  if (method === "Settings.Get") return { ...settings.settings };
  if (method === "Auth.Login") return pendingLogin;
  if (method === "Auth.Status") return pendingStatus ?? { is_logged_in: false };
  if (method === "Auth.AccountsList") return { accounts: [], active: null };
  if (method === "Tasks.List") return { items: [] };
  if (method === "History.List") throw new Error("合成历史读取失败");
  if (method === "Sync.TestConnection") return { http_status: 201, has_backup: false };
  if (method === "App.PickDirectory") return "";
  if (method === "App.OpenExternal") return;
  return {};
});
function mount(component: Component, props = {}) {
  const el = document.createElement("div");
  document.body.append(el);
  const app = createApp(component, props).use(pinia).use(i18n).use(router);
  app.mount(el);
  return { el, dispose() { app.unmount(); el.remove(); } };
}

async function run() {
  // 只在调用入口截获定时器并立即模拟到期，登录 IPC 仍由测试显式完成。
  const auth = useAuthStore(pinia);
  for (const status of ["success", "cancelled", "timeout", "error"]) {
    for (const repeats of [0, 1, 5]) {
      let finish!: (value: unknown) => void;
      pendingLogin = new Promise(resolve => { finish = resolve; });
      pendingStatus = Promise.resolve({ is_logged_in: status === "success", user_id: "7" });
      const before = stub.calls.length;
      const expire: (() => void)[] = [];
      const delay = window.setTimeout;
      const start = () => {
        window.setTimeout = ((fn: TimerHandler, ms?: number, ...args: unknown[]) => {
          if (typeof fn !== "function" || !ms) return delay(fn, ms, ...args);
          expire.push(() => fn(...args));
          return -expire.length;
        }) as typeof window.setTimeout;
        try { return auth.login().catch((error: unknown) => error); }
        finally { window.setTimeout = delay; }
      };
      const first = start();
      const extra = Array.from({ length: repeats }, start);
      for (const fire of expire) fire();
      await settle();
      assert(auth.isLoggingIn && stub.calls.slice(before).filter(c => c.method === "Auth.Login").length === 1, "登录只发起一次，并保持等待直到宿主返回");
      finish({ status, user: status === "success" ? { user_id: "7" } : null });
      const [result] = await Promise.all([first, ...extra]);
      assert(!auth.isLoggingIn && auth.isLoggedIn === (status === "success"), "宿主返回后结束等待并刷新身份");
      assert(status === "success" ? result === undefined : result instanceof LoginError && result.status === status, "登录结果与宿主状态一致");
    }
  }
  pendingStatus = pendingLogin = undefined;

  const scope = effectScope();
  const pending: { resolve: (data: PagedList<number>) => void; reject: (error: Error) => void; current: () => boolean }[] = [];
  const list = scope.run(() => useInfiniteList<number>((_page, current) => new Promise((resolve, reject) => pending.push({ resolve, reject, current }))))!;
  const old = list.loadMore();
  list.reset();
  const fresh = list.loadMore();
  assert(!pending[0].current() && pending[1].current(), "重置使旧游标副作用失效");
  pending[0].resolve({ items: [1], next_page: 7 });
  await old;
  assert(!list.items.value.length && list.loading.value, "旧响应不得回填或结束新请求 loading");
  pending[1].resolve({ items: [2], next_page: 2 });
  await fresh;
  assert(list.items.value[0] === 2 && list.page.value === 2, "当前请求正常提交内容与分页");
  const staleError = list.loadMore();
  list.reset();
  pending[2].reject(new Error("过期错误"));
  await staleError;
  assert(!list.error.value, "过期失败不得污染当前列表");
  const late = list.loadMore();
  scope.stop();
  pending[3].resolve({ items: [3] });
  await late;
  assert(!list.items.value.length && !pending[3].current(), "卸载后忽略在途列表与游标更新");
  await list.loadMore();
  assert(pending.length === 4, "卸载后不再发起新请求");

  for (const url of ["javascript:alert(1)", "file:///C:/Windows/test.exe", "data:text/html,test", "custom:launch", "https://name:password@example.com/path"]) {
    let rejected = false;
    try { await openInBrowser(url); } catch { rejected = true; }
    assert(rejected, "危险 scheme 与 URL 凭据在 opener 前被拒绝");
  }
  const openerCalls = () => stub.calls.filter(call => call.method === "App.OpenExternal").length;
  assert(openerCalls() === 0, "被拒绝的地址不调用系统 opener");
  await openInBrowser("https://www.pixiv.net/artworks/42");
  await openInBrowser("http://example.com/work");
  // 外链走 App.OpenExternal 绑定方法（宿主再做一次 http/https + userinfo 校验）。
  assert(openerCalls() === 2, "正常 HTTPS/HTTP 外链仍可打开");

  const show = ref(false);
  const login = mount({ setup: () => () => h(LoginDialog, { show: show.value, "onUpdate:show": (value: boolean) => { show.value = value; } }) });
  show.value = true;
  await settle();
  const tabs = login.el.querySelector("md-tabs") as HTMLElement & { activeTabIndex: number };
  tabs.activeTabIndex = 1;
  tabs.dispatchEvent(new Event("change"));
  await settle();
  const input = login.el.querySelector("#login-phpsessid") as HTMLInputElement;
  assert(input.getAttribute("type") === "password", "Cookie 使用密码字段");
  input.value = "synthetic-session-for-regression";
  input.dispatchEvent(new Event("input"));
  await settle();
  show.value = false;
  await settle();
  assert(input.value === "", "取消或关闭登录清除临时 Cookie");
  login.dispose();
  const panel = mount(SettingsPanel, { section: "images" });
  await settle();
  assert(panel.el.querySelector("#saucenao-api-key")?.getAttribute("type") === "password", "SauceNAO Key 遮罩显示");
  panel.dispose();

  const download = mount(SettingsPanel, { section: "download" });
  await settle();
  const destination = download.el.querySelector<HTMLInputElement>("#output-dir")!;
  for (const raw of ["D:/作品/中文 路径", "  C:/another path  ", "  ", ""]) {
    destination.value = raw;
    destination.dispatchEvent(new Event("input", { bubbles: true }));
    await nextTick();
    const before = stub.calls.length;
    download.el.querySelector<HTMLElement>(".settings-path-row md-outlined-button")!.click();
    await settle();
    const calls = stub.calls.slice(before).filter(c => c.method === "App.PickDirectory");
    assert(calls.length === 1 && calls[0].args[0] === (raw.trim() || null), "目录选择起点使用当前输入，空值交给宿主");
    assert(destination.value === raw, "取消目录选择保留未保存的输入");
  }
  download.dispose();

  // 测试连接只依赖端点。上传、恢复额外要求测试成功且选择了至少一个范围。
  for (const connected of [false, true]) {
    const values = ref({ ...settings.settings, webdav_url: "https://example.invalid/dav" });
    const sync = mount(SyncPanel, {
      values: values.value, connection: connected ? { has: false, time: null } : null, status: null,
      webdavPassword: "", syncPassphrase: "", clearWebdavPassword: false, clearSyncPassphrase: false,
    });
    const probe = sync.el.querySelector<HTMLButtonElement>(".sync-actions md-filled-button")!;
    const actions = [...sync.el.querySelectorAll<HTMLButtonElement>(".sync-actions md-outlined-button")];
    for (let mask = 0; mask < 8; mask++) {
      values.value.sync_scope_history = Boolean(mask & 1);
      values.value.sync_scope_auth = Boolean(mask & 2);
      values.value.sync_scope_saucenao = Boolean(mask & 4);
      await nextTick();
      assert(!probe.disabled && actions.length === 2 && actions.every(button => button.disabled === (!connected || !mask)), "同步操作按连接与范围独立门控");
      const before = stub.calls.length;
      probe.click();
      await settle();
      assert(stub.calls.slice(before).filter(c => c.method === "Sync.TestConnection").length === 1, "任意同步范围下均可测试连接");
    }
    sync.dispose();
  }

  const history = useHistoryStore(pinia);
  history.items = [{ id: 1, category: "novel", title: "已有历史", author_name: null, pages: null, series_id: null, illust_type: null, captured_at: "2026-10-01T00:00:00Z" }];
  let historyError = "";
  const onNotify = (event: Event) => { historyError = (event as CustomEvent<string>).detail; };
  window.addEventListener("pyxi:notify", onNotify);
  const historyPage = mount(HistoryView);
  await settle();
  assert(history.items[0]?.title === "已有历史" && historyError === "合成历史读取失败", "历史读取失败保留快照并显示可读错误");
  assert(!historyPage.el.querySelector(".m3-loading"), "失败后历史列表退出 loading");
  // 插画与小说可以同号。换列表模式、重排后，勾选不能跟着下标跑或选中另一种作品。
  history.items.push({ ...history.items[0], category: "illustration", title: "同号插画" });
  await settle();
  const rows = () => [...historyPage.el.querySelectorAll<HTMLElement & { checked: boolean }>("tbody md-checkbox, .history-card md-checkbox")];
  for (const mode of historyPage.el.querySelectorAll<HTMLElement>(".view-switch-btn")) {
    mode.click();
    await settle();
    const [selected, other] = rows();
    selected.checked = true;
    selected.dispatchEvent(new Event("change", { bubbles: true }));
    history.items.reverse();
    await settle();
    const [first, second] = rows();
    assert(first === other && !first.checked && second === selected && second.checked, "列表和宫格都应按类别与 ID 保留勾选");
    second.checked = false;
    second.dispatchEvent(new Event("change", { bubbles: true }));
    await settle();
  }
  historyPage.dispose();
  window.removeEventListener("pyxi:notify", onNotify);

  const visible = ref(true);
  const cached = mount({ setup: () => () => h(KeepAlive, null, { default: () => visible.value ? h(BrowseDiscoverView) : h({ render: () => h("div") }) }) });
  await settle();
  (cached.el.querySelectorAll<HTMLElement>(".chip")[2]).click();
  visible.value = false;
  await settle();
  resolveDiscover({ items: Array.from({ length: 10 }, (_, index) => ({ id: index + 1, kind: "illust", title: "合成插画", author_id: 1, author_name: "作者", page_count: 1, x_restrict: 0 })) });
  await settle();
  check(discoverCalls === 1, "停用的发现页不得为当前筛选后台连续补拉");
  visible.value = true;
  await settle();
  check(discoverCalls === 2, "恢复激活后继续补拉筛选结果");
  resolveDiscover({ items: [] });
  await settle();
  cached.dispose();

  await router.push("/");
  // 登录校验可补登记账号。完成前读取列表会得到旧索引。
  const accountReads = () => stub.calls.filter(call => call.method === "Auth.AccountsList").length;
  for (const outcome of ["logged-in", "guest", "failed"]) {
    const before = accountReads();
    let finish!: () => void;
    pendingStatus = new Promise((resolve, reject) => {
      finish = () => outcome === "failed" ? reject(new Error("合成校验失败")) : resolve({ is_logged_in: outcome === "logged-in", user_id: "1" });
    });
    const mounted = mount(App);
    await settle();
    assert(accountReads() === before, "校验结束前不能读取账号索引");
    assert(stub.listenerCount("app:confirm-exit") === 1, "App 只订阅一次退出确认");
    finish();
    await settle();
    assert(accountReads() === before + 1, "校验结束后只刷新一次账号索引");
    mounted.el.querySelector<HTMLButtonElement>(".account-chip")!.click();
    await settle();
    assert(mounted.el.querySelector(".menu-popover"), "账号菜单应可打开");
    assert(!!mounted.el.querySelector(".menu-hint") === (outcome !== "logged-in"), "空索引不能让已登录用户看到未登录提示");
    mounted.dispose();
    pendingStatus = undefined;
    await settle();
    assert(stub.listenerCount("app:confirm-exit") === 0, "App 卸载时应退订退出确认");
  }

  // 拖放只在以图识图页激活时订阅。分别从激活和缓存状态直接销毁。
  for (const stopActive of [false, true]) {
    const active = ref(false);
    const cachedSearch = mount({ setup: () => () => h(KeepAlive, null, { default: () => active.value ? h(SaucenaoView) : null }) });
    for (const show of [true, false, true, false, stopActive]) {
      active.value = show;
      await settle();
      assert(stub.listenerCount("mygo:file-drop") === Number(show), "仅激活中的以图识图页应有一份拖放订阅");
    }
    cachedSearch.dispose();
    await settle();
    assert(stub.listenerCount("mygo:file-drop") === 0, "以图识图页卸载后无拖放订阅");
  }
}

run().then(() => {
  document.querySelector("#security-result")!.textContent = "PASS：账号校验顺序、列表竞态、敏感输入、外链边界、历史快照、停用补拉与拖放订阅生命周期";
}).catch(error => {
  document.querySelector("#security-result")!.textContent = `FAIL：${String(error)}`;
  console.error(error);
}).finally(() => { stub.uninstall(); });
