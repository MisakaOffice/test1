<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import { Alert as AAlert, Button as AButton, Card as ACard, Space as ASpace, TypographyText as ATypographyText, TypographyTitle as ATypographyTitle } from "ant-design-vue";
import { ArrowLeftOutlined, EyeOutlined, ReloadOutlined } from "@ant-design/icons-vue";
import { CLOUDOS_PORTABLE_ACTIONS, describePortableDevice, formatPortableSize } from "../../adapters/confirmation-text";
import type { CloudOSPortableAction, CloudOSPortableFile, CloudOSPortableJob, CloudOSPortablePreview, CloudOSPortableResult, CloudOSPortableRuntimeApi } from "../../contracts/portable-types";
import { cloudOSPublishedSlots } from "../../contracts/simple-types";
import type { CloudOSDesktopImageUpdates } from "../../contracts/simple-types";
import type { CloudOSImportMediaDevice } from "../../contracts/types";

const props = defineProps<{
  action: CloudOSPortableAction;
  runtime: CloudOSPortableRuntimeApi;
  systemId: string;
  systemName: string;
  updates: CloudOSDesktopImageUpdates;
  keepMode?: boolean;
}>();
const emit = defineEmits<{ close: [recheck: boolean] }>();

const devices = shallowRef<CloudOSImportMediaDevice[]>([]);
const files = shallowRef<CloudOSPortableFile[]>([]);
const deviceId = ref("");
const fileName = ref("");
const preview = shallowRef<CloudOSPortablePreview>();
const activity = ref<"scan" | "list" | "preview" | "start">();
const problem = ref("");
const notice = ref("");
const jobId = ref("");
const job = shallowRef<CloudOSPortableJob>();
const pollProblem = ref("");
const cancelProblem = ref("");
const cancelling = ref(false);
const cancelMessage = ref("");
let readId = 0;
let disposed = false;
let pollTimer: ReturnType<typeof setTimeout> | undefined;

const selectedDevice = computed(() => devices.value.find(({ id }) => id === deviceId.value));
const importing = computed(() => props.action === "import");
const keep = computed(() => props.keepMode || props.updates.persistent);
const verb = computed(() => importing.value ? "导入" : "导出");
const slots = computed(() => cloudOSPublishedSlots(props.updates));
const dropsV1 = computed(() => preview.value?.canInstall && slots.value.includes("V1") && !preview.value.slots.includes("V1"));
const monitoring = computed(() => !!jobId.value && (!job.value || job.value.state === "running"));
const controlsLocked = computed(() => activity.value === "start" || !!jobId.value);
const canConfirm = computed(() => !controlsLocked.value && !activity.value && !!selectedDevice.value &&
  (!importing.value || !!preview.value?.canInstall && !keep.value && !props.updates.draft));
const activityText = { scan: "正在扫描移动盘…", list: "正在读取映像列表…", preview: "正在预览映像，请勿拔出移动盘…", start: "正在等待确认或启动任务…" };
const stageText = new Map([
  ["prepare", "准备传输"], ["inspect", "检查映像"], ["hash", "校验源映像"], ["encode", "压缩映像"],
  ["verify", "读取并校验映像"], ["extract", "提取映像"], ["publish", "提交映像"], ["complete", "传输结束"]
]);
const phase = computed(() => job.value ? stageText.get(job.value.phase) ?? job.value.phase : "等待任务状态");
const byteProgress = computed(() => {
  const current = job.value;
  return current && current.totalBytes > 0 && !["prepare", "inspect", "publish"].includes(current.phase) ? current : undefined;
});
const numberFormat = new Intl.NumberFormat("zh-CN");

function causeMessage(cause: unknown, fallback: string): string {
  return cause instanceof Error && cause.message ? cause.message : fallback;
}

function clearFileSelection(): void {
  fileName.value = "";
  preview.value = undefined;
}

async function read<Result extends object>(
  step: "scan" | "list" | "preview",
  invoke: () => Promise<CloudOSPortableResult<Result>>,
  apply: (result: Result) => void
): Promise<void> {
  const request = ++readId;
  activity.value = step;
  problem.value = notice.value = "";
  try {
    const result = await invoke();
    if (disposed || request !== readId) return;
    if (result.ok) apply(result);
    else problem.value = result.message;
  } catch (cause) {
    if (!disposed && request === readId) problem.value = causeMessage(cause, "无法读取移动盘映像信息。请检查设备后重试。");
  } finally {
    if (!disposed && request === readId) activity.value = undefined;
  }
}

