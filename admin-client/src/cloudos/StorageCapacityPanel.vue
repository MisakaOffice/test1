<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { hasText, isRecord, isByteCount, requestMaintenance, maintenanceError, GIB } from "./maintenance";

interface Capacity {
  targetDisk: string;
  currentPartitionBytes: number;
  currentVolumeBytes: number | null;
  volumeFreeBytes: number | null;
  layoutSystemReserveBytes: number | null;
  expandableBytes: number;
  applyBlockedReason: string;
}

const busy = ref(false);
const capacity = ref<Capacity | null>(null);
const errorMessage = ref("");
const previewMode = ref<"all" | "gib">("all");
const amount = ref("");
const emit = defineEmits<{ close: [] }>();

const maxGiB = computed(() => Math.floor((capacity.value?.expandableBytes ?? 0) / GIB));
const requestedGiB = computed(() => /^[1-9][0-9]*$/.test(amount.value) ? Number(amount.value) : 0);
const addedBytes = computed(() => {
  if (!capacity.value) return 0;
  if (previewMode.value === "all") return capacity.value.expandableBytes;
  return requestedGiB.value >= 1 && requestedGiB.value <= maxGiB.value ? requestedGiB.value * GIB : 0;
});

function format(value: number): string {
  if (value >= GIB) return `${(value / GIB).toFixed(2)} GiB`;
  if (value >= 1024 ** 2) return `${(value / 1024 ** 2).toFixed(2)} MiB`;
  return value >= 1024 ? `${(value / 1024).toFixed(2)} KiB` : `${value} B`;
}

function readCapacity(result: unknown): Capacity {
  if (!isRecord(result) || !hasText(result.targetDisk) || !isByteCount(result.currentPartitionBytes) ||
      result.currentPartitionBytes === 0 || !isByteCount(result.expandableBytes) ||
      !Number.isSafeInteger(result.currentPartitionBytes + result.expandableBytes) ||
      (result.volumeFreeBytes !== null && !isByteCount(result.volumeFreeBytes))) {
    throw new Error("无法核对系统盘容量。");
  }
  const volumeBytes = result.currentVolumeBytes === undefined ? null : result.currentVolumeBytes;
  const layoutReserve = result.layoutSystemReserveBytes === undefined ? null : result.layoutSystemReserveBytes;
  if ((volumeBytes !== null && (!isByteCount(volumeBytes) || volumeBytes === 0 || volumeBytes > result.currentPartitionBytes)) ||
      (layoutReserve !== null && (!isByteCount(layoutReserve) || layoutReserve > result.currentPartitionBytes)) ||
      (result.volumeFreeBytes !== null && result.volumeFreeBytes > (volumeBytes ?? result.currentPartitionBytes))) {
    throw new Error("无法核对系统盘容量。");
  }
  return {
    targetDisk: result.targetDisk,
    currentPartitionBytes: result.currentPartitionBytes,
    currentVolumeBytes: volumeBytes,
    volumeFreeBytes: result.volumeFreeBytes,
    expandableBytes: result.expandableBytes,
    layoutSystemReserveBytes: layoutReserve,
    applyBlockedReason: hasText(result.applyBlockedReason) ? result.applyBlockedReason : "",
  };
}

async function refresh() {
  if (busy.value) return;
  busy.value = true;
  capacity.value = null;
  errorMessage.value = "";
  previewMode.value = "all";
  amount.value = "";
  try {
    capacity.value = readCapacity(await requestMaintenance("storage-preview"));
  } catch (error) {
    errorMessage.value = maintenanceError(error);
  } finally {
    busy.value = false;
  }
}
onMounted(refresh);
</script>

<template>
  <main class="maintenance-screen"><section class="maintenance-card">
    <h1>系统映像存储</h1>
    <p>只读检查 WINCACHE（P4）。只计算紧接 P4 的同盘未分配空间，不会调整 CloudOS 根分区、Windows C 盘或个人盘。</p>
    <p v-if="busy" role="status">正在核对 GPT 分区和存储卷…</p>
    <p v-if="errorMessage" role="alert">{{ errorMessage }}</p>
    <template v-if="capacity">
      <p>{{ capacity.targetDisk }} · P4 分区容量 {{ format(capacity.currentPartitionBytes) }}</p>
      <p>NTFS 卷总容量 {{ capacity.currentVolumeBytes === null ? "未测量" : format(capacity.currentVolumeBytes) }} · 卷内可用 {{ capacity.volumeFreeBytes === null ? "未测量" : format(capacity.volumeFreeBytes) }}</p>
      <p v-if="capacity.layoutSystemReserveBytes !== null">布局最低容量 {{ format(capacity.layoutSystemReserveBytes) }}（不代表当前预留）</p>
      <p>盘尾可扩 {{ format(capacity.expandableBytes) }}</p>
      <p v-if="capacity.expandableBytes === 0">没有紧接 P4 的可扩空间。</p>
      <p v-else-if="maxGiB === 0">可扩空间不足 1 GiB，仅可预览用尽盘尾。</p>
      <div v-if="maxGiB > 0" class="maintenance-form">
        <label>预览方式
          <select v-model="previewMode" aria-label="预览方式">
            <option value="all">用尽可扩空间</option>
            <option value="gib">指定增加 GiB</option>
          </select>
        </label>
        <label v-if="previewMode === 'gib'">增加 GiB
          <input v-model="amount" type="text" inputmode="numeric" aria-label="增加 GiB" :placeholder="`1 至 ${maxGiB}`" />
        </label>
      </div>
      <p v-if="previewMode === 'gib' && addedBytes === 0 && amount !== ''" role="alert">请输入 1 至 {{ maxGiB }} GiB 的整数。</p>
      <p v-if="addedBytes > 0" role="status" data-storage-preview>
        P4 分区预览：{{ format(capacity.currentPartitionBytes) }} → {{ format(capacity.currentPartitionBytes + addedBytes) }}（增加 {{ format(addedBytes) }}）。这不代表扩容后的 NTFS 可用空间。
      </p>
      <p v-if="capacity.applyBlockedReason">{{ capacity.applyBlockedReason }}</p>
    </template>
    <p>尚未开放实盘写入：现有验证仅覆盖一次性镜像，未验证受控离线真盘中断恢复。预览无需重启，也不会修改磁盘。</p>
    <p>如果卷内空间已满足导入要求，可直接添加系统。空间不足时，可先备份，再规划扩大虚拟硬盘或迁移至更大的磁盘；增加盘尾空间不会自动扩大 P4。</p>
    <button type="button" data-action="storage-refresh" :disabled="busy" @click="refresh">检查容量</button>
    <button type="button" @click="emit('close')">返回系统选单</button>
  </section></main>
</template>
