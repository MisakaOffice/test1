<template>
  <div class="page">
    <div class="toolbar">
      <h2>任务中心</h2>
      <div class="toolbar-actions">
        <a-select
          v-model:value="statusFilter"
          :options="statusOptions"
          style="width: 150px"
          @change="load"
        />
        <a-button :loading="loading" @click="load">刷新</a-button>
      </div>
    </div>
    <a-table :columns="columns" :data-source="filteredTasks" row-key="id" :loading="loading">
      <template #bodyCell="{ column, record }">
        <a-progress v-if="column.key === 'progress'" :percent="record.progress" size="small" />
        <a-tag v-if="column.key === 'status'" :color="statusColor(record.status)">{{ record.status }}</a-tag>
        <a-tag v-else-if="column.key === 'stage'" :color="stageColor(record.stage)">{{ stageLabel(record.stage) }}</a-tag>
        <a-button v-else-if="column.key === 'actions'" size="small" @click="showDetails(record)">详情</a-button>
        <span v-else-if="column.key === 'error_message'" class="error-text">{{ record.error_message || "-" }}</span>
      </template>
    </a-table>
    <a-drawer v-model:open="drawerOpen" title="任务详情" width="460">
      <a-descriptions v-if="activeTask" :column="1" bordered size="small">
        <a-descriptions-item label="任务ID">{{ activeTask.task_id }}</a-descriptions-item>
        <a-descriptions-item label="目标ID">{{ activeTask.id }}</a-descriptions-item>
        <a-descriptions-item label="终端">{{ activeTask.terminal_name || activeTask.terminal_id }}</a-descriptions-item>
        <a-descriptions-item label="终端IP">{{ activeTask.terminal_ip || "-" }}</a-descriptions-item>
        <a-descriptions-item label="类型">{{ activeTask.type }}</a-descriptions-item>
        <a-descriptions-item label="状态">{{ activeTask.status }}</a-descriptions-item>
        <a-descriptions-item label="进度">{{ activeTask.progress }}%</a-descriptions-item>
        <a-descriptions-item label="阶段">{{ stageLabel(activeTask.stage) }}</a-descriptions-item>
        <a-descriptions-item label="快照ID">{{ activeTask.snapshot_id || "-" }}</a-descriptions-item>
        <a-descriptions-item label="目标磁盘">{{ activeTask.target_disk || "-" }}</a-descriptions-item>
        <a-descriptions-item label="错误码">{{ activeTask.error_code || "-" }}</a-descriptions-item>
        <a-descriptions-item label="错误信息">{{ activeTask.error_message || "-" }}</a-descriptions-item>
        <a-descriptions-item label="更新时间">{{ formatDate(activeTask.updated_at) }}</a-descriptions-item>
      </a-descriptions>
    </a-drawer>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { computed, onMounted, onUnmounted, ref } from "vue";
import type { TaskTarget } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const tasks = ref<TaskTarget[]>([]);
const statusFilter = ref("");
const drawerOpen = ref(false);
const activeTask = ref<TaskTarget | null>(null);
let refreshTimer: number | undefined;
const columns = [
  { title: "任务ID", dataIndex: "task_id", key: "task_id" },
  { title: "终端名称", dataIndex: "terminal_name", key: "terminal_name" },
  { title: "终端IP", dataIndex: "terminal_ip", key: "terminal_ip" },
  { title: "类型", dataIndex: "type", key: "type" },
  { title: "状态", dataIndex: "status", key: "status" },
  { title: "进度", dataIndex: "progress", key: "progress" },
  { title: "阶段", dataIndex: "stage", key: "stage" },
  { title: "错误", dataIndex: "error_message", key: "error_message" },
  { title: "操作", key: "actions" }
];
const statusOptions = [
  { label: "全部状态", value: "" },
  { label: "pending", value: "pending" },
  { label: "claimed", value: "claimed" },
  { label: "running", value: "running" },
  { label: "succeeded", value: "succeeded" },
  { label: "failed", value: "failed" },
  { label: "cancelled", value: "cancelled" },
  { label: "retrying", value: "retrying" }
];
const filteredTasks = computed(() => {
  if (!statusFilter.value) {
    return tasks.value;
  }
  return tasks.value.filter((task) => task.status === statusFilter.value);
});

async function load(): Promise<void> {
  loading.value = true;
  try {
    tasks.value = await session.api.tasks();
  } catch (error) {
    message.error(errorMessage(error, "加载任务列表失败"));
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

function stageLabel(stage: string): string {
  const labels: Record<string, string> = {
    validating: "校验中",
    capturing: "捕获中",
    verifying: "验证中",
    materializing: "物化中",
    repairing_boot: "修复启动链",
    completed: "已完成"
  };
  return labels[stage] || stage || "-";
}

function stageColor(stage: string): string {
  if (stage === "completed") return "green";
  if (stage === "repairing_boot") return "orange";
  if (stage === "failed") return "red";
  return "blue";
}

function showDetails(task: TaskTarget): void {
  activeTask.value = task;
  drawerOpen.value = true;
}

function formatDate(value: string): string {
  if (!value) return "-";
  return new Date(value).toLocaleString();
}

function errorMessage(error: unknown, fallback: string): string {
  if (error instanceof Error && error.message) {
    return `${fallback}: ${error.message}`;
  }
  return fallback;
}

onMounted(() => {
  void load();
  refreshTimer = window.setInterval(() => void load(), 3000);
});

onUnmounted(() => {
  if (refreshTimer) {
    window.clearInterval(refreshTimer);
  }
});
</script>

<style scoped>
.error-text {
  color: #b42318;
}
</style>
