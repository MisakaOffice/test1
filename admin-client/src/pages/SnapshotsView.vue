<template>
  <div class="page snapshots-page">
    <div class="toolbar">
      <div>
        <h2>快照管理</h2>
        <p class="muted">按父子链查看离线整盘快照，并在明确目标磁盘后恢复。</p>
      </div>
      <div class="toolbar-actions">
        <a-button type="primary" @click="showCreate = true">创建快照</a-button>
        <a-button :loading="loading" @click="load">刷新</a-button>
      </div>
    </div>

    <a-table :columns="columns" :data-source="orderedSnapshots" row-key="id" :loading="loading">
      <template #bodyCell="{ column, record }">
        <span v-if="column.key === 'name'" class="snapshot-name" :style="{ paddingLeft: `${record.chainDepth * 22}px` }">
          <span class="chain-marker">{{ record.chainDepth === 0 ? "◆" : "└" }}</span>
          {{ record.name }}
        </span>
        <a-tag v-else-if="column.key === 'status'" :color="statusColor(record.status)">{{ record.status }}</a-tag>
        <span v-else-if="column.key === 'parent_snapshot_id'">{{ record.parent_snapshot_id || "root" }}</span>
        <span v-else-if="column.key === 'sha256'">{{ shortHash(record.sha256) }}</span>
        <span v-else-if="column.key === 'size'">{{ formatBytes(record.actual_size) }} / {{ formatBytes(record.virtual_size) }}</span>
        <span v-else-if="column.key === 'created_at'">{{ formatDate(record.created_at) }}</span>
        <div v-else-if="column.key === 'actions'" class="snapshot-actions">
          <a-button v-if="record.status !== 'published' && record.status !== 'archived'" size="small" @click="publishSnapshot(record.id)">发布</a-button>
          <a-button size="small" :disabled="hasChildren(record) || record.status === 'archived'" @click="archiveSnapshot(record)">归档</a-button>
          <a-button size="small" :disabled="record.status !== 'published'" @click="openRestore(record)">恢复</a-button>
        </div>
      </template>
    </a-table>

    <a-modal v-model:open="showCreate" title="创建离线快照" @ok="createSnapshot">
      <a-form layout="vertical">
        <a-form-item label="名称"><a-input v-model:value="createForm.name" /></a-form-item>
        <a-form-item label="说明"><a-input v-model:value="createForm.description" /></a-form-item>
        <a-form-item label="父快照">
          <a-select v-model:value="createForm.parent_snapshot_id" :options="parentOptions" allow-clear />
        </a-form-item>
      </a-form>
    </a-modal>

    <a-modal v-model:open="showRestore" title="恢复快照" @ok="confirmRestore">
      <div v-if="activeSnapshot" class="restore-warning">
        <strong>破坏性恢复操作</strong>
        <p>将把快照链物化到所选终端的目标磁盘，现有目标磁盘内容会被覆盖。</p>
        <p>快照：{{ activeSnapshot.name }}</p>
        <p>目标磁盘：{{ targetDisk || "未填写" }}</p>
      </div>
      <a-form layout="vertical">
        <a-form-item label="目标终端">
          <a-select v-model:value="selectedTerminalId" :options="terminalOptions" />
        </a-form-item>
        <a-form-item label="目标磁盘"><a-input v-model:value="targetDisk" placeholder="例如 /dev/nvme1n1" /></a-form-item>
        <a-form-item>
          <a-checkbox v-model:checked="destructiveAcknowledged">我确认这是破坏性写盘操作</a-checkbox>
        </a-form-item>
      </a-form>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { computed, onMounted, reactive, ref } from "vue";
import type { Snapshot, Terminal } from "../api/types";
import { useSessionStore } from "../stores/session";

type OrderedSnapshot = Snapshot & { chainDepth: number };

const session = useSessionStore();
const loading = ref(false);
const snapshots = ref<Snapshot[]>([]);
const terminals = ref<Terminal[]>([]);
const showCreate = ref(false);
const showRestore = ref(false);
const activeSnapshot = ref<Snapshot | null>(null);
const selectedTerminalId = ref<number | undefined>();
const targetDisk = ref("");
const destructiveAcknowledged = ref(false);
const createForm = reactive({
  name: "",
  description: "",
  parent_snapshot_id: null as number | null
});

const columns = [
  { title: "名称 / 链", key: "name", dataIndex: "name" },
  { title: "状态", key: "status", dataIndex: "status" },
  { title: "父快照", key: "parent_snapshot_id", dataIndex: "parent_snapshot_id" },
  { title: "大小", key: "size" },
  { title: "SHA256", key: "sha256", dataIndex: "sha256" },
  { title: "创建时间", key: "created_at", dataIndex: "created_at" },
  { title: "操作", key: "actions" }
];

const parentOptions = computed(() => snapshots.value.map((snapshot) => ({
  label: `${snapshot.name} (#${snapshot.id})`,
  value: snapshot.id
})));

const terminalOptions = computed(() => terminals.value.map((terminal) => ({
  label: `${terminal.name} (${terminal.ip || "无 IP"})`,
  value: terminal.id
})));

