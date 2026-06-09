<template>
  <div class="page">
    <div class="toolbar">
      <h2>系统设置</h2>
      <a-button :loading="loading" @click="load">刷新</a-button>
    </div>
    <a-card>
      <a-form layout="vertical">
        <a-form-item label="镜像仓库路径">
          <a-input v-model:value="settings.image_repository" />
        </a-form-item>
        <a-form-item label="PXE 根目录">
          <a-input v-model:value="settings.pxe_root" />
        </a-form-item>
        <a-form-item label="下载并发数">
          <a-input v-model:value="settings.download_concurrency" />
        </a-form-item>
        <a-button type="primary" :loading="saving" @click="save">保存</a-button>
      </a-form>
    </a-card>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { onMounted, reactive, ref } from "vue";
import type { Settings } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const saving = ref(false);
const settings = reactive<Settings>({});

async function load(): Promise<void> {
  loading.value = true;
  try {
    Object.assign(settings, await session.api.settings());
  } finally {
    loading.value = false;
  }
}

async function save(): Promise<void> {
  saving.value = true;
  try {
    Object.assign(settings, await session.api.updateSettings(settings));
    message.success("设置已保存");
  } finally {
    saving.value = false;
  }
}

onMounted(load);
</script>
