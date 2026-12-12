/** 作者关注流程的可控 IPC 验收；不会访问 Pixiv 或更改真实关注关系。 */
import { assert } from "./assert";
import { createApp, nextTick } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import { createRouter, createMemoryHistory } from "vue-router";
import Author from "../src/views/browse/BrowseAuthorView.vue";
import { useAuthStore } from "../src/stores/auth";
import { installMyGoStub } from "./mygo-stub";
import zh from "../src/locales/zh-CN";
import "../src/styles/main.css";
import "../src/material";

const tick = async () => { await nextTick(); await new Promise(r => setTimeout(r, 0)); };
const pinia = createPinia();
const auth = useAuthStore(pinia); auth.userId = "1";
let followed = false, unknown = false, calls = 0;
let resolveWrite: (value: unknown) => void, rejectWrite: (error: Error) => void;
installMyGoStub(async (method, args) => {
  if (method === "Browse.UserProfile") return { id:42, name:"测试作者", pixiv_id:"", profile_img:"",
    comment_html: "<p>作品简介</p><p>第二行<a href=\"https://www.pixiv.net/artworks/1\">作品链接</a></p>", following_count:1, mypixiv_count:0, is_followed:unknown ? undefined : followed };
  if (method === "Browse.UserWorks") return { items:[], next_page:null };
  if (method === "Browse.UserFollow") {
    assert(args[0] === 42 && typeof args[1] === "boolean", "绑定调用使用目标作者与期望状态（位置参数）");
    calls++;
    return new Promise((resolve, reject) => {
      resolveWrite = value => { followed = Boolean(args[1]); resolve(value); };
      rejectWrite = reject;
    });
  }
  throw new Error(`unexpected method: ${method}`);
});
async function run() {
  const router = createRouter({ history:createMemoryHistory(), routes:[{path:"/browse/author/42",component:{template:"<div/>"}}] });
  await router.push("/browse/author/42");
  const host = document.createElement("div"); document.body.append(host);
  const app = createApp(Author, { id:42 }).use(pinia).use(router).use(createI18n({legacy:false,locale:"zh-CN",messages:{"zh-CN":zh}}));
  app.mount(host); await tick(); await tick();
  const expand = () => host.querySelector<HTMLElement>(".bio-summary .bio-toggle");
  for (const width of [420, 920]) {
    host.style.width = width + "px";
    const trigger = expand();
    assert(trigger, "多行简介应有展开入口");
    trigger.click();
    await tick();
    const body = host.querySelector<HTMLElement>(".bio-text")!;
    const collapse = host.querySelector<HTMLElement>(".bio-collapse");
    assert(collapse, "展开后应有收起入口");
    assert(document.activeElement === body && body.querySelector(".text-link"), "展开后正文获焦且保留链接");
    const text = body.getBoundingClientRect(), button = collapse.getBoundingClientRect();
    const firstLine = text.top + parseFloat(getComputedStyle(body).lineHeight) / 2;
    assert(button.left >= text.right && button.top <= firstLine && button.bottom >= firstLine &&
      button.right <= host.getBoundingClientRect().right, "收起按钮应在正文首行右侧，不能遮住正文或超出容器");
    collapse.click();
    await tick();
    assert(!host.querySelector(".bio-text") && document.activeElement === expand(), "收起后焦点回到展开按钮");
  }
  const button = () => host.querySelector<HTMLElement & {disabled:boolean}>(".follow-button")!;
  assert(button().textContent === "关注", "未关注状态");
  button().click(); button().click(); await tick();
  assert(calls === 1 && button().disabled, "请求中禁用并防止重复提交");
  resolveWrite!({is_followed:true}); await tick();
  assert(button().textContent === "已关注" && button().getAttribute("aria-pressed") === "true", "成功才回显关注状态");
  button().click(); await tick(); rejectWrite!(new Error("模拟失败")); await tick();
  assert(button().textContent === "已关注" && !button().disabled, "失败保留状态并允许重试");
  button().click(); await tick(); resolveWrite!({is_followed:false}); await tick();
  assert(button().textContent === "关注", "取消关注成功回显");
  button().click(); await tick(); auth.userId = "2"; resolveWrite!({is_followed:true}); await tick();
  assert(button().textContent === "关注", "账号切换后忽略旧请求回显");
  auth.userId = "42"; await tick(); assert(!host.querySelector(".follow-button"), "本人资料不显示关注自己");
  app.unmount(); auth.userId = "1"; unknown = true;
  const unknownApp = createApp(Author,{id:42}).use(pinia).use(router).use(createI18n({legacy:false,locale:"zh-CN",messages:{"zh-CN":zh}}));
  unknownApp.mount(host); await tick(); await tick();
  assert(button().disabled && button().title.includes("刷新"), "未知状态禁用，提示刷新");
  unknownApp.unmount(); host.remove();
  document.querySelector("#follow-result")!.textContent = "PASS：简介展开与焦点、关注、取消、失败恢复、防重、账号隔离、本人及未知状态";
}
run().catch(error => { document.querySelector("#follow-result")!.textContent = `FAIL：${String(error)}`; console.error(error); });
