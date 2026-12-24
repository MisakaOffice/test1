<script setup lang="ts">
import { Descriptions as ADescriptions, DescriptionsItem as ADescriptionsItem } from "ant-design-vue";

defineProps<{
  name: string; type: string; version?: string; id: string; slot?: string; mode?: string; status: string;
  linux?: { layout: string; assets: string; return: string };
}>();
</script>

<template>
  <a-descriptions bordered size="small" :column="1" data-section="system-info">
    <a-descriptions-item label="名称">{{ name }}</a-descriptions-item>
    <a-descriptions-item label="类型">{{ type }}</a-descriptions-item>
    <a-descriptions-item label="版本">{{ version || '—' }}</a-descriptions-item>
    <a-descriptions-item v-if="slot" label="还原点">{{ slot }}</a-descriptions-item>
    <a-descriptions-item v-if="mode" label="启动模式">{{ mode }}</a-descriptions-item>
    <a-descriptions-item label="引导状态">{{ status }}</a-descriptions-item>
    <a-descriptions-item label="系统 ID"><code>{{ id }}</code></a-descriptions-item>
  </a-descriptions>
  <a-descriptions v-if="linux" title="Linux 清单检查" :column="1" size="small">
    <a-descriptions-item label="登记布局">{{ linux.layout }}</a-descriptions-item>
    <a-descriptions-item label="实例三件套">{{ linux.assets }}</a-descriptions-item>
    <a-descriptions-item label="返回安装版桌面">{{ linux.return }}</a-descriptions-item>
  </a-descriptions>
</template>
