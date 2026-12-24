<script setup lang="ts">
import { ref, watch } from "vue";
import { PoweroffOutlined } from "@ant-design/icons-vue";
import { Alert as AAlert, Button as AButton, Descriptions as ADescriptions, DescriptionsItem as ADescriptionsItem, Space as ASpace } from "ant-design-vue";
import RestoreModePanel from "./RestoreModePanel.vue";
import type { DesktopModel } from "../systems/useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  inspected, desktop, startRequested, showImageSettings, showLan, showSnapshots, dialogSection, locked,
  imageUpdates, baseline, canStart, closePanel, showGrid, imageActions, canKeep, canSelectRestore,
  imageKeepMode, desktopModeHint, canImageKeep, canImageRestore, finishRestoreSwitch, selectDesktopMode,
  snapshotOnlyBlock, startDesktop, mergeVersions
} = view.model;
const confirmingDiscard = ref(false);
watch([dialogSection, desktop], () => { confirmingDiscard.value = false; });
</script>

<template>
    <template v-if="!showGrid || dialogSection === 'boot'">
      <a-button v-if="!showGrid" class="start" type="primary" size="large" block data-action="start" :disabled="!canStart" @click="startDesktop">
        <template #icon><PoweroffOutlined /></template>启动系统
      </a-button>
      <RestoreModePanel v-if="desktop && !startRequested && !showLan" :mode="desktop.mode === 'keep' ? 'persist' : 'restore'"
        :can-keep="imageUpdates ? imageKeepMode || canImageKeep : canKeep" :can-restore="imageUpdates ? !imageKeepMode || canImageRestore : canSelectRestore"
        :hint="desktopModeHint" :disabled="locked" @select="selectDesktopMode">
        <a-alert v-if="!imageUpdates && desktop.mode === 'restore' && !baseline" type="error" show-icon message="还原模式缺少可用基准，请在快照管理中选择快照。" />
        <p v-if="!showSnapshots && snapshotOnlyBlock" class="hint">快照操作暂不可用，不影响「不还原」启动。</p>
      </RestoreModePanel>
      <a-button v-if="!showGrid && !showLan" data-action="image-settings" :disabled="locked" @click="showImageSettings = !showImageSettings">网络同传</a-button>
    </template>
  <a-button v-if="!showGrid && showImageSettings && !showLan" data-action="image-lan" :disabled="locked" @click="showLan = true">局域网同传</a-button>
  <template v-if="dialogSection === 'restore-switch' && !inspected && imageUpdates?.persistent">
    <p>不还原期间对 C: 的更改如何处理？</p>
    <a-descriptions bordered size="small" :column="1" class="merge-versions">
      <a-descriptions-item label="保存更改">{{ imageActions.includes('persist-publish') ? mergeVersions.after : '更改基于 V0，不能覆盖已有的 V1。' }}</a-descriptions-item>
      <a-descriptions-item label="放弃更改">{{ mergeVersions.discard }}</a-descriptions-item>
    </a-descriptions>
    <a-alert v-if="confirmingDiscard" type="warning" show-icon message="确认放弃不还原期间的全部 C: 更改并切回还原模式？此操作无法撤销。" />
    <p v-else class="hint">放弃更改会丢弃工作层中的全部更改，保留已发布还原点。取消将继续使用不还原模式。</p>
    <a-space wrap>
      <a-button data-action="restore-switch-cancel" @click="closePanel">取消</a-button>
      <a-button v-if="confirmingDiscard" type="primary" danger data-action="restore-switch-discard-confirm" :disabled="!canImageRestore || !imageActions.includes('persist-discard')" @click="finishRestoreSwitch('persist-discard')">确认放弃并还原</a-button>
      <template v-else>
        <a-button danger data-action="restore-switch-discard" :disabled="!canImageRestore || !imageActions.includes('persist-discard')" @click="confirmingDiscard = true">放弃更改并还原</a-button>
        <a-button type="primary" data-action="restore-switch-publish" :disabled="!canImageRestore || !imageActions.includes('persist-publish')" @click="finishRestoreSwitch('persist-publish')">保存更改（合并映像）</a-button>
      </template>
    </a-space>
  </template>
</template>

<style scoped>
h1, h2, p { margin: 0; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.start { min-height: 3.25rem; font-size: 1.1rem; font-weight: 600; }
.merge-versions { margin: 0.5rem 0; }
</style>
