import { createApp } from "vue";
import Antd from "ant-design-vue";
import { createPinia } from "pinia";
import "ant-design-vue/dist/reset.css";
import "./styles.css";
import App from "./App.vue";
import { router } from "./router";
import CloudOSBootApp from "./cloudos/CloudOSBootApp.vue";

const cloudosParam = new URLSearchParams(window.location.search).get("cloudos");
if (import.meta.env.DEV && cloudosParam === "preview" && !window.cloudos) {
  const { previewRuntime, previewMaintenance } = await import("./cloudos/preview-fixture");
  const { getCloudOSRuntime } = await import("./cloudos/runtime");
  window.cloudos = previewRuntime(getCloudOSRuntime());
  window.cloudosMaintenance = { request: previewMaintenance };
}
const bootSelectorMode =
  cloudosParam === "boot-selector" || cloudosParam === "preview" ||
  window.cloudos?.uiMode === "boot-selector";
const root = bootSelectorMode ? CloudOSBootApp : App;
const application = createApp(root).use(createPinia()).use(Antd);
if (!bootSelectorMode) application.use(router);
application.mount("#app");
