<template>
  <div class="page">
    <div class="toolbar">
      <h2>系统模板</h2>
      <div class="toolbar-actions">
        <a-button type="primary" @click="showCreate = true">创建模板</a-button>
        <a-button :loading="loading" @click="load">刷新</a-button>
      </div>
    </div>
    <a-table :columns="columns" :data-source="templates" row-key="id" :loading="loading" />

    <a-modal v-model:open="showCreate" title="创建系统模板" @ok="create">
      <a-form layout="vertical">
        <a-form-item label="模板名称"><a-input v-model:value="form.name" /></a-form-item>
        <a-form-item label="系统类型"><a-select v-model:value="form.os_type" :options="osOptions" /></a-form-item>
        <a-form-item label="镜像版本 ID"><a-input-number v-model:value="form.image_version_id" style="width: 100%" /></a-form-item>
        <a-form-item label="启动模式"><a-select v-model:value="form.required_boot_mode" :options="bootOptions" /></a-form-item>
        <a-form-item label="最低内存 GB"><a-input-number v-model:value="form.min_memory" style="width: 100%" /></a-form-item>
        <a-form-item label="最低磁盘 GB"><a-input-number v-model:value="form.min_disk" style="width: 100%" /></a-form-item>
        <a-form-item><a-checkbox v-model:checked="form.requires_tpm">需要 TPM</a-checkbox></a-form-item>
        <a-form-item><a-checkbox v-model:checked="form.requires_secure_boot">需要安全启动</a-checkbox></a-form-item>
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { onMounted, reactive, ref } from "vue";
import type { SystemTemplate } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const showCreate = ref(false);
const templates = ref<SystemTemplate[]>([]);
const form = reactive({
  name: "Windows 10 Office 环境",
  os_type: "windows10",
  image_version_id: 1,
  required_boot_mode: "UEFI",
  min_memory: 8,
  min_disk: 256,
  requires_tpm: false,
  requires_secure_boot: false,
  description: ""
});
const osOptions = [
  { label: "Windows 10", value: "windows10" },
  { label: "Windows 11", value: "windows11" },
  { label: "Ubuntu LTS", value: "ubuntu" }
];
const bootOptions = [
  { label: "UEFI", value: "UEFI" },
  { label: "Legacy", value: "Legacy" },
  { label: "UEFI + Legacy", value: "UEFI+Legacy" }
];
const columns = [
  { title: "名称", dataIndex: "name", key: "name" },
  { title: "系统", dataIndex: "os_type", key: "os_type" },
  { title: "镜像版本", dataIndex: "image_version_id", key: "image_version_id" },
  { title: "启动模式", dataIndex: "required_boot_mode", key: "required_boot_mode" },
  { title: "最低内存", dataIndex: "min_memory", key: "min_memory" },
  { title: "最低磁盘", dataIndex: "min_disk", key: "min_disk" }
];

async function load(): Promise<void> {
  loading.value = true;
  try {
    templates.value = await session.api.systemTemplates();
  } finally {
    loading.value = false;
  }
}

async function create(): Promise<void> {
  await session.api.createSystemTemplate(form);
  showCreate.value = false;
  message.success("系统模板已创建");
  await load();
}

onMounted(load);
</script>
