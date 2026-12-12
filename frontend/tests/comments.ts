/**
 * 评论发表 / 回复的可控 IPC 验收；不访问 Pixiv、不发真实评论。
 *
 * 根评论与回复按编辑器独立提交。用可控返回顺序检验作品切换、并发展开和发表刷新。
 * 表情与普通文本共用长度上限，失败保留草稿，未登录联动登录窗。
 */
import { assert } from "./assert";
import { createApp, h, nextTick, ref } from "vue";
import { createI18n } from "vue-i18n";
import CommentsSection from "../src/components/browse/CommentsSection.vue";
import { COMMENT_MAX_CHARS, OPEN_LOGIN_EVENT } from "../src/api/browse";
import { installMyGoStub } from "./mygo-stub";
import zh from "../src/locales/zh-CN";
import "../src/styles/main.css";
import "../src/material";

const tick = async () => {
  await nextTick();
  await new Promise((r) => setTimeout(r, 0));
};
/** 轮询等待异步 UI 稳定（发表后重拉首页会经历一次列表刷新）。 */
async function waitFor(condition: () => boolean, message: string): Promise<void> {
  for (let i = 0; i < 50; i += 1) {
    await tick();
    if (condition()) return;
  }
  throw new Error(message);
}

type Field = HTMLElement & { shadowRoot: ShadowRoot | null };
type Button = HTMLElement & { disabled: boolean };

interface Row {
  id: string;
  user_id: number;
  user_name: string;
  content: string;
  stamp_url?: string;
  has_replies?: boolean;
}

let roots: Row[] = [];
let rootsOffsets: number[] = [];
let replyCalls: { commentId: unknown; page: unknown }[] = [];
let addCalls: unknown[][] = [];
let closed = false;
let loginEvents = 0;
let posts: PromiseWithResolvers<unknown>[] = [];
let deferredReplies: PromiseWithResolvers<unknown>[] | null = null;

function resetState(): void {
  roots = [
    { id: "c1", user_id: 11, user_name: "评论者甲", content: "第一条评论", has_replies: true },
    { id: "c2", user_id: 12, user_name: "评论者乙", content: "第二条评论 (happy) 收尾" },
  ];
  rootsOffsets = [];
  replyCalls = [];
  addCalls = [];
  loginEvents = 0;
  posts = [];
}

window.addEventListener(OPEN_LOGIN_EVENT, () => {
  loginEvents += 1;
});

installMyGoStub(async (method, args) => {
  if (method === "Browse.WorkComments") {
    rootsOffsets.push(Number(args[2] ?? 0));
    return closed ? { comments: [], disabled: true } : { comments: roots, next: null };
  }
  if (method === "Browse.CommentReplies") {
    replyCalls.push({ commentId: args[1], page: args[2] });
    if (deferredReplies) {
      const request = Promise.withResolvers<unknown>();
      deferredReplies.push(request);
      return request.promise;
    }
    return {
      comments: [
        { id: `${String(args[1])}-r1`, user_id: 21, user_name: "回复者", content: "既有回复" },
      ],
      next: null,
    };
  }
  if (method === "Browse.CommentAdd") {
    addCalls.push(args);
    const request = Promise.withResolvers<unknown>();
    posts.push(request);
    return request.promise;
  }
  throw new Error(`unexpected method: ${method}`);
});

function mount(authorId: number) {
  const host = document.createElement("div");
  document.body.append(host);
  const workId = ref(9000012);
  const app = createApp(() => h(CommentsSection, { kind: "illust", id: workId.value, authorId }));
  app.use(createI18n({ legacy: false, locale: "zh-CN", messages: { "zh-CN": zh } }));
  app.mount(host);
  return { host, app, workId };
}

function find<T extends HTMLElement = HTMLElement>(host: Element, selector: string): T {
  const el = host.querySelector(selector);
  assert(el, `未找到元素：${selector}`);
  return el as T;
}

function innerTextarea(el: Field): HTMLTextAreaElement {
  const textarea = el.shadowRoot?.querySelector("textarea") ?? el.querySelector("textarea");
  assert(textarea instanceof HTMLTextAreaElement, "文本框内部 textarea 未渲染");
  return textarea;
}

function typeInto(el: Field, value: string): void {
  const textarea = innerTextarea(el);
  textarea.value = value;
  textarea.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
}

/** 按可见正文定位评论项（发表成功后新评论会插到顶部，不能按序号取）。 */
function commentItem(host: Element, text: string): HTMLElement {
  const item = [...host.querySelectorAll<HTMLElement>("li.comment")].find((li) =>
    li.textContent?.includes(text)
  );
  assert(item, `未找到正文含「${text}」的评论项`);
  return item;
}

