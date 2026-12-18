/** 图片预加载引擎、ImageViewer 三模式预载与 SettingsDialog 设置项回归验收（零网络）。 */
import { assert } from "./assert";
import { createApp, h, nextTick, ref } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import ImageViewer from "../src/components/browse/ImageViewer.vue";
import SettingsDialog from "../src/components/settings/SettingsDialog.vue";
import { useSettingsStore } from "../src/stores/settings";
import {
  buildPreloadIndices,
  ImagePreloader,
  normalizeImagePreloadEnabled,
  normalizeImagePreloadPages,
} from "../src/utils/imagePreloader";
import zhCN from "../src/locales/zh-CN";
import enUS from "../src/locales/en-US";
import jaJP from "../src/locales/ja-JP";
import { installMyGoStub } from "./mygo-stub";
import "../src/styles/main.css";
import "../src/material";

const output = document.querySelector<HTMLElement>("#result")!;
const viewerHost = document.querySelector<HTMLElement>("#viewer")!;
const settingsHost = document.querySelector<HTMLElement>("#app")!;

const OriginalImage = window.Image;
const srcDescriptor = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, "src")!;

const settle = (ms = 20) => new Promise<void>((resolve) => setTimeout(resolve, ms));

function makeSvg(index: number, variant: "m" | "o"): string {
  const fill = variant === "m" ? "#cfe5ff" : "#d7e3f8";
  return `data:image/svg+xml,${encodeURIComponent(
    `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="200"><rect width="100" height="200" fill="${fill}"/><text x="30" y="100">${variant}${index + 1}</text></svg>`
  )}`;
}

function makePages(count = 15) {
  return Array.from({ length: count }, (_, i) => ({
    medium: makeSvg(i, "m"),
    original: makeSvg(i, "o"),
    width: 100,
    height: 200,
  }));
}

interface PendingMockImage {
  url: string;
  img: HTMLImageElement;
  resolve: () => void;
  reject: () => void;
}

interface ImageTracker {
  requested: string[];
  activeCount: () => number;
  maxActive: () => number;
  resetStats: () => void;
  pending: PendingMockImage[];
  restore: () => void;
}

function installImageTracker(): ImageTracker {
  const requested: string[] = [];
  const pending: PendingMockImage[] = [];
  let active = 0;
  let maxActive = 0;

  function TrackedImage(width?: number, height?: number): HTMLImageElement {
    const img = new OriginalImage(width, height);
    let inProgress = false;
    const onSettled = () => {
      if (!inProgress) return;
      inProgress = false;
      active -= 1;
    };
    // 在 new Image() 返回前先注册，确保在 load/error 派发时先于调用方设置的 img.onload 扣减并发数
    img.addEventListener("load", onSettled);
    img.addEventListener("error", onSettled);

    Object.defineProperty(img, "src", {
      configurable: true,
      enumerable: true,
      get() {
        return srcDescriptor.get!.call(img);
      },
      set(value: string) {
        requested.push(value);
        if (value.startsWith("mock://")) {
          inProgress = true;
          active += 1;
          if (active > maxActive) maxActive = active;
          const finish = (ok: boolean) => {
            if (!inProgress) return;
            onSettled();
            const idx = pending.findIndex((p) => p.img === img);
            if (idx >= 0) pending.splice(idx, 1);
            if (ok) {
              Object.defineProperty(img, "naturalWidth", { configurable: true, value: 100 });
              Object.defineProperty(img, "naturalHeight", { configurable: true, value: 200 });
              img.onload?.(new Event("load"));
            } else {
              img.onerror?.(new Event("error"));
            }
          };
          pending.push({
            url: value,
            img,
            resolve: () => finish(true),
            reject: () => finish(false),
          });
          return;
        }
        inProgress = true;
        active += 1;
        if (active > maxActive) maxActive = active;
        srcDescriptor.set!.call(img, value);
        if (img.complete && img.naturalWidth > 0) {
          queueMicrotask(onSettled);
        }
      },
    });
    return img;
  }

  window.Image = TrackedImage as unknown as typeof Image;
  return {
    requested,
    activeCount: () => active,
    maxActive: () => maxActive,
    resetStats: () => {
      requested.length = 0;
      maxActive = active;
    },
    pending,
    restore: () => {
      window.Image = OriginalImage;
    },
  };
}

