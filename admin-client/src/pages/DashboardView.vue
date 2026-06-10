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
    <a-card title="最近任务">
      <a-table
        :columns="taskColumns"
        :data-source="recentTasks"
        row-key="id"
        size="small"
        :pagination="false"
      >
        <template #bodyCell="{ column, record }">
          <a-tag v-if="column.key === 'status'" :color="statusColor(record.status)">{{ record.status }}</a-tag>
          <a-progress v-else-if="column.key === 'progress'" :percent="record.progress" size="small" />
        </template>
      </a-table>
    </a-card>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { computed, onMounted, onUnmounted, reactive, ref } from "vue";
import type { Dashboard, TaskTarget } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const tasks = ref<TaskTarget[]>([]);
let refreshTimer: number | undefined;
const dashboard = reactive<Dashboard>({
  online_terminals: 0,
  running_tasks: 0,
  failed_tasks: 0,
  image_count: 0
});
const taskColumns = [
  { title: "任务ID", dataIndex: "task_id", key: "task_id" },
  { title: "终端", dataIndex: "terminal_name", key: "terminal_name" },
  { title: "类型", dataIndex: "type", key: "type" },
  { title: "状态", dataIndex: "status", key: "status" },
  { title: "进度", dataIndex: "progress", key: "progress" }
];
const recentTasks = computed(() =>
  [...tasks.value]
    .sort((left, right) => {
      const byTime = new Date(right.updated_at).getTime() - new Date(left.updated_at).getTime();
      if (byTime !== 0) {
        return byTime;
      }
      return right.id - left.id;
    })
    .slice(0, 6)
);

async function load(): Promise<void> {
  loading.value = true;
  try {
    const [nextDashboard, nextTasks] = await Promise.all([session.api.dashboard(), session.api.tasks()]);
    Object.assign(dashboard, nextDashboard);
    tasks.value = nextTasks;
  } catch (error) {
    message.error(errorMessage(error, "加载仪表盘失败"));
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

function errorMessage(error: unknown, fallback: string): string {
  if (error instanceof Error && error.message) {
    return `${fallback}: ${error.message}`;
  }
  return fallback;
}

onMounted(() => {
  void load();
  refreshTimer = window.setInterval(() => void load(), 5000);
});

onUnmounted(() => {
  if (refreshTimer) {
    window.clearInterval(refreshTimer);
  }
});
</script>
