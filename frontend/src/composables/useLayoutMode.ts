/**
 * 窗口几何驱动的两个布局信号：竖屏最大化「isPortrait」与窄窗口「isNarrow」。
 *
 * 竖屏旋转显示器「最大化」布局判定（P0 判定地基）：
 *  - 进入：窗口最大化 && 逻辑宽高比 < 0.8 && 逻辑高度 ≥ 900
 *  - 退出（滞回，避免边界抖动）：比例 ≥ 0.88 或逻辑高度 < 820；非最大化作为硬门直接退出
 *    （回归要求：竖屏专用布局只作用于竖屏最大化，横屏 / 非最大化窗口沿用横屏布局）。
 *
 * 窄窗口（ADR 0066）：逻辑宽度 < 1200（横屏基准 1200×800 的宽）即为窄，与是否最大化无关。
 * 只看视口宽，初值同步取得、首帧即正确；侧栏折叠不改变视口宽、没有反馈回路，故不设滞回。
 *
 * 非 MyGo（浏览器 / dev 预览）用 window.innerWidth/innerHeight 作逻辑像素降级，并把
 * 「最大化」视为成立（浏览器无 OS 最大化概念），使按形状判定仍可用。import.meta.env.DEV
 * 下额外支持 window.__FORCE_LAYOUT__ 与 URL ?layout= 强制覆盖，供浏览器验收；Vite 生产
 * 构建把 DEV 视为常量 false，该覆盖分支被整体 tree-shake，不含于产物。
 *
 * 本 composable 只导出判定 ref；其余组件不 import 它，统一靠 .app-shell 的 is-portrait /
 * collapsed 祖先 class 在自己的 scoped CSS 内响应（共享契约）。窄窗口只折叠侧栏，不另加 class。
 */
import { onBeforeUnmount, onMounted, ref, type Ref } from "vue";
import { currentWindow } from "mygo-runtime";
import { isMyGo } from "../api/host";

const RATIO_ENTER = 0.8;
const RATIO_EXIT = 0.88;
const HEIGHT_ENTER = 900;
const HEIGHT_EXIT = 820;
/** 窄窗口阈值 = 横屏基准宽（也是窗口默认宽，见 internal/app/host.go）；低于它侧栏自动折叠为 rail。 */
const NARROW_WIDTH = 1200;

type ForceLayout = "portrait" | "landscape";

declare global {
  interface Window {
    /** dev 验收钩子：强制竖屏 / 横屏；生产构建不含读取分支。 */
    __FORCE_LAYOUT__?: ForceLayout;
  }
}

interface Metrics {
  width: number;
  height: number;
  maximized: boolean;
}

/** dev 强制覆盖：window 变量优先，其次 URL ?layout=（兼容 hash 路由 #/...?layout=portrait）。 */
function readOverride(): ForceLayout | null {
  const forced = window.__FORCE_LAYOUT__;
  if (forced === "portrait" || forced === "landscape") return forced;
  for (const src of [window.location.search, window.location.hash]) {
    const q = src.indexOf("?");
    if (q < 0) continue;
    const value = new URLSearchParams(src.slice(q + 1)).get("layout");
    if (value === "portrait" || value === "landscape") return value;
  }
  return null;
}

export function useLayoutMode(): { isPortrait: Ref<boolean>; isNarrow: Ref<boolean> } {
  const isPortrait = ref(false);
  // 窄宽初值同步取自视口宽：首帧就按它折叠；之后随竖屏信号在同一份快照里推进（见 evaluate）。
  const isNarrow = ref(window.innerWidth < NARROW_WIDTH);
  let evalSeq = 0; // 单调递增：丢弃过期的异步判定结果
  let frame = 0;
  let devCleanup: (() => void) | undefined;

  /** 读取当前逻辑尺寸与最大化状态。
   * 窗口内 CSS 像素即 DIP（MyGo 的窗口尺寸与页面视口同单位），最大化状态走
   * currentWindow.isMaximized()（需 Go 侧调用 mygo.BindWindowControls()）。 */
  async function readMetrics(): Promise<Metrics> {
    const width = window.innerWidth;
    const height = window.innerHeight;
    if (isMyGo()) {
      try {
        return { width, height, maximized: await currentWindow.isMaximized() };
      } catch {
        // IPC 不可用时最大化未知视为否，避免误判。
        return { width, height, maximized: false };
      }
    }
    // 浏览器 / dev：无 OS 最大化概念，视作目标窗口以便按形状判定。
    return { width, height, maximized: true };
  }

  /** 带滞回的状态机；非最大化是硬门。 */
  function applyHysteresis(m: Metrics): void {
    if (!m.maximized) {
      isPortrait.value = false;
      return;
    }
    const ratio = m.height > 0 ? m.width / m.height : Number.POSITIVE_INFINITY;
    if (!isPortrait.value) {
      if (ratio < RATIO_ENTER && m.height >= HEIGHT_ENTER) isPortrait.value = true;
    } else if (ratio >= RATIO_EXIT || m.height < HEIGHT_EXIT) {
      isPortrait.value = false;
    }
  }

  async function evaluate(): Promise<void> {
    const seq = ++evalSeq;
    const m = await readMetrics();
    if (seq !== evalSeq) return; // 有更新的判定发起，丢弃本次结果
    if (import.meta.env.DEV && readOverride() !== null) return; // dev 强制覆盖优先，不覆盖
    // 两个信号取自同一份窗口快照并同帧推进：一次跨越两道阈值（窄窗直接最大化到竖屏）时，
    // 自动决策不变，侧栏不会先展开再折叠地闪一下。
    isNarrow.value = m.width < NARROW_WIDTH;
    applyHysteresis(m);
  }

  function recompute(): void {
    if (import.meta.env.DEV) {
      const override = readOverride();
      if (override !== null) {
        // 强制覆盖只钉住竖屏信号；窄窗口仍按真实视口宽判定。
        isNarrow.value = window.innerWidth < NARROW_WIDTH;
        isPortrait.value = override === "portrait";
        return;
      }
    }
    void evaluate();
  }

  /** resize 事件密集，用 rAF 合帧，每帧只判定一次。 */
  function schedule(): void {
    if (frame) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      recompute();
    });
  }

  /**
   * dev 验收钩子：控制台运行期改 window.__FORCE_LAYOUT__ 或 hash 里 ?layout= 时，
   * 普通赋值不触发事件，故轮询检测变化并重新判定；恒在 import.meta.env.DEV 分支内，
   * 生产构建整体消除。
   */
  function installDevOverride(onChange: () => void): () => void {
    let cached = readOverride();
    const poll = (): void => {
      const current = readOverride();
      if (current !== cached) {
        cached = current;
        onChange();
      }
    };
    window.addEventListener("hashchange", poll);
    const timer = window.setInterval(poll, 200);
    return () => {
      window.removeEventListener("hashchange", poll);
      clearInterval(timer);
    };
  }

  onMounted(() => {
    recompute();
    window.addEventListener("resize", schedule);
    if (import.meta.env.DEV) devCleanup = installDevOverride(recompute);
  });

  onBeforeUnmount(() => {
    evalSeq++; // 作废全部在途异步判定
    if (frame) cancelAnimationFrame(frame);
    window.removeEventListener("resize", schedule);
    devCleanup?.();
  });

  return { isPortrait, isNarrow };
}
