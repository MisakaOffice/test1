import { computed, ref, shallowRef } from "vue";
import { isRecord } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import { requireAdminAuth } from "../auth/useAdminAuth";
import { importKey, type ImportedSystem } from "./desktopTypes";
import type { useDesktopState } from "./useDesktopState";
import type { useInventory } from "./useInventory";

export type DefaultBootStatus = {
  configured: boolean;
  kind?: "windows" | "linux";
  instanceId?: string;
  poolId?: string;
  slot?: "v0" | "v1";
  mode?: "restore" | "persist";
  timeoutMs?: number;
  label?: string;
  selectorReady?: boolean;
  reason?: string;
};

export type DefaultBootCandidate = {
  key: string;
  item: ImportedSystem;
  kind?: "windows" | "linux";
  reason: string;
  available: boolean;
  current: boolean;
};

type Context = Pick<ReturnType<typeof useDesktopState>, "props" | "supports" | "locked"> &
  Pick<ReturnType<typeof useInventory>, "imports">;

function isInstanceID(value: unknown): value is string {
  return typeof value === "string" && /^[a-f0-9]{32}$/.test(value);
}

export function parseDefaultBootStatus(value: unknown): DefaultBootStatus {
  if (!isRecord(value) || typeof value.configured !== "boolean") throw new Error("运行时未返回有效的默认启动状态。");
  const optionalText = (key: string) => value[key] === undefined || typeof value[key] === "string";
  const kind = value.kind;
  if (value.kind !== undefined && kind !== "windows" && kind !== "linux") throw new Error("默认启动系统类型无效。");
  if (!["kind", "instanceId", "poolId", "slot", "mode", "label", "reason", "selectorReady"].every(key =>
    key === "selectorReady" ? value.selectorReady === undefined || typeof value.selectorReady === "boolean" : optionalText(key))) {
    throw new Error("运行时返回的默认启动状态格式无效。");
  }
  if (value.timeoutMs !== undefined && (typeof value.timeoutMs !== "number" || !Number.isInteger(value.timeoutMs) ||
    value.timeoutMs < 100 || value.timeoutMs > 10000)) {
    throw new Error("默认启动倒计时格式无效。");
  }
  if (value.configured && (
    (kind !== "windows" && kind !== "linux") || !isInstanceID(value.instanceId) ||
    (value.slot !== "v0" && value.slot !== "v1") || (value.mode !== "restore" && value.mode !== "persist") ||
    (kind === "windows" && !isInstanceID(value.poolId))
  )) {
    throw new Error("已设置的默认启动状态缺少必要字段或取值无效。");
  }
  return {
    configured: value.configured,
    kind: kind as DefaultBootStatus["kind"],
    instanceId: value.instanceId as string | undefined,
    poolId: value.poolId as string | undefined,
    slot: value.slot as DefaultBootStatus["slot"],
    mode: value.mode as DefaultBootStatus["mode"],
    timeoutMs: value.timeoutMs as number | undefined,
    label: value.label as string | undefined,
    selectorReady: value.selectorReady as boolean | undefined,
    reason: value.reason as string | undefined
  };
}

