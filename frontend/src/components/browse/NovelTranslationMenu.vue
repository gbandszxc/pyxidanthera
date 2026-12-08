<script setup lang="ts">
/**
 * 小说翻译浮层（整篇 Job 版，计划 §8.3）。
 *
 * 头部：整篇作品 · N 页 · M 块 + 状态点/状态摘要；四个 tab：
 * - 状态：阶段、计数、进度、当前页/块、实时摘要、已用与用量（TranslationProgressBanner）；
 *   等待确认时另给引导卡，一键切到术语与风格页并滚到确认按钮；
 * - 术语与风格：等待确认时编辑并「确认并继续」，否则只读展示冻结版本；
 * - 预览：块列表 + 选中块原文/译文对照（未译块明确标示）；
 * - 问题：审查问题汇总，未解决块置顶。
 *
 * 关闭浮层 / Esc / 外部点击只关面板，不取消任务；焦点回到入口。
 * 状态摘要是唯一 aria-live 区，进度与逐帧预览不播报。
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useI18n } from "vue-i18n";
import { errorMessage } from "../../api/host";
import {
  isActiveJobState,
  type ChunkPreview,
  type ConstraintConflict,
  type ConstraintTermEdit,
  type PublishStatus,
  type TranslationConstraints,
  type TranslationIssueRow,
  type TranslationIssues,
  type TranslationJobSnapshot,
  type TranslationMode,
} from "../../api/translation";
import { useTranslationStore } from "../../stores/translation";
import { useSettingsStore } from "../../stores/settings";
import { notify } from "../../ui/notify";
import TranslationProgressBanner from "./TranslationProgressBanner.vue";

const props = defineProps<{
  modelValue: TranslationMode;
  /** 该小说最新的 Job 快照（含终态）；null = 从未启动过整篇翻译。 */
  job: TranslationJobSnapshot | null;
  /** 阅读器给出的当前状态摘要（唯一播报文本）。 */
  status: string;
  error: boolean;
  disabled: boolean;
  /** 已有可读译文（任意页）。 */
  translated: boolean;
  /** 原文已是目标语言、本次未请求模型。 */
  skipped: boolean;
  /** 作品总页数（来自阅读器分页）。 */
  pages: number;
  /** 启动请求在途（读者持有 store.start 的 promise，用于禁用重复点击）。 */
  starting: boolean;
  /** 投影结果状态；partial / needs_attention 时提示存在未解决块。 */
  resultStatus: PublishStatus | null;
  resultUnresolved: number;
}>();
const emit = defineEmits<{
  "update:modelValue": [mode: TranslationMode];
  /** 请求启动整篇翻译；force = 重新翻译。 */
  start: [force: boolean];
}>();

const { t } = useI18n();
const store = useTranslationStore();
const settingsStore = useSettingsStore();

const currentModel = computed(() => settingsStore.settings.translation_model);
const availableModels = computed(() => {
  const models = settingsStore.settings.translation_models || [];
  if (currentModel.value && !models.includes(currentModel.value)) {
    return [currentModel.value, ...models];
  }
  return models;
});

const modelSelectRef = ref<HTMLElement | null>(null);

async function copyModelId(): Promise<void> {
  if (!currentModel.value) return;
  try {
    await navigator.clipboard.writeText(currentModel.value);
    notify(t("common.copied"));
  } catch (err) {
    actionError.value = errorMessage(err);
  }
}

/**
 * 针对 Material Web select 的 shadow DOM 穿透补丁：
 * 1. 约束未展开 label 单行、溢出省略截断（修复 flex item 默认 min-width: auto 撑破容器换行）；
 * 2. 展开菜单内部允许模型 ID 正常折行并完整展示；
 * 3. 兼容首次打开时 LitElement 异步渲染 Shadow DOM，具备 updateComplete 等待与微任务重试。
 */
async function patchSelectEllipsis(retries = 8): Promise<void> {
  const select = modelSelectRef.value as (HTMLElement & {
    updateComplete?: Promise<boolean>;
    shadowRoot?: ShadowRoot | null;
  }) | null;
  if (!select) return;

  if (select.updateComplete) {
    try {
      await select.updateComplete;
    } catch {}
  }

  if (!select.shadowRoot) {
    if (retries > 0) {
      requestAnimationFrame(() => void patchSelectEllipsis(retries - 1));
    }
    return;
  }

  if (!select.shadowRoot.querySelector("style[data-ellipsis]")) {
    const style = document.createElement("style");
    style.setAttribute("data-ellipsis", "true");
    style.textContent = `
      :host {
        min-width: 0 !important;
        max-width: 196px !important;
        white-space: nowrap !important;
        overflow: hidden !important;
        display: inline-flex !important;
        resize: none !important;
      }
      .field, .select {
        min-width: 0 !important;
        max-width: 100% !important;
        overflow: hidden !important;
      }
      md-menu {
        max-width: 220px !important;
        --__menu-max-width: 220px !important;
      }
      .menu-wrapper {
        max-width: 220px !important;
      }
      #label {
        min-width: 0 !important;
        width: 100% !important;
        overflow: hidden !important;
        text-overflow: ellipsis !important;
        white-space: nowrap !important;
        display: block !important;
      }
    `;
    select.shadowRoot.appendChild(style);
  }

  const field = select.shadowRoot.querySelector("md-outlined-field") as (HTMLElement & {
    updateComplete?: Promise<boolean>;
    shadowRoot?: ShadowRoot | null;
  }) | null;

  let fieldDone = false;
  if (field) {
    if (field.updateComplete) {
      try {
        await field.updateComplete;
      } catch {}
    }
    if (field.shadowRoot) {
      if (!field.shadowRoot.querySelector("style[data-ellipsis]")) {
        const fieldStyle = document.createElement("style");
        fieldStyle.setAttribute("data-ellipsis", "true");
        fieldStyle.textContent = `
          :host {
            min-width: 0 !important;
            max-width: 100% !important;
            overflow: hidden !important;
            resize: none !important;
          }
          .container, .field, .container-overflow {
            min-width: 0 !important;
            max-width: 100% !important;
            overflow: hidden !important;
            resize: none !important;
          }
          .middle, .content {
            min-width: 0 !important;
            max-width: 100% !important;
            overflow: hidden !important;
          }
        `;
        field.shadowRoot.appendChild(fieldStyle);
      }
      fieldDone = true;
    }
  }

  const options = select.querySelectorAll("md-select-option");
  options.forEach((opt) => {
    const el = opt as HTMLElement & { shadowRoot?: ShadowRoot | null };
    if (el.shadowRoot && !el.shadowRoot.querySelector("style[data-wrap]")) {
      const optStyle = document.createElement("style");
      optStyle.setAttribute("data-wrap", "true");
      optStyle.textContent = `
        #item, md-item {
          height: auto !important;
          min-height: 40px !important;
          white-space: normal !important;
          max-width: 220px !important;
        }
      `;
      el.shadowRoot.appendChild(optStyle);
      const item = el.shadowRoot.querySelector("md-item");
      if (item && item.shadowRoot && !item.shadowRoot.querySelector("style[data-wrap]")) {
        const itemStyle = document.createElement("style");
        itemStyle.setAttribute("data-wrap", "true");
        itemStyle.textContent = `
          .text {
            height: auto !important;
            white-space: normal !important;
            word-break: break-all !important;
            overflow-wrap: anywhere !important;
            line-height: 1.4 !important;
            max-width: 190px !important;
          }
        `;
        item.shadowRoot.appendChild(itemStyle);
      }
    }
  });

  if (!fieldDone && retries > 0) {
    requestAnimationFrame(() => void patchSelectEllipsis(retries - 1));
  }
}

const open = ref(false);
const panel = ref<HTMLElement | null>(null);

watch([open, availableModels, currentModel], () => {
  if (open.value) {
    void nextTick(() => void patchSelectEllipsis());
  }
});

async function onModelChange(model: string) {
  if (!model || model === currentModel.value) return;
  try {
    await settingsStore.saveSettings({ translation_model: model });
    void nextTick(patchSelectEllipsis);
  } catch (err) {
    actionError.value = errorMessage(err);
  }
}

interface Focusable { focus(): void }
const trigger = ref<Focusable | null>(null);

type TabKey = "state" | "terms" | "preview" | "issues";
const tab = ref<TabKey>("state");
const tabs = computed(() => [
  { key: "state" as const, label: t("translation.job.tabState") },
  { key: "terms" as const, label: t("translation.job.tabTerms") },
  { key: "preview" as const, label: t("translation.job.tabPreview") },
  { key: "issues" as const, label: t("translation.job.tabIssues") },
]);
const tablist = ref<HTMLElement | null>(null);

const job = computed(() => props.job);
const state = computed(() => job.value?.state ?? "none");
const chunks = computed(() => job.value?.counts.chunks ?? 0);
const scopeText = computed(() => t("translation.job.scope", { pages: props.pages, chunks: chunks.value }));
const stateLabel = computed(() => (job.value ? t(`translation.job.state.${state.value}`) : t("translation.job.state.none")));
const phaseLabel = computed(() => (job.value ? t(`translation.job.phase.${job.value.phase}`) : ""));

/** 忙碌：启动中或后端仍在推进；用于禁用动作按钮（重复点击不重复派发）。 */
const busy = computed(() => Boolean(job.value && ["queued", "running", "pausing", "cancelling"].includes(job.value.state)));
const awaiting = computed(() => state.value === "awaiting_confirmation");

/** 状态点语义：失败/待处理 error、进行中 primary、完成绿、其余中性。 */
const tone = computed(() => {
  if (props.error || state.value === "needs_attention") return "error";
  if (state.value === "completed") return "done";
  if (busy.value || awaiting.value) return "busy";
  return "idle";
});

const canStart = computed(() => !props.disabled && !busy.value && !awaiting.value);
const canPause = computed(() => Boolean(job.value && ["queued", "running"].includes(job.value.state)));

/**
 * 两种待处理形态（错误码只在 needs_attention / interrupted 下有意义）：
 * - budget_exhausted：调用预算用尽，直接「继续」会立刻再停，只能先追加预算；
 * - content_refused：部分分块被模型按内容政策拒绝，可跳过后继续。
 */
const budgetPending = computed(() => {
  const current = job.value;
  if (!current || (current.state !== "needs_attention" && current.state !== "interrupted")) return false;
  return current.error_code === "budget_exhausted";
});
const refusedPending = computed(() => {
  const current = job.value;
  if (!current || (current.state !== "needs_attention" && current.state !== "interrupted")) return false;
  return current.error_code === "content_refused";
});
/** 追加档位（+64 / +128 / +256），默认 +64。 */
const BUDGET_TIERS = [64, 128, 256] as const;
const budgetTier = ref<number>(64);
/** 被拒块明细：空数组时禁用跳过按钮并提示暂无明细。 */
const refusedIds = computed(() => job.value?.refused_chunks ?? []);

