<template>
  <div class="page">
    <div class="toolbar">
      <h2>镜像管理</h2>
      <div class="toolbar-actions">
        <a-button type="primary" @click="showCreate = true">创建镜像记录</a-button>
        <a-button :loading="loading" @click="load">刷新</a-button>
      </div>
    </div>
    <a-table :columns="imageColumns" :data-source="images" row-key="id" :loading="loading">
      <template #bodyCell="{ column, record }">
        <a-button v-if="column.key === 'actions'" size="small" @click="publish(record.id)">发布</a-button>
      </template>
    </a-table>
    <a-card title="镜像版本">
      <a-table :columns="versionColumns" :data-source="versions" row-key="id" size="small" />
    </a-card>

    <a-modal v-model:open="showCreate" title="创建镜像记录" @ok="create">
      <a-form layout="vertical">
        <a-form-item label="名称"><a-input v-model:value="form.name" /></a-form-item>
        <a-form-item label="系统类型"><a-select v-model:value="form.os_type" :options="osOptions" /></a-form-item>
        <a-form-item label="版本"><a-input v-model:value="form.version" /></a-form-item>
        <a-form-item label="文件路径"><a-input v-model:value="form.file_path" /></a-form-item>
        <a-form-item label="SHA256"><a-input v-model:value="form.sha256" /></a-form-item>
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { onMounted, reactive, ref } from "vue";
import type { Image, ImageVersion } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const showCreate = ref(false);
const images = ref<Image[]>([]);
const versions = ref<ImageVersion[]>([]);
const form = reactive({
  name: "Windows 10 Office",
  os_type: "windows10",
  description: "",
  version: "v1",
  format: "qcow2",
  file_path: "images/windows10-office.qcow2",
  sha256: "",
  boot_modes: "UEFI",
  partition_table: "GPT"
});
const osOptions = [
  { label: "Windows 10", value: "windows10" },
  { label: "Windows 11", value: "windows11" },
  { label: "Ubuntu LTS", value: "ubuntu" }
];
const imageColumns = [
  { title: "名称", dataIndex: "name", key: "name" },
  { title: "系统", dataIndex: "os_type", key: "os_type" },
  { title: "说明", dataIndex: "description", key: "description" },
  { title: "操作", key: "actions" }
];
const versionColumns = [
  { title: "镜像ID", dataIndex: "image_id", key: "image_id" },
  { title: "版本", dataIndex: "version", key: "version" },
  { title: "格式", dataIndex: "format", key: "format" },
  { title: "启动模式", dataIndex: "boot_modes", key: "boot_modes" },
  { title: "状态", dataIndex: "status", key: "status" }
];

async function load(): Promise<void> {
  loading.value = true;
  try {
    images.value = await session.api.images();
    versions.value = await session.api.imageVersions();
  } finally {
    loading.value = false;
  }
}

async function create(): Promise<void> {
  await session.api.createImage(form);
  showCreate.value = false;
  message.success("镜像记录已创建");
  await load();
}

async function publish(id: number): Promise<void> {
  await session.api.publishImage(id);
  message.success("镜像已发布");
  await load();
}

onMounted(load);
</script>
