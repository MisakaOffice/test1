<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { Alert, Button, Modal, Tag, Typography } from "ant-design-vue";
import { FileImageOutlined, FolderOutlined, ReloadOutlined, UsbOutlined, UpOutlined } from "@ant-design/icons-vue";
import type { CloudOSImportMediaDevice, CloudOSImportMediaEntry, CloudOSOperationResult, CloudOSRuntimeApi } from "../contracts/types";

const props = defineProps<{
  runtime: Pick<CloudOSRuntimeApi, "listImportMedia" | "browseImportMedia">;
  importImage: CloudOSRuntimeApi["importMediaImage"];
  disabled: boolean;
}>();
const emit = defineEmits<{ close: [] }>();

const devices = ref<CloudOSImportMediaDevice[]>([]);
const deviceId = ref("");
const directory = ref("");
const entries = ref<CloudOSImportMediaEntry[]>([]);
const truncated = ref(false);
const selectedPath = ref("");
const activity = ref<"scan" | "browse" | "import" | "">("");
const problem = ref<{ message: string; retry: "scan" | "browse"; disconnected?: boolean }>();
let requestSequence = 0;
let active = true;

const selectedDevice = computed(() => devices.value.find((device) => device.id === deviceId.value));
const importing = computed(() => activity.value === "import");
const controlsLocked = computed(() => props.disabled || importing.value);
const canConfirm = computed(() => !controlsLocked.value && !activity.value && !problem.value && !!selectedDevice.value && !!selectedPath.value);
const hasImages = computed(() => entries.value.some((entry) => entry.kind === "image"));

function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "未知";
  const units = ["B", "KB", "MB", "GB", "TB"];
  const unit = bytes < 1000 ? 0 : Math.min(Math.floor(Math.log10(bytes) / 3), units.length - 1);
  return `${Number((bytes / 1000 ** unit).toFixed(unit === 0 ? 0 : 1))} ${units[unit]}`;
}

function isCurrent(request: number): boolean {
  return active && request === requestSequence;
}

function clearEntries(): void {
  entries.value = [];
  selectedPath.value = "";
  truncated.value = false;
}

function disconnect(message = "请重新连接后刷新设备列表"): void {
  devices.value = devices.value.filter((device) => device.id !== deviceId.value);
  deviceId.value = "";
  directory.value = "";
  clearEntries();
  problem.value = { message: `设备已断开：${message}`, retry: "scan", disconnected: true };
}

function reportFailure(error: Pick<CloudOSOperationResult, "message" | "errorCode">, retry: "scan" | "browse"): void {
  const message = error.message || (retry === "scan" ? "无法扫描设备" : "操作失败，请重试");
  if (error.errorCode === "import-media-device-unavailable") {
    disconnect(message);
  } else {
    problem.value = { message: error.errorCode ? `${error.errorCode}: ${message}` : message, retry };
  }
}

async function scanMedia(): Promise<void> {
  if (!active || controlsLocked.value || activity.value === "scan") return;
  const request = ++requestSequence;
  activity.value = "scan";
  problem.value = undefined;
  devices.value = [];
  clearEntries();
  try {
    const result = await props.runtime.listImportMedia();
    if (!isCurrent(request)) return;
    if (!result.ok) {
      reportFailure(result, "scan");
      return;
    }
    devices.value = result.devices;
    if (selectedDevice.value) void browseDirectory(directory.value);
    else if (deviceId.value) disconnect();
  } catch (error) {
    if (isCurrent(request)) reportFailure({ message: error instanceof Error ? error.message : String(error) }, "scan");
  } finally {
    if (isCurrent(request)) activity.value = "";
  }
}

async function browseDirectory(path: string): Promise<void> {
  const device = selectedDevice.value;
  if (!active || !device) return;
  const request = ++requestSequence;
  directory.value = path;
  activity.value = "browse";
  problem.value = undefined;
  clearEntries();
  try {
    const result = await props.runtime.browseImportMedia(device.id, path);
    if (!isCurrent(request)) return;
    if (!result.ok) {
      reportFailure(result, "browse");
      return;
    }
    entries.value = result.entries.filter((entry) => entry.kind === "directory" || /\.qcow2?$/i.test(entry.name));
    truncated.value = result.truncated;
  } catch (error) {
    if (isCurrent(request)) reportFailure({ message: error instanceof Error ? error.message : String(error) }, "browse");
  } finally {
    if (isCurrent(request)) activity.value = "";
  }
}