const canResume = computed(() => {
  if (!job.value || !["paused", "needs_attention", "interrupted"].includes(job.value.state)) return false;
  // 预算耗尽时不出现原「继续」：没有余量，点了只会立刻再次停下。
  return !budgetPending.value;
});
const canCancel = computed(() => Boolean(job.value && isActiveJobState(job.value.state)));
/** 可重新发起（整篇原文一次提交）：从未开始、已完成或已取消。 */
const startable = computed(() => !job.value || job.value.state === "completed" || job.value.state === "cancelled" || job.value.state === "deleted");
const startLabel = computed(() => {
  if (props.skipped) return t("translation.translateAnyway");
  return job.value ? t("translation.job.retranslateJob") : t("translation.job.startJob");
});
/** 只在可发起任务时显示「开始 / 重新翻译」；失败 / 中断态与「继续」并存，
 * 作为资源版本失效等无法续跑场景的出路（force 新建任务）。 */
const showStart = computed(
  () =>
    canStart.value &&
    (startable.value ||
      props.skipped ||
      job.value?.state === "needs_attention" ||
      job.value?.state === "interrupted"),
);
/** 错误码只对需要处理/失败的任务有意义；完成态残留的旧错误码不展示。 */
const errorCode = computed(() => {
  const current = job.value;
  if (!current?.error_code) return "";
  return current.state === "needs_attention" || current.state === "interrupted" ? current.error_code : "";
});
/** 错误码的可读描述：有本地化映射时显示描述并附原始码，否则原样显示。 */
const errorCodeText = computed(() => {
  const code = errorCode.value;
  if (!code) return "";
  const key = `translation.job.errorCodes.${code}`;
  const desc = t(key);
  return desc === key ? code : `${desc}（${code}）`;
});
/** 失败 / 中断时显示后端给出的可读原因（如「还有 2 个分块未翻译」）。 */
const failureMessage = computed(() => {
  const current = job.value;
  if (!current?.message) return "";
  return current.state === "needs_attention" || current.state === "interrupted" ? current.message : "";
});

const partialNotice = computed(() => {
  if (props.resultStatus === "complete") return "";
  if (props.resultStatus === "partial") return t("translation.job.partial", { count: props.resultUnresolved });
  if (props.resultStatus === "needs_attention") return t("translation.job.needsAttentionNotice", { count: props.resultUnresolved });
  return "";
});

// ===== 动作 =====

const pending = ref("");
const actionError = ref("");

async function run(key: string, action: () => Promise<void>): Promise<void> {
  if (pending.value) return;
  pending.value = key;
  actionError.value = "";
  try {
    await action();
  } catch (error) {
    actionError.value = errorMessage(error);
  } finally {
    pending.value = "";
  }
}

/** 启动请求的本地去抖：parent 的 store.start 返回前按钮不可再次触发。 */
function requestStart(force: boolean): void {
  if (props.starting) return;
  emit("start", force);
}

function pauseJob(): void { if (job.value) void run("pause", () => store.pause(job.value!.job_id)); }
function resumeJob(): void { if (job.value) void run("resume", () => store.resume(job.value!.job_id)); }
function cancelJob(): void { if (job.value) void run("cancel", () => store.cancel(job.value!.job_id)); }

/** 追加预算并继续：后端追加后不自动恢复，成功后显式续跑；任一步失败走 actionError。 */
function grantBudgetAndResume(): void {
  const current = job.value;
  if (!current) return;
  void run("budget", async () => {
    await store.grantBudget(current.job_id, budgetTier.value);
    await store.resume(current.job_id);
  });
}

/** 跳过被拒块：后端校验通过后自动恢复任务，成功后轻提示（计数区也会显示已跳过）。 */
function skipRefusedChunks(): void {
  const current = job.value;
  if (!current) return;
  const ids = current.refused_chunks ?? [];
  void run("refused", async () => {
    await store.skipRefused(current.job_id, ids);
    notify(t("translation.job.refusedSkipDone", { count: ids.length }));
  });
}

// ===== 术语与风格 =====

const constraints = ref<TranslationConstraints | null>(null);
const constraintsLoading = ref(false);
const constraintsUnavailable = ref(false);
const draftTerms = ref<ConstraintTermEdit[]>([]);
const draftStyle = ref("");
const termsEditable = computed(() => awaiting.value || constraints.value?.awaiting_confirmation === true);

interface StructuredStyleForm {
  genre: StyleGenre;
  perspective: StylePerspective;
  tendencies: string[];
  forbidden: string[];
  customNotes: string;
}

const STYLE_GENRE_OPTIONS = ["light_novel", "literature", "daily", "fantasy", "auto"] as const;
type StyleGenre = typeof STYLE_GENRE_OPTIONS[number];

const STYLE_PERSPECTIVE_OPTIONS = ["first_person", "third_person", "auto"] as const;
type StylePerspective = typeof STYLE_PERSPECTIVE_OPTIONS[number];

const STYLE_TENDENCY_OPTIONS = [
  "colloquial",
  "catchphrases",
  "honorifics",
  "split_sentences",
  "preserve_syntax",
  "preserve_spacing",
  "onomatopoeia",
] as const;

const STYLE_FORBIDDEN_OPTIONS = [
  "strict_terms",
  "no_hallucination",
  "no_translationese",
  "no_summary",
] as const;

const styleViewMode = ref<"form" | "raw">("form");
const styleForm = ref<StructuredStyleForm>({
  genre: "auto",
  perspective: "auto",
  tendencies: [],
  forbidden: [],
  customNotes: "",
});

function parseStyleToStructured(raw: string): StructuredStyleForm {
  const result: StructuredStyleForm = {
    genre: "auto",
    perspective: "auto",
    tendencies: [],
    forbidden: [],
    customNotes: "",
  };
  const trimmed = raw.trim();
  if (!trimmed) {
    result.genre = "light_novel";
    result.tendencies = ["colloquial", "split_sentences", "preserve_spacing"];
    result.forbidden = ["strict_terms", "no_hallucination", "no_translationese"];
    return result;
  }

  // 1. JSON 解析（Pass 1 扫描模型产出结构化对象）
  if (trimmed.startsWith("{") && trimmed.endsWith("}")) {
    try {
      const obj = JSON.parse(trimmed) as Record<string, unknown>;
      const textType = String(obj.text_type || obj.genre || "").toLowerCase();
      if (textType.includes("小说") || textType.includes("light") || textType.includes("acg")) result.genre = "light_novel";
      else if (textType.includes("文学") || textType.includes("正剧")) result.genre = "literature";
      else if (textType.includes("日常") || textType.includes("喜剧")) result.genre = "daily";
      else if (textType.includes("奇幻") || textType.includes("史诗")) result.genre = "fantasy";

      const dist = String(obj.narrative_distance || obj.perspective || "").toLowerCase();
      if (dist.includes("第一人称") || dist.includes("贴近角色") || dist.includes("主观")) result.perspective = "first_person";
      else if (dist.includes("第三人称") || dist.includes("客观") || dist.includes("全知")) result.perspective = "third_person";

      const dialogue = String(obj.dialogue || "").toLowerCase();
      const syntax = String(obj.syntax || "").toLowerCase();
      const formality = String(obj.formality || "").toLowerCase();
      if (dialogue.includes("口语") || formality.includes("口语")) result.tendencies.push("colloquial");
      if (dialogue.includes("口癖") || dialogue.includes("语尾") || dialogue.includes("习惯")) result.tendencies.push("catchphrases");
      if (dialogue.includes("敬语") || dialogue.includes("礼貌") || dialogue.includes("层级")) result.tendencies.push("honorifics");
      if (syntax.includes("拆") || syntax.includes("短句")) result.tendencies.push("split_sentences");
      if (syntax.includes("长句") || syntax.includes("保留原文句式")) result.tendencies.push("preserve_syntax");
      if (syntax.includes("排版") || syntax.includes("换行") || syntax.includes("留白")) result.tendencies.push("preserve_spacing");

      const annotation = String(obj.annotation || "").toLowerCase();
      if (annotation.includes("拟声") || annotation.includes("汉化")) result.tendencies.push("onomatopoeia");

      if (Array.isArray(obj.forbidden)) {
        const forbList = obj.forbidden.map(String).join(" ");
        if (forbList.includes("术语") || forbList.includes("译名")) result.forbidden.push("strict_terms");
        if (forbList.includes("增删") || forbList.includes("信息")) result.forbidden.push("no_hallucination");
        if (forbList.includes("翻译腔") || forbList.includes("直译")) result.forbidden.push("no_translationese");
        if (forbList.includes("大纲") || forbList.includes("文体") || forbList.includes("总结")) result.forbidden.push("no_summary");
      }

      const rest: string[] = [];
      if (obj.notes) rest.push(String(obj.notes));
      if (obj.emotion) rest.push(String(obj.emotion));
      result.customNotes = rest.join("；");
      return result;
    } catch {
      // 容错回退
    }
  }

  // 2. 自然文本关键词识别与回填（保留全文本在 customNotes，确保 100% 回显与测试兼容）
  result.customNotes = trimmed;
  const lower = trimmed.toLowerCase();
  if (lower.includes("第一人称")) result.perspective = "first_person";
  else if (lower.includes("第三人称")) result.perspective = "third_person";

  if (lower.includes("轻小说") || lower.includes("通俗") || lower.includes("acg")) result.genre = "light_novel";
  else if (lower.includes("文学") || lower.includes("严肃") || lower.includes("正剧")) result.genre = "literature";
  else if (lower.includes("日常") || lower.includes("喜剧")) result.genre = "daily";
  else if (lower.includes("奇幻") || lower.includes("史诗")) result.genre = "fantasy";

  if (lower.includes("口语")) result.tendencies.push("colloquial");
  if (lower.includes("口癖") || lower.includes("语癖")) result.tendencies.push("catchphrases");
  if (lower.includes("敬语") || lower.includes("礼貌")) result.tendencies.push("honorifics");
  if (lower.includes("短句") || lower.includes("拆分长句")) result.tendencies.push("split_sentences");
  if (lower.includes("长句保留") || lower.includes("保留原文句式")) result.tendencies.push("preserve_syntax");
  if (lower.includes("排版") || lower.includes("留白")) result.tendencies.push("preserve_spacing");
  if (lower.includes("拟声")) result.tendencies.push("onomatopoeia");

  if (lower.includes("锁定译名") || lower.includes("固定术语")) result.forbidden.push("strict_terms");
  if (lower.includes("增删") || lower.includes("幻觉") || lower.includes("漏译")) result.forbidden.push("no_hallucination");
  if (lower.includes("翻译腔") || lower.includes("机械直译")) result.forbidden.push("no_translationese");
  if (lower.includes("大纲") || lower.includes("总结文体")) result.forbidden.push("no_summary");

  return result;
}

