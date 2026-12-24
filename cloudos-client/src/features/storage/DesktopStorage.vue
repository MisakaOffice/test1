<script setup lang="ts">
import { CompressOutlined, DeleteOutlined } from "@ant-design/icons-vue";
import { Alert as AAlert, Button as AButton, Descriptions as ADescriptions, DescriptionsItem as ADescriptionsItem } from "ant-design-vue";
import { formatGiB } from "../../shared/formatGiB";
import type { DesktopModel } from "../systems/useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  dialogSection, imageUpdates, imageKeepMode, imageStorage, imageStorageWarning, reclaimableBytes, canReclaim,
  compactEstimateLabel, canCompactBase, compactingBase, reclaimSpace, compactBase
} = view.model;
</script>

<template>
  <section v-if="dialogSection === 'storage' && imageStorage" class="storage-usage" data-section="storage" aria-labelledby="storage-usage-title">
    <h3 id="storage-usage-title" class="storage-usage-title">存储空间</h3>
    <a-descriptions bordered size="small" :column="1" class="merge-versions">
      <a-descriptions-item label="WINCACHE 总容量">{{ formatGiB(imageStorage.cacheTotalBytes) }}</a-descriptions-item>
      <a-descriptions-item label="WINCACHE 可用">{{ formatGiB(imageStorage.cacheFreeBytes) }}</a-descriptions-item>
      <a-descriptions-item label="母盘 V0">{{ formatGiB(imageStorage.baseBytes) }}</a-descriptions-item>
      <a-descriptions-item label="当前子盘">{{ formatGiB(imageStorage.activeBytes) }}</a-descriptions-item>
      <a-descriptions-item label="已发布 V1">{{ formatGiB(imageStorage.publishedBytes) }}</a-descriptions-item>
      <a-descriptions-item label="可清理">{{ formatGiB(reclaimableBytes) }}</a-descriptions-item>
      <a-descriptions-item label="母盘格式">{{ imageStorage.baseDynamic ? "动态（稀疏）" : "固定" }} · 虚拟容量 {{ formatGiB(imageStorage.baseVirtualBytes) }}</a-descriptions-item>
    </a-descriptions>
    <p v-if="imageKeepMode" class="hint">请先切回还原模式，再清理空间或压缩母盘。</p>
    <a-button data-action="image-reclaim" :disabled="!canReclaim" @click="reclaimSpace"><template #icon><DeleteOutlined /></template>清理空间（可释放 {{ formatGiB(reclaimableBytes) }}）</a-button>
    <p v-if="imageUpdates?.draft && reclaimableBytes > 0" class="hint">有更新草稿时不能清理空间，请先合并或放弃草稿。</p>
    <a-button v-if="!imageStorage.baseDynamic" data-action="image-compact-base" :disabled="!canCompactBase" :loading="compactingBase" @click="compactBase"><template #icon><CompressOutlined /></template>压缩母盘（{{ compactEstimateLabel }}）</a-button>
    <p v-else class="hint" data-section="base-dynamic">母盘已是动态格式。</p>
    <p v-if="!imageStorage.baseDynamic && imageUpdates?.draft" class="hint">有更新草稿时不能压缩母盘，请先合并或放弃草稿。</p>
  </section>
  <a-alert v-else-if="dialogSection === 'storage' && imageStorageWarning" type="warning" show-icon data-section="storage-warning" message="无法统计存储空间" :description="imageStorageWarning" />
</template>

<style scoped>
h1, h2, p { margin: 0; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.merge-versions { margin: 0.5rem 0; }
.storage-usage { display: grid; gap: 0.5rem; }
.storage-usage-title { margin: 0; font-size: 1rem; font-weight: 600; }
</style>