async function waitUntil(cond: () => boolean, message: string | (() => string), timeoutMs = 4000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (cond()) return;
    await settle(15);
  }
  const text = typeof message === "function" ? message() : message;
  throw new Error(`等待超时：${text}`);
}

/** 1. 预加载引擎单元断言（优先级、去重、并发上限、跳页替换、reset、markLoaded、失败不重试）。 */
async function testPreloaderUnit(tracker: ImageTracker): Promise<void> {
  assert(normalizeImagePreloadEnabled(undefined) === true, "缺省开关应默认开启");
  assert(normalizeImagePreloadEnabled(false) === false, "显式 false 保留");
  assert(normalizeImagePreloadPages(undefined) === 6, "缺省页数应为 6");
  assert(normalizeImagePreloadPages(0) === 6 && normalizeImagePreloadPages(21) === 6, "越界页数回落 6");
  assert(normalizeImagePreloadPages(1) === 1 && normalizeImagePreloadPages(20) === 20, "合法边界保留");

  const indices = buildPreloadIndices({
    total: 10,
    visibleStart: 2,
    visibleEnd: 3,
    ahead: 4,
    behind: 2,
    skip: (i) => i === 4,
  });
  assert(
    JSON.stringify(indices) === JSON.stringify([5, 6, 7, 1, 0]),
    `优先级下标序列错误：${JSON.stringify(indices)}`
  );
  assert(
    buildPreloadIndices({ total: 1, visibleStart: 0, visibleEnd: 0, ahead: 6 }).length === 0,
    "单页作品不生成预载下标"
  );

  tracker.resetStats();
  const loader = new ImagePreloader({ concurrency: 2, maxRetained: 4 });
  loader.markLoaded("mock://p1");
  loader.setTargets(["mock://p1", "mock://p2", "mock://p2", "mock://p3", "mock://p4", "mock://p5"]);
  assert(tracker.activeCount() === 2 && tracker.maxActive() <= 2, "并发必须受限为 2");
  assert(
    JSON.stringify(tracker.requested) === JSON.stringify(["mock://p2", "mock://p3"]),
    `应跳过已加载的 p1 并只启动前两个：${JSON.stringify(tracker.requested)}`
  );

  // 快速跳页：替换队列，尚未启动的 p4/p5 应被丢弃，换成 p8/p9
  loader.setTargets(["mock://p8", "mock://p9"]);
  tracker.pending[0].resolve(); // p2 完成，立即拉起 p8
  assert(
    JSON.stringify(tracker.requested) === JSON.stringify(["mock://p2", "mock://p3", "mock://p8"]),
    `跳页后应先拉起新队列 p8：${JSON.stringify(tracker.requested)}`
  );

  // p3 失败后记入 failed，同目标重试不得再次发起请求；clearFailed 后才可重试
  const p3 = tracker.pending.find((item) => item.url === "mock://p3")!;
  p3.reject();
  assert(
    tracker.requested[tracker.requested.length - 1] === "mock://p9",
    "p3 结束后应补位启动 p9"
  );
  loader.setTargets(["mock://p3", "mock://p8", "mock://p9"]);
  assert(tracker.requested.filter((u) => u === "mock://p3").length === 1, "失败 URL 不应无限重试");

  // reset() 摘除在途回调，旧回调再触发也不会推进新代次状态
  const p8 = tracker.pending.find((item) => item.url === "mock://p8")!;
  loader.reset();
  p8.resolve();
  assert(tracker.requested.length === 4, "reset 后旧回调不得触发新请求");
  loader.clearFailed();
  loader.setTargets(["mock://p3"]);
  assert(tracker.requested.filter((u) => u === "mock://p3").length === 2, "reset 后允许重新预载");
  while (tracker.pending.length) tracker.pending[0].resolve();
}

