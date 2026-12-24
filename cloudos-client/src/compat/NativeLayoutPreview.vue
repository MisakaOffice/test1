<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from "vue";
import { Alert, Button, Space } from "ant-design-vue";
import type { CloudOSNativeDiskGb, CloudOSNativeLayout, CloudOSNativeRuntimeApi } from "../contracts/native-types";

const props = defineProps<{
  capacities: readonly CloudOSNativeDiskGb[];
  loadLayout: CloudOSNativeRuntimeApi["nativeLayout"];
}>();

const layoutTimeoutMs = 20_000;
const capacity = ref<CloudOSNativeDiskGb>(128);
const layout = ref<CloudOSNativeLayout>();
const busy = ref(false);
const error = ref("");
let cancelWait: (() => void) | undefined;

async function refresh(): Promise<void> {
  if (busy.value) return;
  layout.value = undefined;
  error.value = "";
  busy.value = true;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    const endOfWait = new Promise<"timeout" | "closed">((resolve) => {
      timer = setTimeout(() => resolve("timeout"), layoutTimeoutMs);
      cancelWait = () => {
        clearTimeout(timer);
        resolve("closed");
      };
    });
    const result = await Promise.race([
      Promise.resolve().then(() => props.loadLayout(capacity.value)),
      endOfWait
    ]);
    if (result === "closed") return;
    if (result === "timeout") error.value = "读取布局预览超时。";
    else if (result.ok) layout.value = result;
    else error.value = result.message || "无法读取布局预览。";
  } catch (failure) {
    error.value = (failure instanceof Error ? failure.message : String(failure)) || "无法读取布局预览。";
  } finally {
    clearTimeout(timer);
    cancelWait = undefined;
    busy.value = false;
  }
}

function formatCapacity(bytes: number): string {
  const mib = bytes / 1024 ** 2;
  return mib < 1024 ? `${Math.round(mib)} MiB` : `${(mib / 1024).toFixed(2)} GiB`;
}

onMounted(refresh);
onBeforeUnmount(() => cancelWait?.());
</script>

<template>
  <section class="layout-preview" aria-label="单盘布局预览">
    <h3>单盘布局预览（只读）</h3>
    <Space wrap>
      <label>
        <span>参考容量</span>
        <select v-model="capacity" aria-label="布局参考容量" :disabled="busy" @change="refresh">
          <option v-for="diskGb in capacities" :key="diskGb" :value="diskGb">{{ diskGb }} GB</option>
        </select>
      </label>
      <Button data-action="native-layout" :disabled="busy" @click="refresh">刷新预览</Button>
    </Space>
    <div class="layout-muted">仅为容量规划，不代表检测到的设备或可用的个人盘配额，不会分区或格式化。</div>
    <div v-if="busy" role="status">正在读取布局预览…</div>
    <Alert v-if="error" type="warning" :message="error" description="请刷新预览重试，或联系终端运维检查本机 CloudOS 运行时。" />
    <table v-if="layout">
      <caption>{{ layout.capacity_bytes / 1_000_000_000 }} GB SSD · {{ formatCapacity(layout.capacity_bytes) }}</caption>
      <thead><tr><th scope="col">分区</th><th scope="col">用途</th><th scope="col">文件系统</th><th scope="col">预览容量</th></tr></thead>
      <tbody>
        <tr v-for="partition in layout.partitions" :key="partition.number">
          <th scope="row">P{{ partition.number }}</th><td>{{ partition.role }}</td><td>{{ partition.filesystem || "—" }}</td><td>{{ formatCapacity(partition.size_bytes) }}</td>
        </tr>
      </tbody>
    </table>
  </section>
</template>

<style scoped>
.layout-preview {
  display: grid;
  gap: 8px;
  border-top: 1px solid #e5e7eb;
  padding-top: 10px;
}

h3 {
  margin: 0;
  font-size: 1rem;
}

label {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

select {
  min-width: 0;
  padding: 6px 10px;
  border: 1px solid #d9d9d9;
  border-radius: 6px;
  background: #fff;
}

.layout-muted, caption {
  color: #595959;
}

caption, th, td {
  padding: 3px 8px;
  text-align: left;
}
</style>
