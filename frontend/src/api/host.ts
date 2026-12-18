/**
 * 宿主 IPC 封装 —— 前端所有后端调用统一经生成的 `src/mygo.ts` 客户端走这里。
 *
 * 约定（与 MyGo 绑定服务契约一致）：
 * - 调用参数按生成的 `Service.method(...)` 签名位置传入；可选参数缺省传 `null`。
 * - 返回体保持与旧 HTTP 响应相同的 snake_case（Go DTO 逐字段显式 json tag）。
 * - 业务错误三种形态：
 *   a) 返回值内含 { error: string }（旧 200+error 风格，调用方自行判断）；
 *   b) 方法返回 error → MyGo 以 CallError reject（message 为 Go error 文本），统一用 errorMessage() 归一化；
 *   c) 结构化错误 { code, field?, message }（ADR 0044）由 Go 侧把对象序列化成 error 文本（以 `{` 开头）
 *      跨 IPC 传输，这里用 errorPayload() 还原；旧浏览器 mock 直接抛出同形对象，同样能取形。
 */
import { isCallError, isMyGo as runtimeIsMyGo, runtime } from "mygo-runtime";
import { App } from "../mygo";

/** 是否运行在 MyGo 窗口内（浏览器里直接打开 dev 页时为 false）。 */
export function isMyGo(): boolean {
  return runtimeIsMyGo();
}

/** 非 MyGo 环境立即抛出可读错误，便于误用定位。 */
export function ensureHost(): void {
  if (!isMyGo()) {
    throw new Error(
      "未检测到 MyGo 运行环境：请在 MyGo 应用窗口中运行（开发期使用 `go tool mygo dev`），不要在普通浏览器中直接打开页面。"
    );
  }
}

/**
 * 自定义协议 URL（pixiv-img / pixiv-avatar / pixiv-ugoira / pixiv-download）。
 * Windows 用 `http://<scheme>.localhost/`，其余平台用 `<scheme>://localhost/`。
 * 路径只做一次 encodeURIComponent：后端协议处理器按单次 percent_decode 还原，
 * 与旧宿主桥接的「单次编码」约定一致（双重编码会让 pixiv-img 白名单解析失败）。
 * 只在 MyGo 环境调用；纯浏览器由调用方保留原有 mock 分支。
 */
export function protocolUrl(scheme: string, path: string): string {
  const encoded = encodeURIComponent(path);
  return runtime().platform === "win32"
    ? `http://${scheme}.localhost/${encoded}`
    : `${scheme}://localhost/${encoded}`;
}

/**
 * 结构化错误载荷（ADR 0044）：后端 command 返回的可序列化 Err 对象。
 * code 是稳定错误码（i18n 键 `settings.errors.<code>` 的依据），
 * field 是设置键名（字段停靠依据，整体性错误为 null），
 * message 是后端中文兜底文案（i18n 缺失时的降级显示）。
 */
export interface StructuredError {
  code: string;
  field: string | null;
  message: string;
}

/** 从 JSON 文本还原结构化错误；不是 `{ code, message }` 形状返回 null。 */
function structuredFromJson(message: string): StructuredError | null {
  if (!message.startsWith("{")) return null;
  try {
    const parsed: unknown = JSON.parse(message);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
    const candidate = parsed as { code?: unknown; field?: unknown; message?: unknown };
    if (typeof candidate.code !== "string" || typeof candidate.message !== "string") return null;
    return {
      code: candidate.code,
      field: typeof candidate.field === "string" ? candidate.field : null,
      message: candidate.message,
    };
  } catch {
    return null;
  }
}

/**
 * 从任意 reject 值提取结构化错误载荷；非 `{ code, message }` 形状返回 null。
 * 这是封装层唯一的错误解码点：Go 侧的结构化错误经 CallError.message（JSON 文本）还原，
 * 浏览器 mock 直接抛出同形对象也在此取形。
 */
