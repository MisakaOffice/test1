import { computed, onBeforeUnmount, watch } from "vue";
import { type SystemCardModel as SystemCard } from "../systems/system-menu";
import type { CloudOSDesktopRepair } from "../../contracts/simple-types";
import { isRecord } from "../../contracts/maintenance";
import { maintenanceError, P3NotSubmitted, requestMaintenance } from "../../adapters/maintenance";
import { type DesktopStatus, type ImportedSystem, importKey, isWindowsMode, type BootMode } from "../systems/desktopTypes";
import { type Operation } from "../../shared/useOperationGate";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useInventory } from "../systems/useInventory";
import type { useDesktopStatus } from "../systems/useDesktopStatus";
import type { useSystemMenu } from "../systems/useSystemMenu";
import type { useInstanceDetails } from "../systems/useInstanceDetails";
import type { useDesktopRestore } from "../restore/useDesktopRestore";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "systems" | "systemId" | "desktop" | "startRequested" | "repairState"
    | "autoStartId" | "selectedValue" | "rememberTrigger" | "boot" | "instanceBusy" | "locked"
    | "imageUpdates" | "baseline" | "canStart" | "closePanel"
  > &
  Pick<ReturnType<typeof useInventory>, "refreshInstance" | "awaitWindowsReturn"> &
  Pick<ReturnType<typeof useDesktopStatus>, "runDesktop"> &
  Pick<ReturnType<typeof useSystemMenu>, "startReason" | "selectSystem"> &
  Pick<ReturnType<typeof useInstanceDetails>, "readP3Layers"> &
  Pick<ReturnType<typeof useDesktopRestore>, "runRestore">;