function syncDraftStyleFromForm(): void {
  const form = styleForm.value;
  const hasOptions =
    form.genre !== "auto" ||
    form.perspective !== "auto" ||
    form.tendencies.length > 0 ||
    form.forbidden.length > 0;

  if (!hasOptions && form.customNotes.trim()) {
    draftStyle.value = form.customNotes.trim();
    return;
  }

  const sections: string[] = [];
  if (form.genre !== "auto") {
    sections.push(`文体基调：${t(`translation.job.styleGenres.${form.genre}`)}`);
  }
  if (form.perspective !== "auto") {
    sections.push(`叙述视角：${t(`translation.job.stylePerspectives.${form.perspective}`)}`);
  }
  if (form.tendencies.length) {
    const list = form.tendencies.map((k) => t(`translation.job.styleTendencyOptions.${k}`)).join("、");
    sections.push(`语言与句式：${list}`);
  }
  if (form.forbidden.length) {
    const list = form.forbidden.map((k) => t(`translation.job.styleForbiddenOptions.${k}`)).join("、");
    sections.push(`严格禁止：${list}`);
  }
  const custom = form.customNotes.trim();
  if (custom) {
    sections.push(`补充要求：${custom}`);
  }
  draftStyle.value = sections.join("；\n");
}

function setGenre(genre: StyleGenre): void {
  styleForm.value.genre = genre;
  syncDraftStyleFromForm();
}

function setPerspective(perspective: StylePerspective): void {
  styleForm.value.perspective = perspective;
  syncDraftStyleFromForm();
}

function toggleTendency(key: string): void {
  const list = styleForm.value.tendencies;
  const idx = list.indexOf(key);
  if (idx >= 0) list.splice(idx, 1);
  else list.push(key);
  syncDraftStyleFromForm();
}

function toggleForbidden(key: string): void {
  const list = styleForm.value.forbidden;
  const idx = list.indexOf(key);
  if (idx >= 0) list.splice(idx, 1);
  else list.push(key);
  syncDraftStyleFromForm();
}

function onCustomNotesInput(val: string): void {
  styleForm.value.customNotes = val;
  syncDraftStyleFromForm();
}

function onRawStyleInput(val: string): void {
  draftStyle.value = val;
  styleForm.value.customNotes = val;
}

function setStyleMode(mode: "form" | "raw"): void {
  styleViewMode.value = mode;
  if (mode === "raw") {
    syncDraftStyleFromForm();
  }
}

function toEdits(terms: TranslationConstraints["terms"]): ConstraintTermEdit[] {
  return terms.map((term) => ({
    source_term: term.source_term,
    locked_translation: term.locked_translation,
    term_type: term.term_type ?? "",
    aliases: [...(term.aliases ?? [])],
    notes: term.notes ?? "",
  }));
}

async function loadConstraints(): Promise<void> {
  const current = job.value;
  if (!current) { constraints.value = null; constraintsUnavailable.value = false; return; }
  constraintsLoading.value = true;
  constraintsUnavailable.value = false;
  try {
    const data = await store.constraints(current.job_id);
    if (job.value?.job_id !== current.job_id) return;
    constraints.value = data;
    constraintsUnavailable.value = data === null;
    if (data) {
      draftTerms.value = toEdits(data.terms);
      draftStyle.value = data.style;
      styleForm.value = parseStyleToStructured(data.style);
    }
  } finally {
    if (job.value?.job_id === current.job_id) constraintsLoading.value = false;
  }
}

async function submitConfirm(): Promise<void> {
  const current = job.value;
  if (!current) return;
  await run("confirm", async () => {
    await store.confirm(current.job_id, draftTerms.value, draftStyle.value);
    await loadConstraints();
  });
}

function setTermTranslation(index: number, value: string): void {
  const term = draftTerms.value[index];
  if (term) draftTerms.value[index] = { ...term, locked_translation: value };
}

function setTermNotes(index: number, value: string): void {
  const term = draftTerms.value[index];
  if (term) draftTerms.value[index] = { ...term, notes: value };
}

/** 冲突条目：优先 source_term + reason，缺字段时回退 JSON 片段（只读诊断信息）。 */
function conflictText(conflict: ConstraintConflict): string {
  const term = conflict.source_term ?? "";
  const reason = conflict.reason ?? (Array.isArray(conflict.candidates) ? conflict.candidates.join(" / ") : "");
  if (term && reason) return `${term} — ${reason}`;
  if (term) return term;
  return JSON.stringify(conflict);
}

/** 术语类型：已知类型走词库，未知回退后端原值。 */
const TERM_TYPES = ["person", "place", "organization", "term", "title", "other"] as const;
function termTypeLabel(type: string): string {
  return (TERM_TYPES as readonly string[]).includes(type) ? t(`translation.job.termTypes.${type}`) : type;
}

/** 严重度：已知级别走词库，未知回退原值。 */
const SEVERITIES = ["critical", "major", "minor"] as const;
function severityLabel(severity: string): string {
  return (SEVERITIES as readonly string[]).includes(severity) ? t(`translation.job.severity.${severity}`) : severity;
}

/** 问题处置口径：minor 只是建议，major / critical 才是待修。 */
function issueStatusLabel(severity: string): string {
  return severity === "minor" ? t("translation.job.issueStatus.suggestion") : t("translation.job.issueStatus.repair");
}

// ===== 预览 =====

const chunkIds = computed(() => {
  if (job.value?.chunk_ids?.length) return job.value.chunk_ids;
  // 旧快照（无计划字段）回退到序号；细分后的任务会因此漏块，仅作兼容。
  return Array.from({ length: Math.min(chunks.value, 200) }, (_, index) => `c${String(index + 1).padStart(4, "0")}`);
});
const previews = ref(new Map<string, ChunkPreview>());
const failedPreviews = ref(new Set<string>());
const loadingPreviews = ref(new Set<string>());
const previewListLoading = ref(false);
const selectedChunk = ref("");
let previewToken = 0;

function chunkStatus(id: string): "translated" | "untranslated" | "repair" | "pending" {
  if (failedPreviews.value.has(id)) return "untranslated";
  const data = previews.value.get(id);
  if (!data) return "pending";
  if (data.needs_repair) return "repair";
  return data.translated?.length ? "translated" : "untranslated";
}

async function loadChunk(id: string): Promise<void> {
  const current = job.value;
  if (!current || previews.value.has(id) || failedPreviews.value.has(id) || loadingPreviews.value.has(id)) return;
  const token = previewToken; // 快照：清空重取（flush）后此响应整体过期，写回与收尾都不得干扰新一轮
  loadingPreviews.value = new Set(loadingPreviews.value).add(id);
  try {
    const data = await store.preview(current.job_id, id);
    if (token !== previewToken || job.value?.job_id !== current.job_id) return;
    previews.value = new Map(previews.value).set(id, data);
  } catch {
    if (token === previewToken && job.value?.job_id === current.job_id) failedPreviews.value = new Set(failedPreviews.value).add(id);
  } finally {
    if (token === previewToken && job.value?.job_id === current.job_id) {
      const next = new Set(loadingPreviews.value);
      next.delete(id);
      loadingPreviews.value = next;
    }
  }
}

/** 预取全部块（并发 3），列表状态点随到达逐步点亮；切 tab / 换 Job 时中止。 */
async function prefetchChunks(): Promise<void> {
  const token = ++previewToken;
  const ids = chunkIds.value;
  if (!ids.length) { previewListLoading.value = false; return; }
  previewListLoading.value = true;
  if (!selectedChunk.value) selectedChunk.value = ids[0];
  let cursor = 0;
  const workers = Array.from({ length: Math.min(3, ids.length) }, async () => {
    while (cursor < ids.length && token === previewToken) {
      const id = ids[cursor++];
      await loadChunk(id);
    }
  });
  await Promise.all(workers);
  if (token === previewToken) previewListLoading.value = false;
}

const selectedPreview = computed(() => previews.value.get(selectedChunk.value) ?? null);
const selectedFailure = computed(() => failedPreviews.value.has(selectedChunk.value));
const selectedLoading = computed(() => loadingPreviews.value.has(selectedChunk.value));

/**
 * 已通过块的建议条数：审查结论为 pass 的块可能附带 minor issues，
 * 它们不是待修项，只在通过标签上提示数量。
 */
const selectedSuggestionCount = computed(() => {
  const preview = selectedPreview.value;
  const review = preview?.review;
  if (!preview?.reviewed || !review || review.verdict !== "pass") return 0;
  return review.issues.filter((issue) => issue.severity === "minor").length;
});
const reviewedBadgeText = computed(() => {
  const preview = selectedPreview.value;
  if (!preview?.reviewed) return t("translation.job.notReviewed");
  if (selectedSuggestionCount.value > 0) {
    return t("translation.job.reviewedWithSuggestions", { count: selectedSuggestionCount.value });
  }
  return t("translation.job.reviewed");
});

function translatedFor(preview: ChunkPreview, segmentId: string): string {
  return preview.translated?.find((item) => item.id === segmentId)?.text ?? "";
}

function selectChunk(id: string): void {
  selectedChunk.value = id;
  void loadChunk(id);
}

// ===== 问题 =====

const issueData = ref<TranslationIssues | null>(null);
const issuesLoading = ref(false);
const issuesUnavailable = ref(false);

async function loadIssues(): Promise<void> {
  const current = job.value;
  if (!current) { issueData.value = null; return; }
  issuesLoading.value = true;
  issuesUnavailable.value = false;
  try {
    const data = await store.issues(current.job_id);
    if (job.value?.job_id !== current.job_id) return;
    issueData.value = data;
    issuesUnavailable.value = data === null;
  } finally {
    if (job.value?.job_id === current.job_id) issuesLoading.value = false;
  }
}

function chunkOf(issue: TranslationIssueRow): string {
  return issue.chunk_id ?? issue.chunk ?? "";
}
function segmentOf(issue: TranslationIssueRow): string {
  return issue.segment_id ?? issue.segment ?? "";
}
const SEVERITY_RANK: Record<string, number> = { critical: 0, major: 1, minor: 2 };
const sortedIssues = computed<TranslationIssueRow[]>(() => {
  const data = issueData.value;
  if (!data) return [];
  const unresolved = new Set(data.unresolved_chunks ?? []);
  return [...(data.issues ?? [])].sort((a, b) => {
    const ua = unresolved.has(chunkOf(a)) || a.resolved === false ? 0 : 1;
    const ub = unresolved.has(chunkOf(b)) || b.resolved === false ? 0 : 1;
    if (ua !== ub) return ua - ub;
    return (SEVERITY_RANK[a.severity] ?? 3) - (SEVERITY_RANK[b.severity] ?? 3);
  });
});

// ===== Tab 与生命周期 =====

function activateTab(next: TabKey): Promise<void> | void {
  tab.value = next;
  // 固定高度下四个页签共用同一滚动容器：切换时回到顶部，不继承上一页的滚动位置。
  if (panelBody.value) panelBody.value.scrollTop = 0;
  if (next === "terms") return loadConstraints();
  if (next === "preview") void prefetchChunks();
  else if (next === "issues") void loadIssues();
}

const panelBody = ref<HTMLElement | null>(null);
const confirmButton = ref<HTMLElement | null>(null);
const confirmGuidePending = ref(false);

/**
 * 状态页的待确认引导：切到术语与风格并滚到确认位置。
 * 先取约束再切页：加载期间引导按钮保持可见，焦点不会落进即将隐藏的子树；
 * 切换后焦点随内容进入术语页（优先落在确认按钮）。
 */
