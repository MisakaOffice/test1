<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import DesktopOperationProgress from "./DesktopOperationProgress.vue";
import LanTransferPanel from "./LanTransferPanel.vue";
import PortableImagePanel from "./PortableImagePanel.vue";
import { formatLanRevision } from "./lan-types";
import type { CloudOSLanSnapshot } from "./lan-types";
import { CLOUDOS_PORTABLE_ACTIONS } from "./portable-types";
import type { CloudOSPortableAction } from "./portable-types";
import {
  CLOUDOS_DESKTOP_IMAGE_ACTIONS, CLOUDOS_FACTORY_BASELINE_ID, canRunCloudOSDesktopImage, cloudOSDesktopImageNeedsGrant, cloudOSDesktopImageStartsWindows,
  cloudOSImageUpdateSource, cloudOSPendingRollbackId, cloudOSPublishedSlots, isCloudOSDesktopImageUpdates, isCloudOSDesktopRestoreProgress,
  isCloudOSDesktopSnapshotName, isCloudOSDesktopSnapshotProgress
} from "./simple-types";
import type { CloudOSDesktopImageOperation, CloudOSDesktopRestoreProgress, CloudOSDesktopSnapshot, CloudOSDesktopSnapshotProgress } from "./simple-types";
import type { CloudOSRuntimeApi, CloudOSSystem } from "./types";
import { hasText, isRecord, isUniqueList, maintenanceError, requestMaintenance } from "./maintenance";

type DesktopResult = Awaited<ReturnType<CloudOSRuntimeApi["desktopStatus"]>>;
type DesktopStatus = Extract<DesktopResult, { ok: true }>;
type SystemIdentity = Pick<CloudOSSystem, "id" | "name">;
type Operation = "discover" | "status" | "start" | "mode" | "create" | "rollback" | "image";
type RestoreOperation = "start" | "rollback";

const props = defineProps<{ runtime: CloudOSRuntimeApi; initialSystemId?: string; listImports?: boolean }>();
const emit = defineEmits<{selected: [id: string]; manage: [instanceId: string]}>();
type ImportedSystem = {instanceId: string; name: string; osType: string; version: string};
const imports = shallowRef<ImportedSystem[]>([]);
const importError = ref("");
const inspected = shallowRef<ImportedSystem>();
async function loadImports() {
  try {
    const data = await requestMaintenance("pool-inventory");
    if (!isRecord(data) || data.schemaVersion !== 1 || !isUniqueList(data.systems,
      (item): item is ImportedSystem => isRecord(item) && typeof item.instanceId === "string" && /^[a-f0-9]{32}$/.test(item.instanceId) &&
        hasText(item.name) && hasText(item.osType) && hasText(item.version), item => item.instanceId)) throw new Error("返回的系统列表无效。");
    imports.value = data.systems;
  } catch (cause) { importError.value = maintenanceError(cause); }
}
const systems = shallowRef<SystemIdentity[]>([]);
const systemId = ref("");
const desktop = shallowRef<DesktopStatus>();
const pending = ref<Operation>();
const slowOperation = ref(false);
const error = shallowRef<{ operation: Operation; message: string }>();
const needsCheck = ref(false);
const startRequested = ref(false);
const showImageSettings = ref(false);
const showLan = ref(false);
const resumeLan = shallowRef<CloudOSLanSnapshot>();
const checkingLan = ref(props.runtime.uiMode === "boot-selector");
const portableAction = ref<CloudOSPortableAction>();
const imageNotice = ref("");
const showSnapshots = ref(false);
const snapshotId = ref("");
const snapshotName = ref("");
const composingName = ref(false);
const snapshotCreation = shallowRef<{ name: string; progress?: CloudOSDesktopSnapshotProgress }>();
const createdSnapshot = shallowRef<CloudOSDesktopSnapshot>();
const restoring = shallowRef<{ operation: RestoreOperation; name: string; progress?: CloudOSDesktopRestoreProgress }>();
const rolledBackSnapshot = shallowRef<CloudOSDesktopSnapshot>();
let requestId = 0;
let waitTimer: ReturnType<typeof setTimeout> | undefined;
const waitMs = 30_000;
const imageGrantHint = "请让管理员在本机 root 终端运行对应命令，授权仅可使用一次，有效期为 2 分钟。请勿在界面输入密码。";

