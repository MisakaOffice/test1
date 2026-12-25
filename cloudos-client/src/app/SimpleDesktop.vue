<script setup lang="ts">
import { Alert as AAlert, Button as AButton, ConfigProvider as AConfigProvider, Spin as ASpin } from "ant-design-vue";
import SystemActionDialog from "../shared/SystemActionDialog.vue";
import PersonalDiskPanel from "../features/storage/PersonalDiskPanel.vue";
import LanTransferPanel from "../features/lan/LanTransferPanel.vue";
import PortableImagePanel from "../features/portable/PortableImagePanel.vue";
import { useDesktop } from "../features/systems/useDesktop";
import type { DesktopProps } from "../features/systems/desktopTypes";
import SystemGrid from "../features/systems/SystemGrid.vue";
import DesktopFeedback from "../features/boot/DesktopFeedback.vue";
import SystemEditor from "../features/systems/SystemEditor.vue";
import DesktopStorage from "../features/storage/DesktopStorage.vue";
import LinuxMedia from "../features/portable/LinuxMedia.vue";
import InstanceRestore from "../features/restore/InstanceRestore.vue";
import DesktopSnapshots from "../features/restore/DesktopSnapshots.vue";
import DesktopMode from "../features/restore/DesktopMode.vue";
import DesktopImages from "../features/images/DesktopImages.vue";
import { inject } from "vue";
import { useAdminAuth } from "../features/auth/useAdminAuth";
import AdminLoginDialog from "../features/auth/AdminLoginDialog.vue";

const hasExternalAdminLoginHost = inject("cloudosAdminLoginHost", false);
const adminAuth = useAdminAuth();

const props = defineProps<DesktopProps>();
const emit = defineEmits<{selected: [id: string]}>();
const model = useDesktop(props, emit);
const {
  supports, inspected, instanceError, instanceNotice, systemId, showLan, receiveNew, linuxLan,
  portableAction, panelOpen, dialogSection, trigger, grid, dataDisks, newDataDiskName, pending, error,
  locked, selectedSystem, imageUpdates, imageKeepMode, canRecheck, closePanel, showGrid, checkDesktop, recheck, lanDialog,
  resumeLan, closeLan, windowsFirstInstall, ownFooter, dialogTitle, closePortable, loadingDetails,
  createDataDisk, toggleBindDataDisk
} = model;
defineExpose({ checkDesktop });
</script>

