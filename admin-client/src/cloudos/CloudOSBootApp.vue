<script setup lang="ts">
import { onMounted, ref, shallowRef } from "vue";
import { maintenanceError, readMaintenanceStatus } from "./maintenance";
import type { MaintenanceStatus } from "./maintenance";
import LiveInstallPanel from "./LiveInstallPanel.vue";
import LiveCapturePanel from "./LiveCapturePanel.vue";
import SimpleDesktop from "./SimpleDesktop.vue";
import StorageCapacityPanel from "./StorageCapacityPanel.vue";
import InstanceManager from "./InstanceManager.vue";
import { getCloudOSRuntime } from "./runtime";

const runtime = getCloudOSRuntime();
const status = shallowRef<MaintenanceStatus>();
const checking = ref(false);
const error = ref("");
const showInstall = ref(false);
const showCapture = ref(false);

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
const showInstances = ref(false);
const selectedStartupId = ref("");
const managedInstance = ref("");
function manageInstance(id = "") { managedInstance.value = id; showInstances.value = true; }
function chooseStartup(id: string) { selectedStartupId.value = id; showInstances.value = false; }
onMounted(refresh);
</script>

<template>
  <template v-if="status?.environment === 'installed'">
    <StorageCapacityPanel v-if="showStorage" @close="showStorage = false" />
    <InstanceManager v-else-if="showInstances" :runtime="runtime" :initial-id="managedInstance" :can-add="status.capabilities.includes('pool-add')" @choose="chooseStartup" @close="showInstances = false" />
    <template v-else><SimpleDesktop :runtime="runtime" :list-imports="status.capabilities.includes('pool-inventory')" :initial-system-id="selectedStartupId" @manage="manageInstance" @selected="selectedStartupId = $event" />
      <button v-if="status.capabilities.includes('storage-preview')" class="maintenance-storage-link" type="button" @click="showStorage = true">存储管理</button>
      <button v-if="status.capabilities.includes('systems-list')" class="maintenance-storage-link maintenance-instances-link" type="button" @click="manageInstance()">管理系统</button>
    </template>
  </template>
  <main v-else class="maintenance-screen">
    <section class="maintenance-card" aria-labelledby="maintenance-title">
      <header>
        <p class="maintenance-eyebrow">CloudOS</p>
        <h1 id="maintenance-title">{{ status?.environment === "live" ? "CloudOS Live" : "CloudOS 启动检查" }}</h1>
      </header>
      <template v-if="status?.environment === 'live'">
        <LiveInstallPanel v-if="showInstall" :disks="status.disks" :can-apply="status.capabilities.includes('install-apply')" @close="refresh" />
        <LiveCapturePanel v-else-if="showCapture" :can-export="status.capabilities.includes('capture-export')" @close="refresh" />
        <template v-else>
          <p>请选择一个操作。若要保留旧系统，请先导出并校验，再单独安装 CloudOS。</p>
          <button type="button" data-action="open-install" :disabled="!status.capabilities.includes('install-preview')" @click="showInstall = true">把 CloudOS 安装到硬盘</button>
          <p v-if="!status.capabilities.includes('install-preview')">本机运行时尚未提供安装预览。</p>
          <button type="button" data-action="open-capture" :disabled="!status.capabilities.includes('capture-list')" @click="showCapture = true">将本机系统导出到移动盘</button>
        </template>
      </template>
      <p v-else-if="checking" role="status">正在确认本机启动环境…</p>
      <p v-else role="alert">无法确认本机启动环境，未开放本机操作。{{ error }}</p>
      <button v-if="!checking && !showInstall && !showCapture" type="button" data-action="maintenance-refresh" @click="refresh">重新检测</button>
    </section>
  </main>
</template>

<style src="./maintenance.css"></style>