const selectedSystem = computed(() => systems.value.find((system) => system.id === systemId.value));
const selectedSnapshot = computed(() => desktop.value?.snapshots.find((snapshot) => snapshot.id === snapshotId.value));
const factoryBaseline = computed(() => desktop.value?.factoryBaseline);
const imageUpdates = computed(() => desktop.value?.imageUpdates);
const imageActions = computed(() => {
  const updates = imageUpdates.value;
  return updates ? (Object.keys(CLOUDOS_DESKTOP_IMAGE_ACTIONS) as CloudOSDesktopImageOperation[])
    .filter((operation) => canRunCloudOSDesktopImage(updates, operation)) : [];
});
const selectedRestorePoint = computed(() => factoryBaseline.value?.id === snapshotId.value ? factoryBaseline.value : selectedSnapshot.value);
const baseline = computed(() => {
  const current = desktop.value;
  if (!current?.baseline) return;
  return current.factoryBaseline?.id === current.baseline ? current.factoryBaseline : current.snapshots.find((snapshot) => snapshot.id === current.baseline);
});
const locked = computed(() => startRequested.value || showLan.value || checkingLan.value || !!portableAction.value || (pending.value !== undefined && pending.value !== "status"));
const canEdit = computed(() => !!desktop.value && !pending.value && !locked.value && !needsCheck.value);
const snapshotBlocked = computed(() => !imageUpdates.value && !factoryBaseline.value && desktop.value?.canSnapshot === false);
const pendingRollbackId = computed(() => desktop.value && cloudOSPendingRollbackId(desktop.value));
const canStart = computed(() => !inspected.value && canEdit.value && desktop.value?.ready === true &&
  (!!imageUpdates.value || desktop.value.mode === "keep" || (!!baseline.value && (desktop.value.canSnapshot || !!factoryBaseline.value))));
const canRecheck = computed(() => !pending.value && !locked.value &&
  (needsCheck.value || desktop.value?.ready === false || snapshotBlocked.value));
const canKeep = computed(() => canEdit.value && !imageUpdates.value && !pendingRollbackId.value && (!factoryBaseline.value || desktop.value?.ready === true));
const canUseSnapshots = computed(() => canEdit.value && !imageUpdates.value && desktop.value?.canSnapshot === true);
const canSelectRestore = computed(() => !imageUpdates.value && (factoryBaseline.value ? canEdit.value && desktop.value?.ready === true : canUseSnapshots.value));
const trimmedSnapshotName = computed(() => snapshotName.value.trim());
const validSnapshotName = computed(() => isCloudOSDesktopSnapshotName(trimmedSnapshotName.value));
const invalidSnapshotName = computed(() => !composingName.value && !!trimmedSnapshotName.value && !validSnapshotName.value);
const canSubmitSnapshot = computed(() => canUseSnapshots.value && !composingName.value && validSnapshotName.value);
const canSetBaseline = computed(() => canSelectRestore.value && !!selectedRestorePoint.value &&
  (desktop.value?.mode !== "restore" || selectedRestorePoint.value.id !== baseline.value?.id));
const canRollback = computed(() => canEdit.value && !imageUpdates.value && !!selectedSnapshot.value &&
  (canUseSnapshots.value || pendingRollbackId.value === selectedSnapshot.value.id));
const snapshotRefusal = computed(() => snapshotBlocked.value && !needsCheck.value ? describeSnapshotRefusal(desktop.value?.reason) : undefined);
const snapshotOnlyBlock = computed(() => !!snapshotRefusal.value && desktop.value?.mode === "keep" && desktop.value.ready);
const statusHint = computed(() => {
  const current = desktop.value;
  if (!current || needsCheck.value || startRequested.value || (snapshotRefusal.value && (showSnapshots.value || snapshotOnlyBlock.value))) return "";
  return snapshotRefusal.value?.reason || current.reason || (current.ready ? "" : "系统暂不可启动。");
});
const pendingText: Record<Exclude<Operation, "create" | "rollback">, string> = {
  discover: "正在查找系统…",
  status: "正在检查系统…",
  start: "正在处理启动请求…",
  mode: "正在保存还原设置…",
  image: "正在处理映像操作…"
};
const snapshotDate = new Intl.DateTimeFormat("zh-CN", { dateStyle: "short", timeStyle: "short" });
const snapshotStages: Record<CloudOSDesktopSnapshotProgress["phase"], string> = {
  capture: "捕获 C: 数据",
  verify: "校验快照数据",
  finalize: "提交快照"
};
const restoreStages: Record<CloudOSDesktopRestoreProgress["phase"], string> = {
  checksum: "校验快照完整性",
  validate: "验证快照内容",
  apply: "核对并恢复 C: 数据",
  flush: "同步磁盘",
  readback: "读回校验",
  boot: "准备交给 Windows"
};
const restoreStatusText = computed(() => {
  const current = restoring.value;
  if (!current) return "";
  const forStartup = current.operation === "start";
  const action = forStartup ? "正在将 C: 还原到" : "回滚 C: 到";
  const stage = current.progress ? restoreStages[current.progress.phase] : forStartup ? "等待本机报告进度" : "等待本机确认或报告进度";
  const handoff = forStartup ? "还原成功后才会交给 Windows。" : "";
  return `${action}「${current.name}」 · ${stage}。${handoff}${slowOperation.value ? "尚未收到最终结果，请勿重复操作或关机。" : ""}`;
});
const windowsExit = "请在 Windows 保存工作后选择「重启」，或按住 Shift 点击「关机」以完全关机；不要使用休眠或快速启动关机。";
const offlineInspection = "请联系管理员脱机检查 C:。";
const readOnlyRecheck = "处理后回到 CloudOS，点击「重新检查」（只读）。";
const legacySnapshotRefusals = new Map([
  ["C: Windows is hibernated or the hibernation header is not verifiably inactive; fully shut down Windows", {
    reason: "C: 的休眠状态未解除或无法确认。",
    nextStep: `${windowsExit}${readOnlyRecheck}若仍无法通过检查，${offlineInspection}`
  }],
  ["C: NTFS journal is dirty, cached for Fast Startup, or unsupported; fully shut down Windows", {
    reason: "C: 的 NTFS 日志未通过检查（可能是快速启动、日志未清理或格式不受支持）。",
    nextStep: `${windowsExit}${readOnlyRecheck}若已完全关机仍被拒绝，${offlineInspection}`
  }],
  ["C: NTFS volume flags indicate a dirty or unsupported state", {
    reason: "C: 的 NTFS 卷标志异常，无法确认卷是否干净或受支持。",
    nextStep: `${offlineInspection}${readOnlyRecheck}`
  }]
]);