function selectDevice(event: Event): void {
  if (!active || controlsLocked.value || activity.value === "scan") return;
  const nextId = (event.target as HTMLSelectElement).value;
  if (!devices.value.some((device) => device.id === nextId) || nextId === deviceId.value) return;
  deviceId.value = nextId;
  void browseDirectory("");
}

function goUp(): void {
  if (controlsLocked.value || !directory.value) return;
  void browseDirectory(directory.value.split("/").slice(0, -1).join("/"));
}

function selectEntry(entry: CloudOSImportMediaEntry): void {
  if (!active || controlsLocked.value || activity.value || problem.value || !entries.value.includes(entry)) return;
  if (entry.kind === "directory") void browseDirectory(entry.path);
  else selectedPath.value = entry.path;
}

function retry(): void {
  if (!problem.value || controlsLocked.value || activity.value) return;
  if (problem.value.retry === "browse") void browseDirectory(directory.value);
  else void scanMedia();
}

function close(): void {
  if (!active || importing.value) return;
  active = false;
  emit("close");
}

async function confirmImport(): Promise<void> {
  const device = selectedDevice.value;
  if (!active || !canConfirm.value || !device) return;
  const request = ++requestSequence;
  activity.value = "import";
  try {
    const result = await props.importImage(device.id, selectedPath.value);
    if (!isCurrent(request)) return;
    if (result.ok) {
      activity.value = "";
      close();
    } else {
      clearEntries();
      reportFailure(result, "browse");
    }
  } catch (error) {
    if (isCurrent(request)) {
      clearEntries();
      reportFailure({ message: error instanceof Error ? error.message : String(error) }, "browse");
    }
  } finally {
    if (isCurrent(request)) activity.value = "";
  }
}

onMounted(scanMedia);
onBeforeUnmount(() => { active = false; });
</script>

<template>
  <Modal
    :open="true"
    :width="620"
    :closable="!importing"
    :keyboard="!importing"
    :mask-closable="!importing"
    @cancel="close"
  >
    <template #title><UsbOutlined class="media-picker-title-icon" /> 从 U 盘 / 移动硬盘导入镜像</template>
    <div class="media-picker">
      <div class="media-picker-row">
        <label for="import-media-volume" class="media-picker-label">选择导入卷</label>
        <Button size="small" data-action="refresh-import-media" :disabled="controlsLocked || activity === 'scan'" :loading="activity === 'scan'" @click="scanMedia"><template #icon><ReloadOutlined /></template>刷新设备</Button>
      </div>
      <select
        id="import-media-volume"
        class="media-picker-select"
        aria-label="导入卷"
        :value="selectedDevice?.id ?? ''"
        :disabled="controlsLocked || activity === 'scan' || !devices.length"
        @change="selectDevice"
      >
        <option value="" disabled>请选择 U 盘或移动硬盘上的卷</option>
        <option v-for="device in devices" :key="device.id" :value="device.id">
          {{ device.label || "未命名卷" }}（{{ device.filesystem || "未知" }} · {{ formatSize(device.sizeBytes) }}）
        </option>
      </select>
      <div v-if="selectedDevice" class="media-picker-tags">
        <Tag>文件系统：{{ selectedDevice.filesystem || "未知" }}</Tag>
        <Tag>容量：{{ formatSize(selectedDevice.sizeBytes) }}</Tag>
      </div>
      <Alert v-if="problem" :type="problem.disconnected ? 'warning' : 'error'" :message="problem.message" show-icon>
        <template #action>
          <Button size="small" data-action="retry-import-media" :disabled="controlsLocked" @click="retry"><span>重试</span></Button>
        </template>
      </Alert>
      <div v-if="activity === 'scan'" class="media-picker-meta" role="status">正在扫描设备…</div>
      <Alert
        v-else-if="!devices.length && (!problem || problem.disconnected)"
        type="info"
        message="未发现 U 盘或移动硬盘"
        description="接入设备后，点击“刷新设备”。"
        show-icon
      />

      <template v-if="selectedDevice">
        <div class="media-picker-row media-picker-location">
          <Button size="small" data-action="media-parent-directory" :disabled="controlsLocked || !directory" @click="goUp"><template #icon><UpOutlined /></template>上一级</Button>
          <Typography.Text type="secondary" class="media-picker-path">当前位置：/{{ directory }}</Typography.Text>
        </div>
        <div v-if="activity === 'browse'" class="media-picker-meta" role="status">正在读取目录…</div>
        <template v-else-if="!problem">
          <Alert v-if="truncated" type="warning" message="列表已截断，仅显示部分内容。" show-icon />
          <Alert v-if="!hasImages" type="info" message="当前目录没有可导入的镜像" description="仅支持 .qcow2 / .qcow，可进入子目录查找。" show-icon />
          <ul v-if="entries.length" class="media-picker-entries" aria-label="目录内容">
            <li v-for="entry in entries" :key="entry.path">
              <button
                type="button"
                data-action="select-media-entry"
                :disabled="controlsLocked"
                :aria-pressed="entry.kind === 'image' ? entry.path === selectedPath : undefined"
                @click="selectEntry(entry)"
              >
                <span class="media-picker-entry-name">
                  <FolderOutlined v-if="entry.kind === 'directory'" class="media-picker-entry-icon" />
                  <FileImageOutlined v-else class="media-picker-entry-icon media-picker-entry-icon-image" />
                  {{ entry.name }}
                </span>
                <span class="media-picker-meta">{{ entry.kind === "directory" ? "目录 ›" : formatSize(entry.sizeBytes) }}</span>
              </button>
            </li>
          </ul>
        </template>
      </template>
      <p v-if="selectedPath" class="media-picker-selection"><FileImageOutlined /> 已选镜像：/{{ selectedPath }}</p>
      <Alert v-if="importing" type="info" message="正在导入镜像，请勿拔出设备。" show-icon role="status" />
    </div>
    <template #footer>
      <Button data-action="cancel-media-import" :disabled="importing" @click="close"><span>取消</span></Button>
      <Button type="primary" data-action="confirm-media-import" :disabled="!canConfirm" :loading="importing" @click="confirmImport">确认导入</Button>
    </template>
  </Modal>
