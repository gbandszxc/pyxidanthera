/** 新标签打开 /tests/workspace.html#/browse/home；只使用离线数据，不创建真实任务。 */
import { assert, check } from "./assert";
import { nextTick } from "vue";
import router from "../src/router";
import { goBack } from "../src/router/navigation";
import { useDownloadPanelStore } from "../src/stores/downloadPanel";
import { taskFailedCount, taskProgress, useTaskStore, type Task } from "../src/stores/tasks";
import { fillDownloadForm } from "../src/utils/pixivHooks";
import { fallbackPage } from "../src/router/navigation";
import { installMyGoStub } from "./mygo-stub";

// 无头 Chrome 不保证出帧：nextTick + 宏任务即可让异步组件与 watch 落地。
const settle = async () => { await nextTick(); await new Promise<void>(resolve => setTimeout(resolve, 30)); };
async function waitFor(check: () => boolean) {
  const end = Date.now() + 5000;
  while (!check()) { assert(Date.now() < end, "等待页面超时"); await new Promise(resolve => setTimeout(resolve, 20)); }
}
function task(id: string, status: string, total = 10): Task {
  return { task_id:id, source_type:"single", source_id:id, category:"novel", status, total, done:3, skipped:1, failed_ids:"[]", created_at:id, updated_at:id, error:null };
}

async function verifyTranslationOptions(stub: ReturnType<typeof installMyGoStub>) {
  const panel = useDownloadPanelStore();
  let release!: () => void;
  let reads = 0;
  stub.setHandler(async method => {
    if (method !== "Translation.Jobs") return {};
    const request = ++reads;
    if (request === 1) await new Promise<void>(resolve => { release = resolve; });
    if (request === 4) throw new Error("模拟读取失败");
    const id = 300 + request;
    return { seq: 0, jobs: [
      { novel_id: id, job_id: "2", state: request === 2 ? "running" : "completed", target_language: "zh-CN" },
      { novel_id: 999, job_id: "3", state: "completed", target_language: "zh-CN" },
    ] };
  });
  const option = () => document.querySelectorAll<HTMLInputElement>('.download-panel md-radio[name="novel-download-content"]')[1];
  const hint = () => document.querySelector<HTMLElement>(".download-panel .field-hint");
  function expectDisabled(reason: string) {
    const radio = option();
    const label = radio.closest("label")!;
    const help = hint();
    assert(radio.disabled && !radio.checked && panel.drafts.novel.variant === "original", `${reason}时只能选原文`);
    assert(help && help.textContent?.includes(reason) && label.title === help.textContent, `${reason}的禁用原因可见`);
    assert(help.getBoundingClientRect().top > label.getBoundingClientRect().bottom, "译文提示与选项不重叠");
  }
  for (const id of [301, 302, 303, 304]) {
    panel.open({ form: "novel", sourceType: "single", sourceId: id });
    await settle();
    expectDisabled("正在检查");
    await waitFor(() => reads === id - 300);
    await settle();
    if (id === 302) {
      release(); // 已切换到没有成品的作品，此时上一部的成功响应才返回。
      await settle();
      expectDisabled("暂无已完成");
    } else if (id === 303) {
      assert(!option().disabled && !hint(), "有成品时开放译文选项");
      option().dispatchEvent(new Event("change", { bubbles: true }));
      await nextTick();
      assert(panel.drafts.novel.variant === "translation", "可选译文");
    } else if (id === 304) expectDisabled("检查失败");
  }
  panel.open({ form: "novel", sourceType: "user", sourceId: 305 });
  await settle();
  expectDisabled("用户全集");
  panel.close();
  await nextTick();
}

