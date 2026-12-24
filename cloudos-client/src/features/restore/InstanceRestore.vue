<script setup lang="ts">
import { Alert as AAlert, Button as AButton, Space as ASpace } from "ant-design-vue";
import { canMergeWindows } from "../../contracts/windows-resolve";
import RestoreModePanel from "./RestoreModePanel.vue";
import RestorePointsPanel from "./RestorePointsPanel.vue";
import type { DesktopModel } from "../systems/useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  props, inspected, dialogSection, p3Layers, p3Resolving, winMode, instanceBusy, locked, p3ManageLocked,
  canSetWinMode, canResolveWindows, winPending, winTarget, winResolution, resolveWindows, switchWinMode, winHasV1,
  switchWinSlot, switchP3Slot, selectP3Mode, switchP3Mode, p3Slot, startInstance
} = view.model;
</script>

<template>
  <template v-if="inspected">
    <template v-if="!inspected.source && (props.winStart || canSetWinMode) && inspected.osType.toLowerCase() === 'windows'">
      <RestoreModePanel v-if="dialogSection === 'boot' && canSetWinMode" :mode="inspected.defaultMode ?? 'restore'" :disabled="locked || winPending || !!winResolution" @select="switchWinMode"
        :hint="canResolveWindows ? '不还原会保留系统盘更改。切回还原时需选择如何处理这些更改，不会自动启动。' : '选择后立即保存默认启动模式，不会自动启动。不还原会保留系统盘更改。有未合并的更改时，系统会拒绝切回还原，不会丢弃更改。'">
        <div v-if="winResolution && winTarget" class="instance-field">
          <p>当前还原点：{{ winTarget.slot === 'V1' ? `V1 r${winTarget.revision}` : 'V0' }}。放弃更改将回到此还原点。</p>
          <p v-if="canMergeWindows(winTarget)" class="hint">合并会将系统盘更改保存为 V1 r{{ winTarget.revision + 1 }}，并将其设为默认还原点。V0 保持不变。</p>
          <p v-else-if="winTarget.slot === 'V0'" class="hint">更改基于 V0，不能合并覆盖已有的 V1 r{{ winTarget.revision }}。放弃更改不会删除 V1。</p>
          <p v-else class="hint">无法确定下一修订号，不能合并。</p>
          <a-alert v-if="winResolution === 'confirm-discard'" type="warning" show-icon
            :message="`确认放弃「${inspected.name}」在不还原期间的全部系统盘更改？此操作无法撤销。`" />
          <a-space wrap>
            <a-button data-action="win-persist-cancel" :disabled="locked" @click="resolveWindows('cancel')">取消</a-button>
            <a-button v-if="winResolution === 'confirm-discard'" type="primary" danger data-action="win-persist-discard-confirm"
              :disabled="locked" @click="resolveWindows('discard')">确认放弃并还原</a-button>
            <template v-else>
              <a-button danger data-action="win-persist-discard" :disabled="locked" @click="resolveWindows('ask-discard')">放弃并还原</a-button>
              <a-button type="primary" data-action="win-persist-save" :disabled="locked || !canMergeWindows(winTarget)" @click="resolveWindows('save')">合并并还原</a-button>
            </template>
          </a-space>
          <p v-if="instanceBusy === 'win-resolve'" role="status">正在处理系统盘更改，请勿关机。</p>
        </div>
      </RestoreModePanel>
      <RestoreModePanel v-else-if="dialogSection === 'boot'" :mode="winMode" hint="仅本次启动生效，不修改默认模式。" :disabled="locked" @select="winMode = $event">
        <a-button type="primary" data-action="win-mode-continue" :disabled="locked" @click="startInstance(inspected, winMode)">启动系统</a-button>
      </RestoreModePanel>
      <RestorePointsPanel v-if="dialogSection === 'snapshots'" :current="inspected.defaultSlot ?? 'V0'" :has-v1="winHasV1"
        :revision="inspected.v1Revision" :disabled="locked" :busy="instanceBusy === 'win-slot'" @select="switchWinSlot" />
    </template>
    <template v-if="inspected.source === 'linux-p3' && p3Layers">
      <RestoreModePanel v-if="dialogSection === 'boot'" :mode="p3Layers.defaultMode" :disabled="p3ManageLocked" @select="selectP3Mode"
        hint="还原：启动时恢复系统盘。不还原：重启后继续保留系统盘更改。个人数据盘不受影响。">
        <div v-if="p3Resolving || (p3Layers.hasPersistentLayer && p3Layers.defaultMode === 'restore')" class="instance-field">
          <p class="hint">持久工作层来自 {{ p3Layers.persistentSlot?.toUpperCase() }}。保存将从 r{{ p3Layers.currentRevision }} 发布为 V1 r{{ p3Layers.nextRevision }}；放弃会删除此层更改。{{ p3Layers.conflictReason ?? '' }}</p>
          <a-space wrap>
            <a-button type="primary" data-action="p3-persist-save" :disabled="locked || p3Layers.conflictWithV1 || !!p3Layers.draft" @click="switchP3Mode('restore', 'save')">合并并还原</a-button>
            <a-button danger data-action="p3-persist-discard" :disabled="locked" @click="switchP3Mode('restore', 'discard')">放弃并还原</a-button>
            <a-button data-action="p3-persist-cancel" :disabled="locked" @click="switchP3Mode('restore', 'cancel')">取消</a-button>
          </a-space>
        </div>
      </RestoreModePanel>
      <RestorePointsPanel v-if="dialogSection === 'snapshots'" :current="p3Slot" :has-v1="p3Layers.hasV1" :revision="p3Layers.currentRevision"
        :disabled="p3ManageLocked || !!p3Layers.draft" :hint="p3Layers.draft ? '请先合并或放弃草稿。' : ''" @select="switchP3Slot($event === 'V1' ? 'v1' : 'v0')" />
    </template>
  </template>
</template>

<style scoped>
h1, h2, p { margin: 0; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.instance-field { display: grid; gap: 6px; }
</style>