async function goToTermsConfirm(): Promise<void> {
  if (confirmGuidePending.value) return;
  confirmGuidePending.value = true;
  const jobId = job.value?.job_id;
  try {
    await loadConstraints();
    // 加载期间换了 Job：不要替新任务切换页签或移动焦点。
    if (job.value?.job_id !== jobId) return;
    tab.value = "terms";
    await nextTick();
    const target = confirmButton.value;
    if (target) {
      target.scrollIntoView({ block: "end" });
      target.focus({ preventScroll: true });
      return;
    }
    // 约束命令缺失等降级场景没有确认按钮：至少滚到内容底部，焦点回到当前页签。
    if (panelBody.value) panelBody.value.scrollTop = panelBody.value.scrollHeight;
    (tablist.value?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]'))?.focus();
  } finally {
    confirmGuidePending.value = false;
  }
}

function onTabKeydown(event: KeyboardEvent): void {
  const keys = tabs.value.map((item) => item.key);
  const index = keys.indexOf(tab.value);
  let target = -1;
  if (event.key === "ArrowRight") target = (index + 1) % keys.length;
  else if (event.key === "ArrowLeft") target = (index - 1 + keys.length) % keys.length;
  else if (event.key === "Home") target = 0;
  else if (event.key === "End") target = keys.length - 1;
  if (target < 0) return;
  event.preventDefault();
  // tab 条吃掉方向键：不让阅读器的 ←/→ 翻页同时响应。
  event.stopPropagation();
  activateTab(keys[target]);
  void nextTick(() => {
    tablist.value?.querySelectorAll<HTMLElement>('[role="tab"]')[target]?.focus();
  });
}

/** 换 Job（重译 / 切换小说）：清空与上一 Job 绑定的本地数据。 */
function resetJobData(): void {
  constraints.value = null;
  constraintsUnavailable.value = false;
  constraintsLoading.value = false;
  draftTerms.value = [];
  draftStyle.value = "";
  previews.value = new Map();
  failedPreviews.value = new Set();
  loadingPreviews.value = new Set();
  previewListLoading.value = false;
  selectedChunk.value = "";
  issueData.value = null;
  issuesUnavailable.value = false;
  issuesLoading.value = false;
  cancelPreviewRefresh();
  previewToken += 1;
}

watch(() => job.value?.job_id, (next, previous) => {
  if (next === previous) return;
  resetJobData();
  if (next) activateTab(tab.value);
});

watch(() => job.value?.constraint_version, (next, previous) => {
  if (next === previous) return;
  constraints.value = null;
  if (tab.value === "terms") void loadConstraints();
});

// 进度计数变化说明有块完成翻译 / 审查：丢弃本地旧预览并重新预取，
// 否则早期读到的「未译」会一直留在列表里，与顶部计数矛盾。
// store 的 applySnapshot 会同步失效该 Job 的预览缓存，这里的重取才真正回到后端拿新内容。
// 长篇数百块时每块完成都会推一次计数，逐次清空+全量重取是 O(n) 风暴：
// 尾随防抖把窗口内的连续跳动合并为一轮重取；终态（结束 / 取消）立即冲刷，未译块最终仍会被刷新。
const PREVIEW_REFRESH_DEBOUNCE_MS = 2000;
let previewRefreshTimer: ReturnType<typeof setTimeout> | undefined;

function cancelPreviewRefresh(): void {
  if (previewRefreshTimer === undefined) return;
  clearTimeout(previewRefreshTimer);
  previewRefreshTimer = undefined;
}

function flushPreviewRefresh(): void {
  cancelPreviewRefresh();
  if (!previews.value.size) return;
  previewToken += 1;
  previews.value = new Map();
  failedPreviews.value = new Set();
  loadingPreviews.value = new Set(); // 同批清在途标记：旧响应已过期，新一轮须可重新发起
  if (!chunkIds.value.includes(selectedChunk.value)) selectedChunk.value = chunkIds.value[0] ?? "";
  if (open.value) void prefetchChunks();
}

watch(
  () => {
    const counts = job.value?.counts;
    return counts ? `${counts.translated}:${counts.reviewed}:${counts.needs_repair}` : "";
  },
  (next, previous) => {
    if (next === previous || !previews.value.size) return;
    cancelPreviewRefresh();
    previewRefreshTimer = setTimeout(() => { previewRefreshTimer = undefined; flushPreviewRefresh(); }, PREVIEW_REFRESH_DEBOUNCE_MS);
  },
);

// 任务进入终态（completed / cancelled / interrupted / deleted）时不再有后续计数推送，
// 立即执行挂着的重取，不等防抖窗口。注册在计数 watch 之后，同帧先排程再冲刷。
watch(
  () => job.value?.state,
  (next, previous) => {
    if (next === previous || !next || isActiveJobState(next)) return;
    if (previewRefreshTimer !== undefined) flushPreviewRefresh();
  },
);

// 等待确认：已打开面板时切到术语 tab（用户关闭时不强制重开）。
watch(awaiting, (value) => {
  if (!value) return;
  if (open.value) activateTab("terms");
  else void loadConstraints();
});

function close(): void { open.value = false; }

/**
 * 视口内钳制：默认右缘对齐触发器，窄窗或触发器靠左时改为显式左边界，
 * 始终留在侧栏右侧与视口内（上一步的内联值先清掉，避免多次打开累积偏移）。
 */
function clampPanel(): void {
  const el = panel.value;
  if (!el) return;
  el.style.left = "";
  el.style.right = "";
  const gap = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--space-sm")) || 8;
  const rect = el.getBoundingClientRect();
  const width = rect.width;
  const viewport = document.documentElement.clientWidth || window.innerWidth;
  const sidebar = document.querySelector(".sidebar");
  const minLeft = Math.max(gap, (sidebar?.getBoundingClientRect().right ?? 0) + gap);
  const maxLeft = Math.max(minLeft, viewport - width - gap);
  const target = Math.min(Math.max(rect.left, minLeft), maxLeft);
  if (Math.abs(target - rect.left) < 0.5) return;
  const parent = el.offsetParent as HTMLElement | null;
  const baseLeft = parent?.getBoundingClientRect().left ?? 0;
  el.style.left = `${Math.round(target - baseLeft)}px`;
  el.style.right = "auto";
}
function onKeydown(event: KeyboardEvent): void {
  if (event.key === "Escape" && !document.querySelector("dialog[open]")) close();
}
watch(open, (value) => {
  if (value) {
    window.addEventListener("keydown", onKeydown);
    window.addEventListener("resize", clampPanel);
    activateTab(tab.value);
    void nextTick(() => {
      void document.fonts?.ready.then(() => clampPanel());
      clampPanel();
      panel.value?.focus();
    });
  } else {
    window.removeEventListener("keydown", onKeydown);
    window.removeEventListener("resize", clampPanel);
    // 关面板丢掉挂着的重取：下次打开预览 tab 会重新全量预取，语义不变。
    cancelPreviewRefresh();
    trigger.value?.focus();
  }
});
// 挂载时已有活跃 / 待确认任务（从底栏或侧栏回来）→ 自动展开一次；用户手动关闭后不强制重开。
onMounted(() => {
  if (job.value && isActiveJobState(job.value.state)) open.value = true;
});
onBeforeUnmount(() => {
  cancelPreviewRefresh();
  window.removeEventListener("keydown", onKeydown);
  window.removeEventListener("resize", clampPanel);
});
</script>