function describeSnapshotRefusal(raw?: string): { reason: string; nextStep: string; detail?: string } {
  const detail = raw?.trim();
  const legacy = detail && legacySnapshotRefusals.get(detail);
  if (legacy) return { ...legacy, detail };
  if (detail && /\p{Script=Han}/u.test(detail)) return { reason: detail, nextStep: readOnlyRecheck };
  return { reason: "无法确认 C: 可安全执行快照操作。", nextStep: `${offlineInspection}${readOnlyRecheck}`, detail };
}

function formatDate(value: string): string {
  const timestamp = Date.parse(value);
  return Number.isNaN(timestamp) ? value : snapshotDate.format(timestamp);
}

function snapshotFailure(name: string, message: string, code: unknown): string {
  const diskFull = ["insufficient-space", "disk-full", "ENOSPC", "EDQUOT"].some((candidate) => candidate === code) ||
    /空间不足|no space left|disk quota exceeded|insufficient (?:[^\n]* )?space|repository needs at least .+ free/i.test(message);
  const nextStep = diskFull
    ? "请联系管理员释放快照仓库空间并保留系统所需余量，然后重新检查系统再试。"
    : "请重新检查系统，并确认快照列表后再试；如问题仍在，请联系管理员。";
  return `快照「${name}」创建未确认：${message} ${nextStep}`;
}

function failureMessage(operation: Operation, message: string, code: unknown, imageNeedsGrant: boolean): string {
  if (operation === "image") return imageNeedsGrant ? `${message} 请重新检查映像状态；如需重试，请确认本地授权仍有效。` : `${message} 请重新检查映像状态。`;
  if (operation !== "discover" && (code === "snapshot-blocked" || legacySnapshotRefusals.has(message.trim()))) {
    const refusal = describeSnapshotRefusal(message);
    return `${refusal.reason} ${refusal.nextStep}`;
  }
  return operation === "create" && snapshotCreation.value ? snapshotFailure(snapshotCreation.value.name, message, code) : message;
}

async function run<Result>(operation: Operation, invoke: () => Promise<Result>, apply: (result: Result) => void, imageNeedsGrant = true): Promise<void> {
  const request = ++requestId;
  clearTimeout(waitTimer);
  slowOperation.value = false;
  pending.value = operation;
  error.value = undefined;
  imageNotice.value = "";
  rolledBackSnapshot.value = undefined;
  const isRead = operation === "discover" || operation === "status";
  waitTimer = setTimeout(() => {
    if (request !== requestId) return;
    if (isRead) {
      requestId++;
      pending.value = undefined;
      needsCheck.value = true;
      error.value = { operation, message: "检查系统超时，请重试。" };
    } else {
      slowOperation.value = true;
    }
  }, waitMs);
  try {
    const result = await invoke();
    if (request === requestId) apply(result);
  } catch (cause) {
    if (request !== requestId) return;
    needsCheck.value = true;
    const message = cause instanceof Error && cause.message ? cause.message : "操作未完成，请重新检查系统。";
    error.value = {
      operation,
      message: failureMessage(operation, message, cause instanceof Error ? cause.cause : undefined, imageNeedsGrant)
    };
  } finally {
    if (request === requestId) {
      clearTimeout(waitTimer);
      pending.value = undefined;
      if (operation === "create") snapshotCreation.value = undefined;
      if (operation === "start" || operation === "rollback") restoring.value = undefined;
    }
  }
}

