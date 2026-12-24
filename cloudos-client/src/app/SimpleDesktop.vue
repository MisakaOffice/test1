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
  </main>
  </a-config-provider>
</template>

<style scoped>
.simple-desktop {
  --ink: rgba(0, 0, 0, 0.88);
  --muted: rgba(0, 0, 0, 0.55);
  --accent: #1677ff;
  --line: #f0f0f0;
  display: grid;
  min-height: 100vh;
  place-items: start center;
  padding: clamp(1rem, 4vw, 3rem);
  box-sizing: border-box;
  color: var(--ink);
  background: #f5f7fa;
  line-height: 1.5;
}

.desktop-panel {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 1rem;
  width: min(100%, 60rem);
  padding: clamp(1.25rem, 4vw, 2.5rem);
  box-sizing: border-box;
  border: 1px solid var(--line);
  border-radius: 16px;
  background: #fff;
  box-shadow: 0 6px 24px rgba(15, 23, 42, 0.06);
}

h1, h2, p { margin: 0; }
.desktop-settings { display: grid; gap: 0.75rem; }
.simple-desktop :deep(.system-dialog .ant-modal-body) { display: grid; gap: 1rem; align-content: start; max-height: 70vh; overflow: auto; }
.simple-desktop :deep(.add-system-dialog .ant-modal-body) { display: block; max-height: none; overflow: visible; }
.simple-desktop :deep(.add-system-dialog .add-system-header) { display: none; }
</style>
