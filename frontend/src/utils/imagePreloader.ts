/**
 * 作品查看器图片预加载引擎：
 * - 统一规范预加载开关与页数边界（与后端 internal/config/validate.go 一致）；
 * - 按阅读方向与优先顺序计算待预载页下标；
 * - 使用受限并发与代次隔离的 Image 预载队列，避免抢占当前页带宽并限制内存占用。
 */

export const IMAGE_PRELOAD_DEFAULT_PAGES = 6;
export const IMAGE_PRELOAD_MIN_PAGES = 1;
export const IMAGE_PRELOAD_MAX_PAGES = 20;

/** 归一化预加载开关（缺省或脏值默认开启）。 */
export function normalizeImagePreloadEnabled(value: unknown): boolean {
  return typeof value === "boolean" ? value : true;
}

/** 归一化预加载页数（非整数或越界回落默认 6 页）。 */
export function normalizeImagePreloadPages(value: unknown): number {
  return typeof value === "number" &&
    Number.isInteger(value) &&
    value >= IMAGE_PRELOAD_MIN_PAGES &&
    value <= IMAGE_PRELOAD_MAX_PAGES
    ? value
    : IMAGE_PRELOAD_DEFAULT_PAGES;
}

export interface BuildPreloadIndicesOptions {
  /** 作品总页数 */
  total: number;
  /** 当前视口/屏幕展示的起始页下标（含） */
  visibleStart: number;
  /** 当前视口/屏幕展示的结束页下标（含） */
  visibleEnd: number;
  /** 向后预读页数 */
  ahead: number;
  /** 向前保留的回看预载页数（低优先级排在队列末尾，默认 0） */
  behind?: number;
  /** 跳过判定（例如已被 DOM 挂载加载的页） */
  skip?: (index: number) => boolean;
}

/**
 * 计算待预载页下标列表：
 * 1. 先按顺序向后取 visibleEnd + 1 .. min(total - 1, visibleEnd + ahead)；
 * 2. 再按从近到远向前取 visibleStart - 1 .. max(0, visibleStart - behind)；
 * 3. 自动跳过 [visibleStart, visibleEnd]、skip(i) 返回 true 的页以及重复项。
 */
export function buildPreloadIndices(options: BuildPreloadIndicesOptions): number[] {
  const { total, visibleStart, visibleEnd, ahead, behind = 0, skip } = options;
  if (total <= 1 || ahead <= 0) return [];

  const start = Math.max(0, visibleStart);
  const end = Math.min(total - 1, visibleEnd);
  if (start > end) return [];

  const result: number[] = [];
  const seen = new Set<number>();

  const tryPush = (index: number): void => {
    if (index < 0 || index >= total) return;
    if (index >= start && index <= end) return;
    if (seen.has(index) || skip?.(index)) return;
    seen.add(index);
    result.push(index);
  };

  const forwardLimit = Math.min(total - 1, end + ahead);
  for (let i = end + 1; i <= forwardLimit; i += 1) {
    tryPush(i);
  }

  const backCount = Math.max(0, behind);
  for (let step = 1; step <= backCount; step += 1) {
    tryPush(start - step);
  }

  return result;
}

export interface ImagePreloaderOptions {
  /** 最大并发预载数（默认 2，避免抢占当前页加载） */
  concurrency?: number;
  /** 内存中保留最近预载成功的 Image 对象上限（默认 24，防长篇漫画内存无限增长） */
  maxRetained?: number;
}

/**
 * 作品页图片后台预载队列：
 * - 替换目标队列时仅保留已在途的请求，未启动的旧目标立即丢弃；
 * - 同一 URL 已完成、已失败或在途时不重复发起；
 * - reset() 递增代次并摘除在途回调（不置空 src，避免向当前文档发无效请求）。
 */
export class ImagePreloader {
  private readonly concurrency: number;
  private readonly maxRetained: number;
  private generation = 0;
  private queue: string[] = [];
  private inFlight = new Map<string, HTMLImageElement>();
  private completed = new Set<string>();
  private failed = new Set<string>();
  private retained = new Map<string, HTMLImageElement>();

  constructor(options: ImagePreloaderOptions = {}) {
    this.concurrency = Math.max(1, options.concurrency ?? 2);
    this.maxRetained = Math.max(0, options.maxRetained ?? 24);
  }

  /** 标记某 URL 已被组件自身 <img> 加载完成，避免后台重复预载并清除失败状态。 */
  markLoaded(url: string): void {
    if (!url) return;
    this.failed.delete(url);
    this.completed.add(url);
    if (this.queue.length > 0) {
      this.queue = this.queue.filter((item) => item !== url);
    }
  }

  /** 清除失败标记（全部或单条），用于用户手动重试或重新启用预加载后。 */
  clearFailed(url?: string): void {
    if (url !== undefined) {
      if (url) this.failed.delete(url);
      return;
    }
    this.failed.clear();
  }

  /** 以新的优先级顺序替换待启动队列，并按并发上限推进加载。 */
  setTargets(urls: string[]): void {
    const nextQueue: string[] = [];
    const seen = new Set<string>();
    for (const url of urls) {
      if (!url || seen.has(url)) continue;
      seen.add(url);
      if (this.completed.has(url) || this.failed.has(url) || this.inFlight.has(url)) continue;
      nextQueue.push(url);
    }
    this.queue = nextQueue;
    this.pump();
  }

  /** 暂停后续预载：清空未启动队列，保留已完成缓存。 */
  pause(): void {
    this.queue = [];
  }

  /** 作废当前代次所有预载状态（切换作品 / 卸载时调用）。 */
  reset(): void {
    this.generation += 1;
    this.queue = [];
    for (const img of this.inFlight.values()) {
      img.onload = null;
      img.onerror = null;
    }
    this.inFlight.clear();
    this.completed.clear();
    this.failed.clear();
    this.retained.clear();
  }

  private retain(url: string, img: HTMLImageElement): void {
    if (this.maxRetained <= 0) return;
    if (this.retained.has(url)) {
      this.retained.delete(url);
    }
    this.retained.set(url, img);
    while (this.retained.size > this.maxRetained) {
      const oldest = this.retained.keys().next().value;
      if (oldest === undefined) break;
      this.retained.delete(oldest);
    }
  }

  private pump(): void {
    while (this.inFlight.size < this.concurrency && this.queue.length > 0) {
      const url = this.queue.shift()!;
      if (!url || this.completed.has(url) || this.failed.has(url) || this.inFlight.has(url)) {
        continue;
      }
      this.start(url);
    }
  }

  private start(url: string): void {
    const gen = this.generation;
    const img = new Image();
    img.decoding = "async";
    let settled = false;

    const finish = (ok: boolean): void => {
      if (settled) return;
      settled = true;
      img.onload = null;
      img.onerror = null;
      if (gen !== this.generation) return;
      if (this.inFlight.get(url) === img) {
        this.inFlight.delete(url);
      }
      if (ok) {
        this.failed.delete(url);
        this.completed.add(url);
        this.retain(url, img);
      } else {
        this.failed.add(url);
      }
      this.pump();
    };

    this.inFlight.set(url, img);
    img.onload = () => finish(true);
    img.onerror = () => finish(false);
    img.src = url;
    // 浏览器缓存同步命中时，部分环境下 onload 可能不触发，微任务兜底防止槽位泄漏
    if (img.complete && img.naturalWidth > 0) {
      queueMicrotask(() => {
        if (!settled && gen === this.generation) {
          finish(true);
        }
      });
    }
  }
}
