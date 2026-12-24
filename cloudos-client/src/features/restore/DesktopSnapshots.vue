<script setup lang="ts">
import { Alert as AAlert, Button as AButton, Card as ACard, Empty as AEmpty, Input as AInput, Radio as ARadio, RadioGroup as ARadioGroup, Space as ASpace, Tag as ATag } from "ant-design-vue";
import RestorePointsPanel from "./RestorePointsPanel.vue";
import DesktopOperationProgress from "../../shared/DesktopOperationProgress.vue";
import type { DesktopModel } from "../systems/useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  inspected, desktop, startRequested, showLan, showSnapshots, snapshotId, snapshotName, composingName,
  snapshotCreation, createdSnapshot, restoring, rolledBackSnapshot, dialogSection, pending, slowOperation,
  error, factoryBaseline, imageUpdates, baseline, canEdit, pendingRollbackId, imageActions, switchImageSlot,
  canUseSnapshots, invalidSnapshotName, canSubmitSnapshot, canSetBaseline, canRollback, snapshotRefusal,
  snapshotOnlyBlock, snapshotStages, restoreStatusText, formatDate, setBaseline, createSnapshot,
  rollbackSnapshot
} = view.model;
</script>

<template>
  <RestorePointsPanel v-if="showSnapshots && imageUpdates && dialogSection === 'snapshots'" :current="imageUpdates.version" :has-v1="!!imageUpdates.previous"
    :revision="imageUpdates.publishedRevision" :release-id="imageUpdates.publishedReleaseId" :disabled="!canEdit || !imageActions.includes('rollback')"
    :busy="pending === 'image'" :hint="desktop?.mode === 'keep' ? '请先切回还原模式，再切换默认还原点。' : imageUpdates.draft ? '有未发布的更新草稿。正常启动仍使用已发布还原点。' : ''" @select="switchImageSlot" />
  <template v-if="showSnapshots && !inspected && desktop && !imageUpdates && !startRequested && !showLan">
  <a-card v-if="factoryBaseline" id="desktop-snapshots" class="snapshots" size="small" aria-labelledby="snapshots-title" :bordered="false">
    <h2 id="snapshots-title" class="visually-hidden">还原点</h2>
    <a-space direction="vertical" :size="12" style="width: 100%">
    <a-radio-group v-model:value="snapshotId" name="desktop-snapshot" :disabled="!!pending" class="snapshot-list">
      <a-radio class="snapshot" :value="factoryBaseline.id">
        <span class="snapshot-title">{{ factoryBaseline.name }} <a-tag :bordered="false">不可变</a-tag></span>
      </a-radio>
    </a-radio-group>
    <p class="hint">此桌面不支持创建快照。保存还原设置不会立即改动 C:，仅在启动时生效。</p>
    <a-button type="primary" data-action="set-baseline" :disabled="!canSetBaseline" @click="setBaseline">设为基准并启用还原</a-button>
    </a-space>
  </a-card>
  <a-card v-else id="desktop-snapshots" class="snapshots" size="small" aria-labelledby="snapshots-title" :bordered="false">
    <h2 id="snapshots-title" class="visually-hidden">快照管理</h2>
    <a-space direction="vertical" :size="12" style="width: 100%">
    <p class="hint">快照只记录 C:。设置还原基准不会立即回滚系统。</p>
    <div v-if="snapshotRefusal" id="snapshot-availability" class="snapshot-refusal hint">
      <p v-if="pendingRollbackId">暂不能创建快照或设置还原基准。</p>
      <p v-else>暂不能创建快照、设置还原基准或回滚。{{ snapshotOnlyBlock ? "不影响「不还原」启动。" : "" }}</p>
      <p>{{ snapshotRefusal.reason }}</p>
      <p v-if="!pendingRollbackId">{{ snapshotRefusal.nextStep }}</p>
      <details v-if="snapshotRefusal.detail">
        <summary>查看技术详情</summary>
        <p class="diagnostic">{{ snapshotRefusal.detail }}</p>
      </details>
    </div>
    <form class="settings-row" @submit.prevent="createSnapshot">
      <a-input
        v-model:value="snapshotName"
        aria-label="快照名称"
        placeholder="快照名称"
        :status="invalidSnapshotName ? 'error' : undefined"
        :aria-invalid="invalidSnapshotName || undefined"
        :aria-describedby="invalidSnapshotName ? 'snapshot-name-help' : undefined"
        :disabled="!canUseSnapshots"
        @compositionstart="composingName = true"
        @compositionend="composingName = false"
        @change="(event: Event) => { if (event.type === 'change') composingName = false; }"
      />
      <a-button type="primary" html-type="submit" data-action="create-snapshot" :aria-describedby="snapshotRefusal ? 'snapshot-availability' : undefined" :disabled="!canSubmitSnapshot">
        创建快照
      </a-button>
    </form>
    <p v-if="invalidSnapshotName" id="snapshot-name-help" class="hint">请输入 1–64 个字符，名称不能包含控制字符。</p>
    <DesktopOperationProgress v-if="snapshotCreation" status-id="snapshot-create-status" :progress="snapshotCreation.progress" class="progress-feedback">
      正在创建 C: 快照「{{ snapshotCreation.name }}」 ·
      {{ snapshotCreation.progress ? snapshotStages[snapshotCreation.progress.phase] : "正在等待本机报告进度" }}。
      {{ slowOperation ? "尚未收到最终结果，请勿关机或重复操作。" : "" }}
    </DesktopOperationProgress>
    <a-alert v-else-if="error?.operation === 'create'" type="error" show-icon :message="error.message" />
    <p v-else-if="createdSnapshot && !pending && !rolledBackSnapshot" id="snapshot-create-status" class="progress-feedback" role="status">
      已创建快照「{{ createdSnapshot.name }}」 · <time :datetime="createdSnapshot.createdAt">{{ formatDate(createdSnapshot.createdAt) }}</time>
    </p>
    <a-empty v-if="!desktop.snapshots.length" description="暂无快照" :image-style="{ height: '48px' }" />
    <a-radio-group v-else v-model:value="snapshotId" name="desktop-snapshot" :disabled="!!pending" class="snapshot-list" aria-label="C: 快照">
      <ul class="snapshot-items">
        <li v-for="snapshot in desktop.snapshots" :key="snapshot.id" :data-baseline="snapshot.id === baseline?.id">
          <a-radio class="snapshot" :value="snapshot.id">
            <span class="snapshot-title">{{ snapshot.name }} <a-tag v-if="snapshot.id === baseline?.id" color="blue" :bordered="false">基准</a-tag></span>
            <time class="hint" :datetime="snapshot.createdAt">{{ formatDate(snapshot.createdAt) }}</time>
          </a-radio>
        </li>
      </ul>
    </a-radio-group>
    <p v-if="canUseSnapshots" class="hint">选择快照后，可将它设为每次启动前使用的还原基准。</p>
    <a-button type="primary" data-action="set-baseline" :disabled="!canSetBaseline" @click="setBaseline">
      {{ desktop.mode === "restore" ? "设为还原基准" : "设为基准并启用还原" }}
    </a-button>
    <div class="rollback">
      <p id="rollback-hint" class="hint">手动回滚只恢复 C:，所选快照之后的 C: 更改将丢失。个人数据盘不受影响。系统会另行确认。</p>
      <a-button danger data-action="rollback" aria-describedby="rollback-hint" :disabled="!canRollback" @click="rollbackSnapshot">
        回滚到所选快照
      </a-button>
      <DesktopOperationProgress v-if="restoring?.operation === 'rollback'" status-id="desktop-restore-status" :progress="restoring.progress" class="progress-feedback">
        {{ restoreStatusText }}
      </DesktopOperationProgress>
      <p v-else-if="rolledBackSnapshot" class="progress-feedback" role="status">已回滚 C: 到「{{ rolledBackSnapshot.name }}」。</p>
    </div>
    </a-space>
  </a-card>
  </template>
