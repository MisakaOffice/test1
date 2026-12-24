<script setup lang="ts">
import { DeleteOutlined, SaveOutlined } from "@ant-design/icons-vue";
import { computed } from "vue";
import { Alert as AAlert, Button as AButton, Checkbox as ACheckbox, Input as AInput } from "ant-design-vue";
import SystemInfoPanel from "./SystemInfoPanel.vue";
import type { DesktopModel } from "./useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  props, inspected, inspectRetry, systemId, desktop, dialogSection, p3Layers, instanceBusy, locked, canSetWinMode,
  imageUpdates, baseline, inspection, confirmDeployment, inspectionError, editName, confirmDelete,
  renameTarget, canSaveName, deleteAllowed, canDeleteInstance, renameInstance, deleteInstance,
  deployInstance, osTypeLabel, activeCard, p3LayerError, refreshP3AndDataDisks, p3Slot, infoStatus
} = view.model;
const infoMode = computed(() => {
  if (!inspected.value) return desktop.value && (desktop.value.mode === "keep" ? "不还原" : "还原");
  if (p3Layers.value) return p3Layers.value.defaultMode === "persist" ? "不还原" : "还原";
  if (canSetWinMode.value && !inspected.value.source && inspected.value.osType.toLowerCase() === "windows") {
    return (inspection.value?.defaultMode ?? inspected.value.defaultMode) === "persist" ? "不还原" : "还原";
  }
});
const deployMessage = computed(() => {
  if (inspectionError.value) return inspectionError.value;
  if (!inspection.value) return "正在检查此实例的映像与引导资源…";
  if (dialogSection.value === "deploy" && inspection.value.needsDeployment) return "此系统尚未部署独立引导，部署后即可从系统选单启动。";
  return inspection.value.bootReason;
});
</script>

<template>
  <SystemInfoPanel v-if="dialogSection === 'info' && activeCard" :name="activeCard.name" :type="osTypeLabel(activeCard.osType)"
    :version="activeCard.version" :id="inspected?.instanceId ?? systemId" :status="infoStatus" :linux="inspection?.linux"
    :slot="inspected ? (p3Layers ? p3Slot : inspected.defaultSlot) : (imageUpdates?.version ?? baseline?.name)"
    :mode="infoMode" />
  <div v-if="dialogSection === 'rename' && renameTarget" class="instance-field">
    <span>映像名称 · {{ renameTarget.name }} · {{ renameTarget.id.slice(-8) }}</span>
    <div class="instance-row">
      <a-input v-model:value="editName" :maxlength="80" :disabled="locked" aria-label="映像名称" data-field="instance-name" @press-enter="renameInstance" />
      <a-button type="primary" data-action="rename-system" :loading="instanceBusy === 'rename'" :disabled="!canSaveName || locked" @click="renameInstance"><template #icon><SaveOutlined /></template>保存名称</a-button>
    </div>
    <p v-if="!inspected" class="hint">本机主系统由出厂登记管理，只能重命名，不能在此删除。</p>
  </div>
  <template v-if="inspected">
    <div v-if="dialogSection === 'deploy' || (dialogSection === 'delete' && !inspected.source && props.canInspect)" class="instance-field">
      <a-alert :type="inspectionError ? 'warning' : 'info'" show-icon :message="deployMessage" />
      <a-button v-if="inspectionError" :disabled="locked" @click="inspectRetry++">重新检查此实例</a-button>
      <template v-if="dialogSection === 'deploy' && props.canDeploy && inspection?.needsDeployment">
        <a-checkbox v-model:checked="confirmDeployment" :disabled="locked" data-field="confirm-deploy">为此系统部署独立引导。不改变默认启动项，也不会重启；保留引导资源后暂不支持删除此实例。</a-checkbox>
        <a-button type="primary" data-action="deploy-instance-boot" :loading="instanceBusy === 'deploy'" :disabled="locked || !confirmDeployment" @click="deployInstance">部署独立引导</a-button>
      </template>
    </div>
    <div v-if="p3LayerError" class="instance-field">
      <a-alert type="error" show-icon :message="p3LayerError" />
      <a-button v-if="dialogSection !== 'info'" data-action="p3-layers-retry" :disabled="locked" @click="refreshP3AndDataDisks">重新读取 Linux 工作层</a-button>
    </div>
    <div v-if="dialogSection === 'delete'" class="instance-danger">
      <p v-if="inspection && !inspection.canDelete" class="hint">暂不可删除：{{ inspection.deleteReason }}</p>
      <p v-if="p3Layers?.draft" class="hint">请先合并或放弃草稿。</p>
      <a-checkbox v-model:checked="confirmDelete" :disabled="locked || !deleteAllowed" data-field="confirm-delete">确认删除此系统及其专属映像：{{ inspected.name }} · {{ inspected.instanceId.slice(-8) }}。个人盘将保留。</a-checkbox>
      <a-button danger block data-action="delete-system" :loading="instanceBusy === 'delete'" :disabled="!canDeleteInstance" @click="deleteInstance"><template #icon><DeleteOutlined /></template>删除此系统</a-button>
    </div>
  </template>
</template>

<style scoped>
h1, h2, p { margin: 0; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.instance-field { display: grid; gap: 6px; }
.instance-row { display: flex; gap: 8px; }
.instance-row .ant-input { flex: 1; }
.instance-danger { display: grid; gap: 10px; padding: 12px; border: 1px solid #ffccc7; border-radius: 8px; background: #fff2f0; }
</style>
