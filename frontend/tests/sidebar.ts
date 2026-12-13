/** 启动 dev.ps1 frontend 后，在新标签打开 /tests/sidebar.html。 */
import { assert } from "./assert";

/** 窄窗口阈值 = 横屏基准宽；低于它侧栏自动折叠为 rail（ADR 0066）。 */
const BASELINE_WIDTH = 1200;
/** 保持横屏：宽高比 ≥ 0.8，不触发竖屏专用布局（ADR 0052）。 */
const LANDSCAPE_HEIGHT = 800;
const EXPANDED_WIDTH = 256;
const RAIL_WIDTH = 72;
const MAX_POLLS = 5000;

/** 无头验收由 --virtual-time-budget 驱动：主线程空等时虚拟时钟直奔预算终点而不出帧，只有定时器
 *  轮询期间才出帧。等待一律轮询到条件成立，不直接 await 动画帧；上限按轮询次数计，不看虚拟毫秒。 */
async function waitFor(check: () => boolean, message: string): Promise<void> {
  for (let polls = 0; !check(); polls++) {
    assert(polls < MAX_POLLS, `等待超时：${message}`);
    await new Promise((resolve) => setTimeout(resolve, 1));
  }
}

/** 以指定视口新开一个应用实例；每个场景独立挂载，手动记忆互不串扰。 */
async function open(width: number, height: number): Promise<{ frame: HTMLIFrameElement; doc: Document }> {
  const frame = document.createElement("iframe");
  frame.style.border = "0";
  frame.width = String(width);
  frame.height = String(height);
  frame.src = `/?width=${width}#/browse/home`;
  document.body.append(frame);
  await waitFor(() => frame.contentWindow?.location.search === `?width=${width}` && !!frame.contentDocument?.querySelector(".app-shell"),
    `应用未在 ${width}×${height} 视口挂载`);
  return { frame, doc: frame.contentDocument! };
}

/** 改宽并等应用处理完这次尺寸变化再返回。中间某一档可能与当前形态相同（如手动展开后拉宽），
 *  不等处理完就改回去，后续断言会空转通过。屏障取在 resize 事件上：应用的监听先登记、先执行，
 *  它在同一事件里登记的判定回调必然排在下面这里登记的帧之前；标志位靠轮询读取，不 await 帧。 */
async function resize(frame: HTMLIFrameElement, width: number, height: number): Promise<void> {
  const win = frame.contentWindow!;
  let handled = false;
  const onResize = (): void => { win.requestAnimationFrame(() => { handled = true; }); };
  win.addEventListener("resize", onResize);
  try {
    frame.width = String(width);
    frame.height = String(height);
    await waitFor(() => win.innerWidth === width && handled, `视口 ${width}×${height} 的尺寸变化未被处理`);
    await new Promise<void>((resolve) => setTimeout(resolve, 0)); // 等异步判定回传与渲染冲刷
  } finally {
    win.removeEventListener("resize", onResize);
  }
}

function sider(doc: Document) {
  const shell = doc.querySelector(".app-shell")!;
  return {
    collapsed: shell.classList.contains("collapsed"),
    portrait: shell.classList.contains("is-portrait"),
    width: doc.querySelector(".sidebar")!.getBoundingClientRect().width,
    toggleName: doc.querySelector(".sider-header .collapse")!.getAttribute("aria-label") ?? "",
  };
}

async function expectSider(doc: Document, collapsed: boolean, message: string): Promise<void> {
  await waitFor(() => sider(doc).collapsed === collapsed, message);
  const state = sider(doc);
  assert(state.width === (collapsed ? RAIL_WIDTH : EXPANDED_WIDTH), `${message}：侧栏宽度为 ${state.width}px`);
  assert(state.toggleName === (collapsed ? "展开侧栏" : "收起侧栏"), `${message}：折叠按钮的可访问名称未跟随状态`);
}