<template>
  <a-config-provider :auto-insert-space-in-button="false">
  <main ref="grid" class="simple-desktop">
    <div class="selector-bg-art" aria-hidden="true">
      <svg viewBox="0 0 1440 900" preserveAspectRatio="xMidYMid slice" width="100%" height="100%">
        <defs>
          <linearGradient id="selector-sky" x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stop-color="#f4f9ff" />
            <stop offset="48%" stop-color="#e5f0ff" />
            <stop offset="100%" stop-color="#cfe3ff" />
          </linearGradient>
          <linearGradient id="selector-wave-1" x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stop-color="#a8d0ff" stop-opacity=".34" />
            <stop offset="100%" stop-color="#5ca4f5" stop-opacity=".28" />
          </linearGradient>
          <linearGradient id="selector-wave-2" x1="0" y1="0" x2="1" y2="0">
            <stop offset="0%" stop-color="#bcdaff" stop-opacity=".5" />
            <stop offset="55%" stop-color="#8ec2ff" stop-opacity=".36" />
            <stop offset="100%" stop-color="#3d8bfd" stop-opacity=".55" />
          </linearGradient>
          <linearGradient id="selector-prism" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#7bb7ff" stop-opacity=".22" />
            <stop offset="100%" stop-color="#2b7fff" stop-opacity=".36" />
          </linearGradient>
        </defs>
        <rect width="1440" height="900" fill="url(#selector-sky)" />
        <path d="M0 560 C220 450 360 640 590 610 C850 575 1010 370 1440 300 L1440 900 L0 900 Z" fill="url(#selector-wave-1)" />
        <path d="M0 705 C260 640 420 740 720 715 C990 692 1160 575 1440 490 L1440 900 L0 900 Z" fill="url(#selector-wave-2)" />
        <path d="M0 790 C360 740 640 865 990 760 C1170 706 1300 680 1440 690 L1440 900 L0 900 Z" fill="#dcecff" fill-opacity=".65" />
        <path d="M1035 470 1230 350 1440 435 1260 560 Z" fill="url(#selector-prism)" />
        <path d="M1260 560 1440 435 1440 640 1260 735 Z" fill="#5ea2fb" fill-opacity=".2" />
        <path d="M920 560 1095 455 1250 520 1080 635 Z" fill="#6fafff" fill-opacity=".16" />
      </svg>
    </div>
    <section class="desktop-panel" aria-labelledby="desktop-title">
      <SystemGrid :model="model" />
      <DesktopFeedback :model="model" />
      <SystemActionDialog v-if="!showGrid || panelOpen || showLan" :title="receiveNew ? '通过网络同传接收' : linuxLan ? `${linuxLan.name} · 网络同传` : dialogTitle" :inline="!lanDialog" :trigger="trigger"
        :locked="locked" :own-footer="ownFooter" @close="closePanel">
        <LanTransferPanel v-if="showLan" :runtime="runtime" :initial-state="resumeLan" :linux-instance="receiveNew && (p3Manage || resumeLan?.linuxInstance === 'new') ? 'new' : linuxLan?.instanceId"
          :receive-blocked="!receiveNew && !linuxLan && imageKeepMode"
          :windows-first-install="receiveNew && (windowsFirstInstall || !!resumeLan?.windowsFirstInstall)" :back-label="lanDialog ? '关闭' : undefined" @close="closeLan" />
        <template v-if="!showLan || !lanDialog">
        <a-alert v-if="instanceError" type="error" show-icon :message="instanceError" />
        <a-alert v-else-if="instanceNotice" type="success" show-icon :message="instanceNotice" />
        <a-alert v-if="!inspected && error && error.operation !== 'create' && showGrid" type="error" show-icon :message="error.message" />
        <a-button v-if="!inspected && canRecheck && panelOpen && dialogSection !== 'info'" data-action="retry" @click="recheck">重新检查</a-button>
        <p v-if="loadingDetails || (!inspected && pending === 'status' && showGrid)" role="status"><a-spin size="small" /> 正在读取系统状态…</p>
        <SystemEditor :model="model" />
        <DesktopStorage :model="model" />
        <template v-if="inspected">
          <PersonalDiskPanel v-if="dialogSection === 'datadisk' && canDatadisk" v-model:name="newDataDiskName" :disks="dataDisks"
            :instance-id="inspected.instanceId" :os-type="inspected.osType" :disabled="locked || loadingDetails"
            :can-create="supports('pool-datadisk-create')" :can-bind="supports('pool-datadisk-bind')" :can-unbind="supports('pool-datadisk-unbind')"
            @create="createDataDisk" @bind="toggleBindDataDisk" />
          <InstanceRestore :model="model" />
        </template>
        <PortableImagePanel v-else-if="showGrid && portableAction && imageUpdates" :action="portableAction" :runtime="runtime" :system-id="systemId" :system-name="selectedSystem?.name ?? systemId" :updates="imageUpdates" :keep-mode="imageKeepMode" @close="closePortable" />
        <DesktopImages :model="model" />
        <LinuxMedia :model="model" />
        <template v-if="!inspected">
          <DesktopMode :model="model" />
          <DesktopSnapshots :model="model" />
        </template>
        </template>
      </SystemActionDialog>
    </section>
    <AdminLoginDialog v-if="!hasExternalAdminLoginHost && adminAuth.loginOpen.value" />
  </main>
  </a-config-provider>
</template>

<style scoped>
.simple-desktop {
  --ink: rgba(0, 0, 0, 0.88);
  --muted: rgba(0, 0, 0, 0.55);
  --accent: #1d8cf8;
  --line: rgba(148, 178, 219, 0.22);
  position: relative;
  isolation: isolate;
  display: grid;
  min-height: 100vh;
  place-items: start center;
  padding: clamp(1rem, 3vw, 2.5rem) clamp(1rem, 5vw, 4.5rem) 8.5rem;
  box-sizing: border-box;
  color: var(--ink);
  background: #e8f2ff;
  line-height: 1.5;
  overflow: hidden;
}

.selector-bg-art {
  position: fixed;
  inset: 0;
  z-index: -1;
  pointer-events: none;
}

.desktop-panel {
  position: relative;
  z-index: 1;
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 0.75rem;
  width: min(100%, 78rem);
  padding: 0;
  box-sizing: border-box;
  background: transparent;
}

h1, h2, p { margin: 0; }
.desktop-settings { display: grid; gap: 0.75rem; }
.simple-desktop :deep(.system-dialog .ant-modal-body) { display: grid; gap: 1rem; align-content: start; max-height: 70vh; overflow: auto; }
.simple-desktop :deep(.add-system-dialog .ant-modal-body) { display: block; max-height: none; overflow: visible; }
.simple-desktop :deep(.add-system-dialog .add-system-header) { display: none; }
</style>
