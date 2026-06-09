<template>
  <div class="page">
    <div class="toolbar">
      <h2>终端管理</h2>
      <div class="toolbar-actions">
        <a-button :disabled="selectedRowKeys.length === 0" @click="sendBatchCommand('reboot')">重启</a-button>
        <a-button :disabled="selectedRowKeys.length === 0" @click="sendBatchCommand('shutdown')">关机</a-button>
        <a-button :disabled="selectedRowKeys.length === 0" @click="sendBatchCommand('enter_cloudos')">进入 cloudos</a-button>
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
      </template>
    </a-table>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { onMounted, ref } from "vue";
import type { Terminal } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const terminals = ref<Terminal[]>([]);
const selectedRowKeys = ref<number[]>([]);
const columns = [
  { title: "名称", dataIndex: "name", key: "name" },
  { title: "IP", dataIndex: "ip", key: "ip" },
  { title: "MAC", dataIndex: "mac", key: "mac" },
  { title: "启动模式", dataIndex: "boot_mode", key: "boot_mode" },
  { title: "Agent", dataIndex: "agent_mode", key: "agent_mode" },
  { title: "状态", dataIndex: "status", key: "status" },
  { title: "CPU", dataIndex: "cpu", key: "cpu" }
];

async function load(): Promise<void> {
  loading.value = true;
  try {
    terminals.value = await session.api.terminals();
  } finally {
    loading.value = false;
  }
}

function onSelectChange(keys: (string | number)[]): void {
  selectedRowKeys.value = keys.map(Number);
}

async function sendBatchCommand(type: string): Promise<void> {
  await Promise.all(selectedRowKeys.value.map((id) => session.api.sendTerminalCommand(id, type)));
  message.success("任务已下发");
  selectedRowKeys.value = [];
}

function statusColor(status: string): string {
  if (status === "online_guest" || status === "online_cloudos") return "green";
  if (status === "error") return "red";
  if (status === "deploying" || status === "installing") return "blue";
  return "default";
}

onMounted(load);
</script>
