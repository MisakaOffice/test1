import { computed } from "vue";
import { CLOUDOS_FACTORY_BASELINE_ID, isCloudOSDesktopRestoreProgress, isCloudOSDesktopSnapshotName, isCloudOSDesktopSnapshotProgress } from "../../contracts/simple-types";
import { CLOUDOS_RECOVERABLE_CACHE_HINT } from "../../adapters/desktop-display";
import type { CloudOSDesktopRestoreProgress, CloudOSDesktopSnapshot, CloudOSDesktopSnapshotProgress, PersistentImageOperation } from "../../contracts/simple-types";
import type { DesktopResult, DesktopStatus, RestoreOperation } from "../systems/desktopTypes";
import { describeSnapshotRefusal } from "./diagnostics";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useInventory } from "../systems/useInventory";
import type { useDesktopStatus } from "../systems/useDesktopStatus";
import type { useImageActions } from "../images/useImageActions";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "desktop" | "startRequested" | "repairState" | "showImageSettings" | "imageNotice" | "dialogSection"
    | "showSnapshots" | "snapshotName" | "composingName" | "snapshotCreation" | "createdSnapshot"
    | "restoring" | "rolledBackSnapshot" | "setSection" | "slowOperation" | "needsCheck" | "progressGuard"
    | "selectedSnapshot" | "factoryBaseline" | "imageUpdates" | "selectedRestorePoint" | "baseline"
    | "canEdit" | "snapshotBlocked" | "pendingRollbackId" | "repairable" | "closePanel"
  > &
  Pick<ReturnType<typeof useInventory>, "showGrid"> &
  Pick<ReturnType<typeof useDesktopStatus>, "runDesktop"> &
  Pick<ReturnType<typeof useImageActions>, "imageActions" | "imageSlotLabel" | "runImage">;

export function useDesktopRestore(context: Context) {
  const {
    props, desktop, startRequested, repairState, showImageSettings, imageNotice, dialogSection, showSnapshots, snapshotName,
    composingName, snapshotCreation, createdSnapshot, restoring, rolledBackSnapshot, setSection,
    slowOperation, needsCheck, progressGuard, selectedSnapshot, factoryBaseline, imageUpdates,
    selectedRestorePoint, baseline, canEdit, snapshotBlocked, pendingRollbackId, repairable, closePanel,
    showGrid, runDesktop, imageActions, imageSlotLabel, runImage
  } = context;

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
  const imageModeHint = computed(() => {
    const updates = imageUpdates.value;
    if (!updates) return "";
    if (desktop.value?.mode === "keep") {
      if (updates.draft) return "检测到旧更新草稿，请先切回还原模式。切换只修改启动策略，不会合并或删除草稿。之后请在「合并映像」中处理原草稿。";
      const detail = !updates.persistent ? "首次启动时才创建独立工作层，启动前可直接切回还原。"
        : imageActions.value.includes("persist-publish") ? "切回还原时可保存或放弃工作层中的更改。"
        : "更改基于 V0，不能覆盖已有的 V1。切回还原时只能放弃更改。";
      return `不还原：每次启动都保留 C: 的所有更改，重启后依旧不还原。${detail}`;
    }
    return `还原：每次启动前将 C: 恢复到默认还原点 ${imageSlotLabel(updates.version)}。` +
      (updates.draft ? "请先合并或放弃原更新草稿，再切换为不还原。" : "");
  });
  const imageKeepMode = computed(() => !!imageUpdates.value && desktop.value?.mode === "keep");
  const desktopModeHint = computed(() => {
    const hint = imageModeHint.value || (desktop.value?.mode === "keep" ? "不还原：下次启动保留 C: 的更改。" :
      factoryBaseline.value ? "每次启动前将 C: 恢复到根还原点。" : `每次启动前将 C: 恢复到基准快照${baseline.value ? `「${baseline.value.name}」` : ""}。`);
    return `${hint} 个人数据盘不受影响。`;
  });
  const canImageKeep = computed(() => !!imageUpdates.value && !imageUpdates.value.draft && !imageKeepMode.value && canEdit.value && desktop.value?.ready === true);
  const canImageRestore = computed(() => imageKeepMode.value && canEdit.value);
  function imageKeepChanges(): void {
    if (!canImageKeep.value) return;
    runDesktop("mode", (id) => props.runtime.desktopMode(id, "keep"));
  }
  function imageSelectRestore(): void {
    if (!canImageRestore.value) return;
    if (!imageUpdates.value?.persistent) {
      runDesktop("mode", (id) => props.runtime.desktopMode(id, "restore", CLOUDOS_FACTORY_BASELINE_ID));
      return;
    }
    setSection("restore-switch");
  }
  function finishRestoreSwitch(operation: PersistentImageOperation): void {
    if (dialogSection.value !== "restore-switch" || !canImageRestore.value || !imageUpdates.value?.persistent || !imageActions.value.includes(operation)) return;
    closePanel();
    runImage(operation, () => {
      imageNotice.value = operation === "persist-publish" ? "已合并更改并切回还原模式。" : "已放弃更改并切回还原模式。";
    });
  }
  function selectDesktopMode(mode: "restore" | "persist"): void {
    if (mode === "persist") imageUpdates.value ? imageKeepChanges() : keepChanges();
    else imageUpdates.value ? imageSelectRestore() : selectRestore();
  }
  const snapshotRefusal = computed(() => snapshotBlocked.value && !needsCheck.value ? describeSnapshotRefusal(desktop.value?.reason) : undefined);
  const snapshotOnlyBlock = computed(() => !!snapshotRefusal.value && desktop.value?.mode === "keep" && desktop.value.ready);
  const statusHint = computed(() => {
    const current = desktop.value;
    if (!current || needsCheck.value || startRequested.value || repairState.value || (snapshotRefusal.value && (showSnapshots.value || snapshotOnlyBlock.value))) return "";
    if (repairable.value) return CLOUDOS_RECOVERABLE_CACHE_HINT;
    return snapshotRefusal.value?.reason || current.reason || (current.ready ? "" : "系统暂不可启动。");
  });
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
  function formatDate(value: string): string {
    const timestamp = Date.parse(value);
    return Number.isNaN(timestamp) ? value : snapshotDate.format(timestamp);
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
      const currentRequest = progressGuard("create");
      return props.runtime.desktopCreate(id, name, (progress) => {
        if (currentRequest() && isCloudOSDesktopSnapshotProgress(progress)) {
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
    if (showGrid.value) setSection("snapshots");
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
      const currentRequest = progressGuard(operation);
      return invoke(id, (progress) => {
        if (currentRequest() && isCloudOSDesktopRestoreProgress(progress, operation === "start")) {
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

  return {
    canKeep, canUseSnapshots, canSelectRestore, invalidSnapshotName, canSubmitSnapshot, canSetBaseline,
    canRollback, imageKeepMode, desktopModeHint, canImageKeep, canImageRestore, finishRestoreSwitch,
    selectDesktopMode, snapshotRefusal, snapshotOnlyBlock, statusHint, snapshotStages, restoreStatusText,
    formatDate, keepChanges, setBaseline, createSnapshot, runRestore, rollbackSnapshot
  };
}
