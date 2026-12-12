/** /tests/detail.html：三类真实视图的计数、描述、标签导航；不访问 Pixiv。 */
import { assert } from "./assert";
import { createApp, nextTick } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import { createMemoryHistory, createRouter } from "vue-router";
import Work from "../src/views/browse/BrowseWorkView.vue";
import Novel from "../src/views/browse/BrowseNovelView.vue";
import Series from "../src/views/browse/BrowseSeriesView.vue";
import App from "../src/App.vue";
import { useSettingsStore } from "../src/stores/settings";
import { installMyGoStub, type MyGoStub } from "./mygo-stub";
import zhCN from "../src/locales/zh-CN";
import "../src/styles/main.css";
import "../src/material";

const pinia = createPinia();
const i18n = createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN } });
const router = createRouter({ history: createMemoryHistory(), routes: [{ path: "/", component: { template: "<div/>" } }, { path: "/browse/search", component: { template: "<div/>" } }] });
let currentKind = "novel";
let missing = false;
const tick = () => new Promise((resolve) => setTimeout(resolve, 0));
const stub: MyGoStub = installMyGoStub(async (method, args) => {
    if (method === "Browse.IllustSeries" || method === "Browse.NovelSeries") {
      const total = Number(args[0]) - 1;
      return {
        title: "长系列标题".repeat(24), user_id: 1, user_name: "作者", total,
        contents: Array.from({ length: total }, (_, i) => ({
          id: i + 1, series_order: i + 1, title: `第${i + 1}话`, cover: "", x_restrict: 0, text_length: 10, page_count: 1,
        })),
      };
    }
    if (method === "Translation.Result") return { status: "complete", pages: { "1": [{ line: 0, text: "首句译文" }] } };
    if (method === "Browse.WorkDetail") return {
      detail_kind: currentKind === "novel" ? "novel" : "illust",
      item: { id: 42, kind: currentKind, title: "测试作品", author_id: 1, author_name: "测试作者", page_count: 1, x_restrict: 0,
        tags: missing ? [] : ["BanG Dream! & 中文", "很长的标签名称".repeat(12)],
        description: missing ? "" : "第一行<br>第二行 &amp; 说明<p>第三行</p><script>不应显示脚本</script>",
        text_length: missing ? undefined : 16474,
        // 接口 readingTime 为秒：1976 秒 ≈ 32 分钟（与 pixiv 网页端一致）
        reading_time: missing ? undefined : 1976,
        create_date: missing ? undefined : "2026-10-17T23:00:00+09:00",
        like_count: missing ? undefined : 0, bookmark_count: missing ? undefined : 1234, view_count: missing ? undefined : 56789 },
      pages: [{ original: "data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg'/>" }],
      content: "小说正文第一段。\n小说正文第二段。\n[newpage]\n第二页", bookmarkState: null,
    };
    if (method === "Browse.Related") return { items: [], next_page: null };
    return {};
});

