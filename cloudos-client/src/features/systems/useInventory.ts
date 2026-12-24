import { computed, onBeforeUnmount, ref, shallowRef } from "vue";
import { type SystemCardModel as SystemCard } from "./system-menu";
import { hasText, isRecord, isUniqueList } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import { type ImportedSystem, importKey, isWindowsMode, windowsStartBlock } from "./desktopTypes";
import type { useDesktopState } from "./useDesktopState";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "recovering" | "systems"
  >;

export function useInventory(context: Context) {
  const {
    props, inspected, recovering, systems
  } = context;

  const imports = shallowRef<ImportedSystem[]>([]);
  const windowsBoot = ref<Record<string, string>>({});
  const warmTimes = new Map<string, number>();
  let initialWarmRequested = false;
  const pendingReturn = computed(() => imports.value.some(item => !item.source && item.osType.toLowerCase() === "windows" && item.activity === "pending-boot"));
  const settlingReturn = ref(false);
  let settling: Promise<void> | undefined;
  function settleWindowsReturn(): void {
    if (settling || !pendingReturn.value || !props.capabilities?.includes("pool-win-return")) return;
    settling = runWindowsReturn();
  }
  function warmWindows(item: ImportedSystem, force = false): void {
    if (!props.capabilities?.includes("pool-win-warm") || item.source || item.osType.toLowerCase() !== "windows") return;
    if (pendingReturn.value || windowsStartBlock(windowsBoot.value[importKey(item)])) return;
    const now = Date.now();
    if (!force && now - (warmTimes.get(item.instanceId) ?? 0) < 1500) return;
    warmTimes.set(item.instanceId, now);
    void requestMaintenance("pool-win-warm", { instanceId: item.instanceId }).catch(() => undefined);
  }
  function warmInitialWindows(items: ImportedSystem[], preferred?: string): void {
    if (initialWarmRequested || pendingReturn.value) return;
    const eligible = items.filter(item => !item.source && item.osType.toLowerCase() === "windows" &&
      !item.dataDiskId && !windowsStartBlock(windowsBoot.value[importKey(item)]));
    const candidate = eligible.find(item => item.instanceId === preferred) ?? eligible[0];
    if (!candidate) return;
    initialWarmRequested = true;
    warmWindows(candidate, true);
  }
  function awaitWindowsReturn(): Promise<void> {
    return settling ?? Promise.resolve();
  }
  async function runWindowsReturn(): Promise<void> {
    settlingReturn.value = true;
    try {
      const result = await requestMaintenance("pool-win-return");
      if (isRecord(result) && result.reconciled === true) await loadImports();
    } catch {
      return;
    } finally {
      settlingReturn.value = false;
    }
  }
  function needsWindowsInspection(item: ImportedSystem): boolean {
    return !!props.canInspect && !item.source && item.osType.toLowerCase() === "windows" &&
      !windowsBoot.value[importKey(item)] && item.bootDeploymentReserved !== true && !pendingReturn.value;
  }
  function recordWindowsBoot(item: ImportedSystem, result: unknown) {
    if (!isRecord(result) || result.instanceId !== item.instanceId || result.source !== undefined ||
        (result.bootState !== undefined && !hasText(result.bootState))) throw new Error("无法核实此 Windows 实例的引导状态，请重试。");
    if (item.activity === "pending-boot" || result.activity === "pending-boot") return;
    if (hasText(result.bootState)) windowsBoot.value[importKey(item)] = result.bootState;
  }
  async function inspectWindowsStart(item: ImportedSystem): Promise<string | undefined> {
    let timeout: number | undefined;
    try {
      const deadline = new Promise<never>((_, reject) => {
        timeout = window.setTimeout(() => reject(new Error("引导检查超时，请重试或在编辑菜单查看信息。")), 4000);
      });
      const result = await Promise.race([requestMaintenance("pool-inspect", { instanceId: item.instanceId }), deadline]);
      if (!imports.value.includes(item)) return "系统列表已变化，请重新选择实例。";
      recordWindowsBoot(item, result);
    } catch (cause) { return maintenanceError(cause); }
    finally { window.clearTimeout(timeout); }
  }
  const importError = ref("");
  const loadingImports = ref(false);
  const ambiguousIds = computed(() => {
    const seen = new Set<string>();
    const duplicates = new Set<string>();
    for (const item of imports.value) {
      if (seen.has(item.instanceId)) duplicates.add(item.instanceId);
      seen.add(item.instanceId);
    }
    return duplicates;
  });
  type PendingOperation = { kind: "enroll" | "delete" | "win-save" | "win-discard"; instanceId: string };
  function validPending(value: unknown): value is PendingOperation {
    return isRecord(value) && (value.kind === "enroll" || value.kind === "delete" || value.kind === "win-save" || value.kind === "win-discard") &&
      typeof value.instanceId === "string" && /^[a-f0-9]{32}$/.test(value.instanceId);
  }
  const pendingOperation = ref<PendingOperation>();
  const confirmRecovery = ref(false);
  const recoverError = ref("");
  const recoverNotice = ref("");
  async function recoverPending(): Promise<void> {
    const pending = pendingOperation.value;
    if (!props.canRecover || !pending || !confirmRecovery.value || recovering.value) return;
    recovering.value = true;
    recoverError.value = recoverNotice.value = "";
    confirmRecovery.value = false;
    try {
      const data = await requestMaintenance("pool-recover", { kind: pending.kind, instanceId: pending.instanceId });
      if (!isRecord(data) || data.schemaVersion !== 1 || data.pendingOperation !== undefined) throw new Error("实例目录回执无效。");
      await loadImports();
      if (importError.value || pendingOperation.value) throw new Error(importError.value || "仍有未决事务，请重新核对。");
      recoverNotice.value = "已完成未决事务。";
    } catch (cause) { recoverError.value = maintenanceError(cause); }
    finally { recovering.value = false; }
  }
  let inventoryEpoch = 0;
  const transientBusy = /正忙|busy|temporarily unavailable|another operation may be running/i;
  async function requestInventory(epoch: number): Promise<unknown> {
    for (let attempt = 0; ; attempt++) {
      try {
        return await requestMaintenance("pool-inventory");
      } catch (cause) {
        if (attempt >= 5 || epoch !== inventoryEpoch || !transientBusy.test(maintenanceError(cause))) throw cause;
        await new Promise(resolve => setTimeout(resolve, 400 * (attempt + 1)));
      }
    }
  }
  async function loadImports() {
    const epoch = ++inventoryEpoch;
    loadingImports.value = true;
    try {
      const data = await requestInventory(epoch);
      if (epoch !== inventoryEpoch) return;
      if (isRecord(data) && data.pendingOperation !== undefined && !validPending(data.pendingOperation)) throw new Error("返回的系统列表无效。");
      const pending = isRecord(data) && validPending(data.pendingOperation) ? data.pendingOperation : undefined;
      if (pending?.kind !== pendingOperation.value?.kind || pending?.instanceId !== pendingOperation.value?.instanceId) {
        confirmRecovery.value = false;
        recoverError.value = recoverNotice.value = "";
      }
      pendingOperation.value = pending;
      if (!isRecord(data) || data.schemaVersion !== 1 || !isUniqueList(data.systems,
        (item): item is ImportedSystem => isRecord(item) && typeof item.instanceId === "string" && /^[a-f0-9]{32}$/.test(item.instanceId) &&
          hasText(item.name) && hasText(item.osType) && hasText(item.version) &&
          (item.source === undefined || (item.source === "linux-p3" && item.osType === "linux")) &&
          (item.osType.toLowerCase() !== "windows" || item.defaultMode === undefined || isWindowsMode(item.defaultMode)) &&
          (item.defaultSlot === undefined || item.defaultSlot === "V0" || item.defaultSlot === "V1"), importKey)) throw new Error("返回的系统列表无效。");
      const states: Record<string, string> = {};
      for (const item of data.systems) {
        if (item.source || item.osType.toLowerCase() !== "windows" || item.activity === "pending-boot") continue;
        const key = importKey(item);
        if (hasText(item.bootState)) states[key] = item.bootState;
        else if (windowsStartBlock(windowsBoot.value[key])) states[key] = windowsBoot.value[key];
      }
      windowsBoot.value = states;
      imports.value = [...data.systems];
      importError.value = "";
      const preferred = isRecord(data) && typeof data.defaultInstanceId === "string" ? data.defaultInstanceId : undefined;
      warmInitialWindows(imports.value, preferred);
      settleWindowsReturn();
    } catch (cause) {
      if (epoch !== inventoryEpoch) return;
      importError.value = maintenanceError(cause);
    } finally {
      if (epoch === inventoryEpoch) loadingImports.value = false;
    }
  }
  const systemCards = computed<SystemCard[]>(() => [
    ...systems.value.map((system) => ({ value: system.id, name: system.name, osType: system.osType, version: system.version, imported: false })),
    ...imports.value.map((item) => ({ value: importKey(item), name: item.name, osType: item.osType, version: item.version, imported: true, source: item.source }))
  ]);
  const showGrid = computed(() => systemCards.value.length > 0);
  async function refreshInstance(item: ImportedSystem): Promise<void> {
    await loadImports();
    if (importError.value) throw new Error(importError.value);
    const refreshed = imports.value.find(candidate => importKey(candidate) === importKey(item));
    if (!refreshed) throw new Error(importError.value || "无法重新获取此实例，请刷新系统列表。");
    inspected.value = refreshed;
  }
  onBeforeUnmount(() => { inventoryEpoch++; });

  return {
    imports, windowsBoot, settlingReturn, awaitWindowsReturn, needsWindowsInspection, recordWindowsBoot, inspectWindowsStart, importError, loadingImports,
    warmWindows,
    ambiguousIds, pendingOperation, confirmRecovery, recoverError, recoverNotice,
    recoverPending, loadImports, systemCards, showGrid, refreshInstance
  };
}
