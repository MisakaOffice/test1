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
  let previewAdminAuthed = false;
  window.cloudosMaintenance = {
    request,
    loginAdmin: async (password: string) => {
      previewAdminAuthed = password === "OpenTCI@123";
      return previewAdminAuthed
        ? { ok: true, authenticated: true }
        : { ok: false, authenticated: false, message: "管理员密码错误，请重新输入。" };
    },
    logoutAdmin: async () => { previewAdminAuthed = false; return { ok: true, authenticated: false }; },
    adminStatus: async () => ({ ok: true, authenticated: previewAdminAuthed })
  };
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
