<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from "vue";
import { AppstoreOutlined, CodeOutlined, DeleteOutlined, DesktopOutlined, EditOutlined, HddOutlined, ImportOutlined, PlusOutlined, PoweroffOutlined, SaveOutlined, WindowsOutlined } from "@ant-design/icons-vue";
import {
  Alert as AAlert, Button as AButton, Card as ACard, Checkbox as ACheckbox, Col as ACol, ConfigProvider as AConfigProvider, Descriptions as ADescriptions, DescriptionsItem as ADescriptionsItem,
  Dropdown as ADropdown, Empty as AEmpty, Input as AInput, Menu as AMenu, MenuItem as AMenuItem, Modal as AModal,
  Radio as ARadio, RadioGroup as ARadioGroup, Row as ARow, Space as ASpace, Spin as ASpin, Tag as ATag
} from "ant-design-vue";
import AddSystemPanel from "./AddSystemPanel.vue";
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
import type { CloudOSDesktopImageOperation, CloudOSDesktopRestoreProgress, CloudOSDesktopSnapshot, CloudOSDesktopSnapshotProgress, CloudOSImageSlot } from "./simple-types";
import type { CloudOSRuntimeApi, CloudOSSystem } from "./types";
import { hasText, isRecord, isUniqueList, maintenanceError, requestMaintenance } from "./maintenance";

type DesktopResult = Awaited<ReturnType<CloudOSRuntimeApi["desktopStatus"]>>;
type DesktopStatus = Extract<DesktopResult, { ok: true }>;
type SystemIdentity = Pick<CloudOSSystem, "id" | "name" | "osType" | "version">;
type Operation = "discover" | "status" | "start" | "mode" | "create" | "rollback" | "image";
type RestoreOperation = "start" | "rollback";

const props = defineProps<{ runtime: CloudOSRuntimeApi; initialSystemId?: string; listImports?: boolean; canAdd?: boolean; canRename?: boolean; canDelete?: boolean; canRenameSystem?: boolean; canRecover?: boolean }>();
const addOpen = ref(false);
const addNotice = ref("");
function systemAdded(name: string): void {
  addOpen.value = false;
  addNotice.value = "已导入 " + name + "。新导入的映像尚未验证原生启动，可在系统选单中查看。";
  if (props.listImports) void loadImports();
}
const emit = defineEmits<{selected: [id: string]}>();
type ImportedSystem = {instanceId: string; name: string; osType: string; version: string; defaultSlot?: "V0" | "V1"};
const imports = shallowRef<ImportedSystem[]>([]);
const importError = ref("");
const inspected = shallowRef<ImportedSystem>();
const editName = ref("");
const confirmDelete = ref(false);
const instanceBusy = ref<"rename" | "delete">();
const instanceError = ref("");
const instanceNotice = ref("");
const trimmedEditName = computed(() => editName.value.trim());
const renameTarget = computed(() => inspected.value
  ? (props.canRename ? { kind: "pool" as const, id: inspected.value.instanceId, name: inspected.value.name } : undefined)
  : (props.canRenameSystem && selectedSystem.value ? { kind: "system" as const, id: selectedSystem.value.id, name: selectedSystem.value.name } : undefined));
