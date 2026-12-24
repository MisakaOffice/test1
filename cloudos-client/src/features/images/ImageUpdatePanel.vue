<script setup lang="ts">
import { Button as AButton, Space as ASpace } from "ant-design-vue";

defineProps<{ description: string; disabled: boolean; resume: boolean; busy?: boolean }>();
const emit = defineEmits<{ confirm: []; cancel: [] }>();
</script>

<template>
  <div class="image-update">
    <p>{{ description }}</p>
    <a-space wrap class="actions">
      <a-button data-action="update-mode-cancel" :disabled="busy" @click="emit('cancel')">取消</a-button>
      <a-button
        type="primary" data-action="update-mode-confirm" :loading="busy"
        :disabled="disabled || busy" @click="emit('confirm')"
      >{{ resume ? "继续映像更新模式" : "进入映像更新模式" }}</a-button>
    </a-space>
  </div>
</template>

<style scoped>
.image-update { display: grid; gap: 0.75rem; }
p { margin: 0; overflow-wrap: anywhere; }
.actions { justify-content: flex-end; }
</style>
