<template>
  <div class="page">
    <div class="toolbar">
      <h2>仪表盘</h2>
      <a-button :loading="loading" @click="load">刷新</a-button>
    </div>
    <div class="status-grid">
      <a-card>
        <a-statistic title="在线终端" :value="dashboard.online_terminals" />
      </a-card>
      <a-card>
        <a-statistic title="进行中任务" :value="dashboard.running_tasks" />
      </a-card>
      <a-card>
        <a-statistic title="失败任务" :value="dashboard.failed_tasks" />
      </a-card>
      <a-card>
        <a-statistic title="镜像数量" :value="dashboard.image_count" />
      </a-card>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from "vue";
import type { Dashboard } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const dashboard = reactive<Dashboard>({
  online_terminals: 0,
  running_tasks: 0,
  failed_tasks: 0,
  image_count: 0
});

async function load(): Promise<void> {
  loading.value = true;
  try {
    Object.assign(dashboard, await session.api.dashboard());
  } finally {
    loading.value = false;
  }
}

onMounted(load);
</script>
