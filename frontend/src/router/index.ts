import { createRouter, createWebHashHistory } from "vue-router";
import type { RouteLocation, RouteRecordRaw } from "vue-router";
import { useSettingsStore } from "../stores/settings";
import { groupRoots } from "./navigation";

/** /browse/channel 系（插画/漫画/小说）三路由复用 BrowseChannelView，props 区分 kind。 */
const browseChannelRoutes: RouteRecordRaw[] = (
  ["illustration", "manga", "novel"] as const
).map((kind) => ({
  path: `/browse/${kind}`,
  name: `browse-${kind}`,
  component: () => import("../views/browse/BrowseChannelView.vue"),
  props: { kind },
}));

/**
 * /browse/work/:kind/:id 作品详情：kind 用正则约束，按 kind 落到不同 View
 * （illust/manga → BrowseWorkView，novel → BrowseNovelView 阅读器）。配置数组生成，避免重复。
 */
const browseWorkRoutes: RouteRecordRaw[] = [
  { kinds: ["illust", "manga"], component: () => import("../views/browse/BrowseWorkView.vue") },
  { kinds: ["novel"], component: () => import("../views/browse/BrowseNovelView.vue") },
].map(({ kinds, component }) => ({
  path: `/browse/work/:kind(${kinds.join("|")})/:id`,
  name: `browse-work-${kinds.join("-")}`,
  component,
  props: (route: RouteLocation) => ({
    kind: route.params.kind as "illust" | "manga" | "novel",
    id: Number(route.params.id),
  }),
}));

/** 旧路径 → /tools/* 的函数式 redirect：保留 query 与 hash（浏览页「返填表单」跳 / 或 /illustration 并带 query 预填，依赖此处透传）。 */
const legacyFormRedirect = (form: "novel" | "illustration") => (to: RouteLocation) => ({ path: "/tools/tasks", query: { ...to.query, downloadForm: form }, hash: to.hash });
const legacyToolRedirect = (path: string) => (to: RouteLocation) => ({ path, query: to.query, hash: to.hash });

const router = createRouter({
  // MyGo 静态资源（mygo:// 或 http://mygo.localhost）下 hash 路由无需服务端回退，最稳。
  history: createWebHashHistory(),
  routes: [
    // ===== 工具页（页签壳 ToolsView，子路由 = 顶部页签）=====
    {
      path: "/tools",
      component: () => import("../views/ToolsView.vue"),
      children: [
        { path: "", redirect: "/tools/tasks" },
        { path: "novel", redirect: legacyFormRedirect("novel") },
        { path: "illustration", redirect: legacyFormRedirect("illustration") },
        { path: "tasks", name: "tools-tasks", component: () => import("../views/TasksView.vue") },
        { path: "history", name: "tools-history", component: () => import("../views/HistoryView.vue") },
      ],
    },
    // 旧抓取页路径保留为重定向；/settings 已移除（设置在账号菜单的「设置」入口 → 模态设置弹窗）。
    {
      path: "/",
      redirect: (to) => {
        // 旧下载链接仍透传预填参数；无参数的应用入口按已保存的启动页导航。
        if (Object.keys(to.query).length) return legacyFormRedirect("novel")(to);
        const page = useSettingsStore().settings.startup_page;
        return Object.values(groupRoots).includes(page) ? page : groupRoots.discover;
      },
    },
    { path: "/illustration", redirect: legacyFormRedirect("illustration") },
    { path: "/tasks", redirect: legacyToolRedirect("/tools/tasks") },
    { path: "/history", redirect: legacyToolRedirect("/tools/history") },
    // ===== 浏览模式（browse-ui-v1，F1-F5 替换占位实现）=====
    {
      path: "/browse/home",
      name: "browse-home",
      component: () => import("../views/browse/BrowseHomeView.vue"),
    },
    ...browseChannelRoutes,
    {
      path: "/browse/discover",
      redirect: "/browse/home",
    },
    {
      path: "/browse/feed",
      name: "browse-feed",
      component: () => import("../views/browse/BrowseFeedView.vue"),
    },
    {
      path: "/browse/watchlist",
      name: "browse-watchlist",
      component: () => import("../views/browse/BrowseWatchlistView.vue"),
    },
    {
      path: "/browse/search",
      name: "browse-search",
      component: () => import("../views/browse/BrowseSearchView.vue"),
    },
    {
      path: "/browse/ranking",
      name: "browse-ranking",
      component: () => import("../views/browse/BrowseRankingView.vue"),
    },
    {
      path: "/browse/bookmark",
      name: "browse-bookmark",
      component: () => import("../views/browse/BrowseBookmarkView.vue"),
    },
    {
      path: "/browse/history",
      name: "browse-history",
      component: () => import("../views/browse/BrowseHistoryView.vue"),
    },
    {
      // 主页：「我的」分区的第三个一级入口。页面内按当前登录态解析 uid，
      // 复用作者页组件展示资料与作品/收藏 tab（不参与「四个核心导航入口」与 startup_page）。
      path: "/browse/me",
      name: "browse-me",
      component: () => import("../views/browse/BrowseMeView.vue"),
    },
    ...browseWorkRoutes,
    {
      // 系列分集页：kind = novel（小说系列）| illust（插画/漫画系列，官方接口族不区分；
      // watchlist 的 manga 语义在入口处映射为 illust）。
      path: "/browse/series/:kind(novel|illust)/:id",
      name: "browse-series",
      component: () => import("../views/browse/BrowseSeriesView.vue"),
      props: (route: RouteLocation) => ({
        kind: route.params.kind as "novel" | "illust",
        id: Number(route.params.id),
      }),
    },
    {
      // 旧深链（无 kind 段）→ novel 系列：函数式 redirect 保留 query 与 hash。
      path: "/browse/series/:id",
      redirect: (to: RouteLocation) => ({
        path: `/browse/series/novel/${String(to.params.id)}`,
        query: to.query,
        hash: to.hash,
      }),
    },
    {
      path: "/browse/user/:id",
      name: "browse-author",
      component: () => import("../views/browse/BrowseAuthorView.vue"),
      props: (route: RouteLocation) => ({ id: Number(route.params.id) }),
    },
    // ===== 以图识图（SauceNAO 反搜，独立前缀避免 /tools* 前缀高亮冲突）=====
    {
      path: "/saucenao",
      name: "saucenao",
      component: () => import("../views/SaucenaoView.vue"),
    },
  ],
});

export default router;
