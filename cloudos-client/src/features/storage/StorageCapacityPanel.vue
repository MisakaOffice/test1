<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Alert, Button, Card, ConfigProvider, Input, Space, Tag, Typography } from "ant-design-vue";
import { HddOutlined, LoadingOutlined, ReloadOutlined, RollbackOutlined } from "@ant-design/icons-vue";
import { hasText, isRecord, isByteCount, GIB } from "../../contracts/maintenance";
import { requestMaintenance, maintenanceError } from "../../adapters/maintenance";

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
  <ConfigProvider :auto-insert-space-in-button="false">
    <main class="storage-page">
      <Card class="storage-card" :bordered="false">
        <template #title>
          <Space :size="8" align="center"><HddOutlined class="storage-title-icon" /><span>系统映像存储</span></Space>
        </template>
        <template #extra>
          <Space :size="8">
            <Button type="primary" html-type="button" data-action="storage-refresh" :disabled="busy" @click="refresh"><template #icon><ReloadOutlined /></template>检查容量</Button>
            <Button html-type="button" @click="emit('close')"><template #icon><RollbackOutlined /></template>返回系统选单</Button>
          </Space>
        </template>

        <div class="storage-stack">
          <Typography.Text type="secondary">只读检查 WINCACHE（P4）。只计算紧接 P4 的同盘未分配空间，不会调整 CloudOS 根分区、Windows C 盘或个人盘。</Typography.Text>
          <p v-if="busy" role="status" class="storage-muted"><LoadingOutlined /> 正在核对 GPT 分区和存储卷…</p>
          <Alert v-if="errorMessage" type="error" show-icon :message="errorMessage" />

          <template v-if="capacity">
            <div class="storage-facts">
              <div class="storage-fact"><Tag color="blue">{{ capacity.targetDisk }}</Tag><span>P4 分区容量 {{ format(capacity.currentPartitionBytes) }}</span></div>
              <div class="storage-fact"><span>NTFS 卷总容量 {{ capacity.currentVolumeBytes === null ? "未测量" : format(capacity.currentVolumeBytes) }}</span><span class="storage-dot">·</span><span>卷内可用 {{ capacity.volumeFreeBytes === null ? "未测量" : format(capacity.volumeFreeBytes) }}</span></div>
              <div v-if="capacity.layoutSystemReserveBytes !== null" class="storage-fact storage-muted"><span>布局最低容量 {{ format(capacity.layoutSystemReserveBytes) }}（不代表当前预留）</span></div>
              <div class="storage-fact storage-fact-strong"><span>盘尾可扩 {{ format(capacity.expandableBytes) }}</span></div>
            </div>

            <Alert v-if="capacity.expandableBytes === 0" type="info" show-icon message="没有紧接 P4 的可扩空间。" />
            <Alert v-else-if="maxGiB === 0" type="warning" show-icon message="可扩空间不足 1 GiB，仅可预览用尽盘尾。" />

            <section v-if="maxGiB > 0" class="storage-form">
              <Typography.Title :level="5" class="storage-section-title">扩容预览</Typography.Title>
              <label class="storage-field">
                <span class="storage-label">预览方式</span>
                <select class="storage-select" v-model="previewMode" aria-label="预览方式">
                  <option value="all">用尽可扩空间</option>
                  <option value="gib">指定增加 GiB</option>
                </select>
              </label>
              <label v-if="previewMode === 'gib'" class="storage-field">
                <span class="storage-label">增加 GiB</span>
                <Input v-model:value="amount" type="text" inputmode="numeric" aria-label="增加 GiB" :placeholder="`1 至 ${maxGiB}`" addon-after="GiB" />
              </label>
            </section>

            <Alert v-if="previewMode === 'gib' && addedBytes === 0 && amount !== ''" type="error" show-icon :message="`请输入 1 至 ${maxGiB} GiB 的整数。`" />
            <p v-if="addedBytes > 0" role="status" data-storage-preview class="storage-preview">
              P4 分区预览：{{ format(capacity.currentPartitionBytes) }} → {{ format(capacity.currentPartitionBytes + addedBytes) }}（增加 {{ format(addedBytes) }}）。这不代表扩容后的 NTFS 可用空间。
            </p>
            <Alert v-if="capacity.applyBlockedReason" type="warning" show-icon :message="capacity.applyBlockedReason" />
          </template>

          <div class="storage-notes">
            <p>尚未开放实盘写入：现有验证仅覆盖一次性镜像，未验证受控离线真盘中断恢复。预览无需重启，也不会修改磁盘。</p>
            <p>如果卷内空间已满足导入要求，可直接添加系统。空间不足时，可先备份，再规划扩大虚拟硬盘或迁移至更大的磁盘；增加盘尾空间不会自动扩大 P4。</p>
          </div>
        </div>
      </Card>
    </main>
  </ConfigProvider>
</template>

<style scoped>
.storage-page {
  display: grid;
  min-height: 100%;
  box-sizing: border-box;
  grid-template-columns: minmax(0, min(100%, 960px));
  justify-content: center;
  align-content: start;
  padding: 24px;
  background: #f5f7fa;
}
.storage-card {
  width: 100%;
  border-radius: 12px;
  box-shadow: 0 1px 2px rgba(16, 24, 40, 0.06), 0 8px 24px rgba(16, 24, 40, 0.06);
}
.storage-title-icon { color: #1677ff; }
.storage-stack { display: grid; gap: 16px; min-width: 0; }
.storage-stack p { margin: 0; }
.storage-muted { color: rgba(0, 0, 0, 0.45); }
.storage-facts {
  display: grid;
  gap: 8px;
  padding: 14px 16px;
  border: 1px solid #f0f0f0;
  border-radius: 8px;
  background: #fafafa;
}
.storage-fact { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.storage-fact-strong { font-weight: 600; color: #0958d9; }
.storage-dot { color: rgba(0, 0, 0, 0.25); }
.storage-form {
  display: grid;
  gap: 12px;
  padding: 16px;
  border: 1px solid #f0f0f0;
  border-radius: 8px;
  background: #fafcff;
}
.storage-section-title.ant-typography { margin: 0; }
.storage-field { display: grid; gap: 6px; min-width: 0; }
.storage-label { font-size: 13px; color: rgba(0, 0, 0, 0.65); }
.storage-select {
  width: 100%;
  min-height: 32px;
  padding: 4px 11px;
  border: 1px solid #d9d9d9;
  border-radius: 6px;
  background: #fff;
  color: rgba(0, 0, 0, 0.88);
  font: inherit;
  transition: border-color .2s, box-shadow .2s;
}
.storage-select:hover:not(:disabled) { border-color: #4096ff; }
.storage-select:focus-visible { outline: none; border-color: #1677ff; box-shadow: 0 0 0 2px rgba(5, 145, 255, 0.1); }
.storage-preview {
  padding: 12px;
  border: 1px solid #91caff;
  border-radius: 8px;
  background: #e6f4ff;
  color: #0958d9;
  font-weight: 600;
}
.storage-notes {
  display: grid;
  gap: 6px;
  padding-top: 12px;
  border-top: 1px solid #f0f0f0;
  color: rgba(0, 0, 0, 0.45);
  font-size: 13px;
}
</style>
