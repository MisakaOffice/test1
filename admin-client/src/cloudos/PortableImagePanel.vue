<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import { CLOUDOS_PORTABLE_ACTIONS, describePortableDevice, formatPortableSize } from "./portable-types";
import type { CloudOSPortableAction, CloudOSPortableFile, CloudOSPortableJob, CloudOSPortablePreview, CloudOSPortableResult, CloudOSPortableRuntimeApi } from "./portable-types";
import { cloudOSPublishedSlots } from "./simple-types";
import type { CloudOSDesktopImageUpdates } from "./simple-types";
import type { CloudOSImportMediaDevice } from "./types";

const props = defineProps<{
  action: CloudOSPortableAction;
  runtime: CloudOSPortableRuntimeApi;
  systemId: string;
  systemName: string;
  updates: CloudOSDesktopImageUpdates;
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
const verb = computed(() => importing.value ? "导入" : "导出");
const slots = computed(() => cloudOSPublishedSlots(props.updates));
const dropsV1 = computed(() => preview.value?.canInstall && slots.value.includes("V1") && !preview.value.slots.includes("V1"));
const monitoring = computed(() => !!jobId.value && (!job.value || job.value.state === "running"));
const controlsLocked = computed(() => activity.value === "start" || !!jobId.value);
const canConfirm = computed(() => !controlsLocked.value && !activity.value && !!selectedDevice.value &&
  (!importing.value || !!preview.value?.canInstall && !props.updates.draft));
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
    <h3 id="portable-title">{{ CLOUDOS_PORTABLE_ACTIONS[action] }}</h3>
    <template v-if="!jobId">
      <template v-if="!importing">
        <p>来源：{{ systemName }}（{{ systemId }}） · 已发布槽位：{{ slots.join("、") }} · 默认启动：{{ updates.version }}</p>
        <p class="hint">{{ updates.draft ? "有未发布的更新草稿，草稿不随映像导出。" : "没有未发布的更新草稿。" }}个人数据盘和普通会话不随映像导出。</p>
      </template>
      <p v-else class="hint">选择可信来源的映像包；FAT32 分片请选 <code>.cloudos.index</code>，无需逐个选择分片。</p>
      <div class="portable-row">
        <label for="portable-device">{{ importing ? "来源移动盘" : "目标移动盘" }}</label>
        <button type="button" data-action="refresh-portable-devices" :disabled="controlsLocked || activity === 'scan'" @click="scan">刷新设备</button>
      </div>
      <select id="portable-device" :value="deviceId" :disabled="controlsLocked || activity === 'scan' || !devices.length" @change="selectDevice">
        <option value="" disabled>请选择 U 盘或移动硬盘上的卷</option>
        <option v-for="device in devices" :key="device.id" :value="device.id">{{ describePortableDevice(device) }}</option>
      </select>
      <p v-if="selectedDevice" class="hint">{{ importing ? "来源" : "目标" }}：{{ describePortableDevice(selectedDevice) }}</p>
      <p v-else-if="!activity && !problem && !devices.length" class="hint">未发现可用的移动盘。接入设备后请刷新。</p>

      <template v-if="importing && selectedDevice">
        <label for="portable-file">选择映像包</label>
        <select id="portable-file" :value="fileName" :disabled="controlsLocked || !files.length" @change="selectFile">
          <option value="" disabled>请选择映像包文件</option>
          <option v-for="entry in files" :key="entry.name" :value="entry.name">{{ entry.name }}（{{ formatPortableSize(entry.sizeBytes) }}）</option>
        </select>
        <p v-if="!activity && !problem && !files.length" class="hint">此卷没有找到系统映像包。</p>
        <button type="button" data-action="preview-portable-image" :disabled="controlsLocked || !!activity || !fileName" @click="previewFile">预览映像</button>
        <div v-if="preview" class="portable-preview">
          <p>包内系统：{{ preview.systemId }} · 槽位：{{ preview.slots.join("、") }} · 默认启动：{{ preview.defaultSlot }} · 映像大小：{{ formatPortableSize(preview.sizeBytes) }}</p>
          <p>安装到本机：{{ systemName }}（{{ systemId }}）。</p>
          <p v-if="!preview.canInstall" class="error" role="alert">{{ preview.reason || "此映像包无法安装到所选系统。" }}</p>
          <p v-else-if="updates.draft" class="error" role="alert">本机有未发布的更新草稿，不能直接覆盖。</p>
          <template v-else>
            <p v-if="dropsV1" class="warning">此映像包仅有 V0。继续安装将移除本机已发布的 V1。</p>
            <p class="hint">导入将按预览结果更新本机的已发布映像及默认启动选择；不会改动个人数据盘或重启。</p>
          </template>
        </div>
      </template>

      <p v-if="updates.debugNoGrant" class="hint">核对来源和目标后，请在本机确认。</p>
      <p v-else class="hint">旧版运行时需要管理员在本机执行：<code>cloudos-image-authorize {{ systemId }} {{ action }}</code></p>
      <p v-if="activity" class="hint" role="status">{{ activityText[activity] }}</p>
      <p v-if="problem" class="error" role="alert">{{ problem }}</p>
      <p v-if="notice" class="hint" role="status">{{ notice }}</p>
      <button type="button" data-action="confirm-portable-transfer" :disabled="!canConfirm" @click="startTransfer">{{ importing ? "确认安装" : "确认导出" }}</button>
    </template>

    <template v-else-if="monitoring">
      <p class="hint">{{ selectedDevice ? describePortableDevice(selectedDevice) : "移动盘" }}{{ importing ? ` / ${fileName}` : "" }}。任务未结束前请勿拔出移动盘或关机。</p>
      <div class="portable-preview">
        <p id="portable-job-status" role="status">{{ verb }}中 · {{ phase }}{{ job?.message && !cancelMessage ? ` · ${job.message}` : "" }}</p>
        <progress aria-labelledby="portable-job-status" :value.attr="byteProgress?.completedBytes" :max="byteProgress?.totalBytes ?? 1" />
        <p v-if="byteProgress" class="hint">{{ numberFormat.format(byteProgress.completedBytes) }} / {{ numberFormat.format(byteProgress.totalBytes) }} 字节</p>
      </div>
      <p v-if="pollProblem" class="error" role="alert">无法查询任务：{{ pollProblem }} 将继续重试。</p>
      <p v-if="cancelProblem" class="error" role="alert">取消未确认：{{ cancelProblem }}</p>
      <p v-if="cancelMessage" class="hint" role="status">已请求取消 · {{ cancelMessage }}</p>
      <button type="button" data-action="cancel-portable-job" :disabled="cancelling || !!cancelMessage" @click="cancelJob">{{ cancelling ? "正在请求取消…" : "取消任务" }}</button>
    </template>
    <template v-else>
      <p v-if="job?.state === 'done'" class="portable-preview" role="status">{{ importing ? "导入完成。下次启动无需连接移动盘。" : "导出完成，可安全拔出移动盘。" }}{{ job.message ? ` ${job.message}` : "" }}</p>
      <p v-else-if="job?.state === 'cancelled'" class="hint" role="status">{{ verb }}已取消。{{ job.message }}</p>
      <p v-else class="error" role="alert">{{ verb }}失败：{{ job?.message || "本机未报告失败原因。请重新检查映像和移动盘后再试。" }}</p>
    </template>
    <button type="button" data-action="close-portable-transfer" :disabled="activity === 'start' || monitoring" @click="close">返回映像管理</button>
  </section>
</template>

<style scoped>
.portable-panel { display: grid; grid-template-columns: minmax(0, 1fr); gap: 0.5rem; padding-top: 0.75rem; border-top: 1px solid var(--line); }
h3, p { margin: 0; overflow-wrap: anywhere; }
h3 { font-size: 1rem; }
.hint { color: var(--muted); }
.error, .warning { color: #9c2626; }
.warning { font-weight: 650; }
.portable-row { display: flex; align-items: center; justify-content: space-between; gap: 0.5rem; }
.portable-preview { display: grid; gap: 0.25rem; padding: 0.75rem; border-radius: 0.5rem; background: #e8f3f8; }
progress { width: 100%; accent-color: var(--accent); }
button, select { min-height: 2.75rem; min-width: 0; padding: 0.5rem 0.75rem; border: 1px solid var(--line); border-radius: 0.5rem; color: inherit; background: #fff; font: inherit; }
button:not(:disabled) { cursor: pointer; }
button:disabled, select:disabled { opacity: 0.55; }
:is(button, select):focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
</style>