</template>

<style scoped>
h1, h2, p { margin: 0; }
h2 { font-size: 1rem; font-weight: 600; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.visually-hidden { position: absolute; width: 1px; height: 1px; margin: -1px; overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; }
.snapshots :deep(.ant-card-body) { padding: 0; }
.snapshots :deep(.ant-card-head) { min-height: auto; padding: 0.5rem 1rem; }
.snapshot-refusal { display: grid; gap: 0.375rem; }
.diagnostic { white-space: pre-wrap; }
.settings-row { display: flex; flex-wrap: wrap; gap: 0.5rem; }
.settings-row { justify-content: space-between; align-items: center; }
.settings-row :deep(.ant-input) { flex: 1 1 10rem; min-width: 0; }
.rollback { display: grid; gap: 0.75rem; padding-top: 0.75rem; border-top: 1px solid var(--line); }
.progress-feedback { padding: 0.75rem; border-radius: 8px; background: #e6f4ff; overflow-wrap: anywhere; }
.snapshot-list { display: block; width: 100%; }
.snapshot-items { display: grid; gap: 0.375rem; max-height: 13rem; overflow: auto; margin: 0; padding: 0; list-style: none; }
.snapshot { display: flex; width: 100%; padding: 0.5rem; border-radius: 8px; background: #fafafa; }
.snapshot :deep(span.ant-radio + span) { display: grid; gap: 0.125rem; }
.snapshot-title { overflow-wrap: anywhere; }
.snapshot time { font-size: 0.85rem; }
</style>