function runDesktop(
  operation: Exclude<Operation, "discover">,
  invoke: (id: string) => Promise<DesktopResult>,
  onSuccess?: (status: DesktopStatus) => void,
  imageNeedsGrant?: boolean
): void {
  const id = systemId.value;
  void run(operation, () => invoke(id), (result) => {
    if (result?.ok === false) {
      if (operation !== "status" && result.errorCode === "cancelled") {
        error.value = { operation, message: result.message };
        return;
      }
      throw new Error(result.message, { cause: result.errorCode });
    }
    if (result?.ok !== true || result.systemId !== id ||
      (result.mode !== "keep" && result.mode !== "restore") || typeof result.baseline !== "string" ||
      typeof result.ready !== "boolean" || typeof result.canSnapshot !== "boolean" ||
      (result.reason !== undefined && typeof result.reason !== "string") || !Array.isArray(result.snapshots) ||
      (result.imageUpdates !== undefined && !isCloudOSDesktopImageUpdates(result.imageUpdates)) ||
      ((operation === "image" || (operation === "start" && imageUpdates.value)) && !result.imageUpdates) ||
      (result.factoryBaseline !== undefined && (!result.factoryBaseline || result.factoryBaseline.id !== CLOUDOS_FACTORY_BASELINE_ID ||
        !isCloudOSDesktopSnapshotName(result.factoryBaseline.name) || result.canSnapshot || result.snapshots.length !== 0 ||
        (!result.imageUpdates && result.baseline !== (result.mode === "restore" ? CLOUDOS_FACTORY_BASELINE_ID : "")))) ||
      !result.snapshots.every((item) => item && typeof item.id === "string" && item.id !== "" &&
        typeof item.name === "string" && typeof item.createdAt === "string")) {
      throw new Error("无法核实所选系统的状态。");
    }
    desktop.value = result;
    needsCheck.value = false;
    if (!selectedRestorePoint.value) snapshotId.value = "";
    onSuccess?.(result);
  }, imageNeedsGrant);
}

function checkDesktop(): void {
  if (!systemId.value || locked.value) return;
  runDesktop("status", (id) => props.runtime.desktopStatus(id));
}

function selectSystem(id: string): void {
  if (locked.value) return;
  const imported = imports.value.find(item => `pool:${item.instanceId}` === id);
  if (imported) {
    inspected.value = imported;
    showImageSettings.value = false;
    showSnapshots.value = false;
    return;
  }
  if ((!inspected.value && id === systemId.value) || !systems.value.some((system) => system.id === id)) return;
  inspected.value = undefined;
  systemId.value = id;
  emit("selected", id);
  desktop.value = undefined;
  showImageSettings.value = false;
  showSnapshots.value = false;
  snapshotId.value = "";
  snapshotName.value = "";
  composingName.value = false;
  createdSnapshot.value = undefined;
  checkDesktop();
}

function discoverSystems(): void {
  void run("discover", () => props.runtime.discover(), (result) => {
    if (!("systems" in result)) throw new Error(result.message);
    systems.value = result.systems.map(({ id, name }) => ({ id, name }));
    needsCheck.value = false;
    const initial = systems.value.find(system => system.id === props.initialSystemId);
    if (initial || (!props.initialSystemId && systems.value.length === 1)) {
      systemId.value = (initial ?? systems.value[0]).id;
      runDesktop("status", (id) => props.runtime.desktopStatus(id));
    }
  });
}

function recheck(): void {
  if (!canRecheck.value) return;
  if (systemId.value) checkDesktop();
  else discoverSystems();
}

function startDesktop(): void {
  if (!canStart.value) return;
  const acceptStart = (result: DesktopStatus): void => {
    startRequested.value = result.ready && (!!result.imageUpdates || result.mode === "keep" || !!baseline.value);
  };
  const snapshot = !imageUpdates.value && desktop.value?.mode === "restore" ? baseline.value : undefined;
  if (snapshot) {
    runRestore("start", snapshot, (id, onProgress) => props.runtime.desktopStart(id, onProgress), acceptStart);
  } else {
    runDesktop("start", (id) => props.runtime.desktopStart(id), acceptStart);
  }
}

function runImage(operation: CloudOSDesktopImageOperation): void {
  const updates = imageUpdates.value;
  if (!canEdit.value || !updates || !imageActions.value.includes(operation)) return;
  runDesktop("image", (id) => props.runtime.desktopImage(id, operation), (result) => {
    if (cloudOSDesktopImageStartsWindows(operation)) {
      startRequested.value = true;
    } else {
      const action = operation === "rollback" ? "切换默认启动" : CLOUDOS_DESKTOP_IMAGE_ACTIONS[operation];
      imageNotice.value = `${action}已完成。默认启动：${result.imageUpdates?.version}。`;
    }
  }, cloudOSDesktopImageNeedsGrant(updates, operation));
}

function openPortable(action: CloudOSPortableAction): void {
  if (!canEdit.value || !imageUpdates.value) return;
  imageNotice.value = "";
  portableAction.value = action;
}

function closePortable(recheck: boolean): void {
  portableAction.value = undefined;
  if (recheck) checkDesktop();
}

function closeLan(recheck: boolean): void {
  showLan.value = false;
  resumeLan.value = undefined;
  if (recheck) {
    desktop.value = undefined;
    systemId.value = "";
    discoverSystems();
  }
}

function keepChanges(): void {
  if (!canKeep.value || desktop.value?.mode === "keep") return;
  runDesktop("mode", (id) => props.runtime.desktopMode(id, "keep"));
}