function scan(): void {
  if (controlsLocked.value || activity.value === "scan") return;
  devices.value = [];
  deviceId.value = "";
  files.value = [];
  clearFileSelection();
  void read("scan", () => props.runtime.desktopPortableDevices(props.systemId), (result) => { devices.value = result.devices; });
}

function selectDevice(event: Event): void {
  if (controlsLocked.value || activity.value === "scan") return;
  const id = (event.target as HTMLSelectElement).value;
  if (id === deviceId.value || !devices.value.some((device) => device.id === id)) return;
  deviceId.value = id;
  files.value = [];
  clearFileSelection();
  problem.value = notice.value = "";
  if (importing.value) void read("list", () => props.runtime.desktopPortableList(props.systemId, id), (result) => { files.value = result.files; });
}

function selectFile(event: Event): void {
  if (controlsLocked.value) return;
  const file = (event.target as HTMLSelectElement).value;
  if (file === fileName.value || !files.value.some(({ name }) => name === file)) return;
  readId++;
  activity.value = undefined;
  fileName.value = file;
  preview.value = undefined;
  problem.value = notice.value = "";
}

function previewFile(): void {
  if (controlsLocked.value || activity.value || !selectedDevice.value || !fileName.value) return;
  preview.value = undefined;
  void read("preview", () => props.runtime.desktopPortablePreview(props.systemId, deviceId.value, fileName.value), (result) => { preview.value = result; });
}

async function startTransfer(): Promise<void> {
  if (!canConfirm.value) return;
  activity.value = "start";
  problem.value = notice.value = "";
  try {
    const result = importing.value && preview.value
      ? await props.runtime.desktopPortableImport(props.systemId, deviceId.value, fileName.value, preview.value.token)
      : await props.runtime.desktopPortableExport(props.systemId, deviceId.value);
    if (disposed) return;
    if (result.ok) {
      jobId.value = result.jobId;
      void pollJob();
    } else if (result.errorCode === "cancelled") {
      notice.value = result.message;
    } else {
      preview.value = undefined;
      problem.value = result.message;
    }
  } catch (cause) {
    if (!disposed) {
      preview.value = undefined;
      problem.value = causeMessage(cause, `未能确认${verb.value}任务已启动。`);
    }
  } finally {
    if (!disposed) activity.value = undefined;
  }
}

async function pollJob(): Promise<void> {
  if (disposed || !monitoring.value) return;
  try {
    const result = await props.runtime.desktopPortableStatus(props.systemId, jobId.value);
    if (disposed || !monitoring.value) return;
    if (result.ok) {
      pollProblem.value = "";
      job.value = result;
    } else {
      pollProblem.value = result.message;
    }
  } catch (cause) {
    if (!disposed && monitoring.value) pollProblem.value = causeMessage(cause, "暂时无法查询任务。");
  } finally {
    if (!disposed && monitoring.value) pollTimer = setTimeout(pollJob, pollProblem.value ? 2_500 : 1_000);
  }
}

async function cancelJob(): Promise<void> {
  if (!monitoring.value || cancelling.value || cancelMessage.value) return;
  cancelling.value = true;
  cancelProblem.value = "";
  try {
    const result = await props.runtime.desktopPortableCancel(props.systemId, jobId.value);
    if (disposed || !monitoring.value) return;
    if (!result.ok) {
      cancelProblem.value = result.message;
    } else if (result.state === "running") {
      cancelMessage.value = result.message || "请等待当前安全写入阶段结束。";
      job.value ??= result;
    } else {
      clearTimeout(pollTimer);
      job.value = result;
    }
  } catch (cause) {
    if (!disposed && monitoring.value) cancelProblem.value = causeMessage(cause, "未能确认已发出取消请求。");
  } finally {
    if (!disposed) cancelling.value = false;
  }
}

function close(): void {
  if (activity.value === "start" || monitoring.value) return;
  emit("close", importing.value && !!jobId.value);
}

onMounted(scan);
onBeforeUnmount(() => {
  disposed = true;
  clearTimeout(pollTimer);
});
</script>

