<script setup lang="ts">
import { computed } from "vue";
import { LoadingOutlined } from "@ant-design/icons-vue";
import type { CloudOSDesktopProgress } from "../contracts/simple-types";

const props = defineProps<{ statusId: string; progress?: CloudOSDesktopProgress }>();
const byteCount = new Intl.NumberFormat("zh-CN");
const bytes = computed(() => {
  const progress = props.progress;
  if (!progress || progress.phase === "flush" || progress.phase === "boot") return "";
  const { done, total, phase } = progress;
  const tenths = BigInt(done) * 1000n / BigInt(total);
  const percent = done > 0 && tenths === 0n ? "<0.1%" : `${Number(tenths) / 10}%`;
  const unit = phase === "apply" ? "逻辑字节" : "字节";
  return `${byteCount.format(done)} / ${byteCount.format(total)} ${unit}（${percent}）`;
});
</script>

<template>
  <div class="operation-progress">
    <p :id="statusId" role="status"><LoadingOutlined spin /> <slot /></p>
    <progress :aria-labelledby="statusId" :value.attr="progress?.done" :max="progress?.total ?? 1" />
    <p v-if="bytes" class="hint">{{ bytes }}</p>
  </div>
</template>

<style scoped>
.operation-progress { display: grid; gap: 0.25rem; }
p { margin: 0; }
progress { width: 100%; height: 8px; accent-color: #1677ff; }
progress::-webkit-progress-bar { border-radius: 100px; background: rgba(0, 0, 0, 0.06); }
progress::-webkit-progress-value { border-radius: 100px; background: #1677ff; }
.hint { color: rgba(0, 0, 0, 0.55); }
</style>
