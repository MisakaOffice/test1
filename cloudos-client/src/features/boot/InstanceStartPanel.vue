<script setup lang="ts">
import { Alert as AAlert, Button as AButton } from "ant-design-vue";

defineProps<{
  name: string;
  mode?: "restore" | "persist" | "draft";
  locked: boolean;
  failed?: boolean;
  message: string;
  needsRecovery?: boolean;
}>();
const emit = defineEmits<{ recover: [] }>();
const modeLabels = { restore: "还原", persist: "不还原", draft: "映像更新草稿" };
</script>

<template>
  <a-alert show-icon :type="failed ? 'error' : needsRecovery ? 'warning' : 'info'">
    <template #message><span role="status">{{ name }}{{ mode ? ` · ${modeLabels[mode]}` : '' }}：{{ message }}</span></template>
    <template v-if="needsRecovery" #action>
      <a-button data-action="p3-recover" :disabled="locked" @click="emit('recover')">恢复此系统的未完成更新</a-button>
    </template>
  </a-alert>
</template>