function toggle(doc: Document): void {
  doc.querySelector<HTMLElement>(".sider-header .collapse")!.click();
}

async function scenario<T>(width: number, height: number, body: (doc: Document, frame: HTMLIFrameElement) => Promise<T>): Promise<T> {
  const { frame, doc } = await open(width, height);
  try {
    return await body(doc, frame);
  } finally {
    frame.remove();
  }
}

async function run(): Promise<void> {
  // 一、阈值边界与自动往返：基准宽 1200 展开，低 1px 折叠，拉回基准宽再展开。
  await scenario(BASELINE_WIDTH, LANDSCAPE_HEIGHT, async (doc, frame) => {
    await expectSider(doc, false, "横屏基准 1200×800 保持展开");
    assert(!!doc.querySelector(".sider-title") && !!doc.querySelector(".nav-label"), "展开时显示应用简称与导航文字");
    await resize(frame, BASELINE_WIDTH - 1, LANDSCAPE_HEIGHT);
    await expectSider(doc, true, "窄窗口自动折叠");
    assert(!doc.querySelector(".sider-title") && !doc.querySelector(".nav-label"), "折叠为 rail 时只留图标");
    await resize(frame, BASELINE_WIDTH, LANDSCAPE_HEIGHT);
    await expectSider(doc, false, "拉回基准宽度后自动展开");
  });

  // 二、窄窗口手动展开：自动档位未变时保持展开，窄 ↔ 宽往返后仍是展开。
  await scenario(BASELINE_WIDTH - 1, LANDSCAPE_HEIGHT, async (doc, frame) => {
    await expectSider(doc, true, "窄窗口首屏折叠");
    toggle(doc);
    await expectSider(doc, false, "窄窗口可手动展开");
    await resize(frame, BASELINE_WIDTH, LANDSCAPE_HEIGHT);
    await resize(frame, BASELINE_WIDTH - 1, LANDSCAPE_HEIGHT);
    await expectSider(doc, false, "窄 ↔ 宽往返后沿用用户的手动展开");
  });

  // 三、宽窗口手动收起：缩窄时仍收起，回到宽窗口沿用用户的手动收起。
  await scenario(BASELINE_WIDTH, LANDSCAPE_HEIGHT, async (doc, frame) => {
    toggle(doc);
    await expectSider(doc, true, "宽窗口可手动收起");
    await resize(frame, BASELINE_WIDTH - 1, LANDSCAPE_HEIGHT);
    await resize(frame, BASELINE_WIDTH, LANDSCAPE_HEIGHT);
    await expectSider(doc, true, "窄 ↔ 宽往返后沿用用户的手动收起");
  });

  // 四、竖屏最大化布局（ADR 0052）独立生效：够宽但高瘦的视口同样折叠，手动覆盖仍然优先。
  await scenario(1300, 1800, async (doc, frame) => {
    assert(sider(doc).portrait, "高瘦视口应进入竖屏布局");
    await expectSider(doc, true, "竖屏布局的侧栏自动折叠");
    toggle(doc);
    await expectSider(doc, false, "竖屏布局可手动展开");
    await resize(frame, BASELINE_WIDTH, LANDSCAPE_HEIGHT);
    await waitFor(() => !sider(doc).portrait, "退出竖屏布局");
    await expectSider(doc, false, "退出竖屏布局后保持横屏展开");
  });
}

const result = document.querySelector("#sidebar-result")!;
run().then(() => {
  result.textContent = "PASS：阈值边界与自动往返、窄窗口手动展开记忆、宽窗口手动收起记忆、竖屏布局独立折叠与手动覆盖";
  result.setAttribute("data-status", "passed");
}).catch((error: unknown) => {
  const stack = error instanceof Error ? `\n${error.stack}` : "";
  result.textContent = `FAIL：${String(error)}${stack}`;
  result.setAttribute("data-status", "failed");
  console.error(error);
});