const canSaveName = computed(() => !!renameTarget.value && !instanceBusy.value && !!trimmedEditName.value && trimmedEditName.value !== renameTarget.value.name);
const canDeleteInstance = computed(() => !!props.canDelete && !!inspected.value && !instanceBusy.value && confirmDelete.value);
function resetInstanceForm(item?: { name: string }): void {
  editName.value = item?.name ?? "";
  confirmDelete.value = false;
  instanceBusy.value = undefined;
  instanceError.value = "";
  instanceNotice.value = "";
}
async function renameInstance(): Promise<void> {
  const target = renameTarget.value;
  if (!target || !canSaveName.value) return;
  const name = trimmedEditName.value;
  instanceBusy.value = "rename";
  instanceError.value = "";
  instanceNotice.value = "";
  try {
    if (target.kind === "pool") {
      await requestMaintenance("pool-rename", { instanceId: target.id, name });
      await loadImports();
      const refreshed = imports.value.find((item) => item.instanceId === target.id);
      const current = inspected.value;
      inspected.value = refreshed ?? (current ? { ...current, name } : undefined);
    } else {
      await requestMaintenance("factory-rename", { systemId: target.id, name });
      systems.value = systems.value.map((system) => system.id === target.id ? { ...system, name } : system);
    }
    editName.value = name;
    instanceNotice.value = "名称已更新为 " + name + "。";
  } catch (cause) { instanceError.value = maintenanceError(cause); }
  finally { instanceBusy.value = undefined; }
}
async function deleteInstance(): Promise<void> {
  const target = inspected.value;
  if (!target || !canDeleteInstance.value) return;
  instanceBusy.value = "delete";
  instanceError.value = "";
  instanceNotice.value = "";
  try {
    await requestMaintenance("pool-delete", { instanceId: target.instanceId });
    await loadImports();
    inspected.value = undefined;
    panelOpen.value = false;
    addNotice.value = "已删除系统 " + target.name + "。";
    resetInstanceForm();
  } catch (cause) { instanceError.value = maintenanceError(cause); instanceBusy.value = undefined; }
}
type PendingOperation = { kind: "enroll" | "delete"; instanceId: string };
function validPending(value: unknown): value is PendingOperation {
  return isRecord(value) && (value.kind === "enroll" || value.kind === "delete") &&
    typeof value.instanceId === "string" && /^[a-f0-9]{32}$/.test(value.instanceId);
}
const pendingOperation = ref<PendingOperation>();
const confirmRecovery = ref(false);
const recovering = ref(false);
const recoverError = ref("");
const recoverNotice = ref("");
async function recoverPending(): Promise<void> {
  const pending = pendingOperation.value;
  if (!props.canRecover || !pending || !confirmRecovery.value || recovering.value) return;
  recovering.value = true;
  recoverError.value = "";
  try {
    const data = await requestMaintenance("pool-recover", { kind: pending.kind, instanceId: pending.instanceId });
    if (!isRecord(data) || data.schemaVersion !== 1 || data.pendingOperation !== undefined) throw new Error("实例目录回执无效。");
    pendingOperation.value = undefined;
    confirmRecovery.value = false;
    recoverNotice.value = "已完成未决事务。";
    await loadImports();
  } catch (cause) { recoverError.value = maintenanceError(cause); }
  finally { recovering.value = false; }
}
async function loadImports() {
  try {
    const data = await requestMaintenance("pool-inventory");
    if (isRecord(data) && data.pendingOperation !== undefined && !validPending(data.pendingOperation)) throw new Error("返回的系统列表无效。");
    pendingOperation.value = isRecord(data) && validPending(data.pendingOperation) ? data.pendingOperation : undefined;
    if (!isRecord(data) || data.schemaVersion !== 1 || !isUniqueList(data.systems,
      (item): item is ImportedSystem => isRecord(item) && typeof item.instanceId === "string" && /^[a-f0-9]{32}$/.test(item.instanceId) &&
        hasText(item.name) && hasText(item.osType) && hasText(item.version) &&
        (item.defaultSlot === undefined || item.defaultSlot === "V0" || item.defaultSlot === "V1"), item => item.instanceId)) throw new Error("返回的系统列表无效。");
    imports.value = [...data.systems];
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

type SystemCard = { value: string; name: string; osType: string; version?: string; imported: boolean };
const osTypeLabels: Record<string, string> = { windows: "Windows", linux: "Linux", other: "其他" };
const osTypeIcons = { windows: WindowsOutlined, linux: CodeOutlined, other: HddOutlined } as const;
function osTypeLabel(osType: string): string { return osTypeLabels[osType.toLowerCase()] ?? osType; }
function osTypeIcon(osType: string) { return osTypeIcons[osType.toLowerCase() as keyof typeof osTypeIcons] ?? DesktopOutlined; }
const systemCards = computed<SystemCard[]>(() => [
  ...systems.value.map((system) => ({ value: system.id, name: system.name, osType: system.osType, version: system.version, imported: false })),
  ...imports.value.map((item) => ({ value: `pool:${item.instanceId}`, name: item.name, osType: item.osType, version: item.version, imported: true }))
]);
const selectedValue = computed(() => inspected.value ? `pool:${inspected.value.instanceId}` : systemId.value);
const showGrid = computed(() => systems.value.length > 0 || imports.value.length > 0);
const selectedSystem = computed(() => systems.value.find((system) => system.id === systemId.value));
const selectedSnapshot = computed(() => desktop.value?.snapshots.find((snapshot) => snapshot.id === snapshotId.value));
const factoryBaseline = computed(() => desktop.value?.factoryBaseline);
const imageUpdates = computed(() => desktop.value?.imageUpdates);
const imageActions = computed(() => {
  const updates = imageUpdates.value;
  return updates ? (Object.keys(CLOUDOS_DESKTOP_IMAGE_ACTIONS) as CloudOSDesktopImageOperation[])
    .filter((operation) => canRunCloudOSDesktopImage(updates, operation)) : [];
});
const imageSlotChoice = ref<CloudOSImageSlot>();
const selectedImageSlot = computed(() => imageSlotChoice.value ?? imageUpdates.value?.version);
function imageSlotLabel(slot: CloudOSImageSlot): string {
  const updates = imageUpdates.value;
  if (slot === "V0") return "V0 · 出厂母版";
  if (updates?.publishedRevision) return `${formatLanRevision(updates.publishedRevision)} · 最新已发布更新`;
  return "V1 · 最新已发布更新（旧版／待比对）";
}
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
const canSwitchImageSlot = computed(() => canEdit.value && !!imageUpdates.value && imageActions.value.includes("rollback") &&
  !!selectedImageSlot.value && selectedImageSlot.value !== imageUpdates.value.version);
function switchImageSlot(): void {
  if (!canSwitchImageSlot.value) return;
  imageSlotChoice.value = undefined;
  runImage("rollback");
}
const imageModeHint = computed(() => {
  const updates = imageUpdates.value;
  if (!updates) return "";
  return updates.draft
    ? "不还原（映像更新模式）：下次启动保留 C: 的更改；完成更改后请选择「还原」，在弹出的「合并映像」中发布为新基线或放弃更改。"
    : `还原：每次启动前将 C: 恢复到默认基线 ${imageSlotLabel(updates.version)}。如需安装软件或修改系统，请选择「不还原」进入映像更新模式。`;
});
const canImageKeep = computed(() => !!imageUpdates.value && !imageUpdates.value.draft && canEdit.value && imageActions.value.includes("update"));
const canImageRestore = computed(() => !!imageUpdates.value && imageUpdates.value.draft && canEdit.value &&
  (imageActions.value.includes("publish") || imageActions.value.includes("discard")));
function imageKeepChanges(): void {
  if (!canImageKeep.value) return;
  panelOpen.value = false;
  mergeOpen.value = false;
  updateModeOpen.value = true;
}
function imageSelectRestore(): void {
  if (!canImageRestore.value) return;
  panelOpen.value = false;
  updateModeOpen.value = false;
  mergeOpen.value = true;
}
const autoStartId = ref("");
function cardCanStart(card: SystemCard): boolean {
  if (card.imported || locked.value) return false;
  return card.value === systemId.value && !inspected.value ? canStart.value : systems.value.some((system) => system.id === card.value);
}
function startCard(card: SystemCard): void {
  if (!cardCanStart(card)) return;
  if (card.value === systemId.value && !inspected.value) { startDesktop(); return; }
  autoStartId.value = card.value;
  selectSystem(card.value);
}
const panelOpen = ref(!!props.initialSystemId);
type PanelSection = "info" | "boot" | "snapshots" | "images";
const dialogSection = ref<PanelSection>("boot");
const dialogTitle = computed(() => {
  const name = inspected.value?.name ?? selectedSystem.value?.name ?? "";
  const label = { info: "系统信息", boot: "切换还原", snapshots: factoryBaseline.value ? "还原基线" : "快照管理", images: "网络同传" }[dialogSection.value];
  return name ? `${name} · ${label}` : label;
});
const cardMenu = computed(() => [
  { key: "info", label: "查看信息" },
  { key: "boot", label: "切换还原" },
  { key: "snapshots", label: factoryBaseline.value ? "还原基线" : "快照管理" },
  { key: "images", label: "网络同传" },
  { key: "update-mode", label: "进入映像更新模式" },
  { key: "merge", label: "合并映像" }
] as { key: PanelSection | "update-mode" | "merge"; label: string }[]);
const panelImageActions = computed(() => showGrid.value ? imageActions.value.filter((operation) => operation !== "publish" && operation !== "discard") : imageActions.value);
const mergeOpen = ref(false);
const mergeKind = computed<"publish" | "snapshot" | undefined>(() => {
  if (inspected.value || !desktop.value) return undefined;
  if (imageUpdates.value) return imageActions.value.includes("publish") ? "publish" : undefined;
  return desktop.value.mode === "keep" && canUseSnapshots.value ? "snapshot" : undefined;
});
const canMerge = computed(() => !!mergeKind.value && canEdit.value);
const discardTarget = computed(() => baseline.value ?? desktop.value?.snapshots.slice().sort((left, right) => right.createdAt.localeCompare(left.createdAt))[0]);
const canDiscardMerge = computed(() => canEdit.value && (mergeKind.value === "publish" ? imageActions.value.includes("discard") : mergeKind.value === "snapshot" && !!discardTarget.value));
const mergeVersions = computed(() => {
  const updates = imageUpdates.value;
  if (updates) {
    const current = updates.publishedRevision ? formatLanRevision(updates.publishedRevision) : updates.version;
    const next = updates.publishedRevision ? formatLanRevision(updates.publishedRevision + 1) : "V1 r1";
    return { before: current + "（当前默认启动）", after: next + "（新的还原基线）", discard: current + "（保持不变，草稿内容丢弃）" };
  }
  const point = baseline.value;
  const target = discardTarget.value;
  const before = point ? "快照「" + point.name + "」（当前还原基准）" : "未设置还原基准（映像更新模式）";
  return { before, after: "新快照（以合并时间命名，设为还原基准）", discard: target ? "快照「" + target.name + "」（下次启动还原到此，未保存的更改丢弃）" : "无可用快照，无法放弃合并" };
});
function openMerge(card: SystemCard): void {
  autoStartId.value = "";
  if (card.value !== selectedValue.value) selectSystem(card.value);
  if (card.value !== selectedValue.value) return;
  panelOpen.value = false;
  updateModeOpen.value = false;
  mergeOpen.value = true;
}
function confirmMerge(): void {
  const kind = mergeKind.value;
  mergeOpen.value = false;
  if (!kind || !canMerge.value) return;
  if (kind === "publish") { runImage("publish"); return; }
  const now = new Date();
  const pad = (value: number) => String(value).padStart(2, "0");
  const name = "合并 " + [now.getFullYear(), pad(now.getMonth() + 1), pad(now.getDate())].join("-") + " " + pad(now.getHours()) + ":" + pad(now.getMinutes());
  const previousIds = new Set(desktop.value?.snapshots.map(({ id }) => id));
  snapshotCreation.value = { name };
  createdSnapshot.value = undefined;
  runDesktop("create", (id) => props.runtime.desktopCreate(id, name, (progress) => {
    if (pending.value === "create" && isCloudOSDesktopSnapshotProgress(progress)) snapshotCreation.value = { name, progress };
  }), (result) => {
    snapshotCreation.value = undefined;
    const created = result.snapshots.find((snapshot) => snapshot.name === name && !previousIds.has(snapshot.id));
    if (!created) throw new Error("本机未返回所请求的快照。");
    createdSnapshot.value = created;
    snapshotId.value = created.id;
    runDesktop("mode", (id) => props.runtime.desktopMode(id, "restore", created.id));
  });
}
function discardMerge(): void {
  const kind = mergeKind.value;
  mergeOpen.value = false;
  if (!canDiscardMerge.value) return;
  if (kind === "publish") { runImage("discard"); return; }
  const point = discardTarget.value;
  if (point) runDesktop("mode", (id) => props.runtime.desktopMode(id, "restore", point.id));
}
const updateModeOpen = ref(false);
const updateModeOperation = computed<CloudOSDesktopImageOperation | "keep" | undefined>(() => {
  if (inspected.value || !desktop.value) return undefined;
  const updates = imageUpdates.value;
  if (updates) return imageActions.value.includes("resume") ? "resume" : imageActions.value.includes("update") ? "update" : undefined;
  return canKeep.value ? "keep" : undefined;
});
const canEnterUpdateMode = computed(() => !!updateModeOperation.value && canEdit.value);
function openUpdateMode(card: SystemCard): void {
  autoStartId.value = "";
  if (card.value !== selectedValue.value) selectSystem(card.value);
  if (card.value !== selectedValue.value) return;
  panelOpen.value = false;
  updateModeOpen.value = true;
}
function confirmUpdateMode(): void {
  const operation = updateModeOperation.value;
  updateModeOpen.value = false;
  if (!operation || !canEnterUpdateMode.value) return;
  if (operation === "keep") { keepChanges(); return; }
  runImage(operation);
}
function openPanel(card: SystemCard, section: PanelSection = "boot"): void {
  autoStartId.value = "";
  if (card.value !== selectedValue.value) selectSystem(card.value);
  if (card.value !== selectedValue.value) return;
  dialogSection.value = card.imported && section !== "info" ? "info" : section;
  if (section === "snapshots") { showSnapshots.value = true; showImageSettings.value = false; }
  else if (section === "images") { showImageSettings.value = true; showSnapshots.value = false; composingName.value = false; if (!portableAction.value) showLan.value = true; }
  else { showSnapshots.value = false; showImageSettings.value = false; }
  panelOpen.value = true;
}
function closePanel(): void {
  if (portableAction.value || showLan.value) return;
  panelOpen.value = false;
}
function onCardMenu(card: SystemCard, info: { key: string | number }): void {
  if (info.key === "update-mode") { openUpdateMode(card); return; }
  if (info.key === "merge") { openMerge(card); return; }
  openPanel(card, String(info.key) as PanelSection);
}
function cardStatus(card: SystemCard): string {
  if (card.imported) return "尚未配置独立引导，不能启动";
  if (card.value !== systemId.value || inspected.value) return "";
  const current = desktop.value;
  if (!current) return pending.value === "status" ? "正在检查…" : "";
  if (current.imageUpdates) return `还原至 ${current.imageUpdates.version}`;
  if (current.mode === "keep") return "不还原 · 保留更改";
  return baseline.value ? `还原 · 基准：${baseline.value.name}` : "还原 · 未选择基准";
}
watch([canStart, systemId], ([ready, id]) => {
  if (!autoStartId.value) return;
  if (autoStartId.value !== id || inspected.value) { autoStartId.value = ""; return; }
  if (!ready) return;
  autoStartId.value = "";
  startDesktop();
});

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
      if (operation === "status" && !canStart.value) autoStartId.value = "";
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
    imageSlotChoice.value = undefined;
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
    resetInstanceForm(imported);
    showImageSettings.value = false;
    showSnapshots.value = false;
    dialogSection.value = "info";
    panelOpen.value = true;
    return;
  }
  if ((!inspected.value && id === systemId.value) || !systems.value.some((system) => system.id === id)) return;
  inspected.value = undefined;
  systemId.value = id;
  resetInstanceForm(systems.value.find((system) => system.id === id));
  emit("selected", id);
  desktop.value = undefined;
  showImageSettings.value = false;
  showSnapshots.value = false;
  snapshotId.value = "";
  snapshotName.value = "";
  composingName.value = false;
  createdSnapshot.value = undefined;
  if (!autoStartId.value) { dialogSection.value = "boot"; panelOpen.value = true; }
  checkDesktop();
}

