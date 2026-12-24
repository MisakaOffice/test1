<script setup lang="ts">
import ImageUpdatePanel from "./ImageUpdatePanel.vue";
import ImageMergePanel from "./ImageMergePanel.vue";
import type { DesktopModel } from "../systems/useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  inspected, instanceNotice, desktop, dialogSection, p3Layers, instanceBusy, p3ManageLocked, closePanel,
  manageP3Draft, draftDescription, p3Versions, mergeKind, canMerge, canDiscardMerge, mergeVersions,
  confirmMerge, discardMerge, updateModeOperation, canEnterUpdateMode, updateDescription, confirmUpdateMode
} = view.model;
</script>

<template>
  <template v-if="inspected?.source === 'linux-p3' && p3Layers">
      <ImageUpdatePanel v-if="dialogSection === 'update-mode'" :resume="!!p3Layers.draft" :disabled="p3ManageLocked" :busy="!!instanceBusy"
        :description="draftDescription"
        @confirm="manageP3Draft('begin')" @cancel="closePanel" />
      <ImageMergePanel v-if="dialogSection === 'merge' && p3Layers.draft" :versions="p3Versions" :can-merge="!p3ManageLocked" :can-discard="!p3ManageLocked"
        hint="合并会发布新的 V1，V0 保持不变。放弃将丢弃草稿中的所有更改。" :busy="!!instanceBusy" @confirm="manageP3Draft('publish')" @discard="manageP3Draft('discard')" @cancel="closePanel" />
      <p v-if="dialogSection === 'merge' && !p3Layers.draft && !instanceNotice">没有待合并的更新草稿。</p>
    </template>
  <template v-else-if="!inspected">
    <ImageUpdatePanel v-if="dialogSection === 'update-mode' && desktop" :description="updateDescription" :disabled="!canEnterUpdateMode"
      :resume="updateModeOperation === 'resume'" @confirm="confirmUpdateMode" @cancel="closePanel" />
    <ImageMergePanel v-if="dialogSection === 'merge' && desktop" :versions="mergeKind ? mergeVersions : undefined" :can-merge="canMerge" :can-discard="canDiscardMerge"
      :hint="mergeKind === 'publish' ? '合并将发布新的 V1，还原点 V0 保持不变。放弃将丢弃草稿中的所有更改。' : mergeKind === 'snapshot' ? '合并将当前系统盘内容保存为新快照并切回还原模式。' : '没有待合并的更改。'"
      @confirm="confirmMerge" @discard="discardMerge" @cancel="closePanel" />
  </template>
</template>

<style scoped>
h1, h2, p { margin: 0; }
</style>
