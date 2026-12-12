/** /tests/search-counts.html：真实搜索视图 + 确定性 IPC，验证请求数量与排序。 */
import { createApp, nextTick } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import { createMemoryHistory, createRouter } from "vue-router";
import Search from "../src/views/browse/BrowseSearchView.vue";
import Ranking from "../src/views/browse/BrowseRankingView.vue";
import type { BrowseWorkItem } from "../src/api/browse";
import { installMyGoStub, type MyGoStub } from "./mygo-stub";
import zhCN from "../src/locales/zh-CN";
import "../src/styles/main.css";
import "../src/material";

function assert(value: unknown, message: string): asserts value {
  if (!value) throw new Error(message);
}
const requests: { kind: string; ids: number[] }[] = [];
let missingBookmark = false;
let pageTotal = 0;
const pages: number[] = [];
const stub: MyGoStub = installMyGoStub(async (method, args) => {
    if (method === "Browse.Search") {
      if (pageTotal) {
        const page = Number(args[6]);
        pages.push(page);
        const start = (page - 1) * 30;
        const items = Array.from({ length: Math.min(30, pageTotal - start) }, (_, i) => ({
          id: start + i + 1, kind: "novel", title: `作品${start + i}`, author_id: 1, author_name: "作者", page_count: 1,
        }));
        return { items, total: pageTotal, last_page: Math.ceil(pageTotal / 30) };
      }
      const items: BrowseWorkItem[] = [0, 8, 3].map((count, i) => ({
        id: i + (missingBookmark ? 10 : 1), kind: "novel", title: `作品${i}`,
        author_id: 1, author_name: "作者", page_count: 1,
        bookmark_count: missingBookmark && i === 1 ? undefined : count,
      }));
      return { items, total: 3, last_page: 1 };
    }
    if (method === "Browse.WorkCounts") {
      const ids = args[1] as number[];
      requests.push({ kind: args[0] as string, ids });
      return { counts: Object.fromEntries(ids.map((id) => [id, {
        like_count: id, view_count: 100 - id,
        // 详情缺收藏数：保留列表原有值，未知字段垫底。
        ...(missingBookmark ? {} : { bookmark_count: id === 1 ? 0 : id === 2 ? 8 : 3 }),
      }])) };
    }
    return {};
});
const router = createRouter({ history: createMemoryHistory(), routes: [{ path: "/browse/search", component: Search }] });
const app = createApp(Search).use(createPinia()).use(router)
  .use(createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN } }));
const host = document.createElement("div");
document.body.append(host);
const tick = async () => { await new Promise((resolve) => setTimeout(resolve, 0)); await nextTick(); };
function sort(key: string) {
  const select = host.querySelector<HTMLElement & { value: string }>(".local-sort md-outlined-select");
  assert(select, "排序控件存在");
  select.value = key;
  select.dispatchEvent(new Event("change", { bubbles: true }));
}
const titles = () => [...host.querySelectorAll(".work-card")].map((el) => el.textContent?.match(/作品\d+/)?.[0]).join(",");
// 仅控制浏览器的尺寸通知与 IPC 返回顺序，分页计算、请求代次判断和渲染均走真实页面。
async function checkResizeWhileLoading(ranking: boolean) {
  const view = ranking ? Ranking : Search;
  const path = ranking ? "/browse/ranking" : "/browse/search";
  const localRouter = createRouter({ history: createMemoryHistory(), routes: [{ path, component: view }] });
  await localRouter.push(path + (ranking ? "?kind=novel&mode=daily" : "?kind=novel&word=resize"));
  const local = createApp(view).use(createPinia()).use(localRouter)
    .use(createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN } }));
  const container = document.createElement("div");
  container.style.width = "820px";
  document.body.append(container);
  const pending: ((result: unknown) => void)[] = [];
  stub.setHandler(method => method === (ranking ? "Browse.Ranking" : "Browse.Search")
    ? new Promise(resolve => pending.push(resolve)) : {});
  const Observer = window.ResizeObserver;
  let resize!: (width: number) => void;
  window.ResizeObserver = class extends Observer {
    constructor(private callback: ResizeObserverCallback) { super(callback); }
    override observe(element: Element, options?: ResizeObserverOptions) {
      if (element !== container.querySelector(".page-view")) return super.observe(element, options);
      resize = width => this.callback([{ target: element, contentRect: new DOMRect(0, 0, width, 500) } as ResizeObserverEntry], this);
    }
  };
  try {
    local.mount(container);
    await tick();
    assert(pending.length > 0, `${path} 需有首屏请求`);
    // 四列切到五列、再切到七列。两次变化时前一份请求都没有返回。
    for (const width of [1000, 1400]) {
      const previous = pending.length;
      resize(width);
      await new Promise(resolve => setTimeout(resolve, 180));
      assert(pending.length === previous + 1, `${path} 等待中变宽应发起新的整行请求`);
    }
    const items = Array.from({ length: ranking ? 50 : 30 }, (_, i) => ({
      id: i + 1, kind: "novel", title: `新作${i}`, author_id: 1, author_name: "作者", page_count: 1,
    }));
    pending.pop()!({ items, total: items.length, last_page: 1, date: "20261020", next_page: null });
    await tick();
    const expected = ranking ? 49 : 21;
    const check = () => {
      const cards = [...container.querySelectorAll(".work-card")];
      assert(cards.length === expected && cards.every((el, i) => el.textContent?.includes(`新作${i}`)), `${path} 应保留新容量与顺序`);
    };
    check();
    for (const finish of pending.reverse()) {
      finish({ items: [], total: 0, last_page: 1, date: "", next_page: null });
      await tick();
      check();
    }
  } finally {
    local.unmount();
    container.remove();
    window.ResizeObserver = Observer;
  }
}