const ROOT_FIELD = "section.comments > .composer md-outlined-text-field";
const ROOT_SUBMIT = "section.comments > .composer md-filled-button";

// 两个编辑器同时可见时，目标和草稿由操作所在的编辑器决定。
async function checkComposerOwnership() {
  for (const reply of [false, true]) {
    for (const stamp of [false, true]) {
      resetState();
      const { app, host } = mount(77);
      try {
        await waitFor(() => Boolean(host.querySelector(ROOT_FIELD)), "缺少根评论编辑器");
        find(host, ".reply-link").click();
        await tick();
        const root = find<Field>(host, ROOT_FIELD);
        const response = find<Field>(host, ".reply-composer md-outlined-text-field");
        const own = reply ? response : root;
        const other = reply ? root : response;
        const composer = own.closest(".composer")!;
        const trigger = find(composer, ".emoji-trigger");
        typeInto(other, "不应修改");
        if (stamp) {
          trigger.click();
          await tick();
          const emoji = find(composer, ".emoji-cell");
          const token = emoji.title;
          const limit = COMMENT_MAX_CHARS - token.length;
          for (const extra of [1, 0, -1]) {
            const base = "字".repeat(limit + extra);
            typeInto(own, base);
            await tick();
            emoji.click();
            await tick();
            assert(innerTextarea(own).maxLength === COMMENT_MAX_CHARS, "输入框未接入官方字符上限");
            assert(innerTextarea(own).value === (extra > 0 ? base : base + token), "表情插入越界或目标错误");
            assert(innerTextarea(other).value === "不应修改", "表情污染了另一份草稿");
          }
          emoji.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
          await tick();
          assert(document.activeElement === trigger, "关闭表情面板应回到触发器");
          trigger.click();
          await tick();
          composer.querySelectorAll<HTMLElement>(".emoji-tab")[1].click();
          await tick();
          find(composer, ".stamp-cell").click();
        } else {
          typeInto(own, "正文");
          await tick();
          find(composer, "md-filled-button").click();
        }
        await tick();
        const [call] = addCalls;
        assert(call && call[5] === (reply ? "c1" : null), "根评论与回复的投递目标混淆");
        assert(stamp ? call[3] === null && call[4] === "301" : call[3] === innerTextarea(own).value && call[4] === null,
          "应只发送所选贴图或本编辑器的正文");
        if (reply) {
          find(commentItem(host, "第二条评论"), ".reply-link").click();
          await tick();
          assert(response.isConnected, "回复发送中不得切换目标");
        }
        posts.at(-1)!.reject(new Error("失败保留草稿"));
        await waitFor(() => own.hasAttribute("error"), "错误必须回到发起编辑器");
        assert(!other.hasAttribute("error") && innerTextarea(other).value === "不应修改", "错误不应污染另一编辑器");
      } finally {
        app.unmount();
        host.remove();
      }
    }
  }
}

// 切换作品后，旧提交无论成功还是失败，都不能清除新草稿、提前解锁新提交或重新加载新作品。
async function checkLatePosts() {
  for (const resolves of [false, true]) {
    resetState();
    const { app, host, workId } = mount(77);
    try {
      for (const text of ["旧草稿", "新草稿"]) {
        await waitFor(() => Boolean(host.querySelector(ROOT_FIELD)), "等待编辑器");
        typeInto(find(host, ROOT_FIELD), text);
        await tick();
        find(host, ROOT_SUBMIT).click();
        await tick();
        if (text === "旧草稿") {
          workId.value++;
          await tick();
          if (resolves) {
            // 即使离开后回到同一个作品，旧发表仍不属于重新打开的编辑器。
            workId.value--;
            await tick();
          }
        }
      }
      assert(posts.length === 2 && addCalls[1][1] === workId.value, "切作品后应能独立提交");
      const loads = rootsOffsets.length;
      const [old, current] = posts;
      if (resolves) old.resolve({ comment_id: "old" });
      else old.reject(new Error("旧作品请求失败"));
      await tick();
      const field = find<Field>(host, ROOT_FIELD);
      assert(!field.hasAttribute("error") && innerTextarea(field).value === "新草稿", "旧提交写入新作品");
      assert(find<Button>(host, ROOT_SUBMIT).disabled && rootsOffsets.length === loads, "旧提交提前解锁或重载新作品");
      current.resolve({ comment_id: "new" });
      await waitFor(() => innerTextarea(field).value === "", "当前请求完成后必须清空自己草稿");
    } finally {
      app.unmount();
      host.remove();
    }
  }
}

