<template>
  <a-layout class="shell">
    <a-layout-sider class="shell-sider" :width="236">
      <div class="brand">TCI Admin</div>
      <a-menu theme="dark" mode="inline" :selected-keys="[selectedKey]" @click="navigate">
        <a-menu-item key="/app/dashboard">
          <DashboardOutlined />
          <span>仪表盘</span>
        </a-menu-item>
        <a-menu-item key="/app/terminals">
          <DesktopOutlined />
          <span>终端管理</span>
        </a-menu-item>
        <a-menu-item key="/app/images">
          <DatabaseOutlined />
          <span>镜像仓库</span>
        </a-menu-item>
        <a-menu-item key="/app/snapshots">
          <HddOutlined />
          <span>快照管理</span>
        </a-menu-item>
        <a-menu-item key="/app/templates">
          <PartitionOutlined />
          <span>系统模板</span>
        </a-menu-item>
        <a-menu-item key="/app/tasks">
          <BarsOutlined />
          <span>任务中心</span>
        </a-menu-item>
        <a-menu-item key="/app/settings">
          <SettingOutlined />
          <span>系统设置</span>
        </a-menu-item>
      </a-menu>
    </a-layout-sider>
    <a-layout>
      <a-layout-header class="shell-header">
        <div>
          <div class="server">{{ session.serverUrl }}</div>
          <div class="muted">管理员：{{ session.username || "未登录" }}</div>
        </div>
        <a-button @click="logout">退出</a-button>
      </a-layout-header>
      <a-layout-content class="shell-content">
        <RouterView />
      </a-layout-content>
    </a-layout>
  </a-layout>
</template>

<script setup lang="ts">
import {
  BarsOutlined,
  DashboardOutlined,
  DatabaseOutlined,
  DesktopOutlined,
  HddOutlined,
  PartitionOutlined,
  SettingOutlined
} from "@ant-design/icons-vue";
import { computed } from "vue";
import { useRoute, useRouter } from "vue-router";
import { useSessionStore } from "../stores/session";

const route = useRoute();
const router = useRouter();
const session = useSessionStore();
const selectedKey = computed(() => route.path);

function navigate(event: { key: string }): void {
  router.push(event.key);
}

function logout(): void {
  session.logout();
  router.push("/login");
}
</script>

<style scoped>
.shell {
  min-height: 100vh;
}

.shell-sider {
  background: #17202a;
}

.brand {
  height: 56px;
  display: flex;
  align-items: center;
  padding: 0 20px;
  color: #ffffff;
  font-size: 18px;
  font-weight: 700;
}

.shell-header {
  height: 64px;
  padding: 0 20px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  background: #ffffff;
  border-bottom: 1px solid #e5e7eb;
}

.server {
  font-weight: 600;
  line-height: 22px;
}

.shell-content {
  padding: 20px;
  min-height: calc(100vh - 64px);
}
</style>
