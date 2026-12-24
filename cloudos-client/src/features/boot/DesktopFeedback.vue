<script setup lang="ts">
import { Alert as AAlert, Button as AButton, Empty as AEmpty, Spin as ASpin } from "ant-design-vue";
import DesktopOperationProgress from "../../shared/DesktopOperationProgress.vue";
import type { DesktopModel } from "../systems/useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  inspected, startRequested, repairState, imageNotice, restoring, panelOpen, pending, slowOperation, error,
  canRecheck, showGrid, recheck, statusHint, restoreStatusText, repairMessage, pendingText,
  importError, loadingImports, loadImports, locked
} = view.model;

function retryChecks(): void {
  if (locked.value || pending.value || loadingImports.value) return;
  if (importError.value) void loadImports();
  if (canRecheck.value) recheck();
}
</script>

<template>
  <template v-if="!inspected">
    <DesktopOperationProgress v-if="restoring?.operation === 'start'" status-id="desktop-restore-status" :progress="restoring.progress" class="progress-feedback">
      {{ restoreStatusText }}
    </DesktopOperationProgress>
    <p v-else-if="pending && pending !== 'create' && pending !== 'rollback'" class="hint" role="status">
      <a-spin size="small" /> {{ pendingText[pending] }}{{ slowOperation ? "本机尚未返回结果，请勿重复操作。" : "" }}
    </p>
    <a-alert v-else-if="startRequested && repairState?.phase === 'scheduled'" type="info" show-icon data-repair="scheduled" :message="repairMessage" />
    <p v-else-if="startRequested" class="hint" role="status">已提交启动请求，请等待系统切换。</p>
    <p v-else-if="imageNotice" class="hint" role="status">{{ imageNotice }}</p>
    <a-alert v-if="repairState && repairState.phase !== 'scheduled' && !startRequested" :type="repairState.phase === 'failed' ? 'error' : 'info'" show-icon :data-repair="repairState.phase" :message="repairMessage" />
    <a-alert v-if="error && !panelOpen" type="error" show-icon :message="error.message" />
    <p v-if="statusHint" class="hint">{{ statusHint }}</p>
    <a-empty v-else-if="!showGrid && !pending && !error && !loadingImports && !importError" description="未找到本地系统。" />
    <a-button v-if="!panelOpen && (canRecheck || (importError && !locked && !pending))" data-action="retry" :loading="loadingImports" @click="retryChecks">重新检查</a-button>
  </template>
</template>

<style scoped>
h1, h2, p { margin: 0; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.progress-feedback { padding: 0.75rem; border-radius: 8px; background: #e6f4ff; overflow-wrap: anywhere; }
</style>