async function checkReplyOrdering() {
  for (const oldFirst of [false, true]) {
    resetState();
    roots[1].has_replies = true;
    const requests: PromiseWithResolvers<unknown>[] = [];
    deferredReplies = requests;
    const { app, host } = mount(77);
    try {
      await waitFor(() => host.querySelectorAll(".replies-toggle").length === 2, "等待两组回复");
      const [a, b] = host.querySelectorAll<HTMLElement>("li.comment");
      for (const row of [a, b]) {
        find(row, ".replies-toggle").click();
        await tick();
      }
      assert(replyCalls.map((call) => call.commentId).join() === "c1,c2", "两组回复应可并行展开");
      find(a, ".reply-link").click();
      await tick();
      typeInto(find(a, ".reply-composer md-outlined-text-field"), "新回复");
      await tick();
      find(a, ".reply-composer md-filled-button").click();
      await tick();
      posts.at(-1)!.resolve({ comment_id: "c1-new" });
      await tick();
      assert(requests.length === 3 && replyCalls[2].commentId === "c1", "发表后只刷新对应回复");
      const payload = (text: string) => ({ comments: [{ id: text, user_id: 1, user_name: "回复者", content: text }] });
      requests[1].resolve(payload("第二组保留"));
      if (oldFirst) {
        requests[0].resolve(payload("过期回复"));
        await tick();
        assert(a.querySelector(".reply-skeleton"), "过期请求不得提前清空新请求加载态");
      }
      requests[2].resolve(payload("第一组最新"));
      await tick();
      if (!oldFirst) requests[0].reject(new Error("过期请求失败"));
      await tick();
      assert(b.textContent?.includes("第二组保留"), "不同评论的展开不应互相取消");
      assert(a.textContent?.includes("第一组最新") && !a.textContent?.includes("过期"), "仅同条评论最新请求能写入");
    } finally {
      deferredReplies = null;
      app.unmount();
      host.remove();
    }
  }
}