export function errorPayload(err: unknown): StructuredError | null {
  if (err && typeof err === "object" && !Array.isArray(err)) {
    const candidate = err as { code?: unknown; field?: unknown; message?: unknown };
    if (typeof candidate.code === "string" && typeof candidate.message === "string") {
      return {
        code: candidate.code,
        field: typeof candidate.field === "string" ? candidate.field : null,
        message: candidate.message,
      };
    }
  }
  if (isCallError(err)) return structuredFromJson(err.message);
  return null;
}

/**
 * 错误归一化：把任意错误形状转成可直接展示的 string。
 * - 字符串 reject（旧 4xx/5xx detail 风格）→ 原样
 * - 结构化载荷（ADR 0044 / Go 侧 JSON 文本）→ message 兜底文案
 * - 旧 axios 形状（err.response.data.error / .detail）→ 取 detail（过渡兼容）
 * - CallError / Error → message
 * - 其他 → String(err)
 */
export function errorMessage(err: unknown): string {
  if (typeof err === "string") return err;
  if (err && typeof err === "object") {
    const payload = errorPayload(err);
    if (payload?.message) return payload.message;
    // 过渡兼容：旧 axios 错误形状。注意 axios 错误同时是 Error 实例，
    // 因此先取 response.data 里的业务错误，取不到再落到 message。
    const data = (err as { response?: { data?: { error?: unknown; detail?: unknown } } })
      .response?.data;
    const detail = data?.error ?? data?.detail;
    if (typeof detail === "string" && detail) return detail;
    if (err instanceof Error && err.message) return err.message;
  }
  return String(err);
}

/** 设置窗口原生主题（NSAppearance），深浅色模式下 webview 的
 * prefers-color-scheme 随之切换。仅 MyGo 环境可用；非 MyGo（浏览器调试）静默跳过。 */
export async function setWindowTheme(theme: "light" | "dark"): Promise<void> {
  if (!isMyGo()) return;
  await App.setTheme(theme);
}

// ===== 后端契约类型（snake_case，与 Rust 命令返回体一致）=====

/** tasks_list 返回的任务行。failed_ids 为 JSON 字符串。 */
export interface TaskRow {
  task_id: string;
  source_type: string;
  source_id: string;
  category: string;
  status: string;
  total: number;
  done: number;
  skipped: number;
  failed_ids: string;
  created_at: string;
  updated_at: string;
  error: string | null;
}

/** task_create / task_retry_failed 的返回：成功含 task_id，失败含 error。 */
export interface TaskMutationResult {
  task_id?: string;
  status?: string;
  error?: string;
}

