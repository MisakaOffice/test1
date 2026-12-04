import { createApp } from "vue";
import Antd from "ant-design-vue";
import { createPinia } from "pinia";
import "ant-design-vue/dist/reset.css";
import "./styles.css";
import App from "./App.vue";
import { router } from "./router";
import CloudOSBootApp from "./cloudos/CloudOSBootApp.vue";

const bootSelectorMode =
  new URLSearchParams(window.location.search).get("cloudos") === "boot-selector" ||
  window.cloudos?.uiMode === "boot-selector";
const root = bootSelectorMode ? CloudOSBootApp : App;
const application = createApp(root).use(createPinia()).use(Antd);
if (!bootSelectorMode) application.use(router);
application.mount("#app");