export function useDefaultBoot(context: Context) {
  const { props, supports, locked, imports } = context;
  const showDefaultBoot = ref(false);
  const defaultBoot = shallowRef<DefaultBootStatus>();
  const defaultBootLoading = ref(false);
  const defaultBootBusy = ref("");
  const defaultBootError = ref("");
  const defaultBootNotice = ref("");
  let statusEpoch = 0;

  const defaultBootCandidates = computed<DefaultBootCandidate[]>(() => imports.value.map(item => {
    const os = item.osType.toLowerCase();
    const kind = os === "windows" ? "windows" as const : os === "linux" ? "linux" as const : undefined;
    const directBoot = !!kind && (kind !== "linux" || item.source === "linux-p3");
    const current = directBoot && !!defaultBoot.value?.configured &&
      defaultBoot.value.instanceId === item.instanceId && defaultBoot.value.kind === kind;
    let reason = "";
    if (!kind) reason = "仅支持 Windows 或 Linux 系统";
    else if (item.activity) reason = "此系统正在执行其他操作，请稍后再设置";
    else if (kind === "windows") {
      if (!item.bootDeploymentReserved) reason = "请先在编辑菜单部署独立引导";
      else if ((item.defaultMode ?? "restore") !== "persist") reason = "Windows 默认启动需要在编辑菜单切换为不还原模式";
    } else if (item.source !== "linux-p3") reason = "仅支持 Linux P3 实例池中的系统";
    else if (item.bootState === "backing-invalid") {
      reason = "系统映像缺失或已改变";
    }
    return { key: importKey(item), item, kind, reason, available: !reason && directBoot, current };
  }));

  async function loadDefaultBoot(): Promise<void> {
    if (!supports("default-boot-status") || locked.value || defaultBootBusy.value) return;
    const epoch = ++statusEpoch;
    defaultBootLoading.value = true;
    defaultBootError.value = "";
    try {
      const status = parseDefaultBootStatus(await requestMaintenance("default-boot-status"));
      if (epoch !== statusEpoch) return;
      defaultBoot.value = status;
    } catch (cause) {
      if (epoch !== statusEpoch) return;
      defaultBootError.value = maintenanceError(cause);
    } finally {
      if (epoch === statusEpoch) defaultBootLoading.value = false;
    }
  }

  function openDefaultBoot(): void {
    requireAdminAuth(() => {
      showDefaultBoot.value = true;
      defaultBootNotice.value = "";
      defaultBootError.value = "";
      void loadDefaultBoot();
    });
  }

  function closeDefaultBoot(): void {
    if (defaultBootBusy.value || !showDefaultBoot.value) return;
    statusEpoch++;
    defaultBootLoading.value = false;
    showDefaultBoot.value = false;
  }

  async function setDefaultBoot(candidate: DefaultBootCandidate): Promise<void> {
    if (!candidate.available || !candidate.kind || locked.value || defaultBootBusy.value || !supports("default-boot-set")) return;
    const epoch = ++statusEpoch;
    defaultBootBusy.value = candidate.key;
    defaultBootLoading.value = false;
    defaultBootError.value = defaultBootNotice.value = "";
    try {
      const status = parseDefaultBootStatus(await requestMaintenance("default-boot-set", { instanceId: candidate.item.instanceId, kind: candidate.kind }));
      if (epoch !== statusEpoch) return;
      defaultBoot.value = status;
      defaultBootNotice.value = `已设为默认启动系统：${candidate.item.name}`;
    } catch (cause) {
      if (epoch !== statusEpoch) return;
      defaultBootError.value = maintenanceError(cause);
    } finally {
      if (epoch === statusEpoch) defaultBootBusy.value = "";
    }
  }

  async function clearDefaultBoot(): Promise<void> {
    if (locked.value || defaultBootBusy.value || !supports("default-boot-clear")) return;
    const epoch = ++statusEpoch;
    defaultBootBusy.value = "clear";
    defaultBootLoading.value = false;
    defaultBootError.value = defaultBootNotice.value = "";
    try {
      const status = parseDefaultBootStatus(await requestMaintenance("default-boot-clear"));
      if (epoch !== statusEpoch) return;
      defaultBoot.value = status;
      defaultBootNotice.value = "已取消默认启动系统，重启后将进入 CloudOS 系统选单。";
    } catch (cause) {
      if (epoch !== statusEpoch) return;
      defaultBootError.value = maintenanceError(cause);
    } finally {
      if (epoch === statusEpoch) defaultBootBusy.value = "";
    }
  }

  return {
    showDefaultBoot, defaultBoot, defaultBootLoading, defaultBootBusy, defaultBootError, defaultBootNotice,
    defaultBootCandidates, loadDefaultBoot, openDefaultBoot, closeDefaultBoot, setDefaultBoot, clearDefaultBoot
  };
}
