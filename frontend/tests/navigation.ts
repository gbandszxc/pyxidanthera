/** 启动 dev.ps1 frontend 后，在新标签打开 /tests/navigation.html#/browse/home。 */
import { assert } from "./assert";
import { nextTick } from "vue";
import router from "../src/router";


async function waitFor(check: () => boolean): Promise<void> {
  const deadline = Date.now() + 5000;
  while (!check()) {
    assert(Date.now() < deadline, `等待页面超时（${router.currentRoute.value.path}）`);
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
}

async function click(selector: string, expectedPath?: string): Promise<void> {
  await waitFor(() => !!document.querySelector(selector));
  (document.querySelector(selector) as HTMLElement).click();
  if (expectedPath) await waitFor(() => router.currentRoute.value.fullPath === expectedPath);
  await nextTick();
}

async function back(expectedPath: string): Promise<void> {
  const selector = router.currentRoute.value.path.startsWith("/browse/work/")
    ? ".work-topbar md-icon-button, .topbar md-icon-button"
    : ".page-back";
  await click(selector, expectedPath);
}

function checkInlineBack(): void {
  const button = document.querySelector(".page-back");
  assert(button && button.closest(".page-heading, .author-heading"), "返回必须并入标题或资料行");
  assert(!button.textContent?.trim(), "图标返回不显示常驻文字");
  assert(button.getAttribute("aria-label") === button.getAttribute("title"), "返回保留一致的可访问名称与悬停提示");
}

async function checkDock(doc: Document, controls: string[], content: string): Promise<void> {
  const main = doc.querySelector<HTMLElement>(".app-content")!;
  // 窄视口下侧栏自动折叠，内容区更宽后短页面可能不再溢出一屏；正文滚不动就无从验证吸顶，
  // 这时压低视口制造滚动余量（上限保持横屏，不触发竖屏布局）。
  const viewport = doc.defaultView!.frameElement as HTMLIFrameElement | null;
  if (viewport && main.scrollHeight < main.clientHeight + 120) viewport.height = String(Math.min(720, Math.max(240, main.scrollHeight - 240)));
  const fixed = controls.map((selector) => doc.querySelector(selector)!);
  const moving = doc.querySelector(content)!;
  const before = fixed.map((el) => el.getBoundingClientRect().top);
  const contentTop = moving.getBoundingClientRect().top;
  main.scrollTo({ top: main.scrollTop + 120, behavior: "instant" });
  await waitFor(() => moving.getBoundingClientRect().top < contentTop);
  assert(main.scrollTop > 0 && moving.getBoundingClientRect().top < contentTop, `${doc.location.hash} 正文可以独立滚动（${main.scrollTop}/${main.scrollHeight - main.clientHeight}）`);
  assert(fixed.every((el, i) => Math.abs(el.getBoundingClientRect().top - before[i]) <= 1), "返回和资料必须留在顶栏");
}

function setField(doc: Document, selector: string, value: string): void {
  const input = doc.querySelector<HTMLElement & { value: string }>(selector)!;
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

async function run(): Promise<void> {
  await router.isReady();
  assert(!router.options.history.state.back, "请在新标签运行，保证无上游历史");
  assert(!document.querySelector(".page-back"), "首页无历史时隐藏返回按钮");

  // 深链首开都回首页，replace 不会制造「首页 ↔ 深链」循环。
  for (const path of ["/browse/user/100004", "/browse/work/novel/9000005", "/browse/work/illust/9000005", "/browse/series/novel/700012"]) {
    await router.replace(path);
    await nextTick();
    if (!path.startsWith("/browse/work/")) checkInlineBack();
    await back("/browse/home");
    assert(!router.options.history.state.back, "兜底不得把孤儿页重新压栈");
  }

  // 复现用户链路：真实点击首页卡片和作品作者，再逐层返回。
  await click(".work-card");
  await waitFor(() => router.currentRoute.value.path.startsWith("/browse/work/"));
  const workPath = router.currentRoute.value.fullPath;
  await click(".author-row");
  await waitFor(() => router.currentRoute.value.path.startsWith("/browse/user/"));
  await back(workPath);
  await back("/browse/home");

  // 相关推荐必须保留当前作品，不能覆盖它。
  await router.push("/browse/work/illust/9000005");
  await click(".side-panel .work-card");
  await waitFor(() => router.currentRoute.value.path !== "/browse/work/illust/9000005");
  await back("/browse/work/illust/9000005");
  await back("/browse/home");

  // 正文内链：评论里的 pixiv 链接站内跳转（已封装页面），返回逐层回原作品而非兜底。
  await router.push("/browse/work/illust/9000005");
  await nextTick();
  await new Promise((resolve) => setTimeout(resolve, 50));
  await click(".work-topbar md-icon-button.comments-panel-toggle");
  await waitFor(() => !!document.querySelector(".side-panel .text-link"));
  const commentLink = [...document.querySelectorAll<HTMLElement>(".side-panel .text-link")]
    .find((el) => el.textContent?.includes("/artworks/9000012"));
  assert(commentLink, "mock 评论首条应含 /artworks/9000012 链接");
  commentLink.click();
  await waitFor(() => router.currentRoute.value.fullPath === "/browse/work/illust/9000012");
  await back("/browse/work/illust/9000005");

  // 描述内链接同样站内跳转；小说阅读器 jumpuri 锚文本链到目标作品页。
  const descLink = [...document.querySelectorAll<HTMLElement>(".description .text-link")]
    .find((el) => el.textContent?.includes("/artworks/9000012"));
  assert(descLink, "mock 描述应含 /artworks/9000012 链接");
  descLink.click();
  await waitFor(() => router.currentRoute.value.fullPath === "/browse/work/illust/9000012");
  await back("/browse/work/illust/9000005");
  await router.push("/browse/work/novel/9000005");
  await waitFor(() => !!document.querySelector(".novel-content .text-link"));
  const jumpuriLink = [...document.querySelectorAll<HTMLElement>(".novel-content .text-link")]
    .find((el) => el.textContent?.trim() === "跳转到插画 9000012");
  assert(jumpuriLink, "mock 正文应含 jumpuri 锚文本链接");
  jumpuriLink.click();
  await waitFor(() => router.currentRoute.value.fullPath === "/browse/work/illust/9000012");
  // 内链逐层返回：9000012 → 小说（来路）→ 插画 9000005（小说来路）→ 首页
  await back("/browse/work/novel/9000005");
  await back("/browse/work/illust/9000005");
  await back("/browse/home");

  // 跨页面、多层堆栈、工具旧路径重定向与完整 query 恢复。
  const chain = [
    "/browse/search?word=landscape&kind=novel",
    "/browse/work/novel/9000005",
    "/browse/series/novel/700012",
    "/browse/series/illust/700012",
    "/browse/user/100004",
    "/browse/work/manga/9000002",
    "/illustration?sourceType=single&sourceId=9000002",
    "/saucenao",
    "/tools/history",
    "/browse/history",
    "/browse/ranking?kind=novel&mode=daily",
  ];
  const visited = [router.currentRoute.value.fullPath];
  for (const path of chain) {
    await router.push(path);
    await nextTick();
    await new Promise((resolve) => setTimeout(resolve, 50));
    if (!path.startsWith("/browse/work/")) checkInlineBack();
    visited.push(router.currentRoute.value.fullPath);
  }
  for (const path of visited.slice(0, -1).reverse()) await back(path);

  // 回退后另走分支：旧的前进分支被原生历史替换，新分支仍可返回。
  // /browse/discover 已是重定向（→ /browse/home），返回落在重定向目标。
  await router.push("/browse/discover");
  await router.push("/browse/feed");
  await back("/browse/home");
  await router.push("/browse/bookmark");
  await back("/browse/home");

  for (const path of ["/browse/illustration", "/browse/manga", "/browse/novel", "/browse/watchlist"]) {
    await router.push(path);
    await nextTick();
    checkInlineBack();
    await back("/browse/home");
  }

  // 真实 640px iframe 触发媒体查询，检查窄窗和长标题的返回点击区域。
  const frame = document.createElement("iframe");
  frame.style.border = "0";
  frame.width = "640";
  frame.height = "800";
  document.body.append(frame);
  try {
    for (const path of ["/browse/search", "/browse/user/100004", "/browse/me", "/browse/series/novel/700012"]) {
      frame.src = `/#${path}`;
      await waitFor(() => frame.contentWindow?.location.hash === `#${path}` && !!frame.contentDocument?.querySelector(".page-back"));
      const doc = frame.contentDocument!;
      const button = doc.querySelector(".page-back")!;
      const box = button.getBoundingClientRect();
      assert(box.width === 40 && box.height === 40, "窄窗返回点击区域保持 40×40");
      const heading = doc.querySelector(".page-heading");
      if (heading) {
        const title = heading.querySelector("h1");
        if (title) title.textContent = "用于验证窄窗口换行的长标题".repeat(10);
        assert(heading.scrollWidth <= heading.clientWidth, "长标题不能挤出返回按钮或造成横向溢出");
      }
      if (path.startsWith("/browse/user/") || path === "/browse/me") {
        await waitFor(() => !!doc.querySelector(".author-name[title]") && !!doc.querySelector(".works-pane .work-card"));
        const name = doc.querySelector(".author-name")!;
        name.textContent = "用于验证窄窗口省略的长昵称".repeat(10);
        const heading = name.closest(".author-heading")!;
        assert(heading.scrollWidth <= heading.clientWidth, "长昵称与资料操作不能撑出资料条");
        await checkDock(doc, [".page-back", ".author-name", ".open-browse", ".bio-preview"], ".works-pane .work-card");
      }
    }

    // 让每个页面以确定的初始视口挂载，避免依赖真实屏幕或开发版布局开关。
    for (const [width, height] of [[680, 1000], [1000, 680]]) {
      frame.width = String(width);
      frame.height = String(height);
      frame.src = `/?size=${width}#/browse/work/illust/9000005`;
      await waitFor(() => frame.contentWindow?.location.search === "?size=" + width && !!frame.contentDocument?.querySelector(".work-body"));
      const sheet = frame.contentDocument!;
      const shell = sheet.querySelector(".app-shell")!;
      const portrait = width < height;
      assert(shell.classList.contains("is-portrait") === portrait && shell.clientHeight === height &&
        shell.clientWidth === width, "竖屏适配不能让应用根节点被子面板的尺寸约束裁切");
      assert((sheet.defaultView!.getComputedStyle(sheet.querySelector(".work-body")!).flexDirection === "column") === portrait,
        "竖屏时只让作品区纵向排列，横屏保持原布局");
    }
    frame.width = "640";
    frame.height = "640";
    frame.src = "/#/saucenao";
    await waitFor(() => !!frame.contentDocument?.querySelector(".guide-bar md-text-button:last-child"));
    const doc = frame.contentDocument!;
    doc.querySelector<HTMLElement>(".guide-bar md-text-button:last-child")!.click();
    await waitFor(() => !!doc.querySelector(".settings-dialog[open] #saucenao-api-key"));
    setField(doc, "#saucenao-api-key", "mock-api-key");
    doc.querySelector<HTMLElement>(".settings-dialog-footer md-filled-button")!.click();
    await waitFor(() => !doc.querySelector(".settings-dialog[open]") && !doc.querySelector(".guide-bar"));
    doc.querySelector<HTMLButtonElement>(".input-card .mode-link")!.click();
    await waitFor(() => !!doc.querySelector(".url-field"));
    setField(doc, ".url-field", "https://example.com/image.jpg");
    await nextTick();
    doc.querySelector<HTMLElement>(".search-btn")!.click();
    await waitFor(() => !!doc.querySelector(".result-expand"));
    const scores = () => [...doc.querySelectorAll(".result-item .sim-value")].map(el => parseFloat(el.textContent!));
    const toggle = () => doc.querySelector<HTMLElement>(".result-expand");
    toggle()!.click();
    await waitFor(() => toggle()?.getAttribute("aria-expanded") === "true");
    const all = scores();
    assert(all.length === Number(doc.querySelector(".result-count")?.textContent?.match(/\d+/)?.[0]) && all.every((score, i) => i === 0 || all[i - 1] >= score), "展开后所有来源的结果统一按相似度降序排列");
    toggle()!.click();
    await waitFor(() => scores().length < all.length);
    assert(scores().every((score, i) => score === all[i]), "折叠后保留最高相似度前缀");
    const [first, second] = doc.querySelectorAll(".result-item");
    const cover = first.querySelector(".thumb")!.getBoundingClientRect();
    assert(first.getBoundingClientRect().top === second.getBoundingClientRect().top, "以图识图结果同排展示多张图片");
    assert(cover.width > 96 && cover.height <= 144, "搜图缩略图区保持紧凑");
    const thumbnail = first.querySelector("img")!;
    assert(doc.defaultView?.getComputedStyle(thumbnail).objectFit === "scale-down", "低分辨率搜图结果不可放大");
    await checkDock(doc, [".page-back", ".saucenao-heading h1"], ".result-section");
    const openMatch = first.querySelector<HTMLButtonElement>(".result-open")!;
    openMatch.focus({ preventScroll: true });
    assert(doc.defaultView?.getComputedStyle(first.querySelector(".result-external")!).opacity === "1", "键盘聚焦时可见原网页入口");
    openMatch.click();
    await waitFor(() => frame.contentWindow?.location.hash.startsWith("#/browse/work/illust/") === true);
  } finally {
    frame.remove();
  }
}

const result = document.querySelector("#navigation-result")!;
run().then(() => {
  result.textContent = "PASS：深链兜底、首页→详情→作者、相关推荐、正文内链与多层返回、query、重定向、新分支、滚动时顶栏常驻";
  result.setAttribute("data-status", "passed");
}).catch((error: unknown) => {
  const stack = error instanceof Error ? `\n${error.stack}` : "";
  result.textContent = `FAIL：${String(error)}${stack}`;
  result.setAttribute("data-status", "failed");
  console.error(error);
});
