<script setup lang="ts">
import { AppstoreOutlined, PlusOutlined, SettingOutlined } from "@ant-design/icons-vue";
import { Alert as AAlert, Button as AButton, Checkbox as ACheckbox, Col as ACol, Modal as AModal, Row as ARow } from "ant-design-vue";
import AddSystemPanel from "./AddSystemPanel.vue";
import IconChoices from "../../shared/IconChoices.vue";
import SystemCardView from "./SystemCard.vue";
import InstanceStartPanel from "../boot/InstanceStartPanel.vue";
import DefaultBootSettings from "./DefaultBootSettings.vue";
import type { DesktopModel } from "./useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const recoveryHints = {
  enroll: "恢复将完成先前确认的导入。",
  delete: "恢复将完成先前确认的删除。",
  "win-save": "恢复将完成先前确认的 Windows「合并并还原」，将系统盘更改保存到 V1。",
  "win-discard": "恢复将完成先前确认的 Windows「放弃并还原」，不还原期间的系统盘更改将丢失，无法撤销。"
};
const {
  props, addNotice, inspected, recovering, systemId, desktop, autoStartId, selectedValue, boot, bootLocked,
  pending, locked, importError, pendingOperation, confirmRecovery, recoverError, recoverNotice,
  recoverPending, systemCards, showGrid, addStep, addSource, canReceiveNew, sourceChoices, canContinueAdd,
  chooseAddSource, continueAdd, systemAdded, startReason, readMenuState, cardMenu, openPanel, cardCanStart,
  startCard, warmCard, recoverP3, supports, openDefaultBoot
} = view.model;
</script>

<template>
  <header class="desktop-header">
    <div class="desktop-header-actions">
      <a-button v-if="supports('default-boot-status')" data-action="open-settings" :disabled="locked" @click="openDefaultBoot">
        <template #icon><SettingOutlined /></template>设置
      </a-button>
      <a-button v-if="props.canAdd || canReceiveNew" class="add-system-fab" shape="circle" type="primary" size="large" data-action="add-system-home" aria-label="添加系统" title="添加系统" :disabled="locked" @click="chooseAddSource">
        <template #icon><PlusOutlined /></template>
      </a-button>
    </div>
    <p class="eyebrow"><AppstoreOutlined /> CloudOS</p>
    <h1 id="desktop-title">启动桌面</h1>
  </header>
  <DefaultBootSettings :model="model" />

  <template v-if="showGrid">
    <a-row :gutter="[20, 20]" class="system-grid" role="list" aria-label="系统选单">
      <a-col v-for="card in systemCards" :key="card.value" :xs="24" :sm="12" :lg="8" role="listitem">
        <SystemCardView :card="card" :items="cardMenu(card)" :locked="locked" :can-start="cardCanStart(card)" :start-reason="startReason(card)"
          :loading="(bootLocked && boot?.key === card.value && boot.phase !== 'uncertain') || autoStartId === card.value || (card.value === systemId && !inspected && (pending === 'start' || (pending === 'status' && !desktop)))"
          @start="startCard(card)" @warm="warmCard(card)" @menu-open="readMenuState(card)" @action="openPanel(card, $event)" />
      </a-col>
    </a-row>
    <InstanceStartPanel v-if="boot && inspected && boot.key === selectedValue" :name="inspected.name" :mode="boot.mode" :message="boot.message"
      :failed="boot.phase === 'failed' || boot.phase === 'uncertain'" :needs-recovery="boot.phase === 'recovery'" :locked="locked" @recover="recoverP3" />

  </template>

  <a-alert v-if="importError" type="error" show-icon :message="`无法读取已导入的系统：${importError}`" />
  <a-alert v-if="pendingOperation" type="warning" show-icon class="pending-recovery" message="未完成的映像事务">
    <template #description>
      <p>{{ recoveryHints[pendingOperation.kind] }}实例：<code>{{ pendingOperation.instanceId }}</code></p>
      <template v-if="props.canRecover">
        <a-checkbox v-model:checked="confirmRecovery" :disabled="recovering" data-action="confirm-pool-recover">确认继续这项事务</a-checkbox>
        <div><a-button type="primary" data-action="pool-recover" :loading="recovering" :disabled="recovering || !confirmRecovery" @click="recoverPending">恢复未决事务</a-button></div>
        <p v-if="recovering" class="hint" role="status">正在恢复，请勿关机或重复操作。</p>
        <a-alert v-if="recoverError" type="error" show-icon :message="recoverError" />
      </template>
    </template>
  </a-alert>
  <a-alert v-if="recoverNotice" type="success" show-icon closable :message="recoverNotice" @close="recoverNotice = ''" />
  <a-alert v-if="addNotice" :type="typeof addNotice === 'string' ? 'success' : 'warning'" show-icon closable
    :message="typeof addNotice === 'string' ? addNotice : addNotice.warning" @close="addNotice = ''" />
  <a-modal v-if="addStep" open centered :title="addStep === 'source' ? '添加系统' : '通过移动盘导入'" :footer="null" :width="680" :get-container="false"
    wrap-class-name="system-dialog add-system-dialog" @cancel="addStep = undefined">
    <div v-if="addStep === 'source'" class="add-source">
      <p>从哪里添加系统？</p>
      <IconChoices v-model="addSource" label="添加系统来源" :choices="sourceChoices" :disabled="locked" />
      <div class="add-source-actions">
        <a-button data-action="add-source-cancel" @click="addStep = undefined">取消</a-button>
        <a-button type="primary" data-action="add-source-next" :disabled="!canContinueAdd" @click="continueAdd">下一步</a-button>
      </div>
    </div>
    <AddSystemPanel v-else-if="props.canAdd" @added="systemAdded" @close="addStep = 'source'" />
  </a-modal>
</template>

<style scoped>
h1, h2, p { margin: 0; }
h1 { font-size: clamp(1.5rem, 3vw, 2.1rem); font-weight: 600; overflow-wrap: anywhere; }
.desktop-header { position: relative; display: grid; gap: 0.25rem; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.system-grid { margin: 0; }
.pending-recovery :deep(.ant-alert-description) { display: grid; gap: 8px; }
.pending-recovery p { margin: 0; }
.add-source { display: grid; gap: 16px; padding-top: 8px; }
.add-source-actions { display: flex; justify-content: flex-end; gap: 8px; padding-top: 14px; border-top: 1px solid #edf0f5; }
.desktop-header-actions { position: absolute; top: 0; right: 0; display: flex; align-items: center; gap: 10px; }
.add-system-fab { box-shadow: 0 4px 12px rgba(22, 119, 255, 0.3); }
.eyebrow { color: var(--accent); font-weight: 600; letter-spacing: 0.08em; }
</style>