async function verifyTaskConfirmation(stub: ReturnType<typeof installMyGoStub>) {
  const rows = [task("10", "done"), task("20", "paused")];
  let finish!: () => void;
  stub.setHandler(method => {
    if (method === "Tasks.List") return { items: rows };
    if (method.startsWith("Tasks.Delete")) return new Promise(resolve => { finish = () => resolve({ deleted: 0 }); });
    return {};
  });
  const deletes = () => stub.calls.filter(call => call.method.startsWith("Tasks.Delete"));
  await useTaskStore().fetchTasks();
  await router.push("/tools/tasks");
  await waitFor(() => document.querySelectorAll(".tasks-view .task-item").length === rows.length);
  const view = document.querySelector(".tasks-view")!;
  const dialog = view.querySelector<HTMLDialogElement>("dialog")!;
  const clear = view.querySelector<HTMLButtonElement>(".task-management md-text-button")!;
  const batch = view.querySelector<HTMLButtonElement>(".task-management md-outlined-button")!;
  const single = view.querySelector<HTMLButtonElement>(".task-delete-btn")!;
  const all = view.querySelector<HTMLInputElement>(".tasks-select-all md-checkbox")!;
  all.checked = true;
  all.dispatchEvent(new Event("change", { bubbles: true }));
  await nextTick();
  for (const [trigger, method, args, late] of [
    [single, "Tasks.Delete", ["10"], 0],
    [batch, "Tasks.DeleteMany", [["10", "20"]], 1],
    [clear, "Tasks.DeleteCompleted", [], 3],
  ] as const) {
    const before = deletes().length;
    clear.click();
    await nextTick();
    dialog.querySelector<HTMLElement>("md-text-button")!.click();
    await settle();
    assert(!dialog.open && deletes().length === before && !trigger.disabled, "取消未提交，下一目标可选");
    trigger.click();
    await nextTick();
    const prompt = dialog.getAttribute("aria-label");
    for (let n = 0; n < late; n++) dialog.dispatchEvent(new Event("close"));
    await nextTick();
    assert(dialog.open && prompt && prompt === dialog.querySelector("p")?.textContent && deletes().length === before,
      `${method} 取消或迟到的关闭事件不得提交或改变确认目标`);
    const confirm = dialog.querySelector<HTMLElement>("md-filled-button")!;
    confirm.click(); confirm.click();
    await nextTick();
    const calls = deletes().slice(before);
    assert(calls.length === 1 && calls[0].method === method && JSON.stringify(calls[0].args) === JSON.stringify(args),
      `${method} 重复确认只提交一次且删除范围正确`);
    assert(!dialog.open && trigger.disabled, `${method} 在途时入口禁用`);
    finish();
    await waitFor(() => !trigger.disabled || trigger === batch && !all.checked);
  }
  await router.push("/browse/home");
  await settle();
}