function setBaseline(): void {
  const point = selectedRestorePoint.value;
  if (!canSetBaseline.value || !point) return;
  runDesktop("mode", (id) => props.runtime.desktopMode(id, "restore", point.id));
}

function createSnapshot(): void {
  if (!canSubmitSnapshot.value) return;
  const name = trimmedSnapshotName.value;
  const previousIds = new Set(desktop.value?.snapshots.map(({ id }) => id));
  snapshotCreation.value = { name };
  createdSnapshot.value = undefined;
  runDesktop("create", (id) => {
    const request = requestId;
    return props.runtime.desktopCreate(id, name, (progress) => {
      if (request === requestId && pending.value === "create" && isCloudOSDesktopSnapshotProgress(progress)) {
        snapshotCreation.value = { name, progress };
      }
    });
  }, (result) => {
    const created = result.snapshots.find((snapshot) => snapshot.name === name && !previousIds.has(snapshot.id));
    if (!created) throw new Error("本机未返回所请求的快照。");
    createdSnapshot.value = created;
    snapshotName.value = "";
  });
}

function toggleSnapshots(): void {
  if (showSnapshots.value) composingName.value = false;
  showSnapshots.value = !showSnapshots.value;
}

function runRestore(
  operation: RestoreOperation,
  point: Pick<CloudOSDesktopSnapshot, "name">,
  invoke: (id: string, onProgress: (progress: CloudOSDesktopRestoreProgress) => void) => Promise<DesktopResult>,
  onSuccess: (status: DesktopStatus) => void
): void {
  const current = { operation, name: point.name };
  restoring.value = current;
  runDesktop(operation, (id) => {
    const request = requestId;
    return invoke(id, (progress) => {
      if (request === requestId && pending.value === operation && isCloudOSDesktopRestoreProgress(progress, operation === "start")) {
        restoring.value = { ...current, progress };
      }
    });
  }, onSuccess);
}

function rollbackSnapshot(): void {
  const snapshot = selectedSnapshot.value;
  if (!canRollback.value || !snapshot) return;
  runRestore("rollback", snapshot, (id, onProgress) => props.runtime.desktopRollback(id, snapshot.id, onProgress), (result) => {
    if (result.baseline !== snapshot.id || !result.snapshots.some(({ id }) => id === snapshot.id)) {
      throw new Error("未能确认所选快照已回滚，请重新检查。");
    }
    rolledBackSnapshot.value = snapshot;
  });
}

onMounted(async () => {
  discoverSystems();
  if (props.listImports) void loadImports();
  if (!checkingLan.value) return;
  try {
    const state = await props.runtime.desktopLan("status", {});
    if (state.ok && (state.result.role !== "off" || state.result.phase === "registering")) {
      resumeLan.value = state.result;
      showImageSettings.value = true;
      showLan.value = true;
    }
  } catch {
    return;
  } finally {
    checkingLan.value = false;
  }
});
onBeforeUnmount(() => {
  requestId++;
  clearTimeout(waitTimer);
});
</script>