const orderedSnapshots = computed<OrderedSnapshot[]>(() => {
  const byParent = new Map<number | null, Snapshot[]>();
  for (const snapshot of snapshots.value) {
    const siblings = byParent.get(snapshot.parent_snapshot_id) || [];
    siblings.push(snapshot);
    byParent.set(snapshot.parent_snapshot_id, siblings);
  }
  const result: OrderedSnapshot[] = [];
  const visit = (parentId: number | null, depth: number): void => {
    const children = [...(byParent.get(parentId) || [])].sort((left, right) => {
      return new Date(left.created_at || 0).getTime() - new Date(right.created_at || 0).getTime();
    });
    for (const snapshot of children) {
      result.push({ ...snapshot, chainDepth: depth });
      visit(snapshot.id, depth + 1);
    }
  };
  visit(null, 0);
  const included = new Set(result.map((snapshot) => snapshot.id));
  for (const snapshot of snapshots.value) {
    if (!included.has(snapshot.id)) {
      result.push({ ...snapshot, chainDepth: 0 });
    }
  }
  return result;
});

async function load(): Promise<void> {
  loading.value = true;
  try {
    const [snapshotRows, terminalRows] = await Promise.all([session.api.snapshots(), session.api.terminals()]);
    snapshots.value = snapshotRows;
    terminals.value = terminalRows;
  } catch (error) {
    message.error(errorMessage(error, "加载快照列表失败"));
  } finally {
    loading.value = false;
  }
}

async function createSnapshot(): Promise<void> {
  if (!createForm.name.trim()) {
    message.error("请输入快照名称");
    return;
  }
  try {
    await session.api.createSnapshot({
      name: createForm.name.trim(),
      description: createForm.description,
      parent_snapshot_id: createForm.parent_snapshot_id
    });
    showCreate.value = false;
    createForm.name = "";
    createForm.description = "";
    createForm.parent_snapshot_id = null;
    message.success("快照任务已创建");
    await load();
  } catch (error) {
    message.error(errorMessage(error, "创建快照失败"));
  }
}

async function publishSnapshot(snapshotId: number): Promise<void> {
  try {
    await session.api.publishSnapshot(snapshotId);
    message.success("快照已发布");
    await load();
  } catch (error) {
    message.error(errorMessage(error, "发布快照失败"));
  }
}

async function archiveSnapshot(snapshot: Snapshot): Promise<void> {
  if (hasChildren(snapshot)) {
    message.error("快照存在子快照，不能归档");
    return;
  }
  try {
    await session.api.archiveSnapshot(snapshot.id);
    message.success("快照已归档");
    await load();
  } catch (error) {
    message.error(errorMessage(error, "归档快照失败"));
  }
}

function openRestore(snapshot: Snapshot): void {
  activeSnapshot.value = snapshot;
  selectedTerminalId.value = terminals.value[0]?.id;
  targetDisk.value = terminals.value[0]?.target_disk || "";
  destructiveAcknowledged.value = false;
  showRestore.value = true;
}

async function confirmRestore(): Promise<void> {
  if (!activeSnapshot.value || !selectedTerminalId.value) {
    message.error("请选择目标终端");
    return;
  }
  if (!destructiveAcknowledged.value) {
    message.error("请确认破坏性写盘操作");
    return;
  }
  try {
    await session.api.restoreSnapshot(activeSnapshot.value.id, {
      terminal_ids: [selectedTerminalId.value],
      target_disk: targetDisk.value,
      destructive_acknowledged: true
    });
    showRestore.value = false;
    message.success("恢复任务已创建");
  } catch (error) {
    message.error(errorMessage(error, "创建恢复任务失败"));
  }
}

function hasChildren(snapshot: Snapshot): boolean {
  return (snapshot.children_count || 0) > 0 || snapshots.value.some((candidate) => candidate.parent_snapshot_id === snapshot.id);
}

function statusColor(status: string): string {
  if (status === "published") return "green";
  if (status === "failed") return "red";
  if (status === "verifying" || status === "capturing") return "blue";
  if (status === "archived") return "default";
  return "orange";
}

function shortHash(value?: string): string {
  if (!value) return "-";
  return value.length > 16 ? `${value.slice(0, 16)}…` : value;
}

function formatBytes(value?: number): string {
  if (!value) return "-";
  const gb = value / 1024 / 1024 / 1024;
  return `${gb.toFixed(gb >= 10 ? 0 : 1)} GB`;
}

function formatDate(value?: string): string {
  if (!value) return "-";
  return new Date(value).toLocaleString();
}

function errorMessage(error: unknown, fallback: string): string {
  if (error instanceof Error && error.message) return `${fallback}: ${error.message}`;
  return fallback;
}

onMounted(load);
</script>

<style scoped>
.snapshots-page h2 {
  margin-bottom: 4px;
}

.snapshot-name {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-weight: 600;
}

.chain-marker {
  color: #1677ff;
  font-family: monospace;
}

.snapshot-actions {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
}

.restore-warning {
  padding: 12px;
  margin-bottom: 16px;
  color: #8a2c0d;
  background: #fff7e6;
  border: 1px solid #ffd591;
  border-radius: 6px;
}

.restore-warning p {
  margin: 6px 0 0;
}
</style>
