/**
 * 验收页共享的 MyGo 运行时桩。
 *
 * 模拟 `window.mygo` 的最小形态，判定与调用协议以 `mygo-runtime` 的实现为准：
 * - `isMyGo()` 只看 `globalThis.mygo` 是否存在；
 * - 生成客户端 `bind()` → `runtime().callWith(method, args)`；
 * - `Page` → `runtime().on(name, listener)`，返回退订函数；
 * - `Channel` → `runtime().channel(onmessage)`，作为参数传给 `Update.Download`。
 *
 * 只在测试页里使用：安装后所有 `api/*` 走真实绑定调用，卸载后回到纯浏览器 mock。
 */
import type { Runtime } from "mygo-runtime";

export type MyGoCallHandler = (method: string, args: unknown[]) => unknown | Promise<unknown>;

export interface MyGoStub {
  /** 派发一个 Go 侧事件（如 `translation:job`、`app:confirm-exit`）。 */
  emit(name: string, payload: unknown): void;
  /** 当前活跃的事件监听数（用于断言订阅 / 退订时机）。 */
  listenerCount(name: string): number;
  /** 记录过的绑定调用（method + 位置参数）。 */
  readonly calls: { method: string; args: unknown[] }[];
  /** 运行期替换调用处理器（例如切换失败 / 成功阶段）。 */
  setHandler(handler: MyGoCallHandler): void;
  /** 卸载桩：删除 globalThis.mygo 并清空监听。 */
  uninstall(): void;
}

/** 生成与 mygo-runtime 同形的 CallError（Go 方法返回 error 时前端收到的错误）。 */
export function callError(method: string, message: string): Error {
  const error = new Error(message);
  error.name = "CallError";
  Object.defineProperty(error, "method", { value: method, enumerable: true });
  return error;
}

/** 结构化错误的线上形态：Go 侧把 {code,field,message} 序列化成 error 文本后经 CallError 传回。 */
export function structuredCallError(method: string, code: string, field: string | null, message: string): Error {
  return callError(method, JSON.stringify({ code, field, message }));
}

interface StubOptions {
  platform?: "win32" | "darwin" | "linux";
  maximized?: boolean;
}

function makeChannel<T>(onmessage?: (value: T) => void) {
  const channel = {
    onmessage: onmessage ?? null as ((value: T) => void) | null,
    onclose: null as (() => void) | null,
    closed: false,
    close() {
      channel.closed = true;
      channel.onclose?.();
    },
    async *[Symbol.asyncIterator](): AsyncIterator<T> {
      // 测试不使用 for await；保留空迭代器以满足 Channel 类型形状。
    },
  };
  return channel;
}

export function installMyGoStub(handler: MyGoCallHandler, options: StubOptions = {}): MyGoStub {
  const listeners = new Map<string, Set<(payload: unknown) => void>>();
  const calls: { method: string; args: unknown[] }[] = [];
  let current = handler;

  const on = (name: string, listener: (payload: unknown) => void): (() => void) => {
    let set = listeners.get(name);
    if (!set) { set = new Set(); listeners.set(name, set); }
    set.add(listener);
    return () => { set.delete(listener); };
  };
  const once = (name: string, listener: (payload: unknown) => void): (() => void) => {
    const unsubscribe = on(name, (payload) => { unsubscribe(); listener(payload); });
    return unsubscribe;
  };
  const call = async (method: string, args: unknown[]): Promise<unknown> => {
    calls.push({ method, args });
    return await current(method, args);
  };

  const windowControls = {
    minimize: async () => {}, maximize: async () => {}, unmaximize: async () => {},
    toggleMaximize: async () => {}, isMaximized: async () => Boolean(options.maximized),
    isMinimized: async () => false, toggleFullScreen: async () => {}, setFullScreen: async () => {},
    isFullScreen: async () => false, close: async () => {}, setTitle: async () => {}, focus: async () => {},
    isFocused: async () => true, setSize: async () => {}, setPosition: async () => {}, center: async () => {},
    setAlwaysOnTop: async () => {}, isAlwaysOnTop: async () => false,
    getBounds: async () => ({ x: 0, y: 0, width: 1200, height: 900 }),
  };

  const runtime = {
    call: (method: string, ...args: unknown[]) => call(method, args),
    callWith: (method: string, args: unknown[]) => call(method, args),
    channel: makeChannel,
    source: () => { throw new Error("测试桩不提供 Source"); },
    on,
    once,
    platform: options.platform ?? "win32",
    windowId: 1,
    version: "1.0.0-beta.7",
    preferences: { accent: null, reduceMotion: false, reduceTransparency: false, highContrast: false, textScale: 1 },
    locale: "zh-CN",
    dir: "ltr" as const,
    windowActive: true,
    window: windowControls,
  } as unknown as Runtime;

  // mygo-runtime 已在全局声明 `window.mygo?: Runtime`；测试页即浏览器窗口。
  window.mygo = runtime;

  return {
    emit(name, payload) {
      for (const listener of [...(listeners.get(name) ?? [])]) listener(payload);
    },
    listenerCount(name) { return listeners.get(name)?.size ?? 0; },
    calls,
    setHandler(next) { current = next; },
    uninstall() {
      if (window.mygo === runtime) delete window.mygo;
      listeners.clear();
    },
  };
}
