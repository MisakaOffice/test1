<script setup lang="ts">
import { Modal as AModal, Button as AButton } from "ant-design-vue";
import { onBeforeUnmount, onMounted, nextTick } from "vue";

const props = defineProps<{ title: string; inline?: boolean; locked?: boolean; ownFooter?: boolean; trigger?: HTMLElement }>();
const emit = defineEmits<{ close: [] }>();
let trigger: HTMLElement | undefined;
onMounted(() => { trigger = props.trigger; });
onBeforeUnmount(() => {
  if (trigger) void nextTick(() => trigger?.focus({ preventScroll: true }));
});
</script>

<template>
  <div v-if="inline" class="desktop-settings"><slot /></div>
  <a-modal v-else open centered :title="title" :width="680" :footer="null" :get-container="false" wrap-class-name="system-dialog"
    :mask-closable="!locked" :keyboard="!locked" :closable="!locked" :focus-trigger-after-close="false" @cancel="!locked && emit('close')">
    <slot />
    <div v-if="!ownFooter" class="dialog-close">
      <a-button data-action="close-system-dialog" :disabled="locked" @click="emit('close')">关闭</a-button>
    </div>
  </a-modal>
</template>

<style scoped>
.dialog-close { text-align: right; }
</style>