// 挂到实际应用外壳，容器的底部内边距与页面自身的定位任一回退，都会留下空隙。
async function checkReaderAndSeries() {
  const host = document.createElement("div");
  document.body.append(host);
  router.addRoute({ path: "/browse/work/novel/42", component: Novel, props: { id: 42 } });
  router.addRoute({
    path: "/browse/series/:kind/:id", name: "browse-series", component: Series,
    props: ({ params }) => ({ kind: params.kind, id: Number(params.id) }),
  });
  await router.push("/browse/work/novel/42");
  const app = createApp(App).use(pinia).use(i18n).use(router);
  app.mount(host);
  try {
    await tick();
    await tick();
    const main = host.querySelector<HTMLElement>(".app-content")!;
    const pane = host.querySelector<HTMLElement>(".main-pane")!;
    const box = (selector: string) => main.querySelector(selector)!.getBoundingClientRect();
    const checkFooter = () => {
      const footer = box(".app-pagination.is-reader");
      assert(footer.height > 0 && Math.abs(footer.bottom - main.getBoundingClientRect().bottom) <= 1,
        `${router.currentRoute.value.path} 底栏与滚动区之间有空隙`);
    };
    assert(main.querySelector(".translated-text"), "小说应显示已缓存的第一行译文");
    for (const height of [400, 880]) {
      pane.style.height = height + "px";
      checkFooter();
      assert(Math.abs(box(".reader-scroll").bottom - box(".app-pagination").top) <= 1, "正文滚动区不得漏到底栏下");
    }
    await checkReader(main);
    await checkPaper(main);
    for (const kind of ["novel", "illust"]) {
      for (const count of [0, 1, kind === "novel" ? 30 : 12]) {
        await router.push(`/browse/series/${kind}/${count + 1}`);
        await tick();
        const title = main.querySelector<HTMLElement>(".series-heading .page-title")!;
        const row = title.parentElement!;
        assert(row.scrollWidth <= row.clientWidth && title.title === title.textContent, "长标题应保留全文且不挤出操作按钮");
        if (matchMedia("(min-width: 641px)").matches) {
          assert(title.scrollWidth > title.clientWidth && getComputedStyle(title).textOverflow === "ellipsis", "桌面长标题应截断");
        }
        // 单话插画封面高度取决于当前列宽，按实际内容留空，避免把宽屏误判为长列表。
        pane.style.height = "400px";
        if (count <= 1) pane.style.height = (main.scrollHeight + 160) + "px";
        assert((main.scrollHeight - main.clientHeight > 1) === (count > 1), `${kind} ${count} 话的滚动区异常，${main.scrollHeight}/${main.clientHeight}`);
        for (const ratio of [0, 0.5, 1]) {
          main.scrollTop = (main.scrollHeight - main.clientHeight) * ratio;
          checkFooter();
        }
      }
    }
  } finally { app.unmount(); host.remove(); }
}