export interface Settings {
  output_dir: string;
  output_formats: string[];
  /** 下载文件名模板（占位符语法，白名单与校验规则见 utils/filenameTemplate.ts） */
  illust_filename_template: string;
  novel_filename_template: string;
  /** 系列小说模板必须含 {order}；老配置缺键时由视图层回落默认值 */
  novel_series_filename_template: string;
  language: string;
  theme: string;
  theme_color: string;
  /** 应用启动入口：发现 / 关注 / 我的 / 下载。 */
  startup_page: string;
  backend_port: number | null;
  max_wait_seconds: number;
  /** 全局 R-18 展示开关；关闭后列表隐藏 x_restrict >= 1 的作品（详情页仍可访问） */
  show_r18: boolean;
  /** 列表 / 网格封面档位：small | medium | large（经 useThumbTier 读取，脏值兜底 medium） */
  thumb_quality_grid: string;
  /** 详情页主图档位：medium（= 接口 regular 原样，不插 /c/）| large | original */
  thumb_quality_detail: string;
  /** 大图 / 全屏浮层档位：large | original */
  thumb_quality_fullscreen: string;
  /** 图片磁盘缓存上限（MiB），合法区间 256~2048，默认 512（分区淘汰见 ADR 0028） */
  image_cache_max_mib: number;
  /** 作品查看器图片预加载开关（默认 true） */
  image_preload_enabled: boolean;
  /** 作品查看器向后预加载页数（合法区间 1~20，默认 6） */
  image_preload_pages: number;
  /**
   * 插画/漫画详情页图片宽度占比（详情页顶栏缩放控件写入），默认 1.0（撑满舞台），
   * 合法区间 0.5~1.0。老配置 / 部分 mock 不含该键，消费方读取时按 `|| 1` 兜底。
   */
  detail_image_scale: number;
  /** 小说正文字号缩放（小说阅读器底栏缩放控件写入），默认 1.0，合法区间 0.75~2.0 */
  novel_font_scale: number;
  /** 阅读背景色（语义键，空串=跟随主题） */
  novel_bg_color: string;
  /** SauceNAO API Key（以图识图必需；仅保存在本机配置文件，不写日志） */
  saucenao_api_key: string;
  translation_api_url: string;
  /** 接口协议（取值见 api/translation.ts 的 API_FORMATS），默认 chat_completions */
  translation_api_format: string;
  translation_model: string;
  /** 缓存的可用模型列表（获取模型成功后写入） */
  translation_models?: string[];
  /** 翻译目标语言（取值见 api/translation.ts 的 TARGET_LANGUAGE_CODES），空串 = 跟随界面语言 */
  translation_target_language: string;
  /** 小说翻译单请求超时（秒），默认 600（10 分钟），合法区间 30~3600 */
  translation_timeout_seconds: number;
  translation_extra: Record<string, unknown>;
  // ===== 小说翻译运行参数（二级高级设置，键名与区间见旧后端 settings 模块）=====
  // 后端总是返回这些键；标为可选是为了兼容浏览器 mock 与旧响应，读取时按后端默认值兜底。
  /** 全局模型请求并发（1~16，默认 4） */
  translation_agent_global_concurrency?: number;
  /** 单小说子任务并发（1~16，默认 4） */
  translation_agent_novel_concurrency?: number;
  /** 同时活跃小说数（1~8，默认 2） */
  translation_agent_active_novels?: number;
  /** 自动网络重试次数（0~5，默认 2） */
  translation_agent_retry_limit?: number;
  /** 自动退避基础延迟（毫秒，500~30000，默认 1000） */
  translation_agent_backoff_base_ms?: number;
  /** 自动退避上限（秒，10~600，默认 120） */
  translation_agent_backoff_max_seconds?: number;
  /** 质检返工轮数（0~5，默认 2） */
  translation_agent_rework_rounds?: number;
  /** 超限细分深度（0~5，默认 3） */
  translation_agent_split_depth?: number;
  /** 工具参数纠错次数（0~3，默认 2） */
  translation_agent_tool_corrections?: number;
  /** 单子任务模型轮次（4~128，默认 24） */
  translation_agent_max_turns?: number;
  /** 主 Agent 无进展上限（3~32，默认 8） */
  translation_agent_stall_limit?: number;
  /** 未知模型上下文窗口（16384~2097152，默认 131072） */
  translation_agent_context_window?: number;
  /** 单请求输出上限（1024~262144，默认 16384，且不超过上下文窗口） */
  translation_agent_output_cap?: number;
  /** 自动压缩触发百分比（50~90，默认 75） */
  translation_agent_compact_percent?: number;
  /** 保留近期历史 token（512~131072，默认 4096） */
  translation_agent_recent_history_tokens?: number;
  /** 摘要目标 token（256~65536，默认 2048） */
  translation_agent_summary_tokens?: number;
  /** 分块目标字符数（500~100000，默认 3000，且不超过字符上限） */
  translation_agent_chunk_target_chars?: number;
  /** 分块字符上限（1000~200000，默认 6000） */
  translation_agent_chunk_max_chars?: number;
  /** 邻接参考窗口字符数（0~20000，默认 600） */
  translation_agent_context_chars?: number;
  /** 整篇累计模型调用预算（0 = 自动，0~1000000） */
  translation_call_budget?: number;
  /** 请求结果未知时自动重放（默认 false） */
  translation_agent_replay_unknown?: boolean;
  /** 启动前确认术语与风格（默认 false） */
  translation_confirm_before_start?: boolean;
  /** 系统通知（默认 true）：等待确认术语与风格时提醒 */
  notifications_enabled?: boolean;
  // ===== 高级 → 同步（WebDAV 备份，settings_get 返回；凭据只回传是否存在）=====
  /** WebDAV 目录地址（https:// 开头，末尾通常带 /） */
  webdav_url?: string;
  webdav_username?: string;
  /** 只回传是否存在，永不回传 WebDAV 密码。 */
  webdav_password_configured?: boolean;
  /** 只回传是否存在，永不回传同步密码。 */
  sync_passphrase_configured?: boolean;
  /** 同步范围：浏览历史（默认 true） */
  sync_scope_history?: boolean;
  /** 同步范围：登录状态（默认 true） */
  sync_scope_auth?: boolean;
  /** 同步范围：SauceNAO API Key（默认 true，随加密档案同步） */
  sync_scope_saucenao?: boolean;
  /** 只回传凭据是否存在，永不回传 API Key。 */
  translation_key_configured: boolean;
  translation_key_error: string;
}