<template>
  <div class="translation-menu">
    <span class="translation-trigger-wrap">
      <md-icon-button
        ref="trigger"
        class="translation-trigger"
        :class="{ active: open || busy }"
        :aria-label="t('translation.menu')"
        :title="status ? `${t('translation.menu')}：${status}` : t('translation.menu')"
        aria-haspopup="dialog"
        :aria-expanded="open"
        @click="open = !open"
      >
        <!-- Lucide languages：https://lucide.dev/icons/languages -->
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m5 8 6 6m-7 0 6-6 2-3M2 5h12M7 2h1m14 20-5-10-5 10m2-4h6" /></svg>
      </md-icon-button>
      <span v-if="tone !== 'idle' || skipped || translated" class="translation-indicator" :class="`is-${tone}`" :title="status" aria-hidden="true"></span>
    </span>
    <div v-if="open" class="translation-backdrop" @click="close"></div>
    <div v-if="open" ref="panel" class="translation-popover" role="dialog" :aria-label="t('translation.menu')" tabindex="-1">
      <!-- 头部：标题 + 范围 + 状态摘要 + 关闭按钮 -->
      <div class="panel-head">
        <div class="panel-head-top">
          <div class="panel-head-title-group">
            <span class="translation-title">{{ t('translation.menu') }}</span>
            <span class="panel-scope">{{ scopeText }}</span>
          </div>
          <md-icon-button class="panel-close-btn" :aria-label="t('common.close')" @click="close">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 6 6 18M6 6l12 12" /></svg>
          </md-icon-button>
        </div>
        <div class="translation-status-row">
          <span class="translation-indicator" :class="`is-${tone}`" aria-hidden="true"></span>
          <span class="translation-status" :class="{ 'is-error': error }" role="status" aria-live="polite">{{ status }}</span>
        </div>
      </div>

      <!-- 模型快速切换栏 -->
      <div class="panel-model-bar">
        <div class="panel-model-label">
          <svg class="panel-model-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <rect width="16" height="16" x="4" y="4" rx="2" />
            <rect width="6" height="6" x="9" y="9" rx="1" />
            <path d="M15 2v2M15 20v2M2 15h2M2 9h2M20 15h2M20 9h2M9 2v2M9 20v2" />
          </svg>
          <span>{{ t('translation.model') }}</span>
        </div>
        <div class="panel-model-control">
          <md-outlined-select
            v-if="availableModels.length"
            ref="modelSelectRef"
            class="panel-model-select"
            :value="currentModel"
            :title="currentModel"
            :disabled="busy"
            :aria-label="t('translation.model')"
            @vue:mounted="() => patchSelectEllipsis()"
            @change="onModelChange(($event.target as HTMLSelectElement).value)"
          >
            <md-select-option v-for="m in availableModels" :key="m" :value="m">
              <div class="model-option-text">{{ m }}</div>
            </md-select-option>
          </md-outlined-select>
          <span v-else class="panel-model-text" :title="currentModel || t('translation.noModelConfigured')">
            {{ currentModel || t('translation.noModelConfigured') }}
          </span>
          <button
            type="button"
            class="panel-model-copy-btn"
            :disabled="!currentModel"
            :title="t('common.copy')"
            :aria-label="t('common.copy')"
            @click="copyModelId"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <rect width="14" height="14" x="8" y="8" rx="2" ry="2" />
              <path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2" />
            </svg>
          </button>
        </div>
      </div>

      <!-- 四个 tab -->
      <div ref="tablist" class="panel-tabs" role="tablist" :aria-label="t('translation.menu')" @keydown="onTabKeydown">
        <button
          v-for="item in tabs"
          :key="item.key"
          type="button"
          role="tab"
          class="panel-tab"
          :class="{ selected: tab === item.key }"
          :aria-selected="tab === item.key"
          :tabindex="tab === item.key ? 0 : -1"
          :id="`translation-tab-${item.key}`"
          :aria-controls="`translation-panel-${item.key}`"
          @click="activateTab(item.key)"
        >{{ item.label }}</button>
      </div>

      <div ref="panelBody" class="panel-body">
        <!-- 状态 -->
        <section
          v-show="tab === 'state'"
          class="panel-section"
          role="tabpanel"
          :id="`translation-panel-state`"
          :aria-labelledby="`translation-tab-state`"
        >
          <p class="panel-state-line">{{ stateLabel }}<template v-if="phaseLabel"> · {{ phaseLabel }}</template></p>
          <!-- 待确认引导：后台任务停在术语确认时，从状态页一步到术语页底部的确认按钮 -->
          <div v-if="awaiting" class="confirm-guide" role="note">
            <div class="confirm-guide-head">
              <!-- Lucide clipboard-check：https://lucide.dev/icons/clipboard-check -->
              <svg class="confirm-guide-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <rect width="8" height="4" x="8" y="2" rx="1" ry="1" />
                <path d="M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2" />
                <path d="m9 14 2 2 4-4" />
              </svg>
              <span class="confirm-guide-title">{{ t('translation.job.confirmGuideTitle') }}</span>
            </div>
            <p class="confirm-guide-hint">{{ t('translation.job.confirmGuideHint') }}</p>
            <md-filled-button
              class="confirm-guide-action"
              :disabled="confirmGuidePending"
              :aria-busy="confirmGuidePending"
              @click="goToTermsConfirm"
            >
              {{ t('translation.job.confirmGuideAction') }}
            </md-filled-button>
          </div>
          <TranslationProgressBanner v-if="job" :job="job" />
          <p v-else class="panel-empty">{{ t('translation.job.notStarted') }}</p>
          <p v-if="partialNotice" class="panel-notice">{{ partialNotice }}</p>
          <p v-if="failureMessage" class="panel-notice">{{ failureMessage }}</p>
          <p v-if="errorCode" class="panel-error-code">{{ t('translation.job.errorCode', { code: errorCodeText }) }}</p>
          <p v-if="actionError" class="panel-error" role="alert">{{ actionError }}</p>
        </section>

        <!-- 术语与风格 -->
        <section
          v-show="tab === 'terms'"
          class="panel-section"
          role="tabpanel"
          :id="`translation-panel-terms`"
          :aria-labelledby="`translation-tab-terms`"
        >
          <p v-if="constraintsLoading" class="panel-empty">{{ t('common.loading') }}</p>
          <p v-else-if="constraintsUnavailable || !constraints" class="panel-empty">{{ t('translation.job.termsUnavailable') }}</p>
          <template v-else>
            <p class="panel-meta">
              <template v-if="termsEditable">{{ t('translation.job.termsAwaiting', { count: draftTerms.length }) }}</template>
              <template v-else>{{ t('translation.job.termsFrozen', { version: constraints.version }) }}</template>
            </p>
            <div v-if="constraints.conflicts.length" class="panel-subblock">
              <h3 class="panel-subtitle">{{ t('translation.job.conflicts', { count: constraints.conflicts.length }) }}</h3>
              <ul class="panel-list">
                <li v-for="(conflict, index) in constraints.conflicts" :key="index" class="panel-list-item">{{ conflictText(conflict) }}</li>
              </ul>
            </div>
            <div v-if="constraints.unresolved.length" class="panel-subblock">
              <h3 class="panel-subtitle">{{ t('translation.job.unresolvedTerms', { count: constraints.unresolved.length }) }}</h3>
              <ul class="panel-list">
                <li v-for="term in constraints.unresolved" :key="term" class="panel-list-item">{{ term }}</li>
              </ul>
            </div>
            <div v-if="!draftTerms.length" class="panel-empty">{{ t('translation.job.termsEmpty') }}</div>
            <div v-else class="term-list">
              <div v-for="(term, index) in draftTerms" :key="`${term.source_term}-${index}`" class="term-row">
                <div class="term-head">
                  <span class="term-source" :title="term.source_term">{{ term.source_term }}</span>
                  <span v-if="term.term_type" class="term-type">{{ termTypeLabel(term.term_type) }}</span>
                </div>
                <label class="term-field">
                  <span class="term-label">{{ t('translation.job.termTranslation') }}</span>
                  <input
                    v-if="termsEditable"
                    class="term-input"
                    type="text"
                    :value="term.locked_translation"
                    :aria-label="t('translation.job.termTranslationFor', { term: term.source_term })"
                    @input="setTermTranslation(index, ($event.target as HTMLInputElement).value)"
                  />
                  <span v-else class="term-value">{{ term.locked_translation || t('translation.job.termUnset') }}</span>
                </label>
                <label v-if="termsEditable" class="term-field">
                  <span class="term-label">{{ t('translation.job.termNotes') }}</span>
                  <input
                    class="term-input"
                    type="text"
                    :value="term.notes"
                    :aria-label="t('translation.job.termNotesFor', { term: term.source_term })"
                    @input="setTermNotes(index, ($event.target as HTMLInputElement).value)"
                  />
                </label>
                <p v-else-if="term.notes" class="term-notes">{{ term.notes }}</p>
              </div>
            </div>
            <!-- 结构化文风约束区域 -->
            <div class="style-card" :class="{ 'is-editable': termsEditable }">
              <div class="style-card-header">
                <div class="style-card-title">
                  <svg class="style-title-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                    <path d="M12 20h9"/>
                    <path d="M16.5 3.5a2.121 2.121 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z"/>
                  </svg>
                  <span>{{ t('translation.job.styleStructuredTitle') }}</span>
                </div>
                <div v-if="termsEditable" class="style-mode-switcher">
                  <button
                    type="button"
                    class="style-mode-btn"
                    :class="{ active: styleViewMode === 'form' }"
                    @click="setStyleMode('form')"
                  >
                    {{ t('translation.job.styleModeForm') }}
                  </button>
                  <button
                    type="button"
                    class="style-mode-btn"
                    :class="{ active: styleViewMode === 'raw' }"
                    @click="setStyleMode('raw')"
                  >
                    {{ t('translation.job.styleModeRaw') }}
                  </button>
                </div>
                <span v-else class="style-readonly-badge">
                  {{ t('translation.job.termsFrozen', { version: constraints.version }) }}
                </span>
              </div>

              <!-- 编辑态：结构化表单模式 -->
              <div v-if="termsEditable && styleViewMode === 'form'" class="style-form-body">
                <!-- 文体基调 (单选) -->
                <div class="style-group">
                  <span class="style-group-label">{{ t('translation.job.styleGenre') }}</span>
                  <div class="style-chip-group">
                    <button
                      v-for="opt in STYLE_GENRE_OPTIONS"
                      :key="opt"
                      type="button"
                      class="style-chip"
                      :class="{ selected: styleForm.genre === opt }"
                      @click="setGenre(opt)"
                    >
                      {{ t(`translation.job.styleGenres.${opt}`) }}
                    </button>
                  </div>
                </div>

                <!-- 叙述视角 (单选) -->
                <div class="style-group">
                  <span class="style-group-label">{{ t('translation.job.stylePerspective') }}</span>
                  <div class="style-chip-group">
                    <button
                      v-for="opt in STYLE_PERSPECTIVE_OPTIONS"
                      :key="opt"
                      type="button"
                      class="style-chip"
                      :class="{ selected: styleForm.perspective === opt }"
                      @click="setPerspective(opt)"
                    >
                      {{ t(`translation.job.stylePerspectives.${opt}`) }}
                    </button>
                  </div>
                </div>

                <!-- 语言与句式倾向 (多选) -->
                <div class="style-group">
                  <span class="style-group-label">{{ t('translation.job.styleTendencies') }}</span>
                  <div class="style-chip-group">
                    <button
                      v-for="opt in STYLE_TENDENCY_OPTIONS"
                      :key="opt"
                      type="button"
                      class="style-chip filter-chip"
                      :class="{ selected: styleForm.tendencies.includes(opt) }"
                      @click="toggleTendency(opt)"
                    >
                      <svg v-if="styleForm.tendencies.includes(opt)" class="chip-check-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                        <polyline points="20 6 9 17 4 12"/>
                      </svg>
                      {{ t(`translation.job.styleTendencyOptions.${opt}`) }}
                    </button>
                  </div>
                </div>

                <!-- 严格禁止项 (多选，警示色调) -->
                <div class="style-group style-group-forbidden">
                  <span class="style-group-label forbidden-label">{{ t('translation.job.styleForbidden') }}</span>
                  <div class="style-forbidden-list">
                    <label
                      v-for="opt in STYLE_FORBIDDEN_OPTIONS"
                      :key="opt"
                      class="style-forbidden-item"
                      :class="{ checked: styleForm.forbidden.includes(opt) }"
                    >
                      <input
                        type="checkbox"
                        class="forbidden-checkbox"
                        :checked="styleForm.forbidden.includes(opt)"
                        @change="toggleForbidden(opt)"
                      />
                      <span class="forbidden-text">{{ t(`translation.job.styleForbiddenOptions.${opt}`) }}</span>
                    </label>
                  </div>
                </div>

                <!-- 补充说明 / 自定义约束 (可输入) -->
                <div class="style-group">
                  <span class="style-group-label">{{ t('translation.job.styleCustom') }}</span>
                  <textarea
                    class="style-input"
                    rows="2"
                    :value="styleForm.customNotes"
                    :placeholder="t('translation.job.styleCustomPlaceholder')"
                    :aria-label="t('translation.job.styleCustom')"
                    @input="onCustomNotesInput(($event.target as HTMLTextAreaElement).value)"
                  ></textarea>
                </div>
              </div>

              <!-- 编辑态：原始文本模式 (支持直接编辑完整 draftStyle) -->
              <div v-else-if="termsEditable && styleViewMode === 'raw'" class="style-raw-body">
                <textarea
                  class="style-input"
                  rows="5"
                  :value="draftStyle"
                  :aria-label="t('translation.job.style')"
                  @input="onRawStyleInput(($event.target as HTMLTextAreaElement).value)"
                ></textarea>
              </div>

              <!-- 只读冻结态 -->
              <div v-else class="style-readonly-body">
                <div class="readonly-row">
                  <span class="readonly-label">{{ t('translation.job.styleGenre') }}：</span>
                  <span class="readonly-value">
                    {{ t(`translation.job.styleGenres.${styleForm.genre}`) }} · {{ t(`translation.job.stylePerspectives.${styleForm.perspective}`) }}
                  </span>
                </div>
                <div v-if="styleForm.tendencies.length" class="readonly-row">
                  <span class="readonly-label">{{ t('translation.job.styleTendencies') }}：</span>
                  <div class="readonly-chips">
                    <span v-for="opt in styleForm.tendencies" :key="opt" class="readonly-chip">
                      {{ t(`translation.job.styleTendencyOptions.${opt}`) }}
                    </span>
                  </div>
                </div>
                <div v-if="styleForm.forbidden.length" class="readonly-row">
                  <span class="readonly-label forbidden-label">{{ t('translation.job.styleForbidden') }}：</span>
                  <div class="readonly-chips">
                    <span v-for="opt in styleForm.forbidden" :key="opt" class="readonly-chip forbidden-chip">
                      {{ t(`translation.job.styleForbiddenOptions.${opt}`) }}
                    </span>
                  </div>
                </div>
                <div v-if="styleForm.customNotes" class="readonly-row">
                  <span class="readonly-label">{{ t('translation.job.styleCustom') }}：</span>
                  <p class="readonly-custom-text">{{ styleForm.customNotes }}</p>
                </div>
              </div>
            </div>
            <md-filled-button
              v-if="termsEditable"
              ref="confirmButton"
              class="confirm-button"
              :disabled="Boolean(pending)"
              :aria-busy="pending === 'confirm'"
              @click="submitConfirm"
            >{{ pending === 'confirm' ? t('translation.job.confirming') : t('translation.job.confirmContinue') }}</md-filled-button>
          </template>
        </section>

        <!-- 预览 -->
        <section
          v-show="tab === 'preview'"
          class="panel-section"
          role="tabpanel"
          :id="`translation-panel-preview`"
          :aria-labelledby="`translation-tab-preview`"
        >
          <p v-if="!chunkIds.length" class="panel-empty">{{ t('translation.job.chunksPending') }}</p>
          <div v-else class="preview-layout">
            <ul class="chunk-list" :aria-label="t('translation.job.chunkList')">
              <li v-for="id in chunkIds" :key="id">
                <button
                  type="button"
                  class="chunk-item"
                  :class="{ selected: selectedChunk === id }"
                  :aria-pressed="selectedChunk === id"
                  @click="selectChunk(id)"
                >
                  <span class="chunk-dot" :class="`is-${chunkStatus(id)}`" aria-hidden="true"></span>
                  <span class="chunk-name">{{ id }}</span>
                  <span v-if="chunkStatus(id) !== 'pending'" class="chunk-state">{{ t(`translation.job.chunkStates.${chunkStatus(id)}`) }}</span>
                </button>
              </li>
            </ul>
            <div class="chunk-detail">
              <p v-if="previewListLoading && !selectedPreview" class="panel-empty">{{ t('common.loading') }}</p>
              <p v-else-if="selectedFailure" class="panel-empty">{{ t('translation.job.previewUnavailable') }}</p>
              <p v-else-if="!selectedPreview" class="panel-empty">{{ t('translation.job.previewSelect') }}</p>
              <template v-else>
                <div class="chunk-badges">
                  <span class="chunk-badge">{{ t('translation.job.chunkOrder', { order: selectedPreview.order }) }}</span>
                  <span class="chunk-badge" :class="{ ok: selectedPreview.reviewed }">
                    {{ reviewedBadgeText }}
                  </span>
                  <span v-if="selectedPreview.needs_repair" class="chunk-badge warn">{{ t('translation.job.needsRepair') }}</span>
                </div>
                <p v-if="!selectedPreview.translated.length" class="panel-notice is-info">{{ t('translation.job.untranslatedChunk') }}</p>
                <p v-if="selectedPreview.context_prev" class="context-line">{{ t('translation.job.contextPrev') }} {{ selectedPreview.context_prev }}</p>
                <div class="segment-list">
                  <div v-for="segment in selectedPreview.segments" :key="segment.id" class="segment-row">
                    <p class="segment-original">{{ segment.text }}</p>
                    <p v-if="translatedFor(selectedPreview, segment.id)" class="segment-translated">{{ translatedFor(selectedPreview, segment.id) }}</p>
                    <p v-else class="segment-untranslated">{{ t('translation.job.untranslatedSegment') }}</p>
                  </div>
                </div>
                <p v-if="selectedPreview.context_next" class="context-line">{{ t('translation.job.contextNext') }} {{ selectedPreview.context_next }}</p>
              </template>
            </div>
          </div>
        </section>

        <!-- 问题 -->
        <section
          v-show="tab === 'issues'"
          class="panel-section"
          role="tabpanel"
          :id="`translation-panel-issues`"
          :aria-labelledby="`translation-tab-issues`"
        >
          <p v-if="issuesLoading" class="panel-empty">{{ t('common.loading') }}</p>
          <template v-else-if="issuesUnavailable || !issueData">
            <p class="panel-empty">{{ t('translation.job.issuesUnavailable') }}</p>
          </template>
          <template v-else>
            <p class="panel-meta">{{ t('translation.job.issuesSummary', { unresolved: issueData.unresolved_chunks.length, total: issueData.total }) }}</p>
            <p v-if="!issueData.issues.length" class="panel-empty">{{ t('translation.job.issuesEmpty') }}</p>
            <template v-else>
              <p v-if="issueData.unresolved_chunks.length" class="panel-notice">
                {{ t('translation.job.unresolvedChunks', { chunks: issueData.unresolved_chunks.join('、') }) }}
              </p>
              <ul class="issue-list">
                <li v-for="(issue, index) in sortedIssues" :key="index" class="issue-row">
                  <div class="issue-head">
                    <span class="issue-severity" :class="`is-${issue.severity}`" :title="severityLabel(issue.severity)">{{ issueStatusLabel(issue.severity) }}</span>
                    <span v-if="chunkOf(issue)" class="issue-chunk">{{ chunkOf(issue) }}</span>
                    <span v-if="segmentOf(issue)" class="issue-segment">{{ segmentOf(issue) }}</span>
                  </div>
                  <p class="issue-detail">{{ issue.detail }}</p>
                </li>
              </ul>
            </template>
          </template>
        </section>
      </div>

      <!-- 底部动作：常驻，不随内容滚走 -->
      <div class="panel-actions">
        <!-- 预算耗尽：用量 + 追加档位 + 主按钮；此形态下原「继续」不出现（没有余量，点了只会再停） -->
        <div v-if="budgetPending && job" class="panel-rescue">
          <p class="rescue-line">
            {{ t('translation.job.budgetUsage', { used: job.budget.used, limit: job.budget.limit }) }}
            <span v-if="job.budget.manual_extra > 0" class="rescue-hint">{{ t('translation.job.budgetManualExtra', { amount: job.budget.manual_extra }) }}</span>
          </p>
          <div class="budget-tiers" role="group" :aria-label="t('translation.job.budgetTierLabel')">
            <button
              v-for="tier in BUDGET_TIERS"
              :key="tier"
              type="button"
              class="budget-tier"
              :class="{ selected: budgetTier === tier }"
              :aria-pressed="budgetTier === tier"
              @click="budgetTier = tier"
            >+{{ tier }}</button>
          </div>
          <md-filled-button
            class="rescue-button"
            :disabled="Boolean(pending)"
            :aria-busy="pending === 'budget'"
            @click="grantBudgetAndResume"
          >{{ pending === 'budget' ? t('translation.job.working') : t('translation.job.budgetGrant') }}</md-filled-button>
        </div>
        <!-- 内容拒绝：中性说明 + 跳过被拒块（后端校验后自动恢复任务）；无明细时禁用并提示 -->
        <div v-else-if="refusedPending" class="panel-rescue">
          <p class="rescue-note">{{ t('translation.job.refusedNotice') }}</p>
          <p v-if="!refusedIds.length" class="rescue-hint">{{ t('translation.job.refusedEmpty') }}</p>
          <md-filled-button
            class="rescue-button"
            :disabled="Boolean(pending) || !refusedIds.length"
            :aria-busy="pending === 'refused'"
            @click="skipRefusedChunks"
          >{{ pending === 'refused' ? t('translation.job.working') : t('translation.job.refusedSkip') }}</md-filled-button>
        </div>
        <div class="translation-modes" role="group" :aria-label="t('translation.displayMode')">
          <button
            v-for="mode in (['original', 'translated', 'bilingual'] as const)"
            :key="mode"
            type="button"
            class="translation-mode"
            :aria-pressed="modelValue === mode"
            :class="{ selected: modelValue === mode }"
            @click="emit('update:modelValue', mode)"
          >{{ t(`translation.${mode}`) }}</button>
        </div>
        <div class="action-row">
          <md-filled-button
            v-if="showStart"
            :disabled="starting || disabled"
            :aria-busy="starting"
            @click="requestStart(Boolean(skipped) || Boolean(job))"
          >{{ startLabel }}</md-filled-button>
          <md-outlined-button v-if="canResume" :disabled="Boolean(pending)" :aria-busy="pending === 'resume'" @click="resumeJob">
            {{ pending === 'resume' ? t('translation.job.working') : t('translation.job.resume') }}
          </md-outlined-button>
          <md-outlined-button v-if="canPause" :disabled="Boolean(pending)" :aria-busy="pending === 'pause'" @click="pauseJob">
            {{ pending === 'pause' ? t('translation.job.working') : t('translation.job.pause') }}
          </md-outlined-button>
          <md-text-button v-if="canCancel" class="cancel-button" :disabled="Boolean(pending)" @click="cancelJob">
            {{ t('translation.job.cancel') }}
          </md-text-button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.translation-menu { position: relative; display: inline-flex; }
