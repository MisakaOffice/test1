import { createApp } from "vue";
import Antd from "ant-design-vue";
import "ant-design-vue/dist/reset.css";
import "./app/base.css";
import CloudOSBootApp from "./app/CloudOSBootApp.vue";

if (import.meta.env.DEV && !window.cloudos && !window.cloudosMaintenance &&
    new URLSearchParams(window.location.search).get("cloudos") === "preview") {
  const { createPreview } = await import("./preview/preview-fixture");
  const { getCloudOSRuntime } = await import("./adapters/runtime");
  const { runtime, request } = createPreview(getCloudOSRuntime(), window.location.search);
  window.cloudos = runtime;
  window.cloudosMaintenance = { request };
}

if (window.cloudos?.uiMode === "boot-selector" && typeof window.cloudos.discover === "function" &&
    typeof window.cloudosMaintenance?.request === "function") {
  createApp(CloudOSBootApp).use(Antd).mount("#app");
} else {
  const message = document.createElement("p");
  message.setAttribute("role", "alert");
  message.textContent = "CloudOS 本机接口不可用，未开放本机操作。请检查界面和运行时版本。";
  const retry = document.createElement("button");
  retry.dataset.action = "maintenance-refresh";
  retry.textContent = "重新检测";
  retry.onclick = () => window.location.reload();
  document.getElementById("app")!.replaceChildren(message, retry);
}