</template>

<style scoped>
.media-picker {
  display: grid;
  gap: 12px;
}

.media-picker-title-icon { color: #1677ff; }
.media-picker-label { font-size: 13px; color: rgba(0, 0, 0, 0.65); }

.media-picker-select {
  width: 100%;
  min-height: 32px;
  padding: 4px 11px;
  border: 1px solid #d9d9d9;
  border-radius: 6px;
  background: #fff;
  color: rgba(0, 0, 0, 0.88);
  font: inherit;
  transition: border-color .2s, box-shadow .2s;
}
.media-picker-select:hover:not(:disabled) { border-color: #4096ff; }
.media-picker-select:focus-visible { outline: none; border-color: #1677ff; box-shadow: 0 0 0 2px rgba(5, 145, 255, 0.1); }
.media-picker-select:disabled { background: rgba(0, 0, 0, 0.04); color: rgba(0, 0, 0, 0.25); cursor: not-allowed; }

.media-picker-tags { display: flex; flex-wrap: wrap; gap: 4px; }

.media-picker-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.media-picker-location {
  justify-content: flex-start;
  overflow-wrap: anywhere;
}

.media-picker-path { min-width: 0; overflow-wrap: anywhere; }

.media-picker-meta {
  color: rgba(0, 0, 0, 0.45);
}

.media-picker-entries {
  max-height: min(36vh, 320px);
  overflow-y: auto;
  margin: 0;
  padding: 0;
  border: 1px solid #d9d9d9;
  border-radius: 6px;
  list-style: none;
  background: #fff;
}

.media-picker-entries li + li {
  border-top: 1px solid #f0f0f0;
}

.media-picker-entries button {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 12px;
  width: 100%;
  padding: 8px 12px;
  border: 0;
  color: inherit;
  background: transparent;
  text-align: left;
  overflow-wrap: anywhere;
  cursor: pointer;
}

.media-picker-entry-name { display: inline-flex; align-items: center; gap: 8px; min-width: 0; }
.media-picker-entry-icon { color: #faad14; }
.media-picker-entry-icon-image { color: #1677ff; }

.media-picker-entries button:hover:not(:disabled),
.media-picker-entries button[aria-pressed="true"] {
  color: #0958d9;
  background: #e6f4ff;
}

.media-picker-entries button:focus-visible {
  outline: 2px solid #1677ff;
  outline-offset: -2px;
}

.media-picker-entries button:disabled {
  cursor: not-allowed;
}

.media-picker-selection {
  margin: 0;
  padding: 8px 12px;
  border: 1px solid #91caff;
  border-radius: 6px;
  background: #e6f4ff;
  color: #0958d9;
  font-weight: 600;
  overflow-wrap: anywhere;
}
</style>
