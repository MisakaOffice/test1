<template>
  <div class="page">
    <div class="toolbar">
      <h2>任务中心</h2>
      <a-button :loading="loading" @click="load">刷新</a-button>
    </div>
    <a-table :columns="columns" :data-source="tasks" row-key="id" :loading="loading">
      <template #bodyCell="{ column, record }">
        <a-progress v-if="column.key === 'progress'" :percent="record.progress" size="small" />
        <a-tag v-if="column.key === 'status'" :color="statusColor(record.status)">{{ record.status }}</a-tag>
      </template>
    </a-table>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from "vue";
import type { TaskTarget } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const tasks = ref<TaskTarget[]>([]);
const columns = [
  { title: "任务ID", dataIndex: "task_id", key: "task_id" },
  { title: "终端ID", dataIndex: "terminal_id", key: "terminal_id" },
  { title: "类型", dataIndex: "type", key: "type" },
  { title: "状态", dataIndex: "status", key: "status" },
  { title: "进度", dataIndex: "progress", key: "progress" },
  { title: "阶段", dataIndex: "stage", key: "stage" },
  { title: "错误", dataIndex: "error_message", key: "error_message" }
];

async function load(): Promise<void> {
  loading.value = true;
  try {
    tasks.value = await session.api.tasks();
  } finally {
    loading.value = false;
  }
}

function statusColor(status: string): string {
  if (status === "succeeded") return "green";
  if (status === "failed") return "red";
  if (status === "running" || status === "claimed") return "blue";
  return "default";
}

onMounted(load);
</script>
