import { check } from "./assert";
import { createApp, h, nextTick } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import { createMemoryHistory, createRouter } from "vue-router";
import App from "../src/App.vue";
import Search from "../src/views/browse/BrowseSearchView.vue";
import History from "../src/views/browse/BrowseHistoryView.vue";
import Saucenao from "../src/views/SaucenaoView.vue";
import { useSettingsStore } from "../src/stores/settings";
import zhCN from "../src/locales/zh-CN";
import { installMyGoStub } from "./mygo-stub";
import "../src/material";
import "../src/styles/main.css";

const tick = async () => { await new Promise(resolve => setTimeout(resolve, 0)); await nextTick(); };
const find = (selector: string) => {
  const el = document.querySelector<HTMLElement>(selector);
  if (!el) throw new Error("缺少 " + selector);
  return el;
};
const texts = (selector: string) => [...document.querySelectorAll(selector)].map(el => el.textContent?.trim());

const router = createRouter({ history: createMemoryHistory(), routes: [
  { path: "/browse/search", component: Search },
  { path: "/browse/history", component: History },
  { path: "/saucenao", component: Saucenao },
  { path: "/browse/work/illust/:id", component: { render: () => h("article") } },
] });
const pinia = createPinia();
const settings = useSettingsStore(pinia);
const words = ["猫", "海", "云"].map((word, id) => ({
  id: id + 1, word, kind: "novel", searched_at: "2026-01-01T00:00:00Z",
  order: "", mode: "", s_mode: "", users_iri: "", creator_only: false,
}));
const searches: PromiseWithResolvers<unknown>[] = [];
let historyRead: PromiseWithResolvers<unknown> | undefined;
let browseItems = [0, 1, 2];
const stub = installMyGoStub((method, args) => {
  switch (method) {
    case "Settings.Preferences": return { saucenao_api_key: "test" };
    case "BrowseHistory.SearchList": return historyRead?.promise ?? words;
    case "BrowseHistory.SearchDelete": return { deleted: 1 };
    case "Saucenao.HistoryList": return Array.from({ length: 12 }, (_, id) => ({
      id, source_type: "url", source: "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==",
      label: "图片" + id, searched_at: "2026-01-01T00:00:00Z",
    }));
    case "Saucenao.HistoryDelete": return { deleted: 1 };
    case "Saucenao.Search": {
      const request = Promise.withResolvers<unknown>();
      searches.push(request);
      return request.promise;
    }
    case "BrowseHistory.List":
      return { page: args[0], page_size: args[1], total: 93, items: browseItems.map((x_restrict, i) => ({
        kind: "novel", work_id: i + 1, title: "书" + i, author_name: "作者", author_id: 9, cover: "", page_count: 1,
        x_restrict, visited_at: "2026-01-01T00:00:00Z",
      })) };
    case "Tasks.List": return { items: [] };
    case "Auth.AccountsList": return { active: null, accounts: [] };
    default: return {};
  }
});
const app = createApp(App).use(router).use(pinia).use(createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN } }));

async function imageSearch() {
  const history = find(".history-list");
  history.scrollTop = history.scrollHeight;
  check(history.scrollTop > 0 && history.clientHeight < window.innerHeight, "长搜图历史应在列表内滚动");
  find(".history-thumb-img").dispatchEvent(new Event("error"));
  await tick();
  const first = find(".history-thumb-placeholder");
  find(".history-row:last-child .history-remove").click();
  await tick();
  check(history.children.length === 11 && first.isConnected, "删除其他记录不能重试已加载失败的远程缩略图");
  const drop = async (file: string) => {
    stub.emit("mygo:file-drop", { paths: [file] });
    await tick();
    check(find(".zone-preview-img").getAttribute("alt") === file, "当前图片应来自最后一次拖放");
  };
  const result = (title: string) => ({ quota: null, results: [
    { index_id: 5, index_name: "Pixiv", similarity: 92, is_pixiv: true, pixiv_id: 42, title, thumbnail: "" },
  ] });
  for (const late of ["success", "error"]) {
    const start = searches.length;
    await drop("A.jpg");
    find(".search-cta").click();
    await drop("B.jpg");
    await drop("A.jpg");
    check(searches.length === start + 1 && !document.querySelector(".result-section"), "换图不得自动消耗配额");
    find(".search-cta").click();
    check(searches.length === start + 2, "新图片可以手动发起独立搜索");
    searches[start + 1].resolve(result("本次命中"));
    await tick();
    if (late === "success") searches[start].resolve(result("过期命中"));
    else searches[start].reject(new Error("过期错误"));
    await tick();
    check(texts(".item-title").join() === "本次命中" && !document.querySelector(".m3-alert.error"),
      "A→B→A 换图后迟到的 " + late + " 不得覆盖新结果");
    find(".result-open").click();
    await tick();
    check(router.currentRoute.value.path === "/browse/work/illust/42", "站内作品应在当前窗口打开");
    router.back();
    await tick();
    check(texts(".item-title").join() === "本次命中" && searches.length === start + 2 &&
      find(".zone-preview-img").getAttribute("alt") === "A.jpg", "返回搜图页应恢复来源及结果且不重搜");
  }

  // 每次提交后用真实 CSS 列数校验完整行，覆盖不足一行、刚好整行及尾项。
  const columns = () => getComputedStyle(find(".result-grid")).gridTemplateColumns.split(" ").length;
  const cols = columns();
  check(cols > 1, "搜图网格应能容纳多列");
  for (const count of [1, cols, cols + 1, 2 * cols + 1]) {
    const before = searches.length;
    find(".search-cta").click();
    await tick();
    check(searches.length === before + 1, "手动搜图只提交一次");
    const items = Array.from({ length: count }, (_, i) => ({ ...result("结果" + i).results[0], similarity: i + 1 }));
    searches[before].resolve({ results: items, quota: null });
    await tick();
    const ordered = items.toReversed().map(item => item.title);
    const visible = count <= columns() ? count : count - count % columns();
    const toggle = document.querySelector<HTMLElement>(".result-expand");
    check(texts(".item-title").join() === ordered.slice(0, visible).join() && !!toggle === (visible < count),
      `搜图 ${count} 项只折叠非首行尾项且按相似度排序`);
    if (toggle) {
      toggle.click();
      await tick();
      check(texts(".item-title").join() === ordered.join(), "展开恢复全部结果且不重排");
    }
  }
}

