<script setup lang="ts">
import { onMounted, ref, shallowRef } from "vue";
import { Button as AButton, Card as ACard, ConfigProvider as AConfigProvider, Space as ASpace, Spin as ASpin } from "ant-design-vue";
import { DatabaseOutlined, DownloadOutlined, HddOutlined, InfoCircleOutlined, ReloadOutlined } from "@ant-design/icons-vue";
import { maintenanceError, readMaintenanceStatus } from "../adapters/maintenance";
import type { MaintenanceStatus } from "../contracts/maintenance";
import LiveInstallPanel from "../features/live/LiveInstallPanel.vue";
import LiveCapturePanel from "../features/live/LiveCapturePanel.vue";
import SimpleDesktop from "./SimpleDesktop.vue";
import CacheRepairNotice from "../features/boot/CacheRepairNotice.vue";
import StorageCapacityPanel from "../features/storage/StorageCapacityPanel.vue";
import AboutDialog from "../features/about/AboutDialog.vue";
import { getCloudOSRuntime } from "../adapters/runtime";
import { provide } from "vue";
import { requireAdminAuth, useAdminAuth } from "../features/auth/useAdminAuth";
import AdminLoginDialog from "../features/auth/AdminLoginDialog.vue";

const adminAuth = useAdminAuth();
const adminLoginOpen = adminAuth.loginOpen;
provide("cloudosAdminLoginHost", true);

const runtime = getCloudOSRuntime();
const status = shallowRef<MaintenanceStatus>();
const checking = ref(false);
const error = ref("");
const showInstall = ref(false);
const showCapture = ref(false);
const showAbout = ref(false);

async function refresh(): Promise<void> {
  if (checking.value) return;
  checking.value = true;
  status.value = undefined;
  showInstall.value = false;
  showCapture.value = false;
  error.value = "";
  try {
    status.value = await readMaintenanceStatus();
  } catch (cause) {
    error.value = maintenanceError(cause);
  } finally {
    checking.value = false;
  }
}

const showStorage = ref(false);
function openStorageManagement(): void {
  requireAdminAuth(() => { showStorage.value = true; });
}
const selectedStartupId = ref("");
onMounted(refresh);
</script>

<template>
  <a-config-provider :auto-insert-space-in-button="false" :theme="{ token: { colorBgLayout: '#f5f7fa', borderRadius: 8 } }">
  <a-space class="maintenance-toolbar">
    <a-button v-if="status?.environment === 'installed' && status.capabilities.includes('storage-preview')" class="maintenance-storage-link" @click="openStorageManagement"><template #icon><DatabaseOutlined /></template>存储管理</a-button>
    <a-button class="about-entry-link" @click="showAbout = true"><template #icon><InfoCircleOutlined /></template>关于</a-button>
  </a-space>
  <AboutDialog v-if="showAbout" open @update:open="showAbout = $event" />
  <AdminLoginDialog v-if="adminLoginOpen" />
  <template v-if="status?.environment === 'installed'">
    <StorageCapacityPanel v-if="showStorage" @close="showStorage = false" />
    <main v-else-if="status.capabilities.includes('pool-cache-repair')" class="maintenance-screen">
      <a-card class="maintenance-card" :bordered="false"><CacheRepairNotice /></a-card>
    </main>
    <template v-else><SimpleDesktop :capabilities="status.capabilities" :runtime="runtime" :p3-start="status.capabilities.includes('pool-p3-check') && status.capabilities.includes('pool-p3-start')" :p3-manage="status.capabilities.includes('pool-p3-layers')" :win-start="status.capabilities.includes('pool-win-check') && status.capabilities.includes('pool-win-start')" :can-datadisk="status.capabilities.includes('pool-datadisk-list')" :list-imports="status.capabilities.includes('pool-inventory')" :can-inspect="status.capabilities.includes('pool-inspect')" :can-deploy="status.capabilities.includes('pool-deploy-boot')" :can-add="status.capabilities.includes('pool-add')" :can-rename="status.capabilities.includes('pool-rename')" :can-delete="status.capabilities.includes('pool-delete')" :can-rename-system="status.capabilities.includes('factory-rename')" :can-recover="status.capabilities.includes('pool-recover')" :initial-system-id="selectedStartupId" @selected="selectedStartupId = $event" />
    </template>
  </template>
  <main v-else class="maintenance-screen">
    <a-card class="maintenance-card" aria-labelledby="maintenance-title" :bordered="false">
      <header>
        <p class="maintenance-eyebrow">CloudOS</p>
        <h1 id="maintenance-title">{{ status?.environment === "live" ? "CloudOS Live" : "CloudOS 启动检查" }}</h1>
      </header>
      <template v-if="status?.environment === 'live'">
        <LiveInstallPanel v-if="showInstall" :disks="status.disks" :can-apply="status.capabilities.includes('install-apply')" @close="refresh" />
        <LiveCapturePanel v-else-if="showCapture" :can-export="status.capabilities.includes('capture-export')" @close="refresh" />
        <template v-else>
          <p>请选择一个操作。若要保留旧系统，请先导出并校验，再单独安装 CloudOS。</p>
          <a-space direction="vertical" :size="12" style="width: 100%">
            <a-button type="primary" size="large" block data-action="open-install" :disabled="!status.capabilities.includes('install-preview')" @click="showInstall = true"><template #icon><HddOutlined /></template>把 CloudOS 安装到硬盘</a-button>
            <p v-if="!status.capabilities.includes('install-preview')">本机运行时尚未提供安装预览。</p>
            <a-button size="large" block data-action="open-capture" :disabled="!status.capabilities.includes('capture-list')" @click="showCapture = true"><template #icon><DownloadOutlined /></template>将本机系统导出到移动盘</a-button>
          </a-space>
        </template>
      </template>
      <p v-else-if="checking" role="status"><a-spin size="small" /> 正在确认本机启动环境…</p>
      <p v-else role="alert">无法确认本机启动环境，未开放本机操作。{{ error }}</p>
      <a-button v-if="!checking && !showInstall && !showCapture" data-action="maintenance-refresh" @click="refresh"><template #icon><ReloadOutlined /></template>重新检测</a-button>
    </a-card>
  </main>
  </a-config-provider>
</template>

<style src="./maintenance.css"></style>
