import { computed, ref, watch } from "vue";
import { isByteCount, isRecord } from "../../contracts/maintenance";
import { canMergeWindows, isWindowsResolveTarget, windowsResolveResult, type WindowsResolveRequest } from "../../contracts/windows-resolve";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useInventory } from "../systems/useInventory";
import type { WindowsMode } from "../systems/desktopTypes";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "instanceError" | "instanceNotice" | "p3Mode" | "p3Layers" | "p3Resolving"
    | "instanceBusy" | "locked" | "p3ManageLocked" | "dialogSection"
  > &
  Pick<ReturnType<typeof useInventory>, "refreshInstance" | "pendingOperation">;

export function useInstanceRestore(context: Context) {
  const {
    props, inspected, instanceError, instanceNotice, p3Mode, p3Layers, p3Resolving, instanceBusy, locked,
    p3ManageLocked, refreshInstance
  } = context;

  const canSetWinMode = computed(() => props.capabilities?.includes("pool-win-mode") === true);
  const canResolveWindows = computed(() => props.capabilities?.includes("pool-win-resolve") === true);
  const winPending = computed(() => !!inspected.value && context.pendingOperation.value?.instanceId === inspected.value.instanceId);
  const winTarget = computed(() => {
    const item = inspected.value;
    if (!canSetWinMode.value || !canResolveWindows.value || winPending.value || context.dialogSection.value !== "boot" || !item ||
        item.source || item.osType.toLowerCase() !== "windows" || item.defaultMode !== "persist") return;
    const target = { instanceId: item.instanceId, slot: item.defaultSlot, activeId: item.activeId,
      revision: item.v1Revision === undefined ? 0 : item.v1Revision };
    return isWindowsResolveTarget(target) ? target : undefined;
  });
  const winResolution = ref<"choose" | "confirm-discard">();
  watch(winTarget, () => { winResolution.value = undefined; }, { flush: "sync" });

  async function resolveWindows(action: WindowsResolveRequest["action"] | "ask-discard" | "cancel"): Promise<void> {
    const item = inspected.value;
    const target = winTarget.value;
    if (!item || !target || !winResolution.value || locked.value) return;
    if (action === "cancel") { winResolution.value = undefined; return; }
    if (action === "ask-discard") {
      winResolution.value = "confirm-discard";
      return;
    }
    if (action === "discard" && winResolution.value !== "confirm-discard") return;
    if (action === "save" && (winResolution.value !== "choose" || !canMergeWindows(target))) return;
    const request = { ...target, action };
    const expected = windowsResolveResult(request);
    instanceBusy.value = "win-resolve";
    instanceError.value = instanceNotice.value = "";
    let receipt: unknown;
    try {
      try {
        receipt = await requestMaintenance("pool-win-resolve", request);
      } catch (cause) {
        await refreshInstance(item).catch(() => undefined);
        throw cause;
      }
      if (!isRecord(receipt) || receipt.instanceId !== expected.instanceId || receipt.defaultMode !== expected.defaultMode ||
          receipt.defaultSlot !== expected.defaultSlot || receipt.v1Revision !== expected.v1Revision) {
        throw new Error("未收到匹配的 Windows 还原回执，请重新检查。");
      }
      await refreshInstance(item);
      const current = inspected.value;
      if (!current || current.source || current.osType.toLowerCase() !== "windows" || current.instanceId !== expected.instanceId ||
          current.defaultMode !== expected.defaultMode || current.defaultSlot !== expected.defaultSlot ||
          (current.v1Revision === undefined ? 0 : current.v1Revision) !== expected.v1Revision) {
        throw new Error("无法核实 Windows 还原模式和版本，请重新检查。");
      }
      instanceNotice.value = action === "save" ? `已合并到 V1 r${expected.v1Revision} 并切回还原。` : "已放弃系统盘更改并切回还原。";
    } catch (cause) {
      instanceError.value = maintenanceError(cause) + (winPending.value ? " 请关闭窗口，在首页核对未决事务。" : "");
    }
    finally { winResolution.value = undefined; instanceBusy.value = undefined; }
  }

  async function switchWinMode(mode: WindowsMode): Promise<void> {
    const item = inspected.value;
    if (!canSetWinMode.value || winPending.value || !item || item.source || item.osType.toLowerCase() !== "windows" ||
        mode === (item.defaultMode ?? "restore") || locked.value) return;
    instanceError.value = instanceNotice.value = "";
    if (mode === "restore" && canResolveWindows.value) {
      if (!winTarget.value) instanceError.value = "无法核实 Windows 工作层或还原点版本，请刷新系统列表。";
      else winResolution.value = "choose";
      return;
    }
    instanceBusy.value = "win-mode";
    try {
      const receipt = await requestMaintenance("pool-win-mode", { instanceId: item.instanceId, mode });
      if (!isRecord(receipt) || receipt.instanceId !== item.instanceId || receipt.defaultMode !== mode) throw new Error("未收到匹配的 Windows 模式切换回执。");
      await refreshInstance(item);
      if ((inspected.value?.defaultMode ?? "restore") !== mode) throw new Error("无法核实 Windows 默认启动模式，请重新检查。");
      instanceNotice.value = `默认启动模式已改为${mode === "persist" ? "不还原" : "还原"}。`;
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  const winHasV1 = computed(() => inspected.value?.defaultSlot === "V1" || (isByteCount(inspected.value?.v1Revision) && inspected.value.v1Revision > 0));
  async function switchWinSlot(slot: "V0" | "V1"): Promise<void> {
    const item = inspected.value;
    if (!props.winStart || !item || item.source || item.osType.toLowerCase() !== "windows" || !winHasV1.value ||
        slot === (item.defaultSlot ?? "V0") || locked.value) return;
    instanceBusy.value = "win-slot";
    instanceError.value = instanceNotice.value = "";
    try {
      const receipt = await requestMaintenance("pool-win-slot", { instanceId: item.instanceId, slot });
      if (!isRecord(receipt) || receipt.instanceId !== item.instanceId || receipt.slot !== slot) throw new Error("未收到匹配的 Windows 还原点切换回执。");
      await refreshInstance(item);
      if (inspected.value?.defaultSlot !== slot) throw new Error("无法核实 Windows 默认还原点，请重新检查。");
      instanceNotice.value = `默认还原点已切换至 ${slot}。`;
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  async function switchP3Slot(slot: "v0" | "v1"): Promise<void> {
    const item = inspected.value;
    if (!props.p3Manage || !item || item.source !== "linux-p3" || p3ManageLocked.value || p3Layers.value?.draft) return;
    instanceBusy.value = "p3-manage"; instanceError.value = instanceNotice.value = "";
    try {
      const receipt = await requestMaintenance("pool-p3-slot", {instanceId: item.instanceId, slot});
      if (!isRecord(receipt) || receipt.instanceId !== item.instanceId || (receipt.defaultSlot && receipt.defaultSlot !== slot.toUpperCase())) throw new Error("未收到匹配的 Linux 还原点切换回执。");
      await refreshInstance(item);
      instanceNotice.value = `默认启动还原点已切换至 ${slot.toUpperCase()}。`;
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  function selectP3Mode(mode: "restore" | "persist"): void {
    if (p3ManageLocked.value) return;
    p3Mode.value = mode;
    const layers = p3Layers.value;
    if (!layers || mode === layers.defaultMode || p3Resolving.value) return;
    void switchP3Mode(mode);
  }
  async function switchP3Mode(mode: "restore" | "persist", action?: "save" | "discard" | "cancel"): Promise<void> {
    const item = inspected.value;
    const layers = p3Layers.value;
    if (!props.p3Manage || !item || item.source !== "linux-p3" || !layers || locked.value) return;
    if (action && (!layers.hasPersistentLayer || (action === "save" && layers.conflictWithV1))) return;
    p3Mode.value = layers.defaultMode;
    instanceError.value = instanceNotice.value = "";
    if (action === "cancel") { instanceNotice.value = "已取消切换，保留当前持久工作层。"; return; }
    instanceBusy.value = "p3-manage";
    try {
      const receipt = await requestMaintenance("pool-p3-mode", { instanceId: item.instanceId, mode, ...(action ? { action } : {}) });
      if (!isRecord(receipt) || receipt.instanceId !== item.instanceId) throw new Error("未收到匹配的 Linux 模式切换回执。");
      await refreshInstance(item);
      instanceNotice.value = action === "save" ? "已将工作层合并保存为新 V1 并切回还原。" : action === "discard" ? "已放弃工作层并切回还原。" :
        `默认启动模式已改为${mode === "persist" ? "不还原" : "还原"}。`;
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  const p3Slot = computed(() => p3Layers.value?.defaultSlot === "v1" ? "V1" : "V0");

  return {
    canSetWinMode, canResolveWindows, winPending, winTarget, winResolution, resolveWindows, switchWinMode, winHasV1,
    switchWinSlot, switchP3Slot, selectP3Mode, switchP3Mode, p3Slot
  };
}