<template>
  <main class="simple-desktop">
    <section class="desktop-panel" aria-labelledby="desktop-title">
      <header>
        <p class="eyebrow">CloudOS</p>
        <h1 id="desktop-title">{{ inspected?.name ?? selectedSystem?.name ?? "启动桌面" }}</h1>
      </header>

      <select
        v-if="systems.length > 1 || imports.length"
        :value="inspected ? `pool:${inspected.instanceId}` : systemId"
        :disabled="locked"
        aria-label="选择系统"
        @change="selectSystem(($event.target as HTMLSelectElement).value)"
      >
        <option value="" disabled>请选择系统</option>
        <option v-for="system in systems" :key="system.id" :value="system.id">{{ system.name }}</option>
        <option v-for="item in imports" :key="`pool:${item.instanceId}`" :value="`pool:${item.instanceId}`">{{ item.name }} · {{ item.version }} · {{item.instanceId.slice(-8)}}</option>
      </select>

      <button class="start" type="button" data-action="start" :disabled="!canStart" @click="startDesktop">启动系统</button>
      <p v-if="importError" class="error" role="alert">无法读取已导入的系统：{{ importError }}</p>
      <template v-if="inspected"><p class="hint">{{ inspected.osType }} · {{ inspected.version }} · 尚未配置独立原生引导，不能启动。</p>
        <button type="button" @click="emit('manage',inspected.instanceId)">管理此系统</button>
      </template>
      <template v-else>
      <p v-if="imageUpdates" class="hint">还原至：{{ imageUpdates.version }} · C: 更改仅本次有效，个人数据盘不受影响。</p>

      <DesktopOperationProgress v-if="restoring?.operation === 'start'" status-id="desktop-restore-status" :progress="restoring.progress" class="progress-feedback">
        {{ restoreStatusText }}
      </DesktopOperationProgress>
      <p v-else-if="pending && pending !== 'create' && pending !== 'rollback'" class="hint" role="status">
        {{ pendingText[pending] }}{{ slowOperation ? "本机尚未返回结果，请勿重复操作。" : "" }}
      </p>
      <p v-else-if="startRequested" class="hint" role="status">已提交启动请求，请等待系统切换。</p>
      <p v-else-if="imageNotice" class="hint" role="status">{{ imageNotice }}</p>
      <p v-if="error && (error.operation !== 'create' || !showSnapshots)" class="error" role="alert">{{ error.message }}</p>
      <p v-if="statusHint" class="hint">{{ statusHint }}</p>
      <p v-else-if="!systems.length && !pending && !error" class="hint">未找到本地系统。</p>
      <button v-if="canRecheck" type="button" data-action="retry" @click="recheck">
        重新检查
      </button>

      <div v-if="!startRequested" class="desktop-settings">
        <button type="button" data-action="image-settings" :aria-expanded="showImageSettings" :disabled="!!pending || !!portableAction || showLan || checkingLan"
          :aria-controls="showImageSettings ? 'desktop-images' : undefined" @click="showImageSettings = !showImageSettings">
          映像管理
        </button>
        <section v-if="showImageSettings" id="desktop-images" class="snapshots" aria-labelledby="images-title">
          <h2 id="images-title">映像管理</h2>
          <LanTransferPanel v-if="showLan" :runtime="runtime" :initial-state="resumeLan" @close="closeLan" />
          <button v-else type="button" data-action="image-lan" :disabled="!!pending || !!portableAction" @click="showLan = true">局域网同传</button>
          <div v-if="imageUpdates && !showLan" class="desktop-settings">
          <ul class="image-slots" aria-label="已发布还原点">
            <li v-for="slot in cloudOSPublishedSlots(imageUpdates)" :key="slot">
              {{ slot === "V1" && imageUpdates.publishedRevision ? formatLanRevision(imageUpdates.publishedRevision) : slot }} ·
              {{ slot === "V0" ? "出厂母版" : imageUpdates.publishedRevision ? "最新已发布更新" : "最新已发布更新（旧版／待比对）" }}<strong v-if="slot === imageUpdates.version"> · 默认启动</strong>
              <small v-if="slot === 'V1' && imageUpdates.publishedReleaseId" class="hint image-release-id">发布 ID：<code>{{ imageUpdates.publishedReleaseId }}</code></small>
            </li>
          </ul>
          <p class="hint">{{ imageUpdates.draft ? "有未发布的更新草稿。正常启动仍使用已发布映像。" : `没有更新草稿。更新映像会从 ${cloudOSImageUpdateSource(imageUpdates)} 创建独立草稿。` }}</p>
          <p class="hint" id="image-authorization">{{ imageUpdates.debugNoGrant ? "核对操作影响后，请在本机确认。" :
            imageUpdates.updateWorkflowNoGrant ? "更新、继续更新、发布和放弃更新无需一次性授权。" : imageGrantHint }}</p>
          <ul class="image-actions" aria-describedby="image-authorization">
            <li v-for="operation in imageActions" :key="operation">
              <button type="button" :data-action="`image-${operation}`" :disabled="!canEdit"
                :aria-describedby="operation === 'rollback' && imageUpdates.updateWorkflowNoGrant && !imageUpdates.debugNoGrant ? 'image-rollback-authorization' : undefined"
                @click="runImage(operation)">
                {{ operation === "rollback" ? `切换到 ${imageUpdates.previous}` : CLOUDOS_DESKTOP_IMAGE_ACTIONS[operation] }}
              </button>
              <template v-if="cloudOSDesktopImageNeedsGrant(imageUpdates, operation)">
                <code class="hint">cloudos-image-authorize {{ systemId }} {{ operation }}</code>
                <span v-if="operation === 'rollback' && imageUpdates.updateWorkflowNoGrant" id="image-rollback-authorization" class="hint">{{ imageGrantHint }}</span>
              </template>
            </li>
          </ul>
          <div v-if="!portableAction" class="mode-buttons" aria-label="移动盘映像" role="group">
            <button v-for="(title, action) in CLOUDOS_PORTABLE_ACTIONS" :key="action" type="button" :data-action="`image-${action}`" :disabled="!canEdit" @click="openPortable(action)">{{ title }}</button>
          </div>
          <PortableImagePanel v-else :action="portableAction" :runtime="runtime" :system-id="systemId" :system-name="selectedSystem?.name ?? systemId" :updates="imageUpdates" @close="closePortable" />
          </div>
        </section>
      </div>

      <div v-if="desktop && !imageUpdates && !startRequested && !showLan" class="desktop-settings">
        <div class="settings-row">
          <div class="mode-buttons" role="group" aria-label="启动模式" aria-describedby="mode-hint">
            <button type="button" data-action="mode-keep" :aria-pressed="desktop.mode === 'keep'" :disabled="!canKeep" @click="keepChanges">
              不还原
            </button>
            <button
              type="button"
              data-action="mode-restore"
              :aria-pressed="desktop.mode === 'restore'"
              :disabled="!canSelectRestore"
              @click="showSnapshots = true"
            >
              还原
            </button>
          </div>
          <button type="button" data-action="snapshots" :aria-controls="showSnapshots ? 'desktop-snapshots' : undefined" :aria-expanded="showSnapshots" :disabled="!!pending" @click="toggleSnapshots">
            {{ factoryBaseline ? "还原基线" : "快照管理" }}
          </button>
        </div>
        <p id="mode-hint" class="hint">
          {{ desktop.mode === "keep" ? "下次启动保留 C: 的更改。" : factoryBaseline ? "每次启动前将 C: 恢复到出厂基线。" : "每次启动前将 C: 恢复到基准快照。" }} 个人数据盘不受影响。
        </p>
        <p v-if="desktop.mode === 'restore' && !baseline" class="error" role="alert">还原模式缺少可用基准，请在快照管理中选择快照。</p>

        <p v-if="!showSnapshots && snapshotOnlyBlock" class="hint">
          快照操作暂不可用，不影响「不还原」启动。
        </p>

        <section v-if="showSnapshots && factoryBaseline" id="desktop-snapshots" class="snapshots" aria-labelledby="snapshots-title">
          <h2 id="snapshots-title">还原基线</h2>
          <label class="snapshot">
            <input v-model="snapshotId" type="radio" name="desktop-snapshot" :value="factoryBaseline.id" :disabled="!!pending" />
            <span class="snapshot-title">{{ factoryBaseline.name }} <small>不可变</small></span>
          </label>
          <p class="hint">此桌面不支持创建快照。保存还原设置不会立即改动 C:，仅在启动时生效。</p>
          <button type="button" data-action="set-baseline" :disabled="!canSetBaseline" @click="setBaseline">设为基准并启用还原</button>
        </section>
        <section v-else-if="showSnapshots" id="desktop-snapshots" class="snapshots" aria-labelledby="snapshots-title">
          <h2 id="snapshots-title">快照管理</h2>
          <p class="hint">快照只记录 C:。设置还原基准不会立即回滚系统。</p>
          <div v-if="snapshotRefusal" id="snapshot-availability" class="snapshot-refusal hint">
            <p v-if="pendingRollbackId">暂不能创建快照或设置还原基准。</p>
            <p v-else>暂不能创建快照、设置还原基准或回滚。{{ snapshotOnlyBlock ? "不影响「不还原」启动。" : "" }}</p>
            <p>{{ snapshotRefusal.reason }}</p>
            <p v-if="!pendingRollbackId">{{ snapshotRefusal.nextStep }}</p>
            <details v-if="snapshotRefusal.detail">
              <summary>查看技术详情</summary>
              <p class="diagnostic">{{ snapshotRefusal.detail }}</p>
            </details>
          </div>
          <form class="settings-row" @submit.prevent="createSnapshot">
            <input
              v-model="snapshotName"
              type="text"
              aria-label="快照名称"
              placeholder="快照名称"
              :aria-invalid="invalidSnapshotName || undefined"
              :aria-describedby="invalidSnapshotName ? 'snapshot-name-help' : undefined"
              :disabled="!canUseSnapshots"
              @compositionstart="composingName = true"
              @compositionend="composingName = false"
              @change="composingName = false"
            />
            <button type="submit" data-action="create-snapshot" :aria-describedby="snapshotRefusal ? 'snapshot-availability' : undefined" :disabled="!canSubmitSnapshot">
              创建快照
            </button>
          </form>
          <p v-if="invalidSnapshotName" id="snapshot-name-help" class="hint">请输入 1–64 个字符，名称不能包含控制字符。</p>
          <DesktopOperationProgress v-if="snapshotCreation" status-id="snapshot-create-status" :progress="snapshotCreation.progress" class="progress-feedback">
            正在创建 C: 快照「{{ snapshotCreation.name }}」 ·
            {{ snapshotCreation.progress ? snapshotStages[snapshotCreation.progress.phase] : "正在等待本机报告进度" }}。
            {{ slowOperation ? "尚未收到最终结果，请勿关机或重复操作。" : "" }}
          </DesktopOperationProgress>
          <p v-else-if="error?.operation === 'create'" class="error" role="alert">{{ error.message }}</p>
          <p v-else-if="createdSnapshot && !pending && !rolledBackSnapshot" id="snapshot-create-status" class="progress-feedback" role="status">
            已创建快照「{{ createdSnapshot.name }}」 · <time :datetime="createdSnapshot.createdAt">{{ formatDate(createdSnapshot.createdAt) }}</time>
          </p>
          <p v-if="!desktop.snapshots.length" class="hint">暂无快照</p>
          <ul v-else class="snapshot-list" aria-label="C: 快照">
            <li v-for="snapshot in desktop.snapshots" :key="snapshot.id" :data-baseline="snapshot.id === baseline?.id">
              <label class="snapshot">
                <input v-model="snapshotId" type="radio" name="desktop-snapshot" :value="snapshot.id" :disabled="!!pending" />
                <span class="snapshot-title">{{ snapshot.name }} <small v-if="snapshot.id === baseline?.id">基准</small></span>
                <time class="hint" :datetime="snapshot.createdAt">{{ formatDate(snapshot.createdAt) }}</time>
              </label>
            </li>
          </ul>
          <p v-if="canUseSnapshots" class="hint">选择快照后，可将它设为每次启动前使用的还原基准。</p>
          <button type="button" data-action="set-baseline" :disabled="!canSetBaseline" @click="setBaseline">
            {{ desktop.mode === "restore" ? "设为还原基准" : "设为基准并启用还原" }}
          </button>
          <div class="rollback">
            <p id="rollback-hint" class="hint">手动回滚只恢复 C:，所选快照之后的 C: 更改将丢失。个人数据盘不受影响。系统会另行确认。</p>
            <button type="button" data-action="rollback" aria-describedby="rollback-hint" :disabled="!canRollback" @click="rollbackSnapshot">
              回滚到所选快照
            </button>
            <DesktopOperationProgress v-if="restoring?.operation === 'rollback'" status-id="desktop-restore-status" :progress="restoring.progress" class="progress-feedback">
              {{ restoreStatusText }}
            </DesktopOperationProgress>
            <p v-else-if="rolledBackSnapshot" class="progress-feedback" role="status">已回滚 C: 到「{{ rolledBackSnapshot.name }}」。</p>
          </div>
        </section>
      </div>
      </template>
    </section>
  </main>
