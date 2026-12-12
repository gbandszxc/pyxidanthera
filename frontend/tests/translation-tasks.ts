/**
 * 多小说并行整篇翻译与底栏后台指示验收（ADR 0031 / 0034）：
 * store 的 Job 快照隔离、seq 追赶、底栏单/多任务形态、暂停与终态的计数语义、任务菜单跳转。
 * 只使用 mock IPC，不访问模型服务。
 */
import { assert, check } from "./assert";
import { createApp, nextTick } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import { createMemoryHistory, createRouter } from "vue-router";
import DownloadStatusBar from "../src/components/download/DownloadStatusBar.vue";
import { useTranslationStore } from "../src/stores/translation";
import type { NovelTranslationInput, TranslationJobEvent, TranslationJobSnapshot } from "../src/api/translation";
import { installMyGoStub } from "./mygo-stub";
import zhCN from "../src/locales/zh-CN";
import enUS from "../src/locales/en-US";
import "../src/styles/main.css";
import "../src/material";

const settle = async () => { await nextTick(); await new Promise(resolve => setTimeout(resolve, 30)); };

const jobs = new Map<string, TranslationJobSnapshot>();
let seq = 0;
let startCalls = 0;
let previewVersion = 0;
let previewGate = Promise.resolve();

const EMPTY_COUNTS = { pages: 2, chunks: 3, translated: 0, reviewed: 0, needs_repair: 0, skipped: 0, terms: 0 };
const EMPTY_USAGE = { input: 0, output: 0, total: 0 };

function newJob(novelId: number): TranslationJobSnapshot {
  return {
    job_id: `2026102400${String(novelId).padStart(4, "0")}-aaaaaa`,
    novel_id: novelId,
    state: "queued",
    phase: "prepare_source",
    counts: { ...EMPTY_COUNTS },
    chunk_ids: ["c0001", "c0003", "c0004"],
    current: null,
    usage: { ...EMPTY_USAGE },
    elapsed_ms: 0,
    preview: { summary: "", reasoning: "" },
    message: "queued",
    error_code: null,
    seq: 0,
    constraint_version: 1,
    budget: { used: 0, limit: 80, remaining: 80, manual_extra: 0 },
    already_target_language: false,
    target_language: "zh-CN",
  };
}

function emit(jobId: string, patch: Partial<TranslationJobSnapshot>): void {
  const current = jobs.get(jobId);
  assert(current, `任务 ${jobId} 存在`);
  seq += 1;
  const next = { ...current!, ...patch, seq };
  jobs.set(jobId, next);
  const payload: TranslationJobEvent = {
    seq: next.seq, job_id: next.job_id, novel_id: next.novel_id, state: next.state, phase: next.phase,
    counts: next.counts, current: next.current, usage: next.usage, elapsed_ms: next.elapsed_ms,
    preview: next.preview, message: next.message, error_code: next.error_code,
  };
  stub.emit("translation:job", payload);
}

const stub = installMyGoStub(async (method, args) => {
  if (method === "Translation.Jobs") return { seq, jobs: [...jobs.values()] };
  if (method === "Translation.Status") {
    const found = [...jobs.values()].find(job => job.job_id === args[0]);
    if (!found) throw new Error("任务不存在");
    return found;
  }
  if (method === "Translation.Start") {
    startCalls++;
    const novelId = (args[0] as { novel_id: number }).novel_id;
    const existing = [...jobs.values()].find(job => job.novel_id === novelId);
    if (existing && !args[1]) return { job: existing, already_target_language: false };
    const created = newJob(novelId);
    jobs.set(created.job_id, created);
    return { job: created, already_target_language: false };
  }
  if (method === "Translation.Preview") {
    const draft_version = ++previewVersion;
    await previewGate;
    return { chunk_id: args[1], draft_version };
  }
  if (method === "Translation.Result") return null;
  if (method === "Translation.Pause" || method === "Translation.Resume" || method === "Translation.Cancel") return null;
  return {};
});

