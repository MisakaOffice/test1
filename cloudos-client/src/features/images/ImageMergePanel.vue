<script setup lang="ts">
import { ref, watch } from "vue";
import {
  Alert as AAlert, Button as AButton, Descriptions as ADescriptions,
  DescriptionsItem as ADescriptionsItem, Space as ASpace
} from "ant-design-vue";

const props = defineProps<{
  versions?: { before: string; after: string; discard: string };
  canMerge: boolean;
  canDiscard: boolean;
  hint: string;
  busy?: boolean;
}>();
const emit = defineEmits<{ confirm: []; discard: []; cancel: [] }>();
const confirmingDiscard = ref(false);

watch([() => props.versions, () => props.canDiscard, () => props.busy], () => {
  confirmingDiscard.value = false;
}, { deep: true });

function cancel(): void {
  confirmingDiscard.value = false;
  emit("cancel");
}

function discard(): void {
  if (!confirmingDiscard.value || !props.canDiscard || props.busy) return;
  confirmingDiscard.value = false;
  emit("discard");
}
</script>

<template>
  <div class="image-merge">
    <a-descriptions v-if="versions" bordered size="small" :column="1" class="merge-versions">
      <a-descriptions-item label="合并前">{{ versions.before }}</a-descriptions-item>
      <a-descriptions-item label="合并后">{{ versions.after }}</a-descriptions-item>
      <a-descriptions-item label="放弃合并">{{ versions.discard }}</a-descriptions-item>
    </a-descriptions>
    <p v-if="hint" class="hint">{{ hint }}</p>
    <a-alert
      v-if="confirmingDiscard" type="warning" show-icon message="确认放弃合并？本次未保存的更改将丢失。"
      :description="versions?.discard"
    />
    <a-space wrap class="actions">
      <a-button data-action="merge-cancel" :disabled="busy" @click="cancel">取消</a-button>
      <a-button
        v-if="confirmingDiscard" type="primary" danger data-action="merge-discard-confirm"
        :disabled="busy || !canDiscard" @click="discard"
      >确认放弃合并</a-button>
      <template v-else>
        <a-button
          v-if="versions || canDiscard" danger data-action="merge-discard"
          :disabled="busy || !canDiscard" @click="confirmingDiscard = true"
        >放弃合并</a-button>
        <a-button type="primary" data-action="merge-confirm" :disabled="busy || !canMerge" @click="emit('confirm')">合并映像</a-button>
      </template>
    </a-space>
  </div>
</template>

<style scoped>
.image-merge { display: grid; grid-template-columns: minmax(0, 1fr); gap: 0.75rem; overflow-wrap: anywhere; }
.hint { margin: 0; color: var(--muted, rgba(0, 0, 0, 0.55)); }
.actions { justify-content: flex-end; }
</style>