// 用浏览器解析实际绘制的 color-mix；比较正文、译文与纸色，不依赖调色板十六进制值。
async function checkPaper(main: HTMLElement) {
  const settings = useSettingsStore(pinia).settings;
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = 1;
  const ctx = canvas.getContext("2d", { willReadFrequently: true })!;
  const rgb = (color: string) => {
    ctx.clearRect(0, 0, 1, 1);
    ctx.fillStyle = color;
    ctx.fillRect(0, 0, 1, 1);
    return [...ctx.getImageData(0, 0, 1, 1).data].slice(0, 3);
  };
  const luminance = (channels: number[]) => {
    const [r, g, b] = channels.map(byte => {
      const c = byte / 255;
      return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const style = (selector: string) => getComputedStyle(main.querySelector(selector)!);
  for (const theme of ["light", "dark"] as const) {
    settings.theme = theme;
    for (const palette of ["pixiv", "indigo", "jade", "violet", "amber"] as const) {
      settings.theme_color = palette;
      for (const paper of ["green", "kraft", "warm", "mist", "blush"]) {
        settings.novel_bg_color = paper;
        await nextTick();
        const page = luminance(rgb(style(".novel-view").backgroundColor));
        const dot = style(".bg-dot");
        assert(parseFloat(dot.borderWidth) > 0 && luminance(rgb(dot.borderColor)) !== page, "纸色按钮应有可见边界");
        const source = rgb(style(".novel-content .para").color);
        const target = rgb(style(".translated-text").color);
        const primary = rgb(style(".novel-view").getPropertyValue("--md-sys-color-primary"));
        const distance = (other: number[]) => Math.hypot(...target.map((v, i) => v - other[i]));
        const contrast = (page + 0.05) / (Math.max(luminance(source), luminance(target)) + 0.05);
        const mode = `${theme}/${palette}/${paper}`;
        assert(contrast >= 4.5, `${mode} 原译文最低对比度 ${contrast}`);
        assert(distance(source) > 0 && (distance(source) > distance(primary)) === (theme === "light"),
          `${mode} 浅色主题译文应偏主色，暗色主题偏纸面墨色`);
      }
    }
  }
}

async function checkReader(main: HTMLElement) {
  const settings = useSettingsStore(pinia).settings;
  settings.language = "en";
  for (const [target, expected] of [["ja_JP", "ja"], ["zh-Hant", "zh-TW"], ["", "en"], ["?", "zh-CN"]]) {
    settings.translation_target_language = target;
    await tick();
    assert(main.querySelector<HTMLElement>(".translated-text")?.lang === expected, `译文语言 ${target} 应为 ${expected}`);
  }
  const move = async (target: Element, key = "ArrowRight", isComposing = false) => {
    const event = new KeyboardEvent("keydown", { key, bubbles: true, composed: true, cancelable: true, isComposing });
    target.dispatchEvent(event);
    await tick();
    return event.defaultPrevented;
  };
  const dialog = document.createElement("dialog");
  main.append(dialog);
  dialog.showModal();
  await move(dialog);
  dialog.close();
  dialog.remove();
  assert(main.querySelector(".translated-text"), "模态对话框打开时不应翻页");
  const field = document.createElement("md-outlined-text-field");
  field.setAttribute("type", "textarea");
  const editor = document.createElement("div");
  editor.contentEditable = "true";
  const native = document.createElement("textarea");
  main.append(field, editor, native);
  await tick();
  for (const input of [native, editor, field.shadowRoot!.querySelector("textarea")!, main.querySelector("md-slider")!.shadowRoot!.querySelector("input")!]) {
    assert(!(await move(input)) && main.querySelector(".translated-text"), "方向键应交给编辑器与滑杆");
  }
  field.remove();
  editor.remove();
  native.remove();
  assert(!(await move(main, "ArrowRight", true)) && main.querySelector(".translated-text"), "输入法选词时不应翻页");
  assert(await move(main), "正文方向键应接管翻页");
  assert(main.querySelector(".novel-content")?.textContent?.includes("第二页") && !main.querySelector(".translated-text"), "下一页不应借用前一页译文");
  await move(main, "ArrowLeft");
  assert(main.querySelector(".translated-text"), "返回首页恢复译文");
}

async function run() {
  await router.push("/");
  for (const kind of ["novel", "illust", "manga"]) {
    currentKind = kind;
    const host = document.createElement("div");
    document.body.append(host);
    const app = createApp(kind === "novel" ? Novel : Work, { kind, id: 42 }).use(pinia).use(i18n).use(router);
    app.mount(host);
    await tick();
    await tick();
    try {
      const description = host.querySelector(".description")?.textContent;
      assert(description && description.includes("第一行\n第二行 & 说明"), `${kind} 描述正文存在、解码实体且保留换行`);
      assert(description.includes("第三行") && !description.includes("不应显示脚本"), `${kind} HTML 只转为安全文本`);
      assert(!host.querySelector(".description script"), `${kind} 不插入描述 HTML`);
      const counts = kind === "novel" ? host.querySelector(".work-meta")?.textContent : host.querySelector(".count-row")?.textContent;
      assert(counts?.includes("1,234") && counts.includes("56,789") && /\b0\b/.test(counts), `${kind} 三项计数包含零值并按千位格式化`);
      if (kind === "novel") {
        assert(counts?.includes("16,474 字"), "小说元信息展示字数");
        assert(counts?.includes("约 32 分钟"), "小说阅读时长按秒换算为分钟（1976 秒 → 32 分钟）");
        assert(counts?.includes("2026年10月17日 23:00"), `小说元信息按 JST 展示发布时间，实际：${counts}`);
      }
      const tag = host.querySelector<HTMLAnchorElement>("a.tag-chip");
      assert(tag && tag.getAttribute("href")?.includes("browse/search"), `${kind} 标签为原生搜索链接`);
      tag.click();
      await tick();
      assert(router.currentRoute.value.query.word === "BanG Dream! & 中文" && router.currentRoute.value.query.kind === kind, `${kind} 标签保留原文与作品类型进入搜索`);
    } finally { app.unmount(); host.remove(); }
  }
  missing = true;
  currentKind = "novel";
  const host = document.createElement("div");
  document.body.append(host);
  const app = createApp(Novel, { kind: "novel", id: 42 }).use(pinia).use(i18n).use(router);
  app.mount(host);
  await tick();
  assert(!host.querySelector(".description, .tag-row"), "空描述与标签不生成空白分区");
  assert(!host.textContent?.includes("undefined") && !host.textContent?.includes("NaN"), "缺失计数不产生错误文本");
  app.unmount();
  host.remove();
  await checkReaderAndSeries();
}
const output = document.querySelector("#detail-result")!;
run().then(() => {
  output.textContent = "PASS：作品元信息及标签、阅读器翻页与译文、纸色可读性、长短系列底栏";
  output.setAttribute("data-status", "passed");
}).catch((error: unknown) => {
  output.textContent = `FAIL：${String(error)}`;
  output.setAttribute("data-status", "failed");
}).finally(() => { stub.uninstall(); });