/** 2. ImageViewer 真实三模式与设置边界验证。 */
async function testImageViewer(tracker: ImageTracker): Promise<void> {
  const pinia = createPinia();
  const i18n = createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN } });
  const settings = useSettingsStore(pinia);
  settings.settings.thumb_quality_detail = "medium";
  settings.settings.thumb_quality_fullscreen = "original";
  settings.settings.image_preload_enabled = true;
  settings.settings.image_preload_pages = 6;

  const pages = ref(makePages(15));
  const restricted = ref(false);
  const app = createApp({
    setup() {
      return () =>
        h(ImageViewer, {
          pages: pages.value,
          restricted: restricted.value,
        });
    },
  })
    .use(pinia)
    .use(i18n);

  tracker.resetStats();
  app.mount(viewerHost);

  try {
    // 2.1 默认设置（开启、6 页）：舞台第 1 页与 DOM 第 2 页加载，后台按序预载第 3~7 页（共向后预读 6 页）
    await waitUntil(() => tracker.requested.length >= 5 && tracker.activeCount() === 0, "舞台默认向后预读第 3~7 页");
    const domImgs = [...viewerHost.querySelectorAll<HTMLImageElement>(".page-item .shot-img")].map((el) => el.getAttribute("src"));
    assert(
      domImgs.length === 2 && domImgs[0] === pages.value[0].medium && domImgs[1] === pages.value[1].medium,
      `舞台初始应挂载第 1~2 页 DOM，实际 ${domImgs.length} 页`
    );
    const expectedStagePreload = [2, 3, 4, 5, 6].map((i) => pages.value[i].medium);
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify(expectedStagePreload),
      `舞台默认应按序预载第 3~7 页，实际数量 ${tracker.requested.length}`
    );
    assert(tracker.maxActive() <= 2, `舞台并发超出限制：${tracker.maxActive()}`);
    assert(!tracker.requested.includes(pages.value[7].medium), "默认 6 页不得预载第 8 页");

    // 2.2 全屏单页翻页：从第 1 页预载第 2~7 页（original），翻到第 2 页仅增量预载第 8 页
    tracker.resetStats();
    const firstShot = viewerHost.querySelector<HTMLElement>(".page-item:first-child .shot.ready")!;
    firstShot.click();
    await nextTick();
    await waitUntil(() => tracker.requested.length >= 6 && tracker.activeCount() === 0, "全屏第 1 页预载第 2~7 页");
    const expectedFsPreload = [1, 2, 3, 4, 5, 6].map((i) => pages.value[i].original);
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify(expectedFsPreload),
      `全屏单页应预载第 2~7 页，实际 ${tracker.requested.length} 项`
    );

    tracker.resetStats();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", cancelable: true }));
    await nextTick();
    await waitUntil(() => tracker.requested.length >= 1 && tracker.activeCount() === 0, "全屏翻到第 2 页增量预载第 8 页");
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify([pages.value[7].original]),
      `翻到第 2 页应仅增量预载第 8 页（不含重复的 3~7 页），实际 ${tracker.requested.length} 项`
    );

    // 2.3 全屏双图跨页：切到双图模式，重置后从第 1-2 页预载第 3~8 页
    viewerHost.querySelector<HTMLElement>('md-icon-button[title="双图模式"]')!.click();
    await nextTick();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    await nextTick();

    tracker.resetStats();
    pages.value = makePages(15);
    await waitUntil(
      () => viewerHost.querySelector(".page-item:first-child .shot.ready") !== null && tracker.requested.length >= 5 && tracker.activeCount() === 0,
      "双图前等待舞台首页及后台预载就绪"
    );
    tracker.resetStats();
    viewerHost.querySelector<HTMLElement>(".page-item:first-child .shot.ready")!.click();
    await nextTick();
    await waitUntil(() => tracker.requested.length >= 6 && tracker.activeCount() === 0, "全屏双图第 1-2 页预载第 3~8 页");
    const expectedSpreadPreload = [2, 3, 4, 5, 6, 7].map((i) => pages.value[i].original);
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify(expectedSpreadPreload),
      `全屏双图第 1-2 页应预载第 3~8 页，实际 ${tracker.requested.length} 项`
    );

    // 2.4 全屏竖屏：挂载第 2 页并后台预载第 3~7 页
    viewerHost.querySelector<HTMLElement>('md-icon-button[title="竖屏模式"]')!.click();
    await nextTick();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    await nextTick();
    tracker.resetStats();
    pages.value = makePages(15);
    await waitUntil(
      () => viewerHost.querySelector(".page-item:first-child .shot.ready") !== null && tracker.requested.length >= 5 && tracker.activeCount() === 0,
      "竖屏前等待舞台首页及后台预载就绪"
    );
    tracker.resetStats();
    viewerHost.querySelector<HTMLElement>(".page-item:first-child .shot.ready")!.click();
    await nextTick();
    await waitUntil(() => tracker.requested.length >= 5 && tracker.activeCount() === 0, "全屏竖屏第 1 页预载第 3~7 页");
    const vertImgs = [...viewerHost.querySelectorAll<HTMLImageElement>(".fs-scroll .fs-img:not(.low)")];
    assert(vertImgs.length === 2, `全屏竖屏应挂载第 1~2 页 DOM，实际 ${vertImgs.length} 页`);
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify([2, 3, 4, 5, 6].map((i) => pages.value[i].original)),
      `全屏竖屏应后台预载第 3~7 页，实际 ${tracker.requested.length} 项`
    );
    // 退出竖屏并关闭全屏，恢复默认单页偏好
    viewerHost.querySelector<HTMLElement>('md-icon-button[title="竖屏模式"]')!.click();
    await nextTick();
    viewerHost.querySelector<HTMLElement>('md-icon-button[title="双图模式"]')!.click();
    await nextTick();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    await nextTick();

    // 2.5 调整页数为 3：舞台与全屏均只向后预载 3 页
    settings.settings.image_preload_pages = 3;
    pages.value = makePages(15);
    tracker.resetStats();
    await waitUntil(() => tracker.requested.length >= 2 && tracker.activeCount() === 0, "页数为 3 时舞台预载第 3~4 页");
    await settle(60);
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify([2, 3].map((i) => pages.value[i].medium)),
      `页数为 3 时舞台应仅后台预载第 3~4 页，实际 ${tracker.requested.length} 项`
    );
    tracker.resetStats();
    viewerHost.querySelector<HTMLElement>(".page-item:first-child .shot.ready")!.click();
    await nextTick();
    await waitUntil(() => tracker.requested.length >= 3 && tracker.activeCount() === 0, "页数为 3 时全屏预载第 2~4 页");
    await settle(60);
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify([1, 2, 3].map((i) => pages.value[i].original)),
      `页数为 3 时全屏应仅预载第 2~4 页，实际 ${tracker.requested.length} 项`
    );
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    await nextTick();

    // 2.6 关闭预加载开关：舞台仅挂载第 1 页，全屏翻页与全屏竖屏后台预载数为 0
    settings.settings.image_preload_enabled = false;
    pages.value = makePages(15);
    tracker.resetStats();
    await waitUntil(() => viewerHost.querySelector(".page-item:first-child .shot.ready") !== null, "关闭预加载时首页就绪");
    await settle(80);
    assert(
      viewerHost.querySelectorAll(".page-item .shot-img").length === 1,
      "关闭预加载后舞台仅应挂载第 1 页"
    );
    assert(tracker.requested.length === 0, `关闭预加载后舞台后台请求应为 0，实际 ${tracker.requested.length}`);

    viewerHost.querySelector<HTMLElement>(".page-item:first-child .shot.ready")!.click();
    await nextTick();
    await settle(80);
    assert(tracker.requested.length === 0, "关闭预加载后全屏翻页后台请求应为 0");
    viewerHost.querySelector<HTMLElement>('md-icon-button[title="竖屏模式"]')!.click();
    await nextTick();
    await settle(80);
    assert(
      viewerHost.querySelectorAll(".fs-scroll .fs-img:not(.low)").length === 1 && tracker.requested.length === 0,
      "关闭预加载后全屏竖屏仅挂载当前页且后台请求应为 0"
    );
    viewerHost.querySelector<HTMLElement>('md-icon-button[title="竖屏模式"]')!.click();
    await nextTick();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    await nextTick();

    // 2.7 R-18 遮罩期不预载，解除遮罩后立即启动预载
    settings.settings.image_preload_enabled = true;
    settings.settings.image_preload_pages = 4;
    restricted.value = true;
    pages.value = makePages(15);
    tracker.resetStats();
    await settle(80);
    assert(
      viewerHost.querySelectorAll(".page-item .shot-img").length === 1 && tracker.requested.length === 0,
      "R-18 遮罩期不得预载后续页"
    );
    restricted.value = false;
    await waitUntil(() => tracker.requested.length >= 3 && tracker.activeCount() === 0, "解除遮罩后应立即向后预载");
    assert(
      JSON.stringify(tracker.requested) === JSON.stringify([2, 3, 4].map((i) => pages.value[i].medium)),
      `解除遮罩后预载顺序错误：${tracker.requested.length} 项`
    );
  } finally {
    app.unmount();
  }
}