export function useSystemBoot(context: Context) {
  const {
    props, inspected, systems, systemId, desktop, startRequested, repairState, autoStartId, selectedValue,
    rememberTrigger, boot, instanceBusy, locked, imageUpdates, baseline, canStart, closePanel,
    refreshInstance, awaitWindowsReturn, runDesktop, startReason, selectSystem, readP3Layers, runRestore
  } = context;

  function cardCanStart(card: SystemCard): boolean {
    if (locked.value || startReason(card)) return false;
    if (card.imported) {
      if (card.source === "linux-p3") return props.p3Start === true;
      return props.winStart === true && card.osType.toLowerCase() === "windows";
    }
    return card.value === systemId.value && !inspected.value ? canStart.value : systems.value.some((system) => system.id === card.value);
  }
  function startCard(card: SystemCard): void {
    if (!cardCanStart(card)) return;
    rememberTrigger(card, "start");
    if (card.imported) {
      autoStartId.value = "";
      selectSystem(card.value);
      if (inspected.value && selectedValue.value === card.value) void startInstance(inspected.value);
      return;
    }
    if (card.value === systemId.value && !inspected.value) { startDesktop(); return; }
    autoStartId.value = card.value;
    selectSystem(card.value);
  }
  let disposed = false;
  async function checkP3(instanceId: string, draft: boolean): Promise<BootMode | undefined> {
    let timeout: number | undefined;
    try {
      const deadline = new Promise<never>((_, reject) => {
        timeout = window.setTimeout(() => reject(new Error("Linux 启动检查超时，请检查磁盘状态后重试。")), 9500);
      });
      const layers = props.p3Manage ? await Promise.race([readP3Layers(instanceId), deadline]) : undefined;
      if (draft && !layers?.draft) throw new Error("未找到本次更新草稿，请重新进入映像更新模式。");
      const mode = draft ? "draft" : layers?.defaultMode ?? "restore";
      if (mode === "persist" && layers?.draftArmed) throw new Error("检测到未消费的草稿启动标记。请从编辑菜单继续映像更新模式，或先处理草稿。");
      const slot = draft ? layers?.draft?.baseSlot : undefined;
      const data = await Promise.race([requestMaintenance("pool-p3-check", {source:"linux-p3", instanceId, ...(slot && { slot })}), deadline]);
      if (!isRecord(data) || data.source !== "linux-p3" || data.instanceId !== instanceId || data.slot !== slot) throw new Error("未收到此实例的启动检查回执。");
      if (data.status === "recovery-required") return;
      if (data.status !== "checked") throw new Error("未收到此实例的启动检查回执。");
      return mode;
    } finally {
      window.clearTimeout(timeout);
    }
  }
  async function startInstance(target: ImportedSystem, requested?: BootMode): Promise<void> {
    if (disposed || locked.value || inspected.value !== target) return;
    const linux = target.source === "linux-p3";
    if (linux ? !props.p3Start : !props.winStart || target.osType.toLowerCase() !== "windows" || requested === "draft") return;
    closePanel();
    const { instanceId } = target;
    const key = importKey(target);
    boot.value = { key, phase: "checking", message: linux ? "正在检查 Linux 启动资源…" : "正在检查 Windows 启动资源及上次启动状态，请勿关机…" };
    try {
      let mode: BootMode | undefined;
      if (linux) {
        mode = await checkP3(instanceId, requested === "draft");
      } else {
        await awaitWindowsReturn();
        const check = await requestMaintenance("pool-win-check", { instanceId });
        if (!isRecord(check) || check.instanceId !== instanceId || check.status !== "checked") throw new Error("未收到此 Windows 实例的启动预检回执。");
        if (check.defaultMode !== undefined && !isWindowsMode(check.defaultMode)) throw new Error("无法核实 Windows 默认启动模式。");
        mode = requested ?? check.defaultMode ?? target.defaultMode ?? "restore";
      }
      if (disposed || inspected.value !== target) return;
      if (!mode) {
        boot.value = { key, phase: "recovery", message: "上次更新中断。恢复将保留已提交的还原点，撤销未提交的替换。" };
        return;
      }
      boot.value = { key, mode, phase: "submitting", message: linux ? "正在完整校验映像并提交启动，请勿关机。" : "正在设置一次性 UEFI 启动，请勿关机。" };
      const data = linux ? await requestMaintenance("pool-p3-start", { source: "linux-p3", instanceId, mode }) :
        await requestMaintenance("pool-win-start", { instanceId, mode });
      if (!isRecord(data) || (linux && data.source !== "linux-p3") || data.instanceId !== instanceId || data.mode !== mode || data.status !== "reboot-requested") {
        throw new Error("未收到匹配的重启回执。");
      }
      boot.value = { key, mode, phase: "submitted", message: "已请求重启，请等待系统切换。" };
    } catch (cause) {
      if (disposed) return;
      const uncertain = boot.value?.phase === "submitting" && !(cause instanceof P3NotSubmitted);
      boot.value = { key, phase: uncertain ? "uncertain" : "failed", message: maintenanceError(cause) + (uncertain ? " 请核对本机启动状态，不要重复提交。" : "") };
    }
  }
  async function recoverP3(): Promise<void> {
    const target = inspected.value;
    if (target?.source !== "linux-p3" || boot.value?.phase !== "recovery" || boot.value.key !== importKey(target) || locked.value) return;
    instanceBusy.value = "p3-manage";
    try {
      const result = await requestMaintenance("pool-recover", { kind: "linux-v1", instanceId: target.instanceId });
      if (!isRecord(result) || result.instanceId !== target.instanceId || result.status !== "recovered") throw new Error("未收到此实例的恢复回执。");
      await refreshInstance(target);
      boot.value = { key: importKey(target), phase: "recovered", message: "恢复完成，请重新点击「启动系统」。" };
    } catch (cause) { boot.value.message = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  watch([canStart, systemId], ([ready, id]) => {
    if (!autoStartId.value) return;
    if (autoStartId.value !== id || inspected.value) { autoStartId.value = ""; return; }
    if (!ready) return;
    autoStartId.value = "";
    startDesktop();
  });
  const repairDefaults: Record<CloudOSDesktopRepair["phase"], string> = {
    scheduled: "检测到 Windows 上次未正常关机，正在自动修复：电脑将先进入 Windows 完成磁盘修复并自动重启，随后自动启动系统。",
    completed: "自动修复完成，正在启动系统…",
    failed: "自动修复未能完成，请进入 Windows 正常关机后重试。"
  };
  const repairMessage = computed(() => repairState.value ? (repairState.value.message || repairDefaults[repairState.value.phase]) : "");
  const pendingText: Record<Exclude<Operation, "create" | "rollback">, string> = {
    discover: "正在查找系统…",
    status: "正在检查系统…",
    start: "正在处理启动请求…",
    mode: "正在保存还原设置…",
    image: "正在处理映像操作…"
  };
  function startDesktop(): void {
    if (!canStart.value) return;
    const acceptStart = (result: DesktopStatus): void => {
      if (result.repair?.phase === "scheduled") {
        repairState.value = result.repair;
        startRequested.value = true;
        return;
      }
      startRequested.value = result.ready && (!!result.imageUpdates || result.mode === "keep" || !!baseline.value);
    };
    const snapshot = !imageUpdates.value && desktop.value?.mode === "restore" ? baseline.value : undefined;
    if (snapshot) {
      runRestore("start", snapshot, (id, onProgress) => props.runtime.desktopStart(id, onProgress), acceptStart);
    } else {
      runDesktop("start", (id) => props.runtime.desktopStart(id), acceptStart);
    }
  }
  onBeforeUnmount(() => { disposed = true; });

  return {
    cardCanStart, startCard, startInstance, recoverP3, repairMessage, pendingText, startDesktop
  };
}