async function run() {
  await router.isReady(); await waitFor(() => !!document.querySelector('.work-card'));
  const panel = useDownloadPanelStore(); const tasks = useTaskStore();
  assert(document.querySelectorAll('.sidebar .nav-item').length === 4, '只有四个核心入口');
  assert(document.querySelector('.browse-home .browse-navigation a[aria-current="page"]')?.getAttribute('href') === '#/browse/home', '分区导航属于列表页并标明当前页面');
  assert(document.querySelector('.download-status')?.getBoundingClientRect().height === 32, '底部状态栏为32px独立行');
  const main = document.querySelector<HTMLElement>('.app-content')!;
  main.scrollTop = 300; await settle();
  const top = main.scrollTop;
  const first = document.querySelector('.work-card');
  const path = router.currentRoute.value.fullPath;
  const historyPosition = router.options.history.state.position;
  const download = () => document.querySelector<HTMLButtonElement>(".download-panel form md-filled-button")!;
  for (const [form, sourceType] of [['novel','single'], ['novel','series'], ['novel','user'], ['illustration','single'], ['illustration','user']] as const) {
    fillDownloadForm({ form, sourceType, sourceId:42 }); await settle();
    assert(panel.visible && panel.kind === form && panel.drafts[form].sourceType === sourceType, '所有来源就地返填');
    assert(router.currentRoute.value.fullPath === path && router.options.history.state.position === historyPosition, '面板不改变URL与路由历史');
    assert(document.querySelector('.work-card') === first, '展开面板不重挂浏览列表');
    assert(download().textContent?.trim() === (sourceType === "single" ? "下载" : "下载全部"), "下载范围随作品来源变化");
    panel.close(); await settle();
  }
  // 同一作品的 8 种本地保存集合 × 8 种选择集合，验证文案、可操作性和实际全选目标。
  const pages = [0, 1, 2].map(() => ({ original: "data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg'/>" }));
  panel.open({ form: "illustration", sourceType: "single", sourceId: 43, pages });
  await settle();
  const masks = (mask: number) => [0, 1, 2].filter(i => mask & (1 << i));
  const [selectAll, clear] = document.querySelectorAll<HTMLButtonElement>(".page-picker .picker-link");
  for (let saved = 0; saved < 8; saved++) {
    panel.pageCache.illustration!.saved = masks(saved);
    const goal = saved === 7 ? 7 : 7 ^ saved;
    for (let selected = 0; selected < 8; selected++) {
      const chosen = masks(selected);
      panel.setPageSelection("illustration", chosen);
      await nextTick();
      const expected = selected === 0 || selected === 7 ? "下载全部" : `下载所选 ${chosen.length} 项`;
      assert(download().textContent?.trim() === expected && download().disabled === !selected, "下载文案和禁用态按实际选中数更新");
      assert(selectAll.disabled === (selected === goal) && clear.disabled === !selected, "全选与清空只在可改变集合时启用");
      selectAll.click(); await nextTick();
      assert(panel.pageSelection.illustration.join() === masks(goal).join(), "优先全选未下载页，全部已下载时选全部页");
      clear.click(); await nextTick();
      assert(!panel.pageSelection.illustration.length, "清空移除所有选中页");
    }
  }
  panel.close(); await settle();
  assert(Math.abs(main.scrollTop-top) < 2, '面板关闭恢复列表滚动');
  panel.open({ form:'novel', sourceType:'single', sourceId:42 });
  panel.drafts.novel.sourceId='123'; panel.drafts.novel.edited=true; panel.drafts.novel.formats=['markdown'];
  panel.open({ form:'novel', sourceType:'series', sourceId:77 }); await settle();
  assert(panel.pendingTarget && document.querySelector('.download-panel dialog[open]'), '覆盖手动来源先确认');
  const replaceDialog = () => document.querySelector<HTMLDialogElement>('.download-panel dialog')!;
  replaceDialog().querySelector<HTMLElement>("md-text-button")!.click();
  await waitFor(() => !replaceDialog().open);
  check(panel.drafts.novel.sourceId==='123', '取消保留原稿');
  // 每轮重开后注入不同次数的旧 close 事件。只有本轮明确确认才能替换草稿。
  for (const [sourceId, late] of [[53, 0], [61, 1], [77, 3]] as const) {
    panel.open({ form: 'novel', sourceType: 'series', sourceId });
    await waitFor(() => replaceDialog().open);
    for (let n = 0; n < late; n++) replaceDialog().dispatchEvent(new Event("close"));
    await settle();
    assert(replaceDialog().open && panel.pendingTarget?.sourceId === sourceId, "迟到的关闭事件不能清空或替换新确认目标");
    assert(panel.drafts.novel.sourceId === '123', '确认前不得提前覆盖草稿');
    if (sourceId !== 77) {
      replaceDialog().querySelector<HTMLElement>("md-text-button")!.click();
      await waitFor(() => !replaceDialog().open);
    }
  }
  replaceDialog().querySelector<HTMLElement>("md-filled-button")!.click();
  await settle();
  check(panel.drafts.novel.sourceId==='77' && panel.drafts.novel.formats[0]==='markdown', `确认只替换来源，保留格式（id=${panel.drafts.novel.sourceId} formats=${JSON.stringify(panel.drafts.novel.formats)} edited=${panel.drafts.novel.edited} pending=${String(panel.pendingTarget)}）`);
  panel.close(); panel.open(); await settle(); check(panel.drafts.novel.sourceId==='77', '关闭重开保留草稿');
  window.dispatchEvent(new KeyboardEvent('keydown',{ key:'Escape', bubbles:true })); await settle(); assert(!panel.visible,'Escape关闭面板');
  panel.open(); await router.push('/browse/feed'); await settle(); check(!panel.visible && panel.drafts.novel.sourceId==='77','页面导航关闭但保留草稿');
  await router.push('/browse/work/illust/9000005'); await settle();
  assert(document.querySelector('.nav-item.active')?.getAttribute('aria-label')==='关注','详情继承关注来路');
  goBack(router); await waitFor(() => router.currentRoute.value.path==='/browse/feed');
  goBack(router); await waitFor(() => router.currentRoute.value.path==='/browse/home'); await settle();
  assert(document.querySelector('.work-card')===first && Math.abs(main.scrollTop-top)<2,'详情与跨分区返回恢复缓存和位置');
  // 插画详情页进 KeepAlive：作者页与相关推荐往返复用同一实例，不再重新加载
  await router.push('/browse/work/illust/9000005'); await waitFor(() => !!document.querySelector('.work-view .stage-scroll')); await settle();
  const cachedWork = document.querySelector('.work-view');
  assert(!!document.querySelector('.work-view .author-name')?.textContent,'详情加载出作者行');
  await router.push('/browse/user/2'); await waitFor(() => router.currentRoute.value.path==='/browse/user/2'); await settle();
  window.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true})); await settle();
  check(router.currentRoute.value.path==='/browse/user/2','详情停用后不再响应 Esc 返回');
  goBack(router); await waitFor(() => router.currentRoute.value.path==='/browse/work/illust/9000005'); await settle();
  assert(document.querySelector('.work-view')===cachedWork && !document.querySelector('.work-view .sk-line'),'从作者页返回复用已加载详情，不重新加载');
  await router.push('/browse/work/illust/9000006'); await waitFor(() => !!document.querySelector('.work-view .stage-scroll') && document.querySelector('.work-view')!==cachedWork); await settle();
  goBack(router); await waitFor(() => router.currentRoute.value.path==='/browse/work/illust/9000005'); await settle();
  assert(document.querySelector('.work-view')===cachedWork,'相关推荐回退复用已加载详情，不重新加载');
  await router.push('/browse/home'); await waitFor(() => router.currentRoute.value.path==='/browse/home'); await settle();
  window.dispatchEvent(new KeyboardEvent('keydown',{key:'k',ctrlKey:true,bubbles:true})); await waitFor(() => router.currentRoute.value.path==='/browse/search'); await settle();
  assert(!document.querySelector('.search-fab') && document.activeElement?.classList.contains('search-field'),'Ctrl+K进入搜索并聚焦，搜索页无重复胶囊');
  assert(document.body.innerText.includes('以图识图'),'搜索页提供以图识图');
  goBack(router); await waitFor(() => router.currentRoute.value.path==='/browse/home');
  await router.push('/illustration?sourceType=user&sourceId=12&keep=yes#anchor'); await waitFor(() => router.currentRoute.value.path==='/tools/tasks' && !router.currentRoute.value.query.downloadForm); await settle();
  check(panel.visible && panel.kind==='illustration' && panel.drafts.illustration.sourceId==='12','旧路径打开正确的表单');
  assert(document.querySelectorAll('.tools-view h1').length===1,'下载页只有一个主标题，页签不重复生成标题');
  assert(router.currentRoute.value.query.keep==='yes' && router.currentRoute.value.hash==='#anchor','旧路径保留其他query与hash');
  assert(fallbackPage('/browse/watchlist')==='/browse/feed' && fallbackPage('/browse/history')==='/browse/bookmark' && fallbackPage('/tools/history')==='/tools/tasks','无历史回所属核心入口');
  panel.close(); goBack(router); await waitFor(() => router.currentRoute.value.path==='/browse/home'); await settle();
  await router.push('/browse/work/novel/9000005'); await waitFor(() => !!document.querySelector('.novel-view'));
  panel.open({form:'novel',sourceType:'single',sourceId:42}); await settle();
  const readerRect=document.querySelector('.novel-view')!.getBoundingClientRect();
  const paneRect=document.querySelector('.main-pane')!.getBoundingClientRect();
  assert(Math.abs(readerRect.height-paneRect.height)<2 && readerRect.bottom<=paneRect.bottom+1,'阅读器按可用工作区布局，底部控件不被面板遮挡');
  panel.close(); goBack(router); await waitFor(() => router.currentRoute.value.path==='/browse/home'); await settle();

  // 在应用已以浏览器mock挂载后，短暂模拟任务IPC与事件；不触碰真实后端。
  let snapshot = [task('2','pending'),task('3','running'),task('1','running'),task('4','paused')];
  let listCalls=0; let createCalls=0; let browseRefreshCalls=0; let failList=false; let rejectCreate=true;
  const stub = installMyGoStub(async (method) => {
    if (method === 'Tasks.List') { listCalls++; if (failList) throw new Error('offline'); return {items:snapshot}; }
    if (method === 'Browse.HomeFeed') { browseRefreshCalls++; return {items:[]}; }
    if (method === 'Tasks.Create') { createCalls++; await new Promise(resolve=>setTimeout(resolve,40)); return rejectCreate?{error:'测试创建失败'}:{task_id:'new'}; }
    return {};
  });
  const stop = tasks.startMonitoring(); assert(tasks.startMonitoring()===stop,'监控只启动一次');
  await waitFor(() => tasks.tasks.length===4 && stub.listenerCount('task:progress')===1 && stub.listenerCount('task:done')===1);
  panel.open(); await settle();
  const sourceField=document.querySelector<HTMLElement>('.download-panel md-outlined-text-field')!;
  sourceField.focus(); sourceField.dispatchEvent(new KeyboardEvent('keydown',{key:'r',ctrlKey:true,bubbles:true,composed:true})); await settle();
  assert(browseRefreshCalls===0,'面板输入聚焦时刷新快捷键不刷新背后列表');
  document.querySelector<HTMLElement>('.list-refresh')!.click(); await waitFor(()=>browseRefreshCalls===1);
  assert(panel.visible,'手动刷新仍可用且不关闭下载面板');
  panel.close();
  assert(tasks.representative?.task_id==='1' && taskProgress(tasks.representative)===0.3,'代表任务优先运行中再按创建时间，进度done/total');
  snapshot=[task('unknown','pending',0)]; stub.emit('task:progress',{}); await waitFor(()=>tasks.representative?.task_id==='unknown'); await settle();
  assert(document.querySelector<HTMLElement & {indeterminate:boolean}>('.mini-progress')?.indeterminate,'未知总量显示不定进度');
  snapshot=[task('paused','paused',0)]; stub.emit('task:progress',{}); await waitFor(()=>tasks.representative?.status==='paused'); await settle();
  assert(!document.querySelector('.mini-progress')?.hasAttribute('indeterminate'),'暂停停止不定进度动画');
  assert(taskFailedCount({...task('bad','done'),failed_ids:'invalid'})===0,'损坏失败列表不使状态栏崩溃');
  failList=true; await tasks.fetchTasks().catch(()=>{}); await settle();
  assert(tasks.syncFailed && tasks.tasks.length===1 && document.querySelector('.download-status')?.textContent?.includes('正在重试'),'同步失败保留快照并回显');
  failList=false; await tasks.fetchTasks();
  const beforePoll=listCalls; await new Promise(resolve=>setTimeout(resolve,2100)); assert(listCalls>beforePoll,'不在下载页也有轮询兜底');
  panel.open({form:'novel',sourceType:'single',sourceId:99}); await settle();
  const submit=document.querySelector<HTMLElement>('.download-panel form md-filled-button')!;
  submit.click(); submit.click(); await waitFor(()=>!panel.submitting); await settle();
  check(createCalls===1 && panel.visible && panel.error==='测试创建失败' && panel.drafts.novel.sourceId==='99','失败保留输入并阻止重复提交');
  rejectCreate=false; submit.click(); await waitFor(()=>!panel.submitting); await settle();
  check(!panel.visible && router.currentRoute.value.path==='/browse/home','成功关闭面板不跳页');
  stop(); await settle(); assert(stub.listenerCount('task:progress')===0 && stub.listenerCount('task:done')===0,'应用监控可完整清理');
  await verifyTranslationOptions(stub);
  await verifyTaskConfirmation(stub);
  stub.uninstall();