async function run() {
  await router.push("/browse/search?word=original&kind=novel");
  app.mount(host);
  await tick();
  sort("bookmark");
  await tick();
  assert(requests.length === 0, "列表收藏数完整时不请求详情，零值不算缺失");
  assert(titles() === "作品1,作品2,作品0", "复用收藏数正确降序");
  const directions = host.querySelectorAll<HTMLButtonElement>(".sort-direction-toggle button");
  directions[0].click();
  await tick();
  assert(titles() === "作品0,作品2,作品1" && requests.length === 0, "升序正确且不补取零值");
  directions[1].click();
  await tick();
  sort("like");
  await tick();
  assert(Number(requests.length) === 1 && requests[0].ids.join() === "1,2,3", "切换点赞仅补取当前页缺失字段");
  assert(titles() === "作品2,作品1,作品0", "补取后按点赞重排");
  sort("view");
  await tick();
  assert(Number(requests.length) === 1, "切换浏览数复用详情计数缓存");
  assert(titles() === "作品0,作品1,作品2", "浏览数排序正确");
  sort("default");
  await tick();
  missingBookmark = true;
  await router.push("/browse/search?word=other&kind=novel");
  await tick();
  sort("bookmark");
  await tick();
  assert(Number(requests.length) === 2 && requests[1].ids.join() === "11", "只补取缺失收藏数的作品");
  assert(titles() === "作品2,作品0,作品1", "已有零值仍可排序，缺失项垫底");

  // 接口固定 30 条，显示页随列数变化。依次翻到末页后应能精确还原原始序列。
  sort("default");
  for (const total of [29, 30, 31, 59, 60, 61, 97]) {
    pageTotal = total;
    pages.length = 0;
    await router.push(`/browse/search?word=page${total}&kind=novel`);
    const seen: string[] = [];
    for (let page = 1; page <= total; page++) {
      await tick();
      seen.push(...titles().split(","));
      const next = [...host.querySelectorAll<HTMLButtonElement>(".pager .pg-nav")].at(-1);
      if (!next || next.disabled) break;
      next.click();
    }
    assert(seen.join() === Array.from({ length: total }, (_, i) => `作品${i}`).join(), `跨页无重漏，total=${total}`);
    assert(pages.join() === Array.from({ length: Math.ceil(total / 30) }, (_, i) => i + 1).join(), "每个接口页只请求一次");
    const last = titles();
    pages.length = 0;
    host.querySelector<HTMLElement>(".list-refresh")!.click();
    await tick();
    assert(pages.length > 0 && titles() === last, "刷新重取当前显示页，不跳回第一页");
  }

  // 三条记录的所有非空缺失子集。异步补齐前保留原序，补齐后应与已知全集的降序相同。
  for (let missing = 1; missing < 8; missing++) {
    const source = [0, 8, 3].map((count, i) => ({
      id: 1000 + missing * 3 + i, kind: "novel", title: `作品${i}`, author_id: 1, author_name: "作者", page_count: 1,
      bookmark_count: missing & (1 << i) ? undefined : count,
    }));
    const batches: number[][] = [];
    let finish!: () => void;
    stub.setHandler((method, args) => {
      if (method === "Browse.Search") return { items: source, total: 3, last_page: 1 };
      if (method !== "Browse.WorkCounts") return {};
      batches.push(args[1] as number[]);
      return new Promise(resolve => {
        finish = () => resolve({ counts: Object.fromEntries(source.map(({ id }, i) => [id, { bookmark_count: [0, 8, 3][i] }])) });
      });
    });
    await router.push(`/browse/search?word=counts${missing}&kind=novel`);
    await tick();
    sort("bookmark");
    await tick();
    assert(titles() === "作品0,作品1,作品2", "缺失计数未齐时不抢先重排");
    const needs = source.filter(item => item.bookmark_count === undefined).map(item => item.id);
    assert(batches.length === 1 && batches[0].join() === needs.join(), "仅按本页缺失子集批量补取一次");
    finish();
    await tick();
    assert(titles() === "作品1,作品2,作品0", "计数全部就绪后按收藏数降序");
    sort("default");
    await tick();
    assert(titles() === "作品0,作品1,作品2", "取消本页排序恢复接口原序");
  }

  for (const kind of ["illust", "manga", "novel", "user"]) {
    await router.push(`/browse/search?kind=${kind}`);
    await tick();
    const field = host.querySelector<HTMLInputElement>(".search-field")!;
    field.value = "  42001  ";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    field.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    await tick();
    const path = kind === "user" ? "/browse/user" : `/browse/work/${kind}`;
    assert(router.currentRoute.value.path === `${path}/42001`, `纯数字按 ${kind} 类型直达`);
  }
  for (const ranking of [false, true]) await checkResizeWhileLoading(ranking);
}
const output = document.querySelector("#search-result")!;
run().then(() => {
  output.textContent = "PASS：小说跨页无重漏、列表计数复用、零值、维度切换、缓存和缺失项补取";
  output.setAttribute("data-status", "passed");
}).catch((error: unknown) => {
  output.textContent = `FAIL：${String(error)}`;
  output.setAttribute("data-status", "failed");
}).finally(() => { app.unmount(); host.remove(); stub.uninstall(); });