async function run(): Promise<void> {
  await checkReplyOrdering();
  await checkComposerOwnership();
  await checkLatePosts();
  // ===== ① 首屏：评论列表 + 发表入口初始禁用 =====
  resetState();
  const { host, app } = mount(77);
  await waitFor(() => host.querySelectorAll("li.comment").length === 2, "首屏应渲染 2 条根评论");
  await waitFor(() => Boolean(host.querySelector(ROOT_FIELD)), "首屏加载后应显示发表入口");
  const rootField = find<Field>(host, ROOT_FIELD);
  const rootSubmit = find<Button>(host, ROOT_SUBMIT);
  assert(rootSubmit.disabled, "草稿为空时「发表」应禁用");
  assert(rootsOffsets.join(",") === "0", "首屏应拉 roots offset=0");

  // ===== ② 根评论发表：参数 / 防重 / 成功重拉 =====
  typeInto(rootField, "新评论内容");
  await tick();
  assert(!rootSubmit.disabled, "有草稿后「发表」应可用");
  rootSubmit.click();
  await tick();
  assert(addCalls.length === 1, "点击一次只应调用一次 browse_comment_add");
  const first = addCalls[0];
  assert(first[0] === "illust" && first[1] === 9000012, "绑定调用应带作品 kind 与 id（位置参数）");
  assert(first[2] === 77, "绑定调用应带作品作者 id（author_user_id）");
  assert(first[3] === "新评论内容", "绑定调用应带草稿正文");
  assert(first[5] === null, "根评论 parentID 传 null（未指定）");
  assert(rootSubmit.disabled, "发送中应禁用「发表」");
  rootSubmit.click();
  await tick();
  assert(addCalls.length === 1, "发送中重复点击不应再次提交");
  // 后端成功：新评论进入列表顶部，前端重拉首页
  roots = [{ id: "n1", user_id: 77, user_name: "我", content: "新评论内容" }, ...roots];
  posts.at(-1)!.resolve({ comment_id: "n1", user_id: 77, user_name: "我" });
  await waitFor(() => innerTextarea(rootField).value === "", "发表成功后应清空草稿");
  await waitFor(() => rootsOffsets.join(",") === "0,0", "发表成功后应重拉 roots 首页");
  assert(
    host.querySelectorAll("li.comment")[0]?.querySelector(".user-name")?.textContent === "我",
    "新评论应出现在列表顶部"
  );

  // ===== ③ 失败：保留草稿 + 错误文案；未登录文案联动登录弹窗 =====
  typeInto(rootField, "会失败的评论");
  await tick();
  rootSubmit.click();
  await tick();
  posts.at(-1)!.reject(new Error("评论发布响应缺少评论 ID，请刷新后重试"));
  await waitFor(() => rootField.hasAttribute("error"), "失败后文本框应进入 error 态");
  assert(innerTextarea(rootField).value === "会失败的评论", "失败后应保留草稿");
  assert(loginEvents === 0, "普通失败不应弹登录窗");

  rootSubmit.click();
  await tick();
  posts.at(-1)!.reject(new Error("未登录或登录态已失效，请先登录"));
  await waitFor(() => loginEvents === 1, "未登录文案应派发 OPEN_LOGIN_EVENT");
  assert(rootField.hasAttribute("error"), "未登录失败同样进入 error 态");

  // ===== ④ 回复：入口、parentId、展开并重拉回复首页 =====
  const target = commentItem(host, "第二条评论");
  find<HTMLElement>(target, ".reply-link").click();
  await tick();
  const replyField = find<Field>(target, ".reply-composer md-outlined-text-field");
  assert(
    innerTextarea(replyField).placeholder.includes("@评论者乙"),
    "回复框占位应带被回复者昵称"
  );
  typeInto(replyField, "回复内容");
  await tick();
  const replySubmit = find<Button>(target, ".reply-composer md-filled-button");
  assert(!replySubmit.disabled, "有草稿后回复按钮应可用");
  replySubmit.click();
  await tick();
  assert(addCalls.at(-1)?.[5] === "c2", "回复应带被回复评论 id");
  assert(!replyCalls.length, "回复提交前不应拉取回复");
  posts.at(-1)!.resolve({ comment_id: "c2-r9", user_id: 77, user_name: "我", parent_id: "c2" });
  await waitFor(() => replyCalls.length === 1, "回复后应重拉该评论回复");
  assert(replyCalls[0].commentId === "c2", "回复后应重拉被回复评论的回复");
  assert(replyCalls[0].page === 1, "回复后应重拉回复第 1 页");
  await waitFor(() => !host.querySelector(".reply-composer"), "回复成功后应关闭回复框");
  assert(
    target.querySelector(".replies")?.textContent?.includes("既有回复"),
    "回复区应展开并显示服务端返回的回复"
  );

  // 已有根评论草稿时，贴图成功后仍保留正文。
  assert(find(host, ".emoji-inline").getAttribute("alt") === "(happy)", "正文表情应保留可读原文");
  const pickerMenu = find(host, "section.comments > .composer .emoji-menu");
  find(pickerMenu, ".emoji-trigger").click();
  await tick();
  pickerMenu.querySelectorAll<HTMLElement>(".emoji-tab")[1].click();
  await tick();
  find(pickerMenu, ".stamp-cell").click();
  await tick();
  roots = [
    {
      id: "n2",
      user_id: 77,
      user_name: "我",
      content: "",
      stamp_url: "https://s.pximg.net/common/images/stamp/generated-stamps/301_s.jpg",
    },
    ...roots,
  ];
  posts.at(-1)!.resolve({ comment_id: "n2", user_id: 77, user_name: "我", stamp_id: "301" });
  await waitFor(() => rootsOffsets.join(",") === "0,0,0", "发表情贴图后应重拉 roots 首页");
  assert(host.querySelector("li.comment .stamp"), "贴图评论应渲染 stamp 图");
  assert(innerTextarea(rootField).value === "会失败的评论", "发表贴图不清空正文草稿");
  app.unmount();
  host.remove();

  // ===== ⑤ 评论区关闭 / 作者未知：隐藏发表入口 =====
  resetState();
  closed = true;
  const closedView = mount(77);
  await waitFor(
    () => Boolean(closedView.host.textContent?.includes("作者已关闭评论区")),
    "评论区关闭应显示终态文案"
  );
  assert(!closedView.host.querySelector(".composer"), "评论区关闭时不应显示发表入口");
  closedView.app.unmount();
  closedView.host.remove();

  resetState();
  closed = false;
  const noAuthor = mount(0);
  await waitFor(() => noAuthor.host.querySelectorAll("li.comment").length === 2, "无作者 id 仍应展示评论");
  assert(!noAuthor.host.querySelector(".composer"), "作者 id 未知时不应显示发表入口");
  noAuthor.app.unmount();
  noAuthor.host.remove();

  document.querySelector("#comments-result")!.textContent =
    "PASS：根评与回复独立投递、表情长度与焦点、并发展开与过期结果隔离、发表刷新及错误恢复";
}

run().catch((error) => {
  document.querySelector("#comments-result")!.textContent = `FAIL：${String(error)}`;
  console.error(error);
});