.translation-trigger-wrap { position: relative; display: inline-flex; }
.translation-trigger svg { width: 20px; height: 20px; }
.translation-trigger.active { --md-icon-button-icon-color: var(--md-sys-color-primary); }

/* 状态点：进行中 primary、完成绿、失败/待处理 error、其余中性；入口点带 surface 描边。 */
.translation-indicator { flex: none; width: 8px; height: 8px; border-radius: 50%; background: var(--ink-subtle); }
.translation-indicator.is-busy { background: var(--md-sys-color-primary); }
.translation-indicator.is-done { background: var(--state-success-ink); }
.translation-indicator.is-error { background: var(--md-sys-color-error); }
.translation-popover .translation-indicator.is-busy { background: var(--panel-accent); }
.translation-popover .translation-indicator.is-error { background: var(--panel-danger); }
.translation-trigger-wrap > .translation-indicator { position: absolute; top: 3px; right: 3px; box-shadow: 0 0 0 2px var(--md-sys-color-surface); }

.translation-backdrop { position: fixed; inset: 0; z-index: 890; }
.translation-popover {
  position: absolute;
  bottom: calc(100% + var(--space-sm));
  right: 0;
  z-index: 900;
  display: flex;
  flex-direction: column;
  box-sizing: border-box;
  /* 384px = 24 × space-lg（与底栏任务菜单同写法）；固定高度避免切换页签时窗体跳动，
     四页签共用中间滚动层，内容超出时在面板内滚动。高度不绑定视口（70vh 会随窗口
     大小变化，与页签无关的尺寸变化容易被误读为页签跳变）；只有窗口矮于约 596px
     时才由 max-height 兜底收缩。 */
  width: min(calc(var(--space-lg) * 24), calc(100vw - var(--space-lg) * 2));
  max-width: calc(100vw - var(--space-lg) * 2);
  height: 500px;
  max-height: calc(100vh - 96px);
  border-radius: var(--radius-control);
  background: var(--md-sys-color-surface-container);
  color: var(--ink);
  box-shadow: 0 4px 12px rgb(0 0 0 / 18%);
  outline: none;
  /* 纸色阅读背景只重映射 surface / ink 系；浮窗的强调色与模块底色统一从纸面感知色派生，
     避免固定的 secondary-container / surface-container-highest 在彩色纸上形成突兀色块。 */
  --panel-accent: var(--translation-ink, var(--md-sys-color-primary));
  --panel-surface: var(--surface);
  --panel-chip: color-mix(in srgb, var(--ink) 6%, var(--surface));
  --panel-select-bg: color-mix(in srgb, var(--panel-accent) 18%, var(--panel-surface));
  --panel-select-ink: var(--ink);
  /* 纸面恒为浅色；深色主题的 error 是浅粉，直接落在纸上会失去对比度。
     与墨色混成纸面可读的危险色，同时保留 error 的色相语义。 */
  --panel-danger: color-mix(in srgb, var(--md-sys-color-error) 25%, var(--ink));
}
.translation-popover:focus-visible { outline: 2px solid var(--panel-accent); outline-offset: 2px; }
/* 主按钮跟随纸面感知强调色：阅读纸色下不再让固定 primary 蓝跳出画面，标签取纸面底色。 */
.translation-popover md-filled-button {
  --md-filled-button-container-color: var(--panel-accent);
  --md-filled-button-label-text-color: var(--surface);
}

