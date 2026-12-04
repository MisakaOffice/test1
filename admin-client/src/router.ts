import { createRouter, createWebHashHistory } from "vue-router";
import LoginView from "./pages/LoginView.vue";
import ShellView from "./pages/ShellView.vue";
import DashboardView from "./pages/DashboardView.vue";
import TerminalsView from "./pages/TerminalsView.vue";
import ImagesView from "./pages/ImagesView.vue";
import TemplatesView from "./pages/TemplatesView.vue";
import TasksView from "./pages/TasksView.vue";
import SettingsView from "./pages/SettingsView.vue";
import SnapshotsView from "./pages/SnapshotsView.vue";

export const router = createRouter({
  history: createWebHashHistory(),
  routes: [
    { path: "/", redirect: "/login" },
    { path: "/login", component: LoginView },
    {
      path: "/app",
      component: ShellView,
      children: [
        { path: "", redirect: "/app/dashboard" },
        { path: "dashboard", component: DashboardView },
        { path: "terminals", component: TerminalsView },
        { path: "images", component: ImagesView },
        { path: "templates", component: TemplatesView },
        { path: "snapshots", component: SnapshotsView },
        { path: "tasks", component: TasksView },
        { path: "settings", component: SettingsView }
      ]
    }
  ]
});