function discoverSystems(): void {
  void run("discover", () => props.runtime.discover(), (result) => {
    if (!("systems" in result)) throw new Error(result.message);
    systems.value = result.systems.map(({ id, name, osType, version }) => ({ id, name, osType, version }));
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
  if (showGrid.value) { showImageSettings.value = false; panelOpen.value = false; }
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
  if (showSnapshots.value) { showImageSettings.value = false; if (showGrid.value) dialogSection.value = "snapshots"; }
}
function selectRestore(): void {
  if (!canSelectRestore.value) return;
  const point = factoryBaseline.value ?? baseline.value;
  if (showGrid.value && point && desktop.value?.mode !== "restore") {
    runDesktop("mode", (id) => props.runtime.desktopMode(id, "restore", point.id));
    return;
  }
  if (showGrid.value && desktop.value?.mode === "restore") return;
  openSnapshots();
}
function openSnapshots(): void {
  showSnapshots.value = true;
  showImageSettings.value = false;
  if (showGrid.value) dialogSection.value = "snapshots";
}
function toggleImageSettings(): void {
  showImageSettings.value = !showImageSettings.value;
  if (showImageSettings.value) { showSnapshots.value = false; composingName.value = false; if (showGrid.value) dialogSection.value = "images"; }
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
      panelOpen.value = true;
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
  <a-config-provider :auto-insert-space-in-button="false">
  <main class="simple-desktop">
    <section class="desktop-panel" aria-labelledby="desktop-title">
      <header class="desktop-header">
        <a-button v-if="canAdd" class="add-system-fab" shape="circle" type="primary" size="large" data-action="add-system-home" aria-label="从移动盘添加系统" title="从移动盘添加系统" :disabled="locked" @click="addOpen = true; addNotice = ''">
          <template #icon><PlusOutlined /></template>
        </a-button>
        <p class="eyebrow"><AppstoreOutlined /> CloudOS</p>
        <h1 id="desktop-title">{{ showGrid && !panelOpen ? "启动桌面" : (inspected?.name ?? selectedSystem?.name ?? "启动桌面") }}</h1>
        <p v-if="selectedSystem && !inspected && !(showGrid && !panelOpen)" class="hint header-meta">
          <component :is="osTypeIcon(selectedSystem.osType)" /> {{ osTypeLabel(selectedSystem.osType) }}<template v-if="selectedSystem.version"> · {{ selectedSystem.version }}</template>
        </p>
      </header>

      <template v-if="showGrid">
        <select
          class="visually-hidden-select"
          :value="selectedValue"
          :disabled="locked"
          aria-label="选择系统"
          @change="selectSystem(($event.target as HTMLSelectElement).value)"
        >
          <option value="" disabled>请选择系统</option>
          <option v-for="system in systems" :key="system.id" :value="system.id">{{ system.name }}</option>
          <option v-for="item in imports" :key="`pool:${item.instanceId}`" :value="`pool:${item.instanceId}`">{{ item.name }} · {{ item.version }} · {{item.instanceId.slice(-8)}}</option>
        </select>
        <a-row :gutter="[20, 20]" class="system-grid" role="list" aria-label="系统选单">
          <a-col v-for="card in systemCards" :key="card.value" :xs="24" :sm="12" :lg="8" role="listitem">
            <a-card class="system-card" :data-system-card="card.value">
              <a-dropdown :trigger="['click']" :disabled="locked" placement="bottomRight">
                <button type="button" class="system-edit-badge" :data-system-menu="card.value" :disabled="locked" :aria-label="`编辑 ${card.name}`">
                  <EditOutlined />
                </button>
                <template #overlay>
                  <a-menu @click="onCardMenu(card, $event)">
                    <template v-for="item in cardMenu" :key="item.key">
                      <a-menu-item v-if="!card.imported || item.key === 'info'" :key="item.key" :data-system-menu-item="item.key" :disabled="item.key === 'update-mode' && card.value === selectedValue && !canEnterUpdateMode">{{ item.label }}</a-menu-item>
                    </template>
                  </a-menu>
                </template>
              </a-dropdown>
              <div class="system-card-body">
                <span class="system-icon" :class="`system-icon-${card.osType.toLowerCase()}`"><component :is="osTypeIcon(card.osType)" /></span>
                <strong class="system-name">{{ card.name }}</strong>
                <a-space :size="4" wrap class="system-tags">
                  <a-tag :color="card.osType.toLowerCase() === 'windows' ? 'blue' : card.osType.toLowerCase() === 'linux' ? 'orange' : 'default'" :bordered="false">{{ osTypeLabel(card.osType) }}</a-tag>
                  <a-tag v-if="card.version" :bordered="false">{{ card.version }}</a-tag>
                  <a-tag v-if="card.imported" color="purple" :bordered="false"><ImportOutlined /> 已导入</a-tag>
                </a-space>
                <div class="system-actions">
                  <a-button
                    type="primary"
                    class="system-start"
                    block
                    :data-system-start="card.value"
                    :disabled="!cardCanStart(card)"
                    :loading="autoStartId === card.value || (card.value === systemId && !inspected && pending === 'start')"
                    @click="startCard(card)"
                  >
                    <template #icon><PoweroffOutlined /></template>
                    {{ card.imported ? "不可启动" : "启动" }}
                  </a-button>
                </div>
              </div>
            </a-card>
          </a-col>        </a-row>

      </template>

      <a-alert v-if="importError" type="error" show-icon :message="`无法读取已导入的系统：${importError}`" />
      <a-alert v-if="pendingOperation" type="warning" show-icon class="pending-recovery" message="未完成的映像事务">
        <template #description>
          <p>{{ pendingOperation.kind === 'delete' ? '恢复将完成先前确认的删除。' : '恢复将完成先前确认的导入。' }}实例：<code>{{ pendingOperation.instanceId }}</code></p>
          <template v-if="canRecover">
            <a-checkbox v-model:checked="confirmRecovery" :disabled="recovering" data-action="confirm-pool-recover">确认继续这项事务</a-checkbox>
            <div><a-button type="primary" data-action="pool-recover" :loading="recovering" :disabled="recovering || !confirmRecovery" @click="recoverPending">恢复未决事务</a-button></div>
            <p v-if="recovering" class="hint" role="status">正在恢复，请勿关机或重复操作。</p>
            <a-alert v-if="recoverError" type="error" show-icon :message="recoverError" />
          </template>
        </template>
      </a-alert>
      <a-alert v-if="recoverNotice" type="success" show-icon closable :message="recoverNotice" @close="recoverNotice = ''" />
      <a-alert v-if="addNotice" type="success" show-icon closable :message="addNotice" @close="addNotice = ''" />
      <a-modal v-if="canAdd && addOpen" :open="addOpen" title="从移动盘添加系统" :footer="null" :width="640" :get-container="false" wrap-class-name="system-dialog add-system-dialog" @cancel="addOpen = false">
        <AddSystemPanel @added="systemAdded" @close="addOpen = false" />
      </a-modal>
      <template v-if="!inspected">
        <DesktopOperationProgress v-if="restoring?.operation === 'start'" status-id="desktop-restore-status" :progress="restoring.progress" class="progress-feedback">
          {{ restoreStatusText }}
        </DesktopOperationProgress>
        <p v-else-if="pending && pending !== 'create' && pending !== 'rollback'" class="hint" role="status">
          <a-spin size="small" /> {{ pendingText[pending] }}{{ slowOperation ? "本机尚未返回结果，请勿重复操作。" : "" }}
        </p>
        <p v-else-if="startRequested" class="hint" role="status">已提交启动请求，请等待系统切换。</p>
        <p v-else-if="imageNotice" class="hint" role="status">{{ imageNotice }}</p>
        <a-alert v-if="error && (error.operation !== 'create' || !showSnapshots)" type="error" show-icon :message="error.message" />
        <p v-if="statusHint" class="hint">{{ statusHint }}</p>
        <a-empty v-else-if="!systems.length && !pending && !error" description="未找到本地系统。" />
        <a-button v-if="canRecheck" data-action="retry" @click="recheck">重新检查</a-button>
      </template>

      <component :is="showGrid ? AModal : 'div'" v-bind="showGrid ? { open: panelOpen, title: dialogTitle, width: 640, footer: null, getContainer: false, maskClosable: !portableAction && !showLan, destroyOnClose: false, onCancel: closePanel, wrapClassName: 'system-dialog' } : {}" class="desktop-settings">
        <a-descriptions v-if="showGrid && dialogSection === 'info'" bordered size="small" :column="1">
          <a-descriptions-item label="名称">{{ inspected?.name ?? selectedSystem?.name }}</a-descriptions-item>
          <a-descriptions-item label="类型">{{ osTypeLabel(inspected?.osType ?? selectedSystem?.osType ?? "") }}</a-descriptions-item>
          <a-descriptions-item label="版本">{{ inspected?.version ?? selectedSystem?.version ?? "—" }}</a-descriptions-item>
          <a-descriptions-item v-if="inspected" label="实例 ID"><code>{{ inspected.instanceId }}</code></a-descriptions-item>
          <a-descriptions-item v-if="inspected?.defaultSlot" label="包内默认">{{ inspected.defaultSlot }}</a-descriptions-item>
          <a-descriptions-item v-if="!inspected" label="当前状态">{{ cardStatus({ value: systemId, name: '', osType: '', imported: false }) || "—" }}</a-descriptions-item>
        </a-descriptions>
        <template v-if="inspected">
          <a-alert type="info" show-icon message="尚未配置独立原生引导，不能启动。" :description="`${inspected.osType} · ${inspected.version}${inspected.defaultSlot ? ` · 包内默认：${inspected.defaultSlot}` : ''}`" />
          <a-button class="start" type="primary" size="large" block data-action="start" disabled><template #icon><PoweroffOutlined /></template>启动系统</a-button>
          <template v-if="showGrid && (canRename || canDelete)">
            <a-alert v-if="instanceError" type="error" show-icon :message="instanceError" />
            <a-alert v-else-if="instanceNotice" type="success" show-icon :message="instanceNotice" />
            <div v-if="canRename" class="instance-field">
              <span class="instance-label">映像名称</span>
              <div class="instance-row">
                <a-input v-model:value="editName" :maxlength="80" :disabled="!!instanceBusy" aria-label="映像名称" data-field="instance-name" @press-enter="renameInstance" />
                <a-button type="primary" data-action="rename-system" :loading="instanceBusy === 'rename'" :disabled="!canSaveName" @click="renameInstance"><template #icon><SaveOutlined /></template>保存名称</a-button>
              </div>
            </div>
            <div v-if="canDelete" class="instance-danger">
              <a-checkbox v-model:checked="confirmDelete" :disabled="!!instanceBusy" data-field="confirm-delete">确认删除此系统及其专属映像：{{ inspected.name }}</a-checkbox>
              <a-button danger block data-action="delete-system" :loading="instanceBusy === 'delete'" :disabled="!canDeleteInstance" @click="deleteInstance"><template #icon><DeleteOutlined /></template>删除此系统</a-button>
            </div>
          </template>

        </template>
        <template v-else>
          <template v-if="showGrid && dialogSection === 'info' && canRenameSystem && selectedSystem">
            <a-alert v-if="instanceError" type="error" show-icon :message="instanceError" />
            <a-alert v-else-if="instanceNotice" type="success" show-icon :message="instanceNotice" />
            <div class="instance-field">
              <span class="instance-label">映像名称</span>
              <div class="instance-row">
                <a-input v-model:value="editName" :maxlength="80" :disabled="!!instanceBusy || locked" aria-label="映像名称" data-field="instance-name" @press-enter="renameInstance" />
                <a-button type="primary" data-action="rename-system" :loading="instanceBusy === 'rename'" :disabled="!canSaveName || locked" @click="renameInstance"><template #icon><SaveOutlined /></template>保存名称</a-button>
              </div>
            </div>
            <p class="hint">本机主系统由出厂登记管理，只能重命名，不能在此删除。</p>
          </template>
          <template v-if="!showGrid || dialogSection === 'boot'">
            <a-button class="start" :class="{ 'visually-hidden': showGrid }" type="primary" size="large" block data-action="start" :disabled="!canStart" @click="startDesktop">
              <template #icon><PoweroffOutlined /></template>启动系统
            </a-button>
            <p v-if="imageUpdates" class="hint">还原至：{{ imageUpdates.version }} · C: 更改仅本次有效，个人数据盘不受影响。</p>
            <div v-if="imageUpdates && showGrid && !startRequested && !showLan" class="desktop-settings image-switch">
              <a-alert v-if="pending === 'image'" type="info" show-icon message="正在切换默认启动基线…" />
              <a-alert v-else-if="imageNotice" type="success" show-icon :message="imageNotice" />
              <a-alert v-else-if="error?.operation === 'image'" type="error" show-icon :message="error.message" />
              <div class="settings-row">
                <a-space class="mode-buttons" role="group" aria-label="启动模式" aria-describedby="mode-hint">
                  <a-button data-action="mode-keep" :type="imageUpdates.draft ? 'primary' : 'default'" :ghost="imageUpdates.draft" :aria-pressed="imageUpdates.draft" :disabled="!imageUpdates.draft && !canImageKeep" @click="imageKeepChanges">
                    不还原
                  </a-button>
                  <a-button
                    data-action="mode-restore"
                    :type="!imageUpdates.draft ? 'primary' : 'default'"
                    :ghost="!imageUpdates.draft"
                    :aria-pressed="!imageUpdates.draft"
                    :disabled="imageUpdates.draft && !canImageRestore"
                    @click="imageSelectRestore"
                  >
                    还原
                  </a-button>
                </a-space>
              </div>
              <p id="mode-hint" class="hint">{{ imageModeHint }} 个人数据盘不受影响。</p>
              <a-descriptions bordered size="small" :column="1">
                <a-descriptions-item label="默认启动基线">{{ imageSlotLabel(imageUpdates.version) }}</a-descriptions-item>
                <a-descriptions-item v-if="imageUpdates.publishedReleaseId" label="发布 ID"><code class="image-release-id">{{ imageUpdates.publishedReleaseId }}</code></a-descriptions-item>
              </a-descriptions>
              <template v-if="imageUpdates.previous">
                <p class="hint" id="image-slot-hint">选择下次启动时还原到的基线。切换只改变默认启动项，不会修改任何映像内容。</p>
                <a-radio-group :value="selectedImageSlot" name="desktop-image-slot" class="snapshot-list" aria-label="还原基线" aria-describedby="image-slot-hint" :disabled="!canEdit" @update:value="(value: CloudOSImageSlot) => imageSlotChoice = value">
                  <ul class="snapshot-items">
                    <li v-for="slot in cloudOSPublishedSlots(imageUpdates)" :key="slot">
                      <a-radio class="snapshot" :value="slot" :data-image-slot="slot">
                        <span class="snapshot-title">{{ imageSlotLabel(slot) }} <a-tag v-if="slot === imageUpdates.version" color="blue" :bordered="false">默认启动</a-tag></span>
                      </a-radio>
                    </li>
                  </ul>
                </a-radio-group>
                <a-button type="primary" data-action="image-switch-slot" :disabled="!canSwitchImageSlot" @click="switchImageSlot">
                  {{ selectedImageSlot && selectedImageSlot !== imageUpdates.version ? `切换默认启动到 ${selectedImageSlot}` : "切换默认启动基线" }}
                </a-button>
              </template>
              <p v-else class="hint">目前只有出厂母版 V0 一个基线；发布一次映像更新后，才可以在 V0 与 V1 之间切换。</p>
            </div>
            <div v-if="desktop && !imageUpdates && !startRequested && !showLan" class="desktop-settings">
              <div class="settings-row">
                <a-space class="mode-buttons" role="group" aria-label="启动模式" aria-describedby="mode-hint">
                  <a-button data-action="mode-keep" :type="desktop.mode === 'keep' ? 'primary' : 'default'" :ghost="desktop.mode === 'keep'" :aria-pressed="desktop.mode === 'keep'" :disabled="!canKeep" @click="keepChanges">
                    不还原
                  </a-button>
                  <a-button
                    data-action="mode-restore"
                    :type="desktop.mode === 'restore' ? 'primary' : 'default'"
                    :ghost="desktop.mode === 'restore'"
                    :aria-pressed="desktop.mode === 'restore'"
                    :disabled="!canSelectRestore"
                    @click="selectRestore"
                  >
                    还原
                  </a-button>
                </a-space>
              </div>
              <p id="mode-hint" class="hint">
                {{ desktop.mode === "keep" ? "不还原：下次启动保留 C: 的更改。" : factoryBaseline ? "每次启动前将 C: 恢复到出厂基线。" : baseline ? "每次启动前将 C: 恢复到基准快照「" + baseline.name + "」。" : "每次启动前将 C: 恢复到基准快照。" }} 个人数据盘不受影响。
              </p>
              <a-alert v-if="desktop.mode === 'restore' && !baseline" type="error" show-icon message="还原模式缺少可用基准，请在快照管理中选择快照。" />
              <p v-if="!showSnapshots && snapshotOnlyBlock" class="hint">快照操作暂不可用，不影响「不还原」启动。</p>
            </div>
            <a-space v-if="!startRequested" wrap class="panel-tabs" :class="{ 'visually-hidden': showGrid }" role="group" aria-label="更多设置">
              <a-button v-if="!imageUpdates" :type="showSnapshots ? 'primary' : 'default'" :ghost="showSnapshots" data-action="snapshots" :aria-controls="showSnapshots ? 'desktop-snapshots' : undefined" :aria-expanded="showSnapshots" :disabled="!!pending || !desktop || showLan" @click="toggleSnapshots">{{ factoryBaseline ? "还原基线" : "快照管理" }}</a-button>
              <a-button :type="showImageSettings ? 'primary' : 'default'" :ghost="showImageSettings" data-action="image-settings" :aria-controls="showImageSettings ? 'desktop-images' : undefined" :aria-expanded="showImageSettings" :disabled="!!pending || !!portableAction || showLan || checkingLan" @click="toggleImageSettings">映像与分发</a-button>
            </a-space>
          </template>
        <a-card v-if="showImageSettings && !inspected" id="desktop-images" class="snapshots" size="small" aria-labelledby="images-title" :bordered="false">
          <h2 id="images-title" class="visually-hidden">映像管理</h2>
          <a-space direction="vertical" :size="12" style="width: 100%">
          <LanTransferPanel v-if="showLan" :runtime="runtime" :initial-state="resumeLan" :back-label="showGrid ? '关闭' : undefined" @close="closeLan" />
          <a-button v-else data-action="image-lan" :disabled="!!pending || !!portableAction" @click="showLan = true">局域网同传</a-button>
          <div v-if="imageUpdates && !showLan && !showGrid" class="desktop-settings">
          <ul class="image-slots" aria-label="已发布还原点">
            <li v-for="slot in cloudOSPublishedSlots(imageUpdates)" :key="slot">
              {{ slot === "V1" && imageUpdates.publishedRevision ? formatLanRevision(imageUpdates.publishedRevision) : slot }} ·
              {{ slot === "V0" ? "出厂母版" : imageUpdates.publishedRevision ? "最新已发布更新" : "最新已发布更新（旧版／待比对）" }}<strong v-if="slot === imageUpdates.version"> · <a-tag color="blue" :bordered="false">默认启动</a-tag></strong>
              <small v-if="slot === 'V1' && imageUpdates.publishedReleaseId" class="hint image-release-id">发布 ID：<code>{{ imageUpdates.publishedReleaseId }}</code></small>
            </li>
          </ul>
          <p class="hint">{{ imageUpdates.draft ? "有未发布的更新草稿。正常启动仍使用已发布映像。" : `没有更新草稿。更新映像会从 ${cloudOSImageUpdateSource(imageUpdates)} 创建独立草稿。` }}</p>
          <p class="hint" id="image-authorization">{{ imageUpdates.debugNoGrant ? "核对操作影响后，请在本机确认。" :
            imageUpdates.updateWorkflowNoGrant ? "更新、继续更新、发布和放弃更新无需一次性授权。" : imageGrantHint }}</p>
          <ul class="image-actions" aria-describedby="image-authorization">
            <li v-for="operation in panelImageActions" :key="operation">
              <a-button :data-action="`image-${operation}`" :disabled="!canEdit"
                :aria-describedby="operation === 'rollback' && imageUpdates.updateWorkflowNoGrant && !imageUpdates.debugNoGrant ? 'image-rollback-authorization' : undefined"
                @click="runImage(operation)">
                {{ operation === "rollback" ? `切换到 ${imageUpdates.previous}` : CLOUDOS_DESKTOP_IMAGE_ACTIONS[operation] }}
              </a-button>
              <template v-if="cloudOSDesktopImageNeedsGrant(imageUpdates, operation)">
                <code class="hint">cloudos-image-authorize {{ systemId }} {{ operation }}</code>
                <span v-if="operation === 'rollback' && imageUpdates.updateWorkflowNoGrant" id="image-rollback-authorization" class="hint">{{ imageGrantHint }}</span>
              </template>
            </li>
          </ul>
          <a-space v-if="!portableAction" wrap class="mode-buttons" aria-label="移动盘映像" role="group">
            <a-button v-for="(title, action) in CLOUDOS_PORTABLE_ACTIONS" :key="action" :data-action="`image-${action}`" :disabled="!canEdit" @click="openPortable(action)">{{ title }}</a-button>
          </a-space>
          <PortableImagePanel v-else :action="portableAction" :runtime="runtime" :system-id="systemId" :system-name="selectedSystem?.name ?? systemId" :updates="imageUpdates" @close="closePortable" />
          </div>
          </a-space>
        </a-card>

        <a-card v-if="showSnapshots && !inspected && desktop && imageUpdates && showGrid && dialogSection === 'snapshots' && !startRequested && !showLan" id="desktop-snapshots" class="snapshots" size="small" aria-labelledby="snapshots-title" :bordered="false">
          <h2 id="snapshots-title" class="visually-hidden">还原基线</h2>
          <a-space direction="vertical" :size="12" style="width: 100%">
            <p class="hint">本系统采用两槽基线：V0 为出厂母版，保持不变；每次「合并映像」都会覆盖 V1 并递增修订号。每次启动都会还原到默认启动基线。</p>
            <ul class="snapshot-items image-slots" aria-label="已发布还原点">
              <li v-for="slot in cloudOSPublishedSlots(imageUpdates)" :key="slot" class="snapshot" :data-image-slot="slot">
                <span class="snapshot-title">
                  {{ imageSlotLabel(slot) }}
                  <a-tag v-if="slot === imageUpdates.version" color="blue" :bordered="false">默认启动</a-tag>
                  <a-tag v-if="slot === 'V0'" :bordered="false">不可变</a-tag>
                </span>
                <small v-if="slot === 'V1' && imageUpdates.publishedReleaseId" class="hint image-release-id">发布 ID：<code>{{ imageUpdates.publishedReleaseId }}</code></small>
              </li>
            </ul>
            <p class="hint">{{ imageUpdates.draft ? "有未发布的更新草稿：可通过「合并映像」发布为新的 V1，或放弃。正常启动仍使用已发布基线。" : `没有更新草稿。「进入映像更新模式」会从 ${cloudOSImageUpdateSource(imageUpdates)} 创建独立草稿。` }}</p>
            <a-space wrap>
              <a-button data-action="snapshots-switch" :disabled="!imageUpdates.previous || !canEdit" @click="showSnapshots = false; dialogSection = 'boot'">切换默认启动基线</a-button>
            </a-space>
          </a-space>
        </a-card>
        <template v-if="showSnapshots && !inspected && desktop && !imageUpdates && !startRequested && !showLan">
        <a-card v-if="factoryBaseline" id="desktop-snapshots" class="snapshots" size="small" aria-labelledby="snapshots-title" :bordered="false">
          <h2 id="snapshots-title" class="visually-hidden">还原基线</h2>
          <a-space direction="vertical" :size="12" style="width: 100%">
          <a-radio-group v-model:value="snapshotId" name="desktop-snapshot" :disabled="!!pending" class="snapshot-list">
            <a-radio class="snapshot" :value="factoryBaseline.id">
              <span class="snapshot-title">{{ factoryBaseline.name }} <a-tag :bordered="false">不可变</a-tag></span>
            </a-radio>
          </a-radio-group>
          <p class="hint">此桌面不支持创建快照。保存还原设置不会立即改动 C:，仅在启动时生效。</p>
          <a-button type="primary" data-action="set-baseline" :disabled="!canSetBaseline" @click="setBaseline">设为基准并启用还原</a-button>
          </a-space>
        </a-card>
        <a-card v-else id="desktop-snapshots" class="snapshots" size="small" aria-labelledby="snapshots-title" :bordered="false">
          <h2 id="snapshots-title" class="visually-hidden">快照管理</h2>
          <a-space direction="vertical" :size="12" style="width: 100%">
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
            <a-input
              v-model:value="snapshotName"
              aria-label="快照名称"
              placeholder="快照名称"
              :status="invalidSnapshotName ? 'error' : undefined"
              :aria-invalid="invalidSnapshotName || undefined"
              :aria-describedby="invalidSnapshotName ? 'snapshot-name-help' : undefined"
              :disabled="!canUseSnapshots"
              @compositionstart="composingName = true"
              @compositionend="composingName = false"
              @change="(event: Event) => { if (event.type === 'change') composingName = false; }"
            />
            <a-button type="primary" html-type="submit" data-action="create-snapshot" :aria-describedby="snapshotRefusal ? 'snapshot-availability' : undefined" :disabled="!canSubmitSnapshot">
              创建快照
            </a-button>
          </form>
          <p v-if="invalidSnapshotName" id="snapshot-name-help" class="hint">请输入 1–64 个字符，名称不能包含控制字符。</p>
          <DesktopOperationProgress v-if="snapshotCreation" status-id="snapshot-create-status" :progress="snapshotCreation.progress" class="progress-feedback">
            正在创建 C: 快照「{{ snapshotCreation.name }}」 ·
            {{ snapshotCreation.progress ? snapshotStages[snapshotCreation.progress.phase] : "正在等待本机报告进度" }}。
            {{ slowOperation ? "尚未收到最终结果，请勿关机或重复操作。" : "" }}
          </DesktopOperationProgress>
          <a-alert v-else-if="error?.operation === 'create'" type="error" show-icon :message="error.message" />
          <p v-else-if="createdSnapshot && !pending && !rolledBackSnapshot" id="snapshot-create-status" class="progress-feedback" role="status">
            已创建快照「{{ createdSnapshot.name }}」 · <time :datetime="createdSnapshot.createdAt">{{ formatDate(createdSnapshot.createdAt) }}</time>
          </p>
          <a-empty v-if="!desktop.snapshots.length" description="暂无快照" :image-style="{ height: '48px' }" />
          <a-radio-group v-else v-model:value="snapshotId" name="desktop-snapshot" :disabled="!!pending" class="snapshot-list" aria-label="C: 快照">
            <ul class="snapshot-items">
              <li v-for="snapshot in desktop.snapshots" :key="snapshot.id" :data-baseline="snapshot.id === baseline?.id">
                <a-radio class="snapshot" :value="snapshot.id">
                  <span class="snapshot-title">{{ snapshot.name }} <a-tag v-if="snapshot.id === baseline?.id" color="blue" :bordered="false">基准</a-tag></span>
                  <time class="hint" :datetime="snapshot.createdAt">{{ formatDate(snapshot.createdAt) }}</time>
                </a-radio>
              </li>
            </ul>
          </a-radio-group>
          <p v-if="canUseSnapshots" class="hint">选择快照后，可将它设为每次启动前使用的还原基准。</p>
          <a-button type="primary" data-action="set-baseline" :disabled="!canSetBaseline" @click="setBaseline">
            {{ desktop.mode === "restore" ? "设为还原基准" : "设为基准并启用还原" }}
          </a-button>
          <div class="rollback">
            <p id="rollback-hint" class="hint">手动回滚只恢复 C:，所选快照之后的 C: 更改将丢失。个人数据盘不受影响。系统会另行确认。</p>
            <a-button danger data-action="rollback" aria-describedby="rollback-hint" :disabled="!canRollback" @click="rollbackSnapshot">
              回滚到所选快照
            </a-button>
            <DesktopOperationProgress v-if="restoring?.operation === 'rollback'" status-id="desktop-restore-status" :progress="restoring.progress" class="progress-feedback">
              {{ restoreStatusText }}
            </DesktopOperationProgress>
            <p v-else-if="rolledBackSnapshot" class="progress-feedback" role="status">已回滚 C: 到「{{ rolledBackSnapshot.name }}」。</p>
          </div>
          </a-space>
        </a-card>
        </template>
        </template>
      </component>
      <a-modal
        v-if="showGrid"
        :open="updateModeOpen"
        title="进入映像更新模式"
        ok-text="进入"
        cancel-text="取消"
        :get-container="false"
        :ok-button-props="{ disabled: !canEnterUpdateMode }"
        wrap-class-name="system-dialog"
        @ok="confirmUpdateMode"
        @cancel="updateModeOpen = false"
      >
        <p>系统：<strong>{{ selectedSystem?.name }}</strong></p>
        <p v-if="updateModeOperation === 'keep'">进入后，下次启动将保留对 系统盘 的所有更改（安装软件、创建文件等），完成更改后请重启电脑点击对应映像选择 合并映像 选项完成更改。</p>
        <p v-else-if="updateModeOperation">进入后将{{ updateModeOperation === "resume" ? "继续现有的更新草稿并" : "基于当前基线创建更新草稿并" }}启动 Windows，下次启动保留对 系统盘 的所有更改；完成更改后请重启电脑，点击对应映像选择「合并映像」发布为新基线。</p>
        <p v-else class="hint">当前状态下不能进入映像更新模式{{ imageUpdates?.draft ? "：已有更新草稿正在使用中" : "" }}。</p>
      </a-modal>
      <a-modal
        v-if="showGrid && mergeOpen"
        :open="mergeOpen"
        title="合并映像"
        :get-container="false"
        wrap-class-name="system-dialog"
        @cancel="mergeOpen = false"
      >
        <p>系统：<strong>{{ selectedSystem?.name }}</strong></p>
        <template v-if="mergeKind">
          <a-descriptions bordered size="small" :column="1" class="merge-versions">
            <a-descriptions-item label="合并前">{{ mergeVersions.before }}</a-descriptions-item>
            <a-descriptions-item label="合并后">{{ mergeVersions.after }}</a-descriptions-item>
            <a-descriptions-item label="放弃合并">{{ mergeVersions.discard }}</a-descriptions-item>
          </a-descriptions>
          <p v-if="mergeKind === 'publish'" class="hint">合并：把映像更新模式中对系统盘的更改发布为新的还原基线，默认启动即进入新基线，V0 底座保持不变。放弃合并：丢弃更新草稿，不保存任何更改。</p>
          <p v-else class="hint">合并：把当前系统盘内容保存为新快照并设为还原基准，同时切换为「还原」模式。放弃合并：不保存本次更改，切回「还原」模式，下次启动恢复到原基准。</p>
        </template>
        <p v-else class="hint">{{ imageUpdates ? (imageUpdates.draft ? "当前不能合并。" : "没有待合并的更改，请先进入映像更新模式。") : desktop?.mode === "restore" ? "当前为还原模式，没有待合并的更改，请先进入映像更新模式。" : "当前状态下不能合并映像。" }}</p>
        <template #footer>
          <a-button data-action="merge-cancel" @click="mergeOpen = false">取消</a-button>
          <a-button v-if="mergeKind" danger data-action="merge-discard" :disabled="!canDiscardMerge" @click="discardMerge">放弃合并</a-button>
          <a-button type="primary" data-action="merge-confirm" :disabled="!canMerge" @click="confirmMerge">合并映像</a-button>
        </template>
      </a-modal>
    </section>
  </main>
  </a-config-provider>
</template>

<style scoped>
.simple-desktop {
  --ink: rgba(0, 0, 0, 0.88);
  --muted: rgba(0, 0, 0, 0.55);
  --accent: #1677ff;
  --line: #f0f0f0;
  display: grid;
  min-height: 100vh;
  place-items: start center;
  padding: clamp(1rem, 4vw, 3rem);
  box-sizing: border-box;
  color: var(--ink);
  background: #f5f7fa;
  line-height: 1.5;
}

.desktop-panel {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 1rem;
  width: min(100%, 60rem);
  padding: clamp(1.25rem, 4vw, 2.5rem);
  box-sizing: border-box;
  border: 1px solid var(--line);
  border-radius: 16px;
  background: #fff;
  box-shadow: 0 6px 24px rgba(15, 23, 42, 0.06);
}

h1, h2, p { margin: 0; }
h1 { font-size: clamp(1.5rem, 3vw, 2.1rem); font-weight: 600; overflow-wrap: anywhere; }
h2 { font-size: 1rem; font-weight: 600; }
.desktop-header { position: relative; display: grid; gap: 0.25rem; }
.add-system-fab { position: absolute; top: 0; right: 0; box-shadow: 0 4px 12px rgba(22, 119, 255, 0.3); }
.eyebrow { color: var(--accent); font-weight: 600; letter-spacing: 0.08em; }
.header-meta { display: flex; align-items: center; gap: 0.35rem; }
.hint { color: var(--muted); overflow-wrap: anywhere; }

.visually-hidden-select {
  position: absolute;
  width: 1px;
  height: 1px;
  margin: -1px;
  padding: 0;
  overflow: hidden;
  clip: rect(0 0 0 0);
  clip-path: inset(50%);
  white-space: nowrap;
  border: 0;
}
.visually-hidden-select:focus-visible {
  position: static;
  width: auto;
  height: auto;
  margin: 0;
  clip: auto;
  clip-path: none;
}

.system-grid { margin: 0; }
.system-card { position: relative; height: 100%; border-radius: 16px; }
.system-card :deep(.ant-card-body) { padding: 1.75rem 1.5rem 1.5rem; }
.system-card-body { display: grid; justify-items: center; gap: 0.625rem; text-align: center; }
.system-edit-badge {
  position: absolute;
  top: 0.75rem;
  right: 0.75rem;
  display: grid;
  place-items: center;
  width: 2rem;
  height: 2rem;
  padding: 0;
  border: 1px solid #d9d9d9;
  border-radius: 999px;
  color: var(--muted);
  background: #fff;
  font-size: 0.9rem;
  cursor: pointer;
  transition: color 0.2s, border-color 0.2s, background 0.2s;
}
.system-edit-badge:not(:disabled):hover { color: var(--accent); border-color: var(--accent); background: #e6f4ff; }
.system-edit-badge:disabled { cursor: not-allowed; opacity: 0.5; }
.system-edit-badge:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.system-icon {
  display: grid;
  place-items: center;
  width: 5rem;
  height: 5rem;
  border-radius: 20px;
  font-size: 2.5rem;
  color: var(--accent);
  background: #e6f4ff;
}
.system-icon-linux { color: #d46b08; background: #fff7e6; }
.system-icon-other { color: #595959; background: #f5f5f5; }
.system-name { font-size: 1.15rem; overflow-wrap: anywhere; }
.system-tags { justify-content: center; }
.system-version { font-size: 0.85rem; }
.system-status { min-height: 1.25rem; font-size: 0.85rem; }
.system-actions { display: grid; grid-template-columns: 1fr auto; gap: 0.5rem; width: 100%; margin-top: 0.25rem; }
.system-start { min-height: 2.75rem; font-weight: 600; }

.start { min-height: 3.25rem; font-size: 1.1rem; font-weight: 600; }
.pending-recovery :deep(.ant-alert-description) { display: grid; gap: 8px; }
.pending-recovery p { margin: 0; }
.instance-field { display: grid; gap: 6px; }
.instance-label { font-size: 13px; color: var(--muted); }
.instance-row { display: flex; gap: 8px; }
.instance-row .ant-input { flex: 1; }
.instance-danger { display: grid; gap: 10px; padding: 12px; border: 1px solid #ffccc7; border-radius: 8px; background: #fff2f0; }
.visually-hidden { position: absolute; width: 1px; height: 1px; margin: -1px; overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; }

.desktop-settings, .rollback { display: grid; gap: 0.75rem; }
.simple-desktop :deep(.system-dialog .ant-modal-body) { display: grid; gap: 1rem; align-content: start; max-height: 70vh; overflow: auto; }
.simple-desktop :deep(.add-system-dialog .ant-modal-body) { display: block; max-height: none; overflow: visible; }
.simple-desktop :deep(.add-system-dialog .add-system-header) { display: none; }
.panel-tabs { padding-top: 0.25rem; border-top: 1px solid #f0f0f0; }
.merge-versions { margin: 0.5rem 0; }
.snapshots :deep(.ant-card-body) { padding: 0; }
.snapshots :deep(.ant-card-head) { min-height: auto; padding: 0.5rem 1rem; }
.image-actions { display: grid; gap: 0.5rem; margin: 0; padding: 0; list-style: none; }
.image-actions li { display: flex; flex-wrap: wrap; align-items: center; gap: 0.25rem 0.5rem; }
.image-actions code { max-width: 100%; }
.image-slots { margin: 0; padding-left: 1.25rem; color: var(--muted); }
.image-slots.snapshot-items { padding-left: 0; max-height: none; overflow: visible; }
.image-slots.snapshot-items .snapshot { display: grid; gap: 0.125rem; }
.image-switch { display: grid; gap: 0.75rem; }
.image-slots strong { color: var(--accent); }
.snapshot-refusal { display: grid; gap: 0.375rem; }
.diagnostic { white-space: pre-wrap; }
.settings-row, .mode-buttons { display: flex; flex-wrap: wrap; gap: 0.5rem; }
.settings-row { justify-content: space-between; align-items: center; }
.settings-row :deep(.ant-input) { flex: 1 1 10rem; min-width: 0; }
.rollback { padding-top: 0.75rem; border-top: 1px solid var(--line); }
.image-release-id { display: block; overflow-wrap: anywhere; }
.progress-feedback { padding: 0.75rem; border-radius: 8px; background: #e6f4ff; overflow-wrap: anywhere; }
.snapshot-list { display: block; width: 100%; }
.snapshot-items { display: grid; gap: 0.375rem; max-height: 13rem; overflow: auto; margin: 0; padding: 0; list-style: none; }
.snapshot { display: flex; width: 100%; padding: 0.5rem; border-radius: 8px; background: #fafafa; }
.snapshot :deep(span.ant-radio + span) { display: grid; gap: 0.125rem; }
.snapshot-title { overflow-wrap: anywhere; }
.snapshot time { font-size: 0.85rem; }
</style>
