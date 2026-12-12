/** dev.ps1 frontend 后打开 /tests/startup-viewer.html；本地 1–5 页样例，无网络与真实设置写入。 */
import { assert, check } from "./assert";
import { createApp, h, nextTick, ref } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import ImageViewer from "../src/components/browse/ImageViewer.vue";
import router from "../src/router";
import { groupRoots } from "../src/router/navigation";
import { useSettingsStore } from "../src/stores/settings";
import zhCN from "../src/locales/zh-CN";
import "../src/styles/main.css";
import "../src/material";
import { usePageScroll } from "../src/composables/usePageScroll";

const pages = Array.from({ length: 5 }, (_, i) => ({
  original: `data:image/svg+xml,${encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="150"><rect width="100" height="150" fill="lightblue"/><text x="40" y="75">${i + 1}</text></svg>`)}`,
  width: 100, height: 150,
}));
const currentPages = ref(pages);
const app = createApp({
  setup() {
    usePageScroll(ref(document.querySelector<HTMLElement>("#viewer")));
    return () => h(ImageViewer, { pages: currentPages.value });
  },
}).use(createPinia()).use(createI18n({
  legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN },
}));
const settings = useSettingsStore();
const host = document.querySelector<HTMLElement>("#viewer")!;
const output = document.querySelector<HTMLElement>("#result")!;
const key = async (key: string, options: KeyboardEventInit = {}) => {
  window.dispatchEvent(new KeyboardEvent("keydown", { key, cancelable: true, ...options }));
  await nextTick();
};
const label = () => host.querySelector(".fs-label")?.textContent?.trim();
async function wheel(target: Element, deltaY: number, options: WheelEventInit = {}) {
  const e = new WheelEvent("wheel", { deltaY, bubbles: true, cancelable: true, ...options });
  target.dispatchEvent(e);
  await nextTick();
  return e;
}

async function waitFor(selector: string) {
  const deadline = Date.now() + 5000;
  for (;;) {
    const item = host.querySelector<HTMLElement>(selector);
    if (item) return item;
    assert(Date.now() < deadline, `等待 ${selector} 超时，已解码 ${[...host.querySelectorAll<HTMLImageElement>(".shot-img")].filter(img => img.complete && img.naturalWidth).length} 张`);
    await new Promise(resolve => setTimeout(resolve, 20));
  }
}

function press(target: Element, key: string, shiftKey = false) {
  const event = new KeyboardEvent("keydown", { key, shiftKey, bubbles: true, composed: true, cancelable: true });
  target.dispatchEvent(event);
  return event.defaultPrevented;
}

async function checkFullscreenTransitions() {
  // 记住双页偏好后，点击跨页内任一张都应得到同一组，与胶卷导航一致。
  for (const n of [5, 2, 3, 4]) {
    if (n !== pages.length) currentPages.value = pages.slice(0, n);
    await nextTick();
    (await waitFor(".page-item:nth-child(2) .shot.ready")).click();
    await nextTick();
    assert(label() === `第 1-2 / ${n} 页`, `双图重新打开第二页时跨页错位，实际 ${label()}`);
    const thumbs = host.querySelectorAll<HTMLButtonElement>(".fs-thumb");
    for (const [i, thumb] of thumbs.entries()) {
      thumb.click();
      await nextTick();
      const start = i - i % 2;
      const images = [...host.querySelectorAll<HTMLImageElement>(".fs-slot img.fs-img:not(.low)")];
      assert(images.length === Math.min(2, n - start), "大图加载前必须已挂载，奇数尾页单列");
      assert(images.every((img, j) => img.getAttribute("src") === pages[start + j].original), "LTR 页组与胶卷不一致");
      assert(thumbs[start].getAttribute("aria-current") === "true", "胶卷应标记成组首张");
    }
    await key("Escape");
  }

  // 触发真实图片失败事件，重试按钮的键盘激活不能被外层全屏入口接管。
  currentPages.value = [{ ...pages[0], original: "data:image/png,invalid" }];
  await nextTick();
  const retry = await waitFor(".shot-state md-outlined-button");
  const failed = host.querySelector(".shot img")!;
  const sample = document.createElement("span");
  sample.style.backgroundColor = "var(--md-sys-color-surface-container)";
  host.append(sample);
  for (const dark of [true, false]) {
    document.documentElement.classList.toggle("dark", dark);
    assert(getComputedStyle(failed.closest(".shot")!).backgroundColor === getComputedStyle(sample).backgroundColor,
      "加载失败的占位色应随主题变化");
    assert(getComputedStyle(failed.closest(".stage")!).backgroundColor === "rgba(0, 0, 0, 0)", "普通舞台应透出页面底色");
  }
  sample.remove();
  for (const key of ["Enter", " "]) {
    assert(!press(retry, key) && !host.querySelector(".fs-overlay"), "重试键被外层全屏入口吞掉");
  }
  retry.click();
  await nextTick();
  assert(failed !== host.querySelector(".shot img") && !host.querySelector(".fs-overlay"), "重试应重新请求主图");

  currentPages.value = [pages[0]];
  await nextTick();
  (await waitFor(".shot.ready")).click();
  await nextTick();
  await nextTick();
  const overlay = host.querySelector<HTMLElement>(".fs-overlay")!;
  const stage = host.querySelector(".fs-stage")!;
  const close = host.querySelector(".fs-close")!;
  assert(document.activeElement === overlay, "全屏打开后应取得焦点");
  for (const reverse of [false, true, false]) {
    assert(press(document.activeElement!, "Tab", reverse) && document.activeElement === close, "单页 Tab 应回绕到关闭按钮");
  }
  for (const delta of [-1, 1]) {
    assert((await wheel(stage, delta)).defaultPrevented, "单页滚轮不能穿透背景");
    assert(!(await wheel(stage, delta, { metaKey: true })).defaultPrevented, "系统缩放不应被吞掉");
  }
  const image = host.querySelector<HTMLImageElement>(".fs-img:not(.low)")!;
  await image.decode();
  image.dispatchEvent(new Event("error"));
  await nextTick();
  assert(stage.querySelector(".fs-state .stage-text") && !stage.querySelector(".loading-block"), "同地址回落失败应结束加载");
  await key("Escape");
}

async function run() {
  await settings.fetchSettings();
  app.use(router);
  await router.isReady();
  await router.replace("/");
  check(router.currentRoute.value.path === groupRoots.discover, "默认进入发现推荐首页");
  for (const page of Object.values(groupRoots)) {
    await settings.saveSettings({ startup_page: page });
    await settings.fetchSettings();
    await router.replace("/");
    check(router.currentRoute.value.path === page, "保存的启动入口生效");
  }
  await router.replace("/browse/work/manga/42");
  check(router.currentRoute.value.path === "/browse/work/manga/42", "深链不被启动偏好覆盖");
  await router.replace("/?sourceId=123&sourceType=single");
  check(router.currentRoute.value.path === "/tools/tasks" && router.currentRoute.value.query.sourceId === "123" && router.currentRoute.value.query.downloadForm === "novel", "旧下载预填链接仍有效");
  await settings.saveSettings({ startup_page: groupRoots.discover });

  app.mount(host);
  // 图片 complete 在缓存命中时早于组件 load 回调；以真正可打开的入口状态为准。
  await waitFor(".shot.ready");
  const scroll = host.querySelector<HTMLElement>(".stage-scroll")!;
  const rect = scroll.getBoundingClientRect();
  window.dispatchEvent(new PointerEvent("pointermove", { clientX: rect.x + rect.width / 2, clientY: rect.y + rect.height / 2 }));
  await key("PageDown");
  assert(scroll.scrollTop > 0, "非全屏鼠标在图片内 PgDn 滚动图片舞台");
  await key("PageUp");
  assert(scroll.scrollTop === 0, "非全屏 PgUp 向上滚屏");
  host.querySelector<HTMLElement>('[role="button"][title]')!.click();
  await nextTick();
  assert(host.querySelector(".fs-overlay"), "打开全屏");
  await key("PageUp");
  assert(label() === "第 1 / 5 页", "首页 PgUp 不越界");
  await key("PageDown");
  assert(label() === "第 2 / 5 页", "PgDn 单页前进");
  await key("PageUp");
  const stage = host.querySelector(".fs-stage")!;
  assert((await wheel(stage, 100)).defaultPrevented && label() === "第 2 / 5 页", "滚轮下翻页并阻止默认滚动");
  await wheel(stage, 100);
  assert(label() === "第 2 / 5 页", "密集滚轮限速");
  assert(!(await wheel(host.querySelector(".fs-filmstrip")!, 100)).defaultPrevented && label() === "第 2 / 5 页", "胶卷保持原生滚动");
  assert(!(await wheel(stage, 100, { ctrlKey: true })).defaultPrevented, "Ctrl 滚轮不抢占缩放");
  await new Promise(resolve => setTimeout(resolve, 270));
  await wheel(stage, -100);
  assert(label() === "第 1 / 5 页", "滚轮上后退");
  host.querySelector<HTMLElement>('md-icon-button[title="双图模式"]')!.click();
  await nextTick();
  await key("PageDown");
  assert(label() === "第 3-4 / 5 页", "默认 RTL 双页 PgDn 前进一组");
  await key("PageDown");
  assert(label() === "第 5 / 5 页", "奇数末页单独展示");
  await key("PageDown");
  assert(label() === "第 5 / 5 页", "末页不循环");
  await key("PageUp");
  assert(label() === "第 3-4 / 5 页", "双页 PgUp 后退一组");
  await key("PageDown", { ctrlKey: true });
  assert(label() === "第 3-4 / 5 页", "修饰键不抢占系统快捷键");
  const modal = document.createElement("dialog");
  modal.textContent = "模态窗口";
  document.body.append(modal);
  modal.showModal();
  await key("PageDown");
  assert(label() === "第 3-4 / 5 页", "模态窗口打开时全屏预览不抢按键");
  modal.close(); modal.remove();
  await new Promise(resolve => setTimeout(resolve, 270));
  await wheel(stage, 100);
  assert(label() === "第 5 / 5 页", "双页滚轮前进一组");
  await new Promise(resolve => setTimeout(resolve, 270));
  await wheel(stage, -100);
  assert(label() === "第 3-4 / 5 页", "双页滚轮后退一组");
  const control = document.createElement("div");
  host.querySelector(".fs-overlay")!.append(control);
  const input = document.createElement("input");
  control.attachShadow({ mode: "open" }).append(input);
  assert(!press(input, "PageDown"), "控件内部按键应交还输入框");
  await nextTick();
  assert(label() === "第 3-4 / 5 页", "Shadow DOM 输入框按键不触发翻页");
  control.remove();
  const filmstrip = host.querySelector<HTMLElement>(".fs-filmstrip")!;
  filmstrip.style.maxHeight = "160px";
  filmstrip.scrollTop = 0;
  const filmRect = filmstrip.getBoundingClientRect();
  window.dispatchEvent(new PointerEvent("pointermove", { clientX: filmRect.x + filmRect.width / 2, clientY: filmRect.y + 20 }));
  await key("PageDown");
  assert(filmstrip.scrollTop > 0 && label() === "第 3-4 / 5 页", "鼠标在胶卷上 PgDn 只滚胶卷，不切作品页");
  const fsStageRect = stage.getBoundingClientRect();
  window.dispatchEvent(new PointerEvent("pointermove", { clientX: fsStageRect.x + fsStageRect.width / 2, clientY: fsStageRect.y + fsStageRect.height / 2 }));
  filmstrip.querySelector("button")!.dispatchEvent(new KeyboardEvent("keydown", { key: "PageUp", bubbles: true, cancelable: true }));
  await nextTick();
  assert(label() === "第 1-2 / 5 页", "鼠标回到图片后翻作品页，不受胶卷残留焦点影响");
  // 交替阅读方向后，翻页组布局、按键语义、奇数尾页和边界应始终一致。
  for (const rtl of [true, false, true]) {
    const pager = host.querySelector<HTMLElement>(".fs-pager")!;
    assert(getComputedStyle(pager).flexDirection === (rtl ? "row-reverse" : "row"), "翻页控件随阅读方向镜像");
    let group = 0;
    for (const delta of [-1, 1, 1, 1, -1, 1, -1, -1]) {
      await key((delta === 1) === rtl ? "ArrowLeft" : "ArrowRight");
      group = Math.max(0, Math.min(2, group + delta));
      const range = ["1-2", "3-4", "5"][group];
      assert(label() === `第 ${range} / 5 页`, "双页按阅读方向翻页，首末组不越界");
    }
    host.querySelector<HTMLElement>('md-icon-button[title^="阅读方向"]')!.click();
    await nextTick();
  }
  window.dispatchEvent(new Event("blur"));
  await key("Escape");
  assert(!host.querySelector(".fs-overlay") && document.activeElement === host.querySelector(".stage-scroll"), "退出恢复舞台焦点");
  await checkFullscreenTransitions();
  app.unmount();
}
run().then(() => { output.textContent = "PASS：默认与可选启动页、深链与预填、滚轮与限速、胶卷滚动、单双页 PgUp/PgDn 与边界、退出焦点"; output.dataset.status = "passed"; })
  .catch(error => { output.textContent = `FAIL：${error instanceof Error ? error.stack : String(error)}`; output.dataset.status = "failed"; });
