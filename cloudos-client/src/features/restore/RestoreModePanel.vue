<script setup lang="ts">
import { useId } from "vue";
import { Button as AButton, Space as ASpace } from "ant-design-vue";

type Mode = "restore" | "persist";
withDefaults(defineProps<{
  mode: Mode;
  hint: string;
  disabled?: boolean;
  canKeep?: boolean;
  canRestore?: boolean;
}>(), { canKeep: true, canRestore: true });
const emit = defineEmits<{ select: [mode: Mode] }>();
const hintId = useId();
</script>

<template>
  <div class="image-switch">
    <a-space wrap class="mode-buttons" role="group" aria-label="启动模式" :aria-describedby="hintId">
      <a-button
        data-action="mode-keep"
        :type="mode === 'persist' ? 'primary' : 'default'"
        :ghost="mode === 'persist'"
        :aria-pressed="mode === 'persist'"
        :disabled="disabled || !canKeep"
        @click="emit('select', 'persist')"
      >不还原</a-button>
      <a-button
        data-action="mode-restore"
        :type="mode === 'restore' ? 'primary' : 'default'"
        :ghost="mode === 'restore'"
        :aria-pressed="mode === 'restore'"
        :disabled="disabled || !canRestore"
        @click="emit('select', 'restore')"
      >还原</a-button>
    </a-space>
    <p :id="hintId" class="hint">{{ hint }}</p>
    <slot />
  </div>
</template>

<style scoped>
.image-switch { display: grid; gap: 0.75rem; }
.hint { margin: 0; color: var(--muted, rgba(0, 0, 0, 0.55)); overflow-wrap: anywhere; }
</style>