document.querySelector<HTMLElement>('.list-refresh')!.click(); await waitFor(()=>!!document.querySelector('.work-card'));
  panel.reset(); check(panel.drafts.novel.sourceId==='' && panel.drafts.illustration.sourceId==='' && !panel.visible,'账号重置清空两类草稿');
  tasks.tasks=[]; tasks.syncFailed=false;
  window.dispatchEvent(new CustomEvent('pyxi:image-fullscreen',{detail:true})); await settle();
  assert(getComputedStyle(document.querySelector('.download-status')!).display==='none' && getComputedStyle(document.querySelector('.search-fab')!).display==='none','全屏看图隐藏全局状态栏和搜索');
  window.dispatchEvent(new CustomEvent('pyxi:image-fullscreen',{detail:false})); await settle();
  panel.open({form:'novel',sourceType:'single',sourceId:9000005}); await settle();
  const output=document.querySelector<HTMLOutputElement>('#workspace-result')!;
  output.value='PASS：四入口、返填与草稿、缓存返回、详情复用、搜索、旧链接、后台任务事件与轮询、三种任务删除范围与防重入、失败与重复提交'; output.dataset.result='pass';
}
run().catch(error=>{const output=document.querySelector<HTMLOutputElement>('#workspace-result')!;output.value=`FAIL：${String(error)}`;output.dataset.result='fail';console.error(error);});