.panel-head {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: var(--space-md) var(--space-md) var(--space-xs);
}
.panel-head-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-xs);
}
.panel-head-title-group {
  display: flex;
  align-items: baseline;
  gap: var(--space-sm);
  min-width: 0;
}
.translation-title { font-size: 15px; font-weight: 600; color: var(--ink); }
.panel-scope { color: var(--ink-muted); font-size: 12px; }
.panel-close-btn { width: 32px; height: 32px; --md-icon-button-icon-size: 18px; margin: -4px -4px -4px 0; }
.translation-status-row { display: flex; align-items: flex-start; gap: var(--space-xs); }
.translation-status-row .translation-indicator { margin-top: 5px; }
.translation-status { color: var(--ink-muted); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
.translation-status.is-error { color: var(--panel-danger); }

/* 模型快速切换栏 */
.panel-model-bar {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-sm);
  padding: 6px var(--space-sm);
  margin: 0 var(--space-md) var(--space-xs);
  background: var(--panel-surface);
  border-radius: var(--radius-control);
  min-width: 0;
  max-width: calc(100% - var(--space-md) * 2);
  box-sizing: border-box;
  overflow: hidden;
}
.panel-model-label {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--ink-muted);
  font-size: 12px;
  font-weight: 500;
  flex: none;
  white-space: nowrap;
}
.panel-model-icon { width: 15px; height: 15px; color: var(--panel-accent); flex: none; }
.panel-model-control {
  flex: 1 1 0;
  min-width: 0;
  max-width: calc(100% - 76px);
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 4px;
  overflow: hidden;
}
.panel-model-select {
  flex: 1 1 auto;
  width: auto;
  max-width: 196px;
  min-width: 0;
  overflow: hidden;
  --md-outlined-field-top-space: 4px;
  --md-outlined-field-bottom-space: 4px;
  --md-outlined-select-text-field-input-text-size: 12px;
  --md-outlined-field-focus-outline-color: var(--panel-accent);
  --md-outlined-field-focus-label-text-color: var(--panel-accent);
  --md-outlined-select-text-field-focus-outline-color: var(--panel-accent);
  --md-outlined-select-text-field-focus-label-text-color: var(--panel-accent);
}
.panel-model-select md-select-option {
  white-space: normal;
  word-break: break-all;
  overflow-wrap: anywhere;
  height: auto;
  min-height: 40px;
  max-width: 220px;
}
.model-option-text {
  white-space: normal;
  word-break: break-all;
  overflow-wrap: anywhere;
  line-height: 1.4;
  font-size: 12px;
  padding: 4px 0;
  max-width: 190px;
}
.panel-model-text {
  color: var(--ink);
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  text-align: right;
  max-width: 196px;
}
.panel-model-copy-btn {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: 0;
  border-radius: var(--radius-control);
  background: transparent;
  color: var(--ink-muted);
  cursor: pointer;
  transition: color 140ms ease, background 140ms ease;
}
.panel-model-copy-btn:hover:not(:disabled) {
  color: var(--panel-accent);
  background: color-mix(in srgb, var(--panel-accent) 8%, transparent);
}
.panel-model-copy-btn:focus-visible {
  outline: 2px solid var(--panel-accent);
  outline-offset: 1px;
}
.panel-model-copy-btn:disabled {
  opacity: 0.38;
  cursor: not-allowed;
}
.panel-model-copy-btn svg {
  width: 16px;
  height: 16px;
}

/* tab 条：与底部模式组同款的胶囊分段控件；选中态用纸面感知的强调色淡染，
   不再用整块 secondary-container，也不留贴边的直角与下划线。 */
.panel-tabs {
  flex: none;
  display: flex;
  gap: 2px;
  margin: 0 var(--space-md) var(--space-xs);
  padding: 3px;
  border-radius: 999px;
  background: var(--panel-surface);
}
.panel-tab {
  flex: 1;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 0;
  height: 30px;
  padding: 0 var(--space-xxs);
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: var(--ink-muted);
  font: inherit;
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  transition: color 150ms ease, background-color 150ms ease;
}
.panel-tab:hover:not(.selected) { background: color-mix(in srgb, var(--panel-accent) 8%, transparent); color: var(--ink); }
.panel-tab:focus-visible { outline: 2px solid var(--panel-accent); outline-offset: -2px; }
.panel-tab.selected {
  background: var(--panel-select-bg);
  color: var(--panel-select-ink);
  font-weight: 600;
}

/* 内容区是唯一滚动容器：长文、问题列表、预览都在这里内滚。 */
.panel-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: var(--space-sm) var(--space-md);
  scrollbar-width: thin;
  scrollbar-color: color-mix(in srgb, var(--md-sys-color-outline) 35%, transparent) transparent;
}
.panel-body::-webkit-scrollbar { width: 6px; }
.panel-body::-webkit-scrollbar-track { background: transparent; }
.panel-body::-webkit-scrollbar-thumb {
  background: color-mix(in srgb, var(--md-sys-color-outline) 35%, transparent);
  border-radius: 999px;
}
.panel-body::-webkit-scrollbar-thumb:hover {
  background: color-mix(in srgb, var(--md-sys-color-outline) 60%, transparent);
}
.panel-section { display: flex; flex-direction: column; gap: var(--space-sm); min-width: 0; }
.panel-state-line { margin: 0; color: var(--ink); font-size: 13px; font-weight: 600; overflow-wrap: anywhere; }
.panel-meta { margin: 0; color: var(--ink-muted); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
.panel-empty { margin: 0; color: var(--ink-muted); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
.panel-notice {
  margin: 0;
  padding: 8px 12px;
  border-radius: var(--radius-control);
  background: color-mix(in srgb, var(--md-sys-color-error) 10%, transparent);
  border: 1px solid color-mix(in srgb, var(--md-sys-color-error) 20%, transparent);
  color: var(--panel-danger);
  font-size: 12px;
  line-height: 1.5;
  overflow-wrap: anywhere;
}
.panel-notice.is-info {
  background: var(--panel-surface);
  border-color: color-mix(in srgb, var(--md-sys-color-outline) 22%, transparent);
  color: var(--ink);
}
.panel-error { margin: 0; color: var(--panel-danger); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
.panel-error-code { margin: 0; color: var(--ink-subtle); font-size: 11px; line-height: 1.5; overflow-wrap: anywhere; }

/* 待确认引导：中性卡片 + 唯一主按钮，与错误告警和底部救援区区分。 */
.confirm-guide {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-xs);
  padding: var(--space-sm);
  border-radius: var(--radius-control);
  background: var(--panel-surface);
}
.confirm-guide-head { display: flex; align-items: center; gap: var(--space-xs); min-width: 0; }
.confirm-guide-icon { flex: none; width: 16px; height: 16px; color: var(--panel-accent); }
.confirm-guide-title { color: var(--ink); font-size: 12px; font-weight: 600; }
.confirm-guide-hint { margin: 0; color: var(--ink-muted); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
.confirm-guide-action {
  --md-filled-button-container-height: 32px;
  height: 32px;
  margin-top: 2px;
}
.panel-subblock { display: flex; flex-direction: column; gap: var(--space-xxs); }
.panel-subtitle { margin: 0; color: var(--ink); font-size: 12px; font-weight: 600; }
.panel-list { margin: 0; padding-inline-start: var(--space-lg); color: var(--ink-muted); font-size: 12px; line-height: 1.5; }
.panel-list-item { overflow-wrap: anywhere; }

/* 术语：source 只读、locked_translation / notes 可改；非确认态全部只读。 */
.term-list { display: flex; flex-direction: column; gap: var(--space-sm); }
.term-row { display: flex; flex-direction: column; gap: var(--space-xxs); padding: var(--space-sm); border-radius: var(--radius-control); background: var(--surface); }
.term-head { display: flex; align-items: center; gap: var(--space-xs); min-width: 0; }
.term-source { flex: 1; min-width: 0; overflow: hidden; color: var(--ink); font-size: 13px; font-weight: 600; text-overflow: ellipsis; white-space: nowrap; }
.term-type { flex: none; padding: 0 var(--space-xs); border-radius: 999px; background: var(--panel-chip); color: var(--ink); font-size: 11px; line-height: 1.6; }
.term-field { display: flex; flex-direction: column; gap: 2px; }
.term-label { color: var(--ink-muted); font-size: 11px; line-height: 1.4; }
.term-input, .style-input {
  box-sizing: border-box;
  width: 100%;
  min-height: 32px;
  padding: var(--space-xxs) var(--space-sm);
  border: 1px solid var(--md-sys-color-outline);
  border-radius: var(--radius-control);
  background: transparent;
  color: var(--ink);
  font: inherit;
  font-size: 13px;
}
.term-input:focus-visible, .style-input:focus-visible { outline: 2px solid var(--panel-accent); outline-offset: 2px; border-color: transparent; }
.style-input { resize: vertical; line-height: 1.5; font-size: 12px; }
.term-value { color: var(--ink); font-size: 13px; overflow-wrap: anywhere; }
.term-notes { margin: 0; color: var(--ink-muted); font-size: 12px; line-height: 1.4; overflow-wrap: anywhere; }
.confirm-button { align-self: flex-start; }

/* 结构化文风表单卡片 */
.style-card {
  display: flex;
  flex-direction: column;
  gap: var(--space-xs);
  padding: var(--space-sm);
  border-radius: var(--radius-control);
  background: var(--surface);
  border: 1px solid color-mix(in srgb, var(--md-sys-color-outline) 22%, transparent);
  transition: border-color 150ms ease;
}
.style-card.is-editable {
  border-color: color-mix(in srgb, var(--md-sys-color-outline) 35%, transparent);
}
.style-card-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-xs);
  min-width: 0;
}
.style-card-title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  font-weight: 600;
  color: var(--ink);
}
.style-title-icon {
  width: 14px;
  height: 14px;
  color: var(--panel-accent);
  flex: none;
}
.style-mode-switcher {
  display: inline-flex;
  align-items: center;
  background: var(--panel-chip);
  border-radius: 999px;
  padding: 2px;
  gap: 1px;
}
.style-mode-btn {
  height: 22px;
  padding: 0 8px;
  font-size: 11px;
  font-family: inherit;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: var(--ink-muted);
  cursor: pointer;
  transition: all 140ms ease;
}
.style-mode-btn.active {
  background: var(--panel-select-bg);
  color: var(--panel-select-ink);
  font-weight: 600;
}
.style-mode-btn:focus-visible {
  outline: 2px solid var(--panel-accent);
  outline-offset: 1px;
}
.style-readonly-badge {
  font-size: 11px;
  color: var(--ink-subtle);
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--panel-chip);
}
.style-form-body {
  display: flex;
  flex-direction: column;
  gap: var(--space-xs);
}
.style-group {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.style-group-label {
  font-size: 11px;
  font-weight: 600;
  color: var(--ink-muted);
}
.style-chip-group {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.style-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 26px;
  padding: 0 8px;
  border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--md-sys-color-outline) 25%, transparent);
  background: var(--panel-chip);
  color: var(--ink-muted);
  font-family: inherit;
  font-size: 11px;
  font-weight: 500;
  cursor: pointer;
  transition: all 140ms cubic-bezier(0.2, 0, 0, 1);
  user-select: none;
}
.style-chip:hover:not(.selected) {
  background: color-mix(in srgb, var(--panel-accent) 8%, transparent);
  color: var(--ink);
  border-color: color-mix(in srgb, var(--panel-accent) 35%, transparent);
}
.style-chip.selected {
  background: var(--panel-select-bg);
  color: var(--panel-select-ink);
  border-color: transparent;
  font-weight: 600;
}
.style-chip:focus-visible {
  outline: 2px solid var(--panel-accent);
  outline-offset: 1px;
}
.chip-check-icon {
  width: 12px;
  height: 12px;
  flex: none;
  stroke: currentColor;
}
.style-forbidden-list {
  display: flex;
  flex-direction: column;
  gap: 3px;
  background: color-mix(in srgb, var(--md-sys-color-error) 8%, var(--surface));
  padding: 6px 8px;
  border-radius: var(--radius-control);
  border: 1px solid color-mix(in srgb, var(--md-sys-color-error) 18%, transparent);
}
.style-forbidden-item {
  display: flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  font-size: 11px;
  color: var(--ink-muted);
  transition: color 120ms ease;
  user-select: none;
}
.style-forbidden-item:hover {
  color: var(--ink);
}
.style-forbidden-item.checked {
  color: var(--ink);
  font-weight: 500;
}
.forbidden-label {
  color: var(--panel-danger);
}
.forbidden-checkbox {
  accent-color: var(--panel-danger);
  width: 13px;
  height: 13px;
  cursor: pointer;
  margin: 0;
}
.forbidden-text {
  line-height: 1.4;
}
.style-readonly-body {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 11.5px;
}
.readonly-row {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px;
}
.readonly-label {
  color: var(--ink-muted);
  font-weight: 600;
  font-size: 11px;
  flex: none;
}
.readonly-value {
  color: var(--ink);
  font-weight: 500;
}
.readonly-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.readonly-chip {
  display: inline-flex;
  align-items: center;
  padding: 1px 8px;
  border-radius: 999px;
  background: var(--panel-chip);
  color: var(--ink);
  font-size: 11px;
}
.readonly-chip.forbidden-chip {
  background: color-mix(in srgb, var(--md-sys-color-error) 12%, var(--surface));
  color: var(--panel-danger);
  font-weight: 500;
}
.readonly-custom-text {
  margin: 0;
  color: var(--ink);
  font-size: 11.5px;
  line-height: 1.4;
  word-break: break-all;
}

