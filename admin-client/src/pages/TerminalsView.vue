<template>
  <div class="page">
    <div class="toolbar">
      <h2>终端管理</h2>
      <div class="toolbar-actions">
        <a-button :disabled="selectedRowKeys.length === 0" @click="confirmBatchCommand('reboot')">重启</a-button>
        <a-button :disabled="selectedRowKeys.length === 0" @click="confirmBatchCommand('shutdown')">关机</a-button>
        <a-button :disabled="selectedRowKeys.length === 0" @click="confirmBatchCommand('enter_cloudos')">进入 cloudos</a-button>
        <a-button :disabled="selectedRowKeys.length === 0" @click="confirmBatchCommand('predownload_image')">预下载镜像</a-button>
        <a-button :disabled="selectedRowKeys.length === 0" @click="confirmBatchCommand('restore_system')">手动还原</a-button>
        <a-button :loading="loading" @click="load">刷新</a-button>
      </div>
    </div>
    <a-table
      row-key="id"
      :row-selection="{ selectedRowKeys, onChange: onSelectChange }"
      :columns="columns"
      :data-source="terminals"
      :loading="loading"
      size="middle"
    >
      <template #bodyCell="{ column, record }">
        <a-tag v-if="column.key === 'status'" :color="statusColor(record.status)">{{ record.status }}</a-tag>
        <a-button v-else-if="column.key === 'actions'" size="small" @click="showDetails(record)">详情</a-button>
      </template>
    </a-table>
    <a-drawer v-model:open="drawerOpen" title="终端详情" width="420">
      <a-descriptions v-if="activeTerminal" :column="1" bordered size="small">
        <a-descriptions-item label="名称">{{ activeTerminal.name }}</a-descriptions-item>
        <a-descriptions-item label="IP">{{ activeTerminal.ip || "-" }}</a-descriptions-item>
        <a-descriptions-item label="MAC">{{ activeTerminal.mac }}</a-descriptions-item>
        <a-descriptions-item label="主机名">{{ activeTerminal.hostname || "-" }}</a-descriptions-item>
        <a-descriptions-item label="启动模式">{{ activeTerminal.boot_mode || "-" }}</a-descriptions-item>
        <a-descriptions-item label="Agent">{{ activeTerminal.agent_mode || "-" }}</a-descriptions-item>
        <a-descriptions-item label="状态">{{ activeTerminal.status }}</a-descriptions-item>
        <a-descriptions-item label="CPU">{{ activeTerminal.cpu || "-" }}</a-descriptions-item>
        <a-descriptions-item label="内存">{{ formatBytes(activeTerminal.memory) }}</a-descriptions-item>
        <a-descriptions-item label="磁盘">{{ formatBytes(activeTerminal.disk_size) }}</a-descriptions-item>
        <a-descriptions-item label="最后心跳">{{ formatDate(activeTerminal.last_seen_at) }}</a-descriptions-item>
      </a-descriptions>
    </a-drawer>
  </div>
</template>

<script setup lang="ts">
import { Modal, message } from "ant-design-vue";
import { onMounted, onUnmounted, ref } from "vue";
import type { Terminal } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const terminals = ref<Terminal[]>([]);
const selectedRowKeys = ref<number[]>([]);
const drawerOpen = ref(false);
const activeTerminal = ref<Terminal | null>(null);
let refreshTimer: number | undefined;
const columns = [
  { title: "名称", dataIndex: "name", key: "name" },
  { title: "IP", dataIndex: "ip", key: "ip" },
  { title: "MAC", dataIndex: "mac", key: "mac" },
  { title: "启动模式", dataIndex: "boot_mode", key: "boot_mode" },
  { title: "Agent", dataIndex: "agent_mode", key: "agent_mode" },
  { title: "状态", dataIndex: "status", key: "status" },
  { title: "CPU", dataIndex: "cpu", key: "cpu" },
  { title: "操作", key: "actions" }
];
const commandLabels: Record<string, string> = {
  reboot: "重启",
  shutdown: "关机",
  enter_cloudos: "进入 cloudos",
  predownload_image: "预下载镜像",
  restore_system: "手动还原"
};

async function load(): Promise<void> {
  loading.value = true;
  try {
    terminals.value = await session.api.terminals();
  } catch (error) {
    message.error(errorMessage(error, "加载终端列表失败"));
  } finally {
    loading.value = false;
  }
}

function onSelectChange(keys: (string | number)[]): void {
  selectedRowKeys.value = keys.map(Number);
}

function confirmBatchCommand(type: string): void {
  const ids = [...selectedRowKeys.value];
  Modal.confirm({
    title: `确认${commandLabels[type] || type}`,
    content: `将对 ${ids.length} 台终端下发 ${commandLabels[type] || type} 任务。`,
    okText: "确认下发",
    cancelText: "取消",
    onOk: () => sendBatchCommand(type, ids)
  });
}

async function sendBatchCommand(type: string, terminalIds: number[] = selectedRowKeys.value): Promise<void> {
  try {
    const response = await session.api.sendTerminalCommands(terminalIds, type, {});
    message.success(`任务已下发，任务ID ${response.task_id}，目标 ${response.target_count} 台`);
  } catch (error) {
    message.error(errorMessage(error, "批量命令下发失败"));
    return;
  }
  selectedRowKeys.value = [];
  await load();
}

function showDetails(terminal: Terminal): void {
  activeTerminal.value = terminal;
  drawerOpen.value = true;
}

function statusColor(status: string): string {
  if (status === "online_guest" || status === "online_cloudos") return "green";
  if (status === "error") return "red";
  if (status === "deploying" || status === "installing") return "blue";
  return "default";
}

function formatBytes(value: number): string {
  if (!value) return "-";
  const gb = value / 1024 / 1024 / 1024;
  return `${gb.toFixed(gb >= 10 ? 0 : 1)} GB`;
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
  refreshTimer = window.setInterval(() => void load(), 5000);
});

onUnmounted(() => {
  if (refreshTimer) {
    window.clearInterval(refreshTimer);
  }
});
</script>