const novel = (id: number, title: string): NovelTranslationInput => ({ novel_id: id, title, tags: [], description: "", content: "アリスは微笑んだ。" });
const jobId = (novelId: number) => `2026102400${String(novelId).padStart(4, "0")}-aaaaaa`;

const pinia = createPinia();
const i18n = createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zhCN, "en-US": enUS } });
const router = createRouter({
  history: createMemoryHistory(),
  routes: [
    { path: "/", component: { template: "<div/>" } },
    { path: "/browse/work/novel/:id", component: { template: "<div/>" } },
    { path: "/tools/tasks", component: { template: "<div/>" } },
  ],
});

async function run() {
  await router.push("/");
  const host = document.createElement("div");
  document.body.append(host);
  const app = createApp(DownloadStatusBar).use(pinia).use(i18n).use(router);
  app.mount(host);
  await settle();
  const store = useTranslationStore(pinia);
  const statusButton = () => host.querySelector<HTMLElement>(".status-translation");
  const picker = () => host.querySelector<HTMLElement>(".translation-picker");

  assert(!statusButton(), "空闲时不占位");

  // ===== 不同小说并行（每本一条 Job） =====
  await store.start(novel(1, "星の帰り道"));
  await store.start(novel(2, "海辺の手紙"));
  await settle();
  assert(startCalls === 2, "不同小说各自启动，不互相排队");
  check(store.activeJobs.length === 2, "两条活跃 Job 并存");
  assert(store.activeFor(1)?.novel_id === 1 && store.activeFor(2)?.novel_id === 2, "按小说取各自的 Job");
  assert(statusButton()?.textContent?.includes("后台 2 个翻译任务正在进行"), "全部在推进时显示计数文案");

  // ===== 进度事件按 Job 隔离，旧 seq 丢弃 =====
  emit(jobId(1), { state: "running", phase: "translate", counts: { ...EMPTY_COUNTS, translated: 2 }, current: { page: 1, chunk_id: "c0002", role: "translator" }, usage: { input: 100, output: 20, total: 120 }, preview: { summary: "甲小说的摘要", reasoning: "" }, elapsed_ms: 5000 });
  await settle();
  assert(store.activeFor(1)?.counts.translated === 2 && store.activeFor(2)?.counts.translated === 0, "进度事件不串任务");
  assert(store.activeFor(1)?.preview.summary === "甲小说的摘要" && store.activeFor(2)?.preview.summary === "", "预览按 Job 隔离");
  const stale = store.activeFor(1)!.seq;
  emit(jobId(1), { state: "running", phase: "review", counts: { ...EMPTY_COUNTS, translated: 1 } });
  // 重复、乱序和迟到的事件均不得回退当前 Job，也不得改写其他小说。
  const current = store.activeFor(1)!;
  for (const seq of [stale, current.seq, 0, stale, current.seq]) {
    store.ingest({ ...current, seq, phase: "translate", counts: { ...EMPTY_COUNTS, translated: 0 } } as TranslationJobEvent);
    assert(store.activeFor(1)?.seq === current.seq && store.activeFor(1)?.phase === "review", "每个旧事件均被丢弃");
    assert(store.activeFor(2)?.counts.translated === 0, "丢弃旧事件后其他小说的进度不变");
  }
  await settle();
  assert(store.activeFor(1)?.counts.translated === 1, "seq 小于本地的事件被丢弃");
  assert(store.activeFor(1)?.phase === "review", "阶段不被旧事件回退");

  assert(store.activeFor(1)?.chunk_ids?.join() === "c0001,c0003,c0004", "不含计划的进度事件不得抹掉细分块 ID");

  // 相同块 ID 跨 Job 同时缓存。每次仅变更一种计数，只有相关 Job 的过期内容可以回源。
  const reads = (id: number) => stub.calls.filter(c => c.method === "Translation.Preview" && c.args[0] === jobId(id)).length;
  for (const field of ["terms", "translated", "reviewed", "needs_repair", "skipped"] as const) {
    for (const id of [1, 2]) await store.preview(jobId(id), "c0001");
    const before = [reads(1), reads(2)];
    const counts = store.activeFor(1)!.counts;
    emit(jobId(1), { counts: { ...counts, [field]: counts[field] + 1 } });
    for (const id of [1, 2]) await store.preview(jobId(id), "c0001");
    assert(reads(1) === before[0] + Number(field !== "terms") && reads(2) === before[1], `预览按 Job 和内容计数失效 ${field}`);
  }

  const readCounts = [reads(1), reads(2)];
  const changed = jobs.get(jobId(1))!;
  jobs.set(jobId(1), { ...changed, constraint_version: changed.constraint_version + 1 });
  await store.refreshJobs();
  for (const id of [1, 2]) await store.preview(jobId(id), "c0001");
  assert(reads(1) === readCounts[0] + 1 && reads(2) === readCounts[1], "约束版本变化不能清除其他 Job 的预览");

  // ===== 重复启动同小说：后端合并，前端不重复计数 =====
  await store.start(novel(1, "星の帰り道"));
  await settle();
  check(store.activeJobs.length === 2, "同小说重复启动不产生第二条活跃 Job");
  assert(store.jobs.size === 2, "同小说重复启动复用既有 Job 快照");

  // ===== 底栏多任务：计数入口 + 选择菜单 =====
  assert(host.querySelectorAll(".status-translation").length === 1, "多任务只有一个入口");
  const countLabel = statusButton()!.querySelector<HTMLElement>(".translation-full")!;
  assert(countLabel.scrollWidth <= countLabel.clientWidth + 1, `计数文案完整显示（scrollWidth ${countLabel.scrollWidth} / clientWidth ${countLabel.clientWidth}）`);
  assert(statusButton()?.getAttribute("aria-haspopup") === "menu" && statusButton()?.getAttribute("aria-expanded") === "false", "计数入口声明菜单语义");
  statusButton()!.click();
  await settle();
  assert(picker()?.getAttribute("role") === "menu", "点击计数入口浮出任务选择菜单");
  assert(document.activeElement === picker(), "打开后焦点进入菜单");
  const items = [...host.querySelectorAll<HTMLElement>(".picker-item")];
  assert(items.length === 2, "菜单按活跃 Job 列出条目");
  assert(items[0].textContent?.includes("星の帰り道") && items[0].textContent?.includes("第 1 页"), "条目标题为小说名与当前页");
  assert(items[0].textContent?.includes("审查译文") && items[0].textContent?.includes("已用"), "条目回显阶段与已用时间");
  assert(items[1].textContent?.includes("海辺の手紙"), "两个任务都可选择");
  // Esc 关闭并回到入口焦点。
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
  await settle();
  assert(!picker() && document.activeElement === statusButton(), "Esc 关闭菜单并把焦点还给入口");
  // 透明遮罩外部点击关闭。
  statusButton()!.click(); await settle();
  host.querySelector<HTMLElement>(".translation-backdrop")!.click(); await settle();
  assert(!picker(), "点击外部关闭菜单");
  // 选择条目进入对应小说。
  statusButton()!.click(); await settle();
  host.querySelectorAll<HTMLElement>(".picker-item-main")[1].click();
  await settle();
  assert(router.currentRoute.value.path === "/browse/work/novel/2", "选择条目进入该小说页");
  assert(!picker(), "跳转后菜单关闭");

  // ===== 暂停不冒充进行中，但仍计入后台 =====
  emit(jobId(2), { state: "paused", message: "paused" });
  await settle();
  check(store.activeJobs.length === 2, "暂停任务仍计入后台");
  assert(statusButton()?.textContent?.includes("后台 2 个翻译任务") && !statusButton()?.textContent?.includes("正在进行"), "混有暂停任务时不谎称正在进行");
  statusButton()!.click(); await settle();
  const pausedItem = [...host.querySelectorAll<HTMLElement>(".picker-item")].find(el => el.textContent?.includes("海辺の手紙"));
  assert(pausedItem?.textContent?.includes("已暂停"), "菜单条目回显暂停状态");
  assert(pausedItem?.querySelector(".picker-dot.is-paused"), "暂停任务状态点保持中性");
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); await settle();

  // ===== 单任务：长标题不挤坏左侧下载区 =====
  emit(jobId(2), { state: "cancelled", message: "cancelled" });
  await settle();
  check(store.activeJobs.length === 1, "取消的任务退出后台");
  assert(statusButton()?.textContent?.includes("星の帰り道") && statusButton()?.textContent?.includes("第 1 页") && statusButton()?.textContent?.includes("翻译中"), "只剩一个任务时恢复单任务样式");

  // ===== 完成：终态不占位 =====
  emit(jobId(1), { state: "completed", message: "completed", counts: { ...EMPTY_COUNTS, translated: 3, reviewed: 3 } });
  await settle();
  check(store.activeJobs.length === 0, "完成任务退出后台");
  assert(!statusButton(), "任务结束底栏入口退场");
  assert(store.jobFor(1)?.state === "completed", "终态快照保留供浮层回看");
  for (const id of [1, 2]) {
    const frozen = store.elapsedFor(store.jobFor(id)!);
    for (const elapsed_ms of [12000, 90000, 130000]) {
      emit(jobId(id), { elapsed_ms });
      assert(store.elapsedFor(store.jobFor(id)!) === frozen, "完成或取消后的迟到计时不得继续累加");
    }
  }

  // ===== 窄窗短文案 =====
  await store.start(novel(3, "短"));
  await store.start(novel(4, "短"));
  emit(jobId(3), { state: "running", phase: "translate" });
  emit(jobId(4), { state: "running", phase: "translate" });
  await settle();
  assert(host.querySelector(".translation-short")?.textContent?.includes("2 个翻译中"), "窄窗提供计数短文案");
  emit(jobId(3), { state: "completed" });
  emit(jobId(4), { state: "completed" });
  await settle();
  check(store.activeJobs.length === 0, "完成任务全部退场");

  // 不依赖具体宽度比例，验证标题缩略时下载与取消入口仍然可用。
  await store.start(novel(5, "短"));
  const bar = host.querySelector<HTMLElement>(".download-status")!;
  const link = bar.querySelector<HTMLElement>(".status-link")!;
  for (const width of [640, 820, 1280]) {
    host.style.width = `${width}px`;
    for (const title of ["短", "远行手记".repeat(50), "Unbroken".repeat(50)]) {
      store.registerTitle(5, title);
      await nextTick();
      const single = statusButton()!;
      const badge = single.getBoundingClientRect();
      const cancel = bar.querySelector<HTMLElement>(".status-cancel")!.getBoundingClientRect();
      const download = [...link.querySelectorAll("span")].map(el => el.getBoundingClientRect());
      assert(single.title.includes(title) && badge.width > 0, `${width} 任务保留完整提示`);
      assert(download.length >= 2 && download.every(rect => rect.width > 0 && rect.right <= badge.left && Math.abs(rect.top - download[0].top) < 1),
        `${width} 下载文案单行可见且与翻译入口分离`);
      assert(badge.right <= cancel.left && cancel.right <= bar.getBoundingClientRect().right, `${width} 取消入口未被挤出底栏`);
    }
  }
  host.style.width = "";
  emit(jobId(5), { state: "cancelled" });
  await nextTick();
  check(store.activeJobs.length === 0, "长标题任务结束");

  // ===== 多小说任务状态互不覆盖 =====
  await store.start(novel(6, "甲"), false);
  await store.start(novel(7, "乙"), false);
  emit(jobId(6), { state: "needs_attention", counts: { ...EMPTY_COUNTS, translated: 2, needs_repair: 1 } });
  emit(jobId(7), { state: "running", phase: "review", counts: { ...EMPTY_COUNTS, translated: 3, reviewed: 1 } });
  await settle();
  assert(store.activeFor(6)?.state === "needs_attention" && store.activeFor(6)?.counts.needs_repair === 1, "甲小说待处理状态独立");
  assert(store.activeFor(7)?.state === "running" && store.activeFor(7)?.counts.reviewed === 1, "乙小说进度不被甲覆盖");
  assert(statusButton()?.textContent?.includes("后台 2 个翻译任务") && !statusButton()?.textContent?.includes("正在进行"), "含待处理任务时计数不冒充进行中");
  statusButton()!.click(); await settle();
  const needsItem = [...host.querySelectorAll<HTMLElement>(".picker-item")].find(el => el.textContent?.includes("甲"));
  assert(needsItem?.textContent?.includes("需要处理"), "菜单区分需要处理状态");
  assert(statusButton()?.textContent?.includes("后台 2 个翻译任务"), "计数入口保持完整");

  // 真实 IPC 顺序可与调用顺序相反。旧请求即便在新结果之后才完成，也不能重新填充缓存。
  const id = jobId(7);
  for (const refresh of [false, true]) {
    let reject!: (error: Error) => void;
    previewGate = new Promise((_, fail) => { reject = fail; });
    const before = reads(7);
    const waiting = Promise.allSettled([store.preview(id, "c0002", true), store.preview(id, "c0002")]);
    await nextTick();
    assert(reads(7) === before + 1, "同块并发读取只发一次 IPC");
    previewGate = Promise.resolve();
    if (refresh) await store.preview(id, "c0002", true);
    reject(new Error("模拟预览失败"));
    assert((await waiting).every(result => result.status === "rejected"), "同一失败传给所有在等待读取者");
    await store.preview(id, "c0002");
    assert(reads(7) === before + 2, refresh ? "旧失败不删除新结果" : "失败后可立即重试");
  }
  for (const action of ["force", "progress", "publish", "remove", "reset"]) {
    let release!: () => void;
    previewGate = new Promise(resolve => { release = resolve; });
    const before = reads(7);
    const stalePreview = store.preview(id, "c0001", true);
    await nextTick();
    assert(reads(7) === before + 1, `${action} 旧请求已发出`);
    previewGate = Promise.resolve();
    if (action === "progress") emit(id, { counts: { ...store.jobFor(7)!.counts, reviewed: 2 } });
    if (action === "publish") emit(id, { phase: "publish" });
    if (action === "remove") {
      jobs.delete(id);
      await store.refreshJobs(Date.now() + 1);
      assert(!store.jobFor(7), "快照中已删除的任务退出本地索引");
    }
    if (action === "reset") store.reset();
    const cleared = action === "remove" || action === "reset";
    if (cleared) {
      release();
      await stalePreview;
    }
    const latest = store.preview(id, "c0001", action === "force");
    await nextTick();
    assert(reads(7) === before + 2, `${action} 后须重新读取`);
    const fresh = await latest;
    release();
    const old = await stalePreview;
    const cached = await store.preview(id, "c0001");
    assert(fresh.draft_version > old.draft_version && cached.draft_version === fresh.draft_version && reads(7) === before + 2,
      `${action} 迟到的旧预览不得覆写缓存`);
  }

  document.querySelector<HTMLOutputElement>("#translation-tasks-result")!.textContent = "PASS：Job 快照按小说隔离、预览失效与迟到响应、seq 追赶丢弃旧事件、重复启动合并、底栏单/多任务形态、暂停/待处理不冒充进行中、终态退场、长标题不挤坏下载区、选择菜单焦点与跳转";
}
run().catch(error => {
  document.querySelector<HTMLOutputElement>("#translation-tasks-result")!.textContent = `FAIL: ${error.message}`;
  console.error(error);
});