/** 3. 设置弹窗「浏览与图片」分区真实表单控件、校验与保存/取消回归。 */
async function testSettingsDialog(): Promise<void> {
  const pinia = createPinia();
  const i18n = createI18n({
    legacy: false,
    locale: "zh-CN",
    messages: { "zh-CN": zhCN, "en-US": enUS, "ja-JP": jaJP },
  });
  const settingsStore = useSettingsStore(pinia);
  let savedStore = {
    ...settingsStore.settings,
    output_dir: "C:\\Users\\demo\\Downloads\\pyxidanthera",
    image_preload_enabled: true,
    image_preload_pages: 6,
  };
  const savePayloads: Record<string, unknown>[] = [];

  const stub = installMyGoStub((method, args) => {
    switch (method) {
      case "Settings.Get":
        return { ...savedStore };
      case "Settings.Preferences":
        return { ...savedStore };
      case "Settings.Save": {
        const patch = args[0] as Record<string, unknown>;
        savePayloads.push(patch);
        savedStore = { ...savedStore, ...patch };
        return { status: "success" };
      }
      default:
        return {};
    }
  });

  const show = ref(false);
  const app = createApp({
    setup() {
      return () =>
        h(SettingsDialog, {
          show: show.value,
          initialSection: "images",
          "onUpdate:show": (v: boolean) => {
            show.value = v;
          },
        });
    },
  })
    .use(pinia)
    .use(i18n);

  app.mount(settingsHost);

  const openDialog = async () => {
    show.value = true;
    await nextTick();
    await waitUntil(
      () => {
        const saveBtn = document.querySelector<HTMLButtonElement>(".settings-dialog-footer md-filled-button");
        return Boolean(document.querySelector("#image-preload-enabled") && saveBtn && !saveBtn.disabled);
      },
      "设置弹窗浏览与图片分区就绪"
    );
    await settle(20);
  };

  try {
    await openDialog();
    const toggle = () => document.querySelector<HTMLInputElement>("#image-preload-enabled")!;
    const pagesInput = () => document.querySelector<HTMLInputElement>("#image-preload-pages")!;
    const saveBtn = () => document.querySelector<HTMLElement>(".settings-dialog-footer md-filled-button")!;
    const cancelBtn = () => document.querySelector<HTMLElement>(".settings-dialog-footer md-text-button")!;

    assert(toggle().checked === true, "默认应勾选图片预加载开关");
    assert(pagesInput().value === "6" && !pagesInput().disabled, "默认预加载页数应为 6 且可编辑");

    // 取消勾选 → 页数输入框禁用；重新勾选 → 恢复可用
    toggle().checked = false;
    toggle().dispatchEvent(new Event("change"));
    await nextTick();
    assert(pagesInput().disabled === true, "关闭开关后预加载页数输入框应禁用");
    toggle().checked = true;
    toggle().dispatchEvent(new Event("change"));
    await nextTick();
    assert(pagesInput().disabled === false, "重新开启开关后输入框应恢复可用");

    // 输入非法值（0 / 21 / 空串）→ 标红且不发起 Settings.Save
    for (const bad of ["0", "21", ""]) {
      pagesInput().value = bad;
      pagesInput().dispatchEvent(new Event("input"));
      await nextTick();
      saveBtn().click();
      await settle(30);
      assert(pagesInput().hasAttribute("error"), `非法值 "${bad}" 保存时应标红`);
      assert(savePayloads.length === 0, `非法值 "${bad}" 不得发起 Settings.Save`);
      assert(show.value === true, "保存校验失败时应留在设置弹窗");
    }

    // 填入非法值后取消勾选开关 → 清除错误、自动恢复合法值并允许保存
    pagesInput().value = "0";
    pagesInput().dispatchEvent(new Event("input"));
    await nextTick();
    toggle().checked = false;
    toggle().dispatchEvent(new Event("change"));
    await nextTick();
    assert(!pagesInput().hasAttribute("error"), "关闭开关后应清除旧的页数错误");
    saveBtn().click();
    await waitUntil(() => !show.value, "关闭开关后应保存成功并关闭弹窗");
    assert(savePayloads.length === 1, "应成功提交一次 Settings.Save");
    assert(
      savePayloads[0].image_preload_enabled === false && savePayloads[0].image_preload_pages === 6,
      `关闭开关保存载荷应包含布尔 false 与合法回落页数 6：${JSON.stringify(savePayloads[0])}`
    );

    // 重开弹窗，开启并修改为 10 保存
    savePayloads.length = 0;
    await openDialog();
    toggle().checked = true;
    toggle().dispatchEvent(new Event("change"));
    await nextTick();
    pagesInput().value = "10";
    pagesInput().dispatchEvent(new Event("input"));
    await nextTick();
    saveBtn().click();
    await waitUntil(() => !show.value, "修改为 10 后保存成功");
    assert(
      savePayloads.length === 1 &&
        savePayloads[0].image_preload_enabled === true &&
        savePayloads[0].image_preload_pages === 10,
      `修改为 10 后保存载荷不符：${JSON.stringify(savePayloads[0])}`
    );

    // 再打开修改为 12 后点取消，不保存且再打开仍为 10
    savePayloads.length = 0;
    await openDialog();
    pagesInput().value = "12";
    pagesInput().dispatchEvent(new Event("input"));
    await nextTick();
    cancelBtn().click();
    await waitUntil(() => !show.value, "取消应关闭设置弹窗");
    assert(savePayloads.length === 0, "取消修改不得触发 Settings.Save");
    await openDialog();
    assert(pagesInput().value === "10", `取消后重开应回显 10，实际 ${pagesInput().value}`);
  } finally {
    app.unmount();
    stub.uninstall();
  }
}

async function run(): Promise<void> {
  const tracker = installImageTracker();
  try {
    await testPreloaderUnit(tracker);
    await testImageViewer(tracker);
    await testSettingsDialog();
  } finally {
    tracker.restore();
  }
}

run()
  .then(() => {
    output.textContent = "PASS：预加载引擎、普通舞台/全屏翻页/竖屏预载、开关与页数设置及表单校验";
    output.dataset.status = "passed";
  })
  .catch((error) => {
    output.textContent = `FAIL：${error instanceof Error ? error.stack : String(error)}`;
    output.dataset.status = "failed";
  });
