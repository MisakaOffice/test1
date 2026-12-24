<script setup lang="ts">
import { computed, ref, useId, watch } from "vue";
import { Button as AButton, Radio as ARadio, RadioGroup as ARadioGroup, Tag as ATag } from "ant-design-vue";
import { formatLanRevision } from "../../adapters/confirmation-text";
import type { CloudOSImageSlot } from "../../contracts/simple-types";

const props = defineProps<{
  current: CloudOSImageSlot;
  hasV1: boolean;
  revision?: number;
  releaseId?: string;
  disabled?: boolean;
  hint?: string;
  busy?: boolean;
}>();
const emit = defineEmits<{ select: [slot: CloudOSImageSlot] }>();
const groupName = useId();
const selected = ref(props.current);
const locked = computed(() => props.disabled || props.busy || !props.hasV1);
const points = computed<CloudOSImageSlot[]>(() => props.hasV1 ? ["V0", "V1"] : ["V0"]);
const updateLabel = computed(() => props.revision && props.revision > 0
  ? `${formatLanRevision(props.revision)} · 最新已发布更新`
  : "V1 · 最新已发布更新（旧版／待比对）");

watch([() => props.current, () => props.hasV1, () => props.revision, () => props.releaseId], () => {
  selected.value = props.current;
});
</script>

<template>
  <div class="restore-points">
    <p class="hint">本系统采用两槽还原点：V0 为根还原点，保持不变；每次「合并映像」都会覆盖 V1 并递增修订号。</p>
    <a-radio-group v-model:value="selected" :name="groupName" aria-label="已发布还原点" :disabled="locked">
      <ul class="snapshot-items image-slots">
        <li v-for="point in points" :key="point" class="snapshot" :data-image-slot="point">
          <a-radio :value="point">
            {{ point === "V0" ? "V0 · 根还原点" : updateLabel }}
            <a-tag v-if="point === current" color="blue" :bordered="false">默认启动</a-tag>
            <a-tag v-if="point === 'V0'" :bordered="false">不可变</a-tag>
          </a-radio>
          <small v-if="point === 'V1' && releaseId" class="hint image-release-id">发布 ID：<code>{{ releaseId }}</code></small>
        </li>
      </ul>
    </a-radio-group>
    <p v-if="hint" class="hint">{{ hint }}</p>
    <p v-if="hasV1" class="hint">切换只改变默认启动项，不会修改任何映像内容。</p>
    <p v-else class="hint">目前只有 V0 根还原点；发布一次映像更新后，才可以在 V0 与 V1 之间切换。</p>
    <a-button
      type="primary" data-action="image-switch-slot" :loading="busy"
      :disabled="locked || selected === current" @click="emit('select', selected)"
    >{{ selected !== current ? `切换默认启动到 ${selected}` : "切换默认启动还原点" }}</a-button>
  </div>
</template>

<style scoped>
.restore-points { display: grid; grid-template-columns: minmax(0, 1fr); gap: 0.75rem; }
.restore-points > button { justify-self: start; }
.snapshot-items { display: grid; gap: 0.375rem; margin: 0; padding: 0; list-style: none; }
.snapshot { display: grid; gap: 0.125rem; padding: 0.5rem; border-radius: 8px; background: #fafafa; }
.hint { margin: 0; color: var(--muted, rgba(0, 0, 0, 0.55)); overflow-wrap: anywhere; }
</style>