export interface HistoryItem {
  id: number;
  category: "novel" | "illustration";
  title: string;
  author_name: string | null;
  pages: number | null;
  series_id: number | null;
  illust_type: number | null;
   captured_at: string;
  cover_path?: string | null;
  preview_text?: string | null;
  file_removed?: boolean;
}

/**
 * 本地已下载插画缩略图协议 URL（pixiv-download 协议）。
 * 前端图片展示直接从本地文件读取，无需网络。
 */
export function localDownloadSrc(path?: string | null): string {
  if (!isMyGo() || !path) return "";
  return protocolUrl("pixiv-download", path);
}

export interface HistoryListResponse {
  items: HistoryItem[];
  total: number;
  page: number;
  page_size: number;
}

/** auth_status / auth_login.user 共有的用户字段（snake_case）。 */
export interface AuthUserFields {
  user_id?: string;
  pixiv_id?: string;
  name?: string;
  profile_img?: string;
  /** 本地头像缓存的可访问 URL（pixiv-avatar:// 协议），auth_status 提供 */
  avatar_url?: string;
}

export interface AuthStatusResponse extends AuthUserFields {
  is_logged_in: boolean;
}

/** auth_login：真实浏览器登录，长阻塞，status 区分取消/超时/失败。 */
export interface AuthLoginResponse {
  status: "success" | "cancelled" | "timeout" | "error";
  message?: string;
  user?: AuthUserFields;
}

/** auth_login_manual：失败时方法 reject string，成功返回 user。 */
export interface AuthLoginManualResponse {
  status: "success";
  message: string;
  user: AuthUserFields;
}

/** 账号索引条目（auth_accounts_list.accounts 元素，snake_case）。 */
export interface AccountEntry {
  user_id: string;
  pixiv_id?: string;
  name?: string;
  profile_img?: string;
  avatar_file?: string;
  /** 本地头像缓存协议 URL（pixiv-avatar://）；缺省回退首字母 */
  avatar_url?: string;
  saved_at?: number;
}

/** auth_accounts_list：已保存账号列表 + 当前激活账号 user_id。 */
export interface AuthAccountsResponse {
  active: string | null;
  accounts: AccountEntry[];
}

/** task://progress 事件 payload。 */
export interface TaskProgressEvent {
  task_id: string;
  status: string;
  done: number;
  total: number;
  skipped: number;
  current_title?: string;
}

/** task://done 事件 payload。 */
export interface TaskDoneEvent {
  task_id: string;
  status: string;
  done: number;
  total: number;
  failed: number;
  skipped: number;
}