/* 预览：左侧块列表（窄窗改为上下堆叠），右侧原文/译文对照。 */
.preview-layout { display: flex; flex-direction: column; gap: var(--space-sm); min-width: 0; }
.chunk-list { display: flex; flex-wrap: wrap; gap: var(--space-xxs); margin: 0; padding: 0; list-style: none; }
.chunk-item {
  display: inline-flex;
  align-items: center;
  gap: var(--space-xxs);
  min-height: 28px;
  padding: 0 var(--space-xs);
  border: 0;
  border-radius: var(--radius-control);
  background: var(--surface);
  color: var(--ink-muted);
  font: inherit;
  font-size: 11px;
  cursor: pointer;
}
.chunk-item:hover { background: color-mix(in srgb, var(--panel-accent) 8%, transparent); }
.chunk-item:focus-visible { outline: 2px solid var(--panel-accent); outline-offset: -2px; }
.chunk-item.selected { background: var(--panel-select-bg); color: var(--panel-select-ink); }
.chunk-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--ink-subtle); }
.chunk-dot.is-translated { background: var(--state-success-ink); }
.chunk-dot.is-repair { background: var(--panel-danger); }
.chunk-state { color: inherit; font-size: 11px; opacity: 0.8; }
.chunk-detail { display: flex; flex-direction: column; gap: var(--space-xs); min-width: 0; }
.chunk-badges { display: flex; flex-wrap: wrap; gap: var(--space-xxs); }
.chunk-badge { padding: 0 var(--space-xs); border-radius: 999px; background: var(--surface); color: var(--ink-muted); font-size: 11px; line-height: 1.8; }
.chunk-badge.ok { color: var(--state-success-ink); }
.chunk-badge.warn { color: var(--panel-danger); }
.segment-list { display: flex; flex-direction: column; gap: var(--space-sm); }
.segment-row { display: flex; flex-direction: column; gap: 2px; padding-bottom: var(--space-xs); border-bottom: 1px solid color-mix(in srgb, var(--md-sys-color-outline) 25%, transparent); }
.segment-original { margin: 0; color: var(--ink); font-size: 12px; line-height: 1.6; overflow-wrap: anywhere; }
.segment-translated { margin: 0; color: var(--panel-accent); font-size: 12px; line-height: 1.6; overflow-wrap: anywhere; }
.segment-untranslated { margin: 0; color: var(--ink-subtle); font-size: 12px; line-height: 1.6; }
.context-line { margin: 0; color: var(--ink-subtle); font-size: 11px; line-height: 1.5; overflow-wrap: anywhere; }

/* 问题 */
.issue-list { display: flex; flex-direction: column; gap: var(--space-xs); margin: 0; padding: 0; list-style: none; }
.issue-row { display: flex; flex-direction: column; gap: 2px; padding: var(--space-sm); border-radius: var(--radius-control); background: var(--surface); }
.issue-head { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-xs); }
.issue-severity { padding: 0 var(--space-xs); border-radius: 999px; background: var(--panel-chip); color: var(--ink); font-size: 11px; line-height: 1.8; }
.issue-severity.is-critical, .issue-severity.is-major { background: color-mix(in srgb, var(--md-sys-color-error) 10%, var(--surface)); color: var(--panel-danger); }
.issue-chunk, .issue-segment { color: var(--ink-muted); font-size: 11px; }
.issue-detail { margin: 0; color: var(--ink); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }

/* 底部动作常驻：紧凑分段控制器 + 规范 34px 按钮 */
.panel-actions {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: var(--space-xs);
  padding: var(--space-sm) var(--space-md) var(--space-md);
  border-top: 1px solid color-mix(in srgb, var(--md-sys-color-outline) 25%, transparent);
}
.translation-modes {
  display: flex;
  align-items: center;
  background: var(--panel-surface);
  border-radius: 999px;
  padding: 3px;
  gap: 2px;
}
.translation-mode {
  flex: 1;
  min-width: 0;
  height: 28px;
  padding: 0 var(--space-xs);
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: var(--ink-muted);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: all 160ms cubic-bezier(0.2, 0, 0, 1);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.translation-mode:hover:not(.selected) {
  color: var(--ink);
  background: color-mix(in srgb, var(--md-sys-color-on-surface) 6%, transparent);
}
.translation-mode:focus-visible { outline: 2px solid var(--panel-accent); outline-offset: 1px; }
.translation-mode.selected {
  background: var(--panel-select-bg);
  color: var(--panel-select-ink);
  font-weight: 600;
}
.action-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-xs);
  margin-top: 2px;
  --md-filled-button-container-height: 34px;
  --md-outlined-button-container-height: 34px;
  --md-text-button-container-height: 34px;
}
.action-row md-filled-button,
.action-row md-outlined-button,
.action-row md-text-button {
  height: 34px;
}
.cancel-button { --md-text-button-label-text-color: var(--panel-danger); margin-inline-start: auto; }

/* 待处理区（预算耗尽 / 内容拒绝）：中性底色、面向行动，不渲染成错误告警。 */
.panel-rescue {
  display: flex;
  flex-direction: column;
  gap: var(--space-xs);
  padding: var(--space-sm);
  border-radius: var(--radius-control);
  background: var(--panel-surface);
}
.rescue-line { margin: 0; color: var(--ink); font-size: 12px; font-weight: 500; overflow-wrap: anywhere; }
.rescue-note { margin: 0; color: var(--ink-muted); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
.rescue-hint { color: var(--ink-muted); font-size: 11px; line-height: 1.4; overflow-wrap: anywhere; }
.budget-tiers { display: flex; gap: var(--space-xxs); }
.budget-tier {
  min-width: 52px;
  height: 28px;
  padding: 0 var(--space-sm);
  border: 1px solid var(--md-sys-color-outline);
  border-radius: var(--radius-control);
  background: transparent;
  color: var(--ink-muted);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: all 160ms cubic-bezier(0.2, 0, 0, 1);
}
.budget-tier:hover:not(.selected) {
  color: var(--ink);
  background: color-mix(in srgb, var(--md-sys-color-on-surface) 6%, transparent);
}
.budget-tier:focus-visible { outline: 2px solid var(--panel-accent); outline-offset: 1px; }
.budget-tier.selected {
  border-color: transparent;
  background: var(--panel-select-bg);
  color: var(--panel-select-ink);
}
.rescue-button { align-self: flex-start; }

@media (prefers-reduced-motion: reduce) {
  .panel-tab, .translation-mode, .chunk-item, .budget-tier { transition: none; }
}

/* 竖屏：浮窗改为贴底抽屉，!important 压过 clampPanel() 写入的内联 left/top。 */
:global(.app-shell.is-portrait .translation-popover) {
  position: fixed !important;
  left: var(--space-lg) !important;
  right: var(--space-lg) !important;
  top: auto !important;
  bottom: var(--space-lg) !important;
  width: auto !important;
  max-width: none !important;
  height: min(45vh, 500px) !important;
  max-height: calc(100vh - 2 * var(--space-lg)) !important;
}
</style>
