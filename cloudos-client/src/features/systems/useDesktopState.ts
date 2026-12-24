import { computed, ref, shallowRef } from "vue";
import { type SystemCardModel as SystemCard } from "./system-menu";
import { type DataDiskItem } from "../storage/PersonalDiskPanel.vue";
import type { CloudOSPortableAction } from "../../contracts/portable-types";
import { cloudOSPendingRollbackId, isCloudOSRecoverableCacheReason } from "../../contracts/simple-types";
import type { CloudOSDesktopRepair, CloudOSDesktopRestoreProgress, CloudOSDesktopSnapshot, CloudOSDesktopSnapshotProgress } from "../../contracts/simple-types";
import { type DesktopStatus, type SystemIdentity, type RestoreOperation, type ImportedSystem, importKey, type PanelSection, type P3LayerInfo, type BootMode, type DesktopProps } from "./desktopTypes";
import { useOperationGate } from "../../shared/useOperationGate";
import { failureMessage } from "../restore/diagnostics";

export function useDesktopState(props: Readonly<DesktopProps>) {
  function supports(...operations: string[]): boolean {
    return !props.capabilities || operations.every(operation => props.capabilities?.includes(operation));
  }
  const addNotice = ref<string | { warning: string }>("");
  const inspected = shallowRef<ImportedSystem>();
  const inspectRetry = ref(0);
  const instanceError = ref("");
  const instanceNotice = ref("");
  const recovering = ref(false);
  const systems = shallowRef<SystemIdentity[]>([]);
  const systemId = ref("");
  const desktop = shallowRef<DesktopStatus>();
  const startRequested = ref(false);
  const repairState = shallowRef<CloudOSDesktopRepair>();
  const repairAutoStarted = ref(false);
  const showImageSettings = ref(false);
  const showLan = ref(false);
  const receiveNew = ref(false);
  const linuxLan = ref<{ instanceId: string; name: string }>();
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
  const autoStartId = ref("");
  const selectedValue = computed(() => inspected.value ? importKey(inspected.value) : systemId.value);
  const dialog = shallowRef<{ targetKey: string; action: PanelSection }>();
  const panelOpen = computed(() => !!dialog.value && dialog.value.targetKey === selectedValue.value);
  const dialogSection = computed(() => dialog.value?.action);
  const trigger = shallowRef<HTMLElement>();
  const grid = ref<HTMLElement>();
  function rememberTrigger(card: SystemCard, kind: "menu" | "start"): void {
    const attribute = `data-system-${kind}`;
    trigger.value = Array.from(grid.value?.querySelectorAll<HTMLElement>(`[${attribute}]`) ?? []).find(element => element.getAttribute(attribute) === card.value);
  }
  function setSection(action: PanelSection): void {
    dialog.value = { targetKey: selectedValue.value, action };
  }
  const p3Mode = ref<"restore" | "persist">("restore");
  const p3Layers = shallowRef<P3LayerInfo>();
  const p3Resolving = computed(() => p3Mode.value === "restore" && p3Layers.value?.defaultMode === "persist" && p3Layers.value.hasPersistentLayer);
  const dataDisks = shallowRef<DataDiskItem[]>([]);
  const newDataDiskName = ref("");
  const winMode = ref<"restore" | "persist">("restore");
  const draftByKey = ref<Record<string, boolean>>({});
  const desktopByKey = shallowRef<Record<string, DesktopStatus>>({});
  type BootPhase = "checking" | "submitting" | "submitted" | "uncertain" | "failed" | "recovery" | "recovered";
  const boot = ref<{ key: string; phase: BootPhase; message: string; mode?: BootMode }>();
  const bootLocked = computed(() => !!boot.value && ["checking", "submitting", "submitted", "uncertain"].includes(boot.value.phase));
  const { instanceBusy, pending, slowOperation, error, needsCheck, locked, run, cancelStatus, progressGuard } = useOperationGate({
    blocked: () => recovering.value || startRequested.value || bootLocked.value || showLan.value || checkingLan.value || !!portableAction.value,
    onBegin() {
      imageNotice.value = "";
      rolledBackSnapshot.value = undefined;
    },
    onTimeout() { autoStartId.value = ""; },
    onSettled(operation) {
      if (operation === "status" && !canStart.value) autoStartId.value = "";
      if (operation === "create") snapshotCreation.value = undefined;
      if (operation === "start" || operation === "rollback") restoring.value = undefined;
    },
    failureMessage: (operation, message, code, grant) => failureMessage(operation, message, code, grant, snapshotCreation.value?.name)
  });
  const selectedSystem = computed(() => systems.value.find((system) => system.id === systemId.value));
  const selectedSnapshot = computed(() => desktop.value?.snapshots.find((snapshot) => snapshot.id === snapshotId.value));
  const factoryBaseline = computed(() => desktop.value?.factoryBaseline);
  const imageUpdates = computed(() => desktop.value?.imageUpdates);
  const selectedRestorePoint = computed(() => factoryBaseline.value?.id === snapshotId.value ? factoryBaseline.value : selectedSnapshot.value);
  const baseline = computed(() => {
    const current = desktop.value;
    if (!current?.baseline) return;
    return current.factoryBaseline?.id === current.baseline ? current.factoryBaseline : current.snapshots.find((snapshot) => snapshot.id === current.baseline);
  });
  const canEdit = computed(() => !!desktop.value && !pending.value && !locked.value && !needsCheck.value);
  const snapshotBlocked = computed(() => !imageUpdates.value && !factoryBaseline.value && desktop.value?.canSnapshot === false);
  const pendingRollbackId = computed(() => desktop.value && cloudOSPendingRollbackId(desktop.value));
  const repairable = computed(() => !!imageUpdates.value && desktop.value?.ready === false && isCloudOSRecoverableCacheReason(desktop.value.reason));
  const canStart = computed(() => !inspected.value && canEdit.value && (desktop.value?.ready === true || repairable.value) &&
    !(desktop.value?.mode === "keep" && imageUpdates.value?.draft) &&
    (!!imageUpdates.value || desktop.value?.mode === "keep" || (!!baseline.value && (desktop.value?.canSnapshot || !!factoryBaseline.value))));
  const canRecheck = computed(() => !pending.value && !locked.value &&
    (needsCheck.value || desktop.value?.ready === false || snapshotBlocked.value));
  const p3ManageLocked = computed(() => locked.value || p3Resolving.value);
  function closePanel(): void {
    if (locked.value) return;
    dialog.value = undefined;
    showSnapshots.value = showImageSettings.value = false;
    composingName.value = false;
    newDataDiskName.value = "";
  }

  return {
    props, supports, addNotice, inspected, inspectRetry, instanceError, instanceNotice, recovering, systems,
    systemId, desktop, startRequested, repairState, repairAutoStarted, showImageSettings, showLan,
    receiveNew, linuxLan, checkingLan, portableAction, imageNotice, showSnapshots, snapshotId, snapshotName,
    composingName, snapshotCreation, createdSnapshot, restoring, rolledBackSnapshot, autoStartId,
    selectedValue, dialog, panelOpen, dialogSection, trigger, grid, rememberTrigger, setSection, p3Mode,
    p3Layers, p3Resolving, dataDisks, newDataDiskName, winMode, draftByKey, desktopByKey, boot,
    bootLocked, instanceBusy, pending, slowOperation, error, needsCheck, locked, run, cancelStatus,
    progressGuard, selectedSystem, selectedSnapshot, factoryBaseline, imageUpdates, selectedRestorePoint,
    baseline, canEdit, snapshotBlocked, pendingRollbackId, repairable, canStart, canRecheck, p3ManageLocked,
    closePanel
  };
}