<template>
  <section id="desktop-portable-image" class="portable-panel" aria-labelledby="portable-title">
    <a-typography-title id="portable-title" :level="5" class="portable-title">{{ CLOUDOS_PORTABLE_ACTIONS[action] }}</a-typography-title>
    <template v-if="!jobId">
      <a-card size="small" :title="importing ? '来源移动盘' : '目标移动盘'" class="portable-card">
        <template #extra>
          <a-button size="small" data-action="refresh-portable-devices" :disabled="controlsLocked || activity === 'scan'" @click="scan">
            <template #icon><ReloadOutlined /></template>
            刷新设备
          </a-button>
        </template>
        <a-space direction="vertical" :size="10" class="portable-stack">
          <template v-if="!importing">
            <p>来源：{{ systemName }}（{{ systemId }}） · 已发布槽位：{{ slots.join("、") }} · 默认启动：{{ updates.version }}</p>
            <p class="hint">{{ updates.persistent ? "不还原期间的更改不随映像导出。" : updates.draft ? "有未发布的更新草稿，草稿不随映像导出。" : "没有未发布的更新草稿。" }}个人数据盘和普通会话不随映像导出。</p>
          </template>
          <p v-else class="hint">选择可信来源的映像包；FAT32 分片请选 <code>.cloudos.index</code>，无需逐个选择分片。</p>
          <label class="portable-label" for="portable-device">{{ importing ? "来源移动盘" : "目标移动盘" }}</label>
          <select id="portable-device" class="portable-select" :value="deviceId" :disabled="controlsLocked || activity === 'scan' || !devices.length" @change="selectDevice">
            <option value="" disabled>请选择 U 盘或移动硬盘上的卷</option>
            <option v-for="device in devices" :key="device.id" :value="device.id">{{ describePortableDevice(device) }}</option>
          </select>
          <p v-if="selectedDevice" class="hint">{{ importing ? "来源" : "目标" }}：{{ describePortableDevice(selectedDevice) }}</p>
          <p v-else-if="!activity && !problem && !devices.length" class="hint">未发现可用的移动盘。接入设备后请刷新。</p>
        </a-space>
      </a-card>

      <a-card v-if="importing && selectedDevice" size="small" title="映像包" class="portable-card">
        <a-space direction="vertical" :size="10" class="portable-stack">
          <label class="portable-label" for="portable-file">选择映像包</label>
          <select id="portable-file" class="portable-select" :value="fileName" :disabled="controlsLocked || !files.length" @change="selectFile">
            <option value="" disabled>请选择映像包文件</option>
            <option v-for="entry in files" :key="entry.name" :value="entry.name">{{ entry.name }}（{{ formatPortableSize(entry.sizeBytes) }}）</option>
          </select>
          <p v-if="!activity && !problem && !files.length" class="hint">此卷没有找到系统映像包。</p>
          <div>
            <a-button data-action="preview-portable-image" :disabled="controlsLocked || !!activity || !fileName" @click="previewFile">
              <template #icon><EyeOutlined /></template>
              预览映像
            </a-button>
          </div>
          <div v-if="preview" class="portable-preview">
            <p>包内系统：{{ preview.systemId }} · 槽位：{{ preview.slots.join("、") }} · 默认启动：{{ preview.defaultSlot }} · 映像大小：{{ formatPortableSize(preview.sizeBytes) }}</p>
            <p>安装到本机：{{ systemName }}（{{ systemId }}）。</p>
            <a-alert v-if="!preview.canInstall" type="error" show-icon :message="preview.reason || '此映像包无法安装到所选系统。'" />
            <a-alert v-else-if="keep" type="error" show-icon message="请先切回还原模式，再导入映像。" />
            <a-alert v-else-if="updates.draft" type="error" show-icon message="本机有未发布的更新草稿，不能直接覆盖。" />
            <template v-else>
              <p v-if="dropsV1" class="warning">此映像包仅有 V0。继续安装将移除本机已发布的 V1。</p>
              <p class="hint">导入将按预览结果更新本机的已发布映像及默认启动选择；不会改动个人数据盘或重启。</p>
            </template>
          </div>
        </a-space>
      </a-card>

      <p v-if="updates.debugNoGrant" class="hint">核对来源和目标后，请在本机确认。</p>
      <p v-else class="hint">旧版运行时需要管理员在本机执行：<code>cloudos-image-authorize {{ systemId }} {{ action }}</code></p>
      <a-typography-text v-if="activity" type="secondary" role="status">{{ activityText[activity] }}</a-typography-text>
      <a-alert v-if="problem" type="error" show-icon :message="problem" />
      <a-typography-text v-if="notice" type="secondary" role="status">{{ notice }}</a-typography-text>
      <div>
        <a-button type="primary" data-action="confirm-portable-transfer" :disabled="!canConfirm" @click="startTransfer">{{ importing ? "确认安装" : "确认导出" }}</a-button>
      </div>
    </template>

    <template v-else-if="monitoring">
      <p class="hint">{{ selectedDevice ? describePortableDevice(selectedDevice) : "移动盘" }}{{ importing ? ` / ${fileName}` : "" }}。任务未结束前请勿拔出移动盘或关机。</p>
      <a-card size="small" class="portable-card">
        <div class="portable-preview">
          <p id="portable-job-status" role="status">{{ verb }}中 · {{ phase }}{{ job?.message && !cancelMessage ? ` · ${job.message}` : "" }}</p>
          <progress aria-labelledby="portable-job-status" :value.attr="byteProgress?.completedBytes" :max="byteProgress?.totalBytes ?? 1" />
          <p v-if="byteProgress" class="hint">{{ numberFormat.format(byteProgress.completedBytes) }} / {{ numberFormat.format(byteProgress.totalBytes) }} 字节</p>
        </div>
      </a-card>
      <a-alert v-if="pollProblem" type="error" show-icon :message="`无法查询任务：${pollProblem} 将继续重试。`" />
      <a-alert v-if="cancelProblem" type="error" show-icon :message="`取消未确认：${cancelProblem}`" />
      <a-typography-text v-if="cancelMessage" type="secondary" role="status">已请求取消 · {{ cancelMessage }}</a-typography-text>
      <div>
        <a-button danger data-action="cancel-portable-job" :disabled="cancelling || !!cancelMessage" :loading="cancelling" @click="cancelJob">{{ cancelling ? "正在请求取消…" : "取消任务" }}</a-button>
      </div>
    </template>
    <template v-else>
      <p v-if="job?.state === 'done'" class="portable-done" role="status">{{ importing ? "导入完成。下次启动无需连接移动盘。" : "导出完成，可安全拔出移动盘。" }}{{ job.message ? ` ${job.message}` : "" }}</p>
      <p v-else-if="job?.state === 'cancelled'" class="hint" role="status">{{ verb }}已取消。{{ job.message }}</p>
      <a-alert v-else type="error" show-icon :message="`${verb}失败：${job?.message || '本机未报告失败原因。请重新检查映像和移动盘后再试。'}`" />
    </template>
    <div>
      <a-button data-action="close-portable-transfer" :disabled="activity === 'start' || monitoring" @click="close">
        <template #icon><ArrowLeftOutlined /></template>
        返回系统选单
      </a-button>
    </div>
  </section>
