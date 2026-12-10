import { createApp } from "vue";
import { createPinia } from "pinia";
import { createI18n } from "vue-i18n";
import router from "./router";
import App from "./App.vue";
import "./styles/main.css";
import "./styles/work-grid.css";
import "./material";
import zhCN from "./locales/zh-CN";
import enUS from "./locales/en-US";
import jaJP from "./locales/ja-JP";
import { useSettingsStore } from "./stores/settings";

// 设置读取成功前以 localStorage 的上次选择为准。
const savedLang = localStorage.getItem("pyxi-lang") || "zh-CN";

const i18n = createI18n({
  legacy: false, // Composition API 模式
  locale: savedLang,
  fallbackLocale: "zh-CN",
  messages: {
    "zh-CN": zhCN,
    "en-US": enUS,
    "ja-JP": jaJP,
  },
});

const app = createApp(App);
app.use(createPinia());
app.use(i18n);

// 先读已保存设置再开始初次路由，避免默认页闪现或覆盖明确的深链入口。
async function mountApp(): Promise<void> {
  const settingsStore = useSettingsStore();
  await settingsStore.fetchSettings(false).then(() => {
    const language = settingsStore.settings.language;
    if ((language === "zh-CN" || language === "en-US" || language === "ja-JP") && language !== i18n.global.locale.value) {
      i18n.global.locale.value = language;
      localStorage.setItem("pyxi-lang", language);
    }
  }).catch(() => {});
  app.use(router);
  await router.isReady();
  app.mount("#app");
}
void mountApp();