</template>

<style scoped>
.simple-desktop {
  --ink: #182b38;
  --muted: #4e6473;
  --accent: #175774;
  --line: #cad7e0;
  display: grid;
  min-height: 100vh;
  place-items: center;
  padding: clamp(1rem, 4vw, 4rem);
  box-sizing: border-box;
  color: var(--ink);
  background: #f2f6f9;
  line-height: 1.5;
}

.desktop-panel {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 1rem;
  width: min(100%, 34rem);
  padding: clamp(1.25rem, 4vw, 2.5rem);
  box-sizing: border-box;
  border: 1px solid var(--line);
  border-radius: 1.25rem;
  background: #fff;
}

h1, h2, p { margin: 0; }
h1 { font-size: clamp(1.6rem, 4vw, 2.4rem); overflow-wrap: anywhere; }
h2 { font-size: 1.15rem; }
.eyebrow { margin-bottom: 0.25rem; color: var(--accent); font-weight: 650; letter-spacing: 0.08em; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.error { color: #9c2626; overflow-wrap: anywhere; }

button, select, input[type="text"] {
  min-height: 2.75rem;
  padding: 0.5rem 0.75rem;
  border: 1px solid var(--line);
  border-radius: 0.5rem;
  color: inherit;
  background: #fff;
  font: inherit;
}

button:not(:disabled) { cursor: pointer; }
button:disabled, select:disabled, input:disabled { opacity: 0.55; }
:is(button, select, input):focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.start { min-height: 3.25rem; background: var(--accent); color: #fff; font-size: 1.15rem; font-weight: 650; }

.desktop-settings, .snapshots, .rollback { display: grid; gap: 0.75rem; }
.image-actions { display: grid; gap: 0.5rem; margin: 0; padding: 0; list-style: none; }
.image-actions li { display: flex; flex-wrap: wrap; align-items: center; gap: 0.25rem 0.5rem; }
.image-actions code { max-width: 100%; }
.image-slots { margin: 0; padding-left: 1.25rem; color: var(--muted); }
.image-slots strong { color: var(--accent); }
.snapshot-refusal { display: grid; gap: 0.375rem; }
.diagnostic { white-space: pre-wrap; }
.settings-row, .mode-buttons { display: flex; flex-wrap: wrap; gap: 0.5rem; }
.settings-row { justify-content: space-between; }
.settings-row input { flex: 1 1 10rem; min-width: 0; }
.mode-buttons button[aria-pressed="true"] { border-color: var(--accent); background: #e8f3f8; color: var(--accent); }
.snapshots, .rollback { padding-top: 0.75rem; border-top: 1px solid var(--line); }
.image-release-id { display: block; overflow-wrap: anywhere; }
.progress-feedback { padding: 0.75rem; border-radius: 0.5rem; background: #e8f3f8; overflow-wrap: anywhere; }
.snapshot-list { display: grid; gap: 0.375rem; max-height: 13rem; overflow: auto; margin: 0; padding: 0; list-style: none; }
.snapshot { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 0 0.5rem; padding: 0.5rem; border-radius: 0.5rem; background: #f2f6f9; }
.snapshot input { grid-row: span 2; align-self: center; margin: 0; }
.snapshot-title { overflow-wrap: anywhere; }
.snapshot small { margin-left: 0.25rem; color: var(--accent); font-weight: 650; }
.snapshot time { grid-column: 2; font-size: 0.85rem; }
.rollback button { color: #9c2626; }
</style>