</template>

<style scoped>
.portable-panel { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; padding: 16px; border-radius: 8px; background: #f5f7fa; }
.portable-title { margin: 0 !important; }
p { margin: 0; overflow-wrap: anywhere; }
.hint { color: rgba(0, 0, 0, 0.45); }
.warning { color: #d46b08; font-weight: 600; }
.portable-card { width: 100%; background: #fff; border-radius: 8px; }
.portable-stack { display: flex; width: 100%; }
.portable-label { color: rgba(0, 0, 0, 0.88); font-size: 14px; }
.portable-select {
  box-sizing: border-box; width: 100%; min-height: 32px; padding: 4px 11px;
  border: 1px solid #d9d9d9; border-radius: 6px; background: #fff; color: rgba(0, 0, 0, 0.88);
  font: inherit; line-height: 1.5715; transition: border-color 0.2s, box-shadow 0.2s;
}
.portable-select:hover { border-color: #4096ff; }
.portable-select:focus-visible { outline: none; border-color: #1677ff; box-shadow: 0 0 0 2px rgba(5, 145, 255, 0.1); }
.portable-select:disabled { color: rgba(0, 0, 0, 0.25); background: rgba(0, 0, 0, 0.04); cursor: not-allowed; }
.portable-preview { display: grid; gap: 6px; padding: 12px; border-radius: 8px; background: #e6f4ff; border: 1px solid #91caff; }
.portable-done { padding: 12px; border-radius: 8px; background: #f6ffed; border: 1px solid #b7eb8f; color: #389e0d; font-weight: 600; }
progress { width: 100%; height: 8px; accent-color: #1677ff; }
</style>