async function searchHistory() {
  await router.push("/browse/search");
  await tick();
  const field = find(".search-field");
  const focus = () => field.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
  const key = (key: string, isComposing = false) =>
    field.dispatchEvent(new KeyboardEvent("keydown", { key, isComposing, bubbles: true, cancelable: true }));
  focus();
  await tick();
  const row = find(".history-main").getBoundingClientRect();
  check(document.elementFromPoint(row.left + 6, row.top + row.height / 2)?.closest(".history-main"),
    "历史下拉必须能接收指针，不能穿透到搜索筛选栏");
  for (const k of ["ArrowDown", "ArrowUp", "Enter", "Escape"]) {
    check(key(k, true), "输入法组字时不应消费 " + k);
    await tick();
    check(!document.querySelector(".history-drop-row.is-active") && !!document.querySelector(".history-drop")
      && !router.currentRoute.value.query.word, "选词键不得改动搜索、菜单和路由");
  }
  key("Escape");
  historyRead = Promise.withResolvers<unknown>();
  focus();
  await tick();
  find(".history-remove").click();
  await tick();
  check(texts(".history-word").join() === "海,云", "删除只影响所选历史");
  historyRead.resolve(words);
  await tick();
  check(texts(".history-word").join() === "海,云", "删除前发出的历史读取晚到，不得让已删词条复现");

  // 已展开的列表在后台更新。移动高亮之后，即使次序改变也不能悄悄换掉回车目标。
  key("Escape");
  historyRead = Promise.withResolvers<unknown>();
  focus();
  key("ArrowDown");
  await tick();
  historyRead.resolve([words[2], words[1]]);
  await tick();
  check(texts(".is-active .history-word").join() === "海", "重排仍应选中同一条记录");
  key("Escape");
  await tick();
  check(!document.querySelector(".history-drop"), "Esc 关闭已展开的历史");
}

async function browseHistory() {
  for (const restrictions of [[0, 1, 2, 0], [2, 1], [0]]) {
    browseItems = restrictions;
    await router.push("/browse/history");
    await tick();
    const calls = stub.calls.length;
    for (const show of [true, false, true]) {
      settings.settings.show_r18 = show;
      await tick();
      const expected = restrictions.flatMap((x, i) => show || x === 0 ? ["书" + i] : []);
      const titles = [...document.querySelectorAll(".history-grid .work-card")].map(el => el.textContent?.match(/书\d+/)?.[0]);
      check(titles.join() === expected.join() && find(".pg-total").textContent?.includes("93"),
        "全局过滤仅影响当前历史的可见子序列，不能重排或覆盖分页总量");
      const fab = find(".search-fab").getBoundingClientRect(), pager = find(".app-pagination").getBoundingClientRect();
      check(pager.right <= fab.left || pager.top >= fab.bottom || pager.bottom <= fab.top, "浮动搜索按钮不能遮挡分页控件");
      check(!stub.calls.slice(calls).some(c => c.method === "BrowseHistory.List"), "切换全局过滤不应重发历史请求");
    }
    await router.push("/browse/search");
  }
}

async function run() {
  await router.push("/saucenao");
  app.mount("#app");
  await tick();
  try {
    await imageSearch();
    await searchHistory();
    await browseHistory();
  } finally {
    app.unmount();
    stub.uninstall();
  }
}
const output = document.querySelector("output")!;
run().then(() => { output.textContent = "PASS：换图竞态、整行折叠、站内返回、输入法、删除与键盘重排、浏览历史过滤与分页"; })
  .catch(error => { output.textContent = "FAIL：" + String(error); });
