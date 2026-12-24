import type { CloudOSRuntimeApi, CloudOSSystem } from "../contracts/types";
import type { CloudOSDesktopStatus, CloudOSDesktopMode } from "../contracts/simple-types";
import { canRunCloudOSDesktopImage, isPersistentImageOperation } from "../contracts/simple-types";
import type { MaintenanceOperation, MaintenanceReply } from "../contracts/maintenance";
import { isWindowsResolveRequest, windowsResolveResult } from "../contracts/windows-resolve";
import type { CloudOSLanSnapshot } from "../contracts/lan-types";
import type { CloudOSPortableRuntimeApi } from "../contracts/portable-types";

const previewSystems: CloudOSSystem[] = [
  { id: "office", name: "办公 Windows 10 LTSC", osType: "windows", bootMode: "uefi", version: "V1 r3", ready: true },
  { id: "lab", name: "实验桌面", osType: "windows", bootMode: "uefi", version: "V0", ready: true },
  { id: "repair", name: "待修复 Windows", osType: "windows", bootMode: "uefi", version: "V1 r1", ready: false },
  { id: "repair-done", name: "修复完成 Windows", osType: "windows", bootMode: "uefi", version: "V1 r1", ready: true }
];

const repairReason = "出厂桌面 helper baseline-start 未完成：exit status 1：cloudos-factory-native: factory-native requires offline maintenance: WINCACHE $LogFile: first restart page: unsupported NTFS journal 2.0 (2.0 can retain Windows cached metadata)";
const repairUpdates = { debugNoGrant: true as const, updateWorkflowNoGrant: true as const, version: "V1" as const, draft: false, previous: "V0" as const, publishedRevision: 1, publishedReleaseId: "d".repeat(64) };
const GIB = 1024 ** 3;
const labStorage = { cacheTotalBytes: 480 * GIB, cacheFreeBytes: 212 * GIB, baseBytes: 38 * GIB, activeBytes: 9 * GIB, publishedBytes: 46 * GIB, reclaimableBytes: 12 * GIB, orphanBytes: 3 * GIB,
  baseDynamic: false, baseVirtualBytes: 38 * GIB, baseCompactEstimateBytes: 21 * GIB as number | undefined };
const defaultStorage: Record<string, typeof labStorage> = { lab: labStorage };

const labStatus: CloudOSDesktopStatus = {
  systemId: "lab", mode: "restore", baseline: "factory-baseline", ready: true, canSnapshot: false, snapshots: [],
  factoryBaseline: { id: "factory-baseline", name: "根还原点" },
  imageUpdates: { debugNoGrant: true, updateWorkflowNoGrant: true, version: "V1", draft: false, previous: "V0", publishedRevision: 3, publishedReleaseId: "a".repeat(64) }
};
const defaultState: Record<string, CloudOSDesktopStatus> = {
  office: {
    systemId: "office", mode: "keep", baseline: "", ready: true, canSnapshot: true,
    snapshots: [
      { id: "snap-1", name: "装完办公软件", createdAt: "2026-12-01T08:00:00Z" },
      { id: "snap-2", name: "更新驱动后", createdAt: "2026-12-04T09:30:00Z" }
    ]
  },
  lab: labStatus,
  repair: {
    systemId: "repair", mode: "restore", baseline: "factory-baseline", ready: false, canSnapshot: false, snapshots: [], reason: repairReason,
    factoryBaseline: { id: "factory-baseline", name: "映像还原点" }, imageUpdates: repairUpdates
  },
  "repair-done": {
    systemId: "repair-done", mode: "restore", baseline: "factory-baseline", ready: true, canSnapshot: false, snapshots: [],
    factoryBaseline: { id: "factory-baseline", name: "映像还原点" }, imageUpdates: repairUpdates, repair: { phase: "completed" }
  }
};

const delay = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
const unsupported = async () => ({ ok: false as const, errorCode: "preview", message: "预览模式不执行真实操作。" });
const ok = (status: CloudOSDesktopStatus) => ({ ok: true as const, ...status });
const withoutStorage = (status: CloudOSDesktopStatus): CloudOSDesktopStatus => {
  if (!status.imageUpdates?.storage) return status;
  const { storage: _storage, ...rest } = status.imageUpdates;
  return { ...status, imageUpdates: rest };
};

export function createPreview(base: CloudOSRuntimeApi, search: string) {
  const menu = new URLSearchParams(search).get("menu");
  const primary: CloudOSSystem = { id: "lab", name: "Windows 11 主系统", osType: "windows", bootMode: "uefi", version: "V1 r3", ready: true };
  const systems = menu === "blank" ? [] : menu === "multi" ? [primary] : structuredClone(previewSystems);
  const state = structuredClone(defaultState);
  const runtime = previewRuntime(base, () => {
    const updates = state.lab.imageUpdates!;
    return systems.map(system => system.id !== "lab" ? system :
      { ...system, version: updates.version === "V1" ? `V1 r${updates.publishedRevision}` : "V0" });
  }, state, structuredClone(defaultStorage));
  const instances: PreviewInstance[] = menu === "multi" ? [
    { ...linuxInstance("1".repeat(32), "Ubuntu 24.04", 3), mode: "persist", persistentSlot: "v1" },
    { ...linuxInstance("2".repeat(32), "Debian 12", 1), draft: true },
  ] : [];
  if (menu !== "blank") instances.push({ instanceId: "b".repeat(32), name: menu === "multi" ? "Windows 10（导入）" : "考试系统", osType: "windows", slot: "v0", revision: 3, deployed: false });
  let sequence = 100;
  const nextId = () => (++sequence).toString(16).padStart(32, "0");
  const request = menuMaintenance(systems, instances, nextId);
  return { runtime: { ...runtime, ...menuTransfers(instances, state, systems, nextId) }, request };
}

export function previewRuntime(base: CloudOSRuntimeApi, systems = () => previewSystems, state = defaultState, storage = defaultStorage): CloudOSRuntimeApi {
  return {
    ...base,
    uiMode: "boot-selector",
    discover: async () => { await delay(); return { systems: systems(), snapshots: [], targetDisks: [] }; },
    desktopStatus: async (id) => {
      await delay();
      if (!state[id]) return unsupported();
      const status = state[id];
      const result = ok(status.imageUpdates && storage[id] ? { ...status, imageUpdates: { ...status.imageUpdates, storage: storage[id] } } : status);
      if (id === "repair-done") state[id] = { ...state[id], repair: undefined };
      return result;
    },
    desktopMode: async (id, mode: CloudOSDesktopMode, snapshotId) => {
      await delay();
      const current = state[id];
      if (!current) return unsupported();
      if (current.imageUpdates && (mode === "keep" ? current.imageUpdates.draft :
        current.imageUpdates.persistent || snapshotId !== current.factoryBaseline?.id)) return unsupported();
      state[id] = { ...current, mode, baseline: snapshotId ?? current.baseline };
      return ok(state[id]);
    },
    desktopCreate: async (id, name, onProgress) => {
      if (!state[id]?.canSnapshot) return unsupported();
      for (const done of [256, 768, 1024]) { await delay(300); onProgress?.({ event: "snapshot-progress", phase: done < 1024 ? "capture" : "finalize", done, total: 1024 }); }
      state[id] = { ...state[id], snapshots: [...state[id].snapshots, { id: `snap-${Date.now()}`, name, createdAt: new Date().toISOString() }] };
      return ok(state[id]);
    },
    desktopRollback: async (id, snapshotId, onProgress) => {
      if (!state[id]?.canSnapshot) return unsupported();
      for (const phase of ["checksum", "apply", "flush"] as const) { await delay(300); onProgress?.({ event: "restore-progress", phase, done: 1, total: 1 }); }
      state[id] = { ...state[id], baseline: snapshotId }; return ok(state[id]);
    },
    desktopStart: async (id) => {
      await delay(600);
      if (!state[id]) return unsupported();
      if (id === "repair") return ok({ ...state[id], repair: { phase: "scheduled" } });
      const updates = state[id].imageUpdates;
      if (updates && state[id].mode === "keep") {
        if (updates.draft) return unsupported();
        if (!updates.persistent) state[id] = { ...state[id], imageUpdates: { ...updates, persistent: true } };
      }
      return ok(state[id]);
    },
    desktopImage: async (id, operation) => {
      await delay(400);
      const current = state[id];
      if (!current?.imageUpdates || !canRunCloudOSDesktopImage({ ...current.imageUpdates, storage: storage[id] ?? current.imageUpdates.storage }, operation, current.mode)) return unsupported();
      state[id] = withoutStorage(state[id]);
      const updates = state[id].imageUpdates!;
      if (operation === "reclaim") {
        const usage = storage[id];
        const bytes = usage ? usage.reclaimableBytes + usage.orphanBytes : 0;
        if (usage) storage[id] = { ...usage, cacheFreeBytes: usage.cacheFreeBytes + bytes, reclaimableBytes: 0, orphanBytes: 0 };
        return ok({ ...state[id], imageUpdates: { ...updates, reclaimed: { files: bytes ? ["retired-2.vhdx", "recovery-1.vhdx"] : [], bytes, skipped: [] } } });
      }
      if (operation === "compact-base") {
        await delay(1500);
        const usage = storage[id];
        const bytes = usage?.baseCompactEstimateBytes ?? 0;
        if (usage) storage[id] = { ...usage, cacheFreeBytes: usage.cacheFreeBytes + bytes, baseBytes: usage.baseBytes - bytes, baseDynamic: true, baseCompactEstimateBytes: undefined };
        return ok({ ...state[id], imageUpdates: { ...updates, compactedBytes: bytes } });
      }
      if (operation === "update" || operation === "resume") state[id] = { ...state[id], imageUpdates: { ...updates, draft: true } };
      if (operation === "discard" || operation === "publish" || isPersistentImageOperation(operation)) {
        const { persistent: _persistent, ...resolved } = updates;
        resolved.draft = false;
        if (operation === "publish" || operation === "persist-publish") {
          resolved.version = "V1";
          resolved.previous = "V0";
          resolved.publishedRevision = (updates.publishedRevision ?? 0) + 1;
          resolved.publishedReleaseId = resolved.publishedRevision.toString(16).padStart(64, "0");
        }
        state[id] = { ...state[id], mode: "restore", imageUpdates: resolved };
      }
      if (operation === "rollback") state[id] = { ...state[id], imageUpdates: { ...updates, version: updates.previous as "V0" | "V1", previous: updates.version } };
      return ok(state[id]);
    },
    reboot: unsupported,
    shutdown: unsupported
  } as CloudOSRuntimeApi;
}

type Slot = "v0" | "v1";
type PreviewInstance = { instanceId: string; name: string; slot: Slot; revision: number } & (
  { osType: "linux"; lineage: string; mode: "restore" | "persist"; persistentSlot?: Slot; draft?: boolean } |
  { osType: "windows"; deployed: boolean; storageOnly?: boolean; defaultMode?: "restore" | "persist"; activeId?: string; unmerged?: boolean }
);
type PreviewDisk = { diskId: string; name: string; osType: string; format: string; capacityBytes: number; boundInstanceId?: string };

const menuCapabilities: MaintenanceOperation[] = [
  "factory-rename", "storage-preview", "pool-inventory", "pool-list", "pool-inspect", "pool-rename", "pool-delete",
  "pool-deploy-boot", "pool-win-warm", "pool-win-check", "pool-win-start", "pool-win-slot", "pool-win-mode", "pool-win-resolve", "pool-devices", "pool-files", "pool-preview", "pool-add",
  "pool-p3-check", "pool-p3-start", "pool-p3-layers", "pool-p3-rename", "pool-p3-delete", "pool-p3-mode", "pool-p3-slot",
  "pool-p3-draft", "pool-p3-export", "pool-p3-update-preview", "pool-p3-update",
  "pool-datadisk-list", "pool-datadisk-create", "pool-datadisk-bind", "pool-datadisk-unbind",
  "default-boot-status", "default-boot-set", "default-boot-clear"
];
const usb = { id: "media-" + "1".repeat(64), label: "预览 U 盘", filesystem: "ntfs", sizeBytes: 64 * GIB };
const bundles = [
  { name: "ubuntu-r4.cloudos.qcow2", sizeBytes: 4 * GIB, sourceSystem: "Ubuntu 24.04", revision: 4, manifestSha256: "4".repeat(64) },
  { name: "debian-r2.cloudos.qcow2", sizeBytes: 2 * GIB, sourceSystem: "Debian 12", revision: 2, manifestSha256: "2".repeat(64) }
];

function linuxInstance(instanceId: string, name: string, revision: number, lineage = name): Extract<PreviewInstance, { osType: "linux" }> {
  return { instanceId, name, revision, lineage, osType: "linux", mode: "restore", slot: revision > 1 ? "v1" : "v0" };
}

function menuMaintenance(systems: CloudOSSystem[], instances: PreviewInstance[], nextId: () => string) {
  const windowsBundle = { name: "windows.cloudos.qcow2", sizeBytes: 24 * GIB, sourceSystem: "Windows 11", revision: 2, manifestSha256: "5".repeat(64) };
  const media = systems.length ? bundles : [...bundles, windowsBundle];
  const disks: PreviewDisk[] = [
    { diskId: "d".repeat(32), name: "Linux 个人盘", osType: "linux", format: "ext4", capacityBytes: 8 * GIB },
    { diskId: "e".repeat(32), name: "Windows 个人盘", osType: "windows", format: "vhdx", capacityBytes: 16 * GIB }
  ];
  const success = (data: unknown): MaintenanceReply => ({ ok: true, data: structuredClone(data) });
  const fail = (message: string): MaintenanceReply => ({ ok: false, message });
  let defaultBoot: { configured: boolean; kind?: "windows" | "linux"; instanceId?: string; poolId?: string; slot?: string; mode?: string; timeoutMs?: number; label?: string; selectorReady: boolean } = { configured: false, selectorReady: true };
  const defaultBootStatus = () => ({ ...defaultBoot });
  const clearDefaultBootFor = (kind: "windows" | "linux", instanceId: string) => {
    if (defaultBoot.configured && defaultBoot.kind === kind && defaultBoot.instanceId === instanceId) defaultBoot = { configured: false, selectorReady: true };
  };
  function row(item: PreviewInstance) {
    const { instanceId, name, osType, revision } = item;
    const defaultSlot = item.slot.toUpperCase();
    const dataDiskId = disks.find(disk => disk.boundInstanceId === instanceId)?.diskId;
    const common = { instanceId, name, osType, defaultSlot, version: `${defaultSlot} r${revision}`, bootable: false, ...(dataDiskId && { dataDiskId }) };
    if (item.osType === "linux") return { ...common, source: "linux-p3", defaultMode: item.mode, bootState: "return-unverified", bootReason: "预览实例，请先检查启动。",
      canDelete: !item.draft, deleteReason: item.draft ? "请先处理映像草稿。" : "" };
    if (item.storageOnly) return { ...common, bootState: "assets-missing", bootReason: "仅保存映像，无法启动。", canDelete: true, deleteReason: "" };
    return { ...common, defaultMode: item.defaultMode ?? "restore", v1Revision: revision, ...(item.activeId && { activeId: item.activeId }),
      bootState: item.deployed ? "handoff-unverified" : "deployment-needed",
      bootReason: item.deployed ? "已模拟登记独立引导，请先检查启动。" : "需要部署独立引导。",
      canDelete: !item.deployed, deleteReason: item.deployed ? "已保留独立引导资源。" : "" };
  }
  const inventory = () => success({ schemaVersion: 1, defaultInstanceId: "", systems: instances.map(row) });

  return async (op: MaintenanceOperation, args: Record<string, unknown> = {}): Promise<MaintenanceReply> => {
    await delay();
    const { source, slot, mode, action, osType, capacityMiB, device, file, kind } = args;
    const instanceId = typeof args.instanceId === "string" ? args.instanceId : "";
    const name = typeof args.name === "string" ? args.name.trim() : "";
    const bundle = device === usb.id && media.find(entry => entry.name === file);
    switch (op) {
      case "status": return success({ environment: "installed", capabilities: systems.length ? menuCapabilities : [...menuCapabilities.filter(cap => !cap.startsWith("pool-win-") && cap !== "pool-deploy-boot"), "lan-windows-first-install"], disks: [] });
      case "default-boot-status": return success(defaultBootStatus());
      case "default-boot-set": {
        const targetKind = kind === "linux" ? "linux" : kind === "windows" ? "windows" : undefined;
        if (!targetKind) return fail("默认启动系统类型无效");
        const item = instances.find(entry => entry.instanceId === instanceId && entry.osType === targetKind);
        if (!item) return fail("未找到此预览实例。");
        if (item.osType === "windows") {
          if (!item.deployed) return fail("请先部署 Windows 独立引导，再设为默认启动");
          if ((item.defaultMode ?? "restore") !== "persist") return fail("Windows 默认启动仅支持不还原模式，请先切换为不还原模式");
        }
        if (item.osType === "linux" && item.draft) return fail("Linux 系统有未处理的更新草稿，请先完成或放弃草稿");
        defaultBoot = {
          configured: true, kind: targetKind, instanceId, slot: item.osType === "linux" ? item.slot : item.slot.toUpperCase(),
          mode: item.osType === "linux" ? item.mode : "persist", timeoutMs: 3000, label: item.name, selectorReady: true
        };
        return success(defaultBootStatus());
      }
      case "default-boot-clear":
        defaultBoot = { configured: false, selectorReady: true };
        return success(defaultBootStatus());
      case "storage-preview": return success({ targetDisk: "/dev/nvme0n1", currentPartitionBytes: 100e9, currentVolumeBytes: 99e9, volumeFreeBytes: 40e9, layoutSystemReserveBytes: 16e9, expandableBytes: 0, applySupported: false, applyBlockedReason: "预览模式" });
      case "factory-rename": {
        const primary = systems.find(system => system.id === args.systemId);
        if (!primary || !name) return fail("请核对主系统和名称。");
        primary.name = name;
        return success({ id: primary.id, name, osType: primary.osType, bootMode: "UEFI", materializationMode: "factory-native" });
      }
      case "pool-inventory": case "pool-list": case "systems-list": return inventory();
      case "pool-devices": return success([usb]);
      case "pool-files": return device === usb.id ? success(media.map(({ name, sizeBytes }) => ({ name, sizeBytes }))) : fail("未找到预览移动盘。");
      case "pool-preview": case "pool-add": {
        if (!bundle || !name) return fail("请选择映像并填写名称。");
        const storageOnly = bundle === windowsBundle ? true : undefined;
        const token = JSON.stringify([device, file, name, storageOnly]);
        if (op === "pool-preview") return success({ token, sourceSystem: bundle.sourceSystem, slot: "V1", bytes: bundle.sizeBytes, storageOnly, bootNote: "仅添加到预览列表。" });
        if (args.token !== token) return fail("请重新预览映像。");
        const added: PreviewInstance = storageOnly
          ? { instanceId: nextId(), name, osType: "windows", revision: bundle.revision, slot: "v1", storageOnly, deployed: false }
          : linuxInstance(nextId(), name, bundle.revision, bundle.sourceSystem);
        instances.push(added);
        return success({ instanceId: added.instanceId, name, storageOnly });
      }
      case "pool-datadisk-list": return success(disks);
      case "pool-datadisk-create": {
        if (!name || (osType !== "linux" && osType !== "windows") || typeof capacityMiB !== "number" || !Number.isSafeInteger(capacityMiB) || capacityMiB <= 0) return fail("个人盘参数无效。");
        const disk = { diskId: nextId(), name, osType, format: osType === "linux" ? "ext4" : "vhdx", capacityBytes: capacityMiB * 1024 ** 2 };
        disks.push(disk);
        return success(disk);
      }
    }
    const item = instances.find(entry => entry.instanceId === instanceId);
    if (!item) return fail("未找到此预览实例。");
    const isLinux = item.osType === "linux";
    const expectedSource = isLinux ? "linux-p3" : undefined;
    if (op === "pool-inspect") {
      if (source !== expectedSource) return fail("实例来源不匹配。");
      return success({ ...row(item), ...(isLinux && { linuxInspection: {
        layout: "已登记 P3（预览）", assets: "内核、initrd 和系统盘映像（模拟）", return: "未执行实际引导验证。"
      } }) });
    }
    const bound = disks.find(disk => disk.boundInstanceId === instanceId);
    if (op === "pool-datadisk-bind" || op === "pool-datadisk-unbind") {
      const disk = disks.find(entry => entry.diskId === args.diskId);
      if (!disk || disk.osType !== item.osType || osType !== item.osType || source !== expectedSource) return fail("个人盘与目标不匹配。");
      if (op === "pool-datadisk-bind") {
        if (bound || disk.boundInstanceId) return fail("已有个人盘绑定。");
        disk.boundInstanceId = item.instanceId;
      } else {
        if (bound !== disk) return fail("该盘没有绑定至此实例。");
        delete disk.boundInstanceId;
      }
      return success(disk);
    }
    if (op.startsWith("pool-p3-") !== isLinux) return fail("请核对实例来源。");
    if (op === "pool-rename" || op === "pool-p3-rename") {
      if (!name) return fail("请输入系统名称。");
      item.name = name;
      return isLinux ? success(row(item)) : inventory();
    }
    if (op === "pool-delete" || op === "pool-p3-delete") {
      const info = row(item);
      if (!info.canDelete) return fail(info.deleteReason);
      if (bound) delete bound.boundInstanceId;
      clearDefaultBootFor(isLinux ? "linux" : "windows", instanceId);
      instances.splice(instances.indexOf(item), 1);
      return isLinux ? success({ instanceId, status: "deleted" }) : inventory();
    }
    if (item.osType === "windows") {
      if (item.storageOnly) return fail("仅保存映像，无法启动。");
      switch (op) {
        case "pool-deploy-boot":
          item.deployed = true;
          return success({ schemaVersion: 1, instanceId, status: "registered", firmwareEntry: "Boot0007" });
        case "pool-win-slot":
          if (!item.deployed) return fail("请先模拟部署独立引导。");
          if (slot !== "V0" && slot !== "V1") return fail("Windows 还原点无效。");
          if (item.defaultMode === "persist" && item.slot.toUpperCase() !== slot) return fail("请先切回还原模式，再切换 Windows 还原点。");
          item.slot = slot === "V1" ? "v1" : "v0";
          return success({ instanceId, slot });
        case "pool-win-mode":
          if (!item.deployed) return fail("请先模拟部署独立引导。");
          if (mode !== "persist" && mode !== "restore") return fail("Windows 启动模式无效。");
          if (mode === "restore" && item.unmerged) return fail("存在未合并的更改，不能切回还原。更改已保留。");
          if (mode === "restore") clearDefaultBootFor("windows", instanceId);
          if (mode === "persist") item.activeId ??= nextId().repeat(2);
          else delete item.activeId;
          item.defaultMode = mode;
          return success({ instanceId, defaultMode: mode });
        case "pool-win-resolve": {
          if (!item.deployed || item.defaultMode !== "persist" || !isWindowsResolveRequest(args) ||
              args.slot !== item.slot.toUpperCase() || args.revision !== item.revision || args.activeId !== item.activeId) {
            return fail("无法核实当前 Windows 工作层或还原点，请重新检查。");
          }
          const result = windowsResolveResult(args);
          item.slot = result.defaultSlot === "V1" ? "v1" : "v0";
          item.revision = result.v1Revision;
          item.defaultMode = result.defaultMode;
          delete item.activeId;
          delete item.unmerged;
          clearDefaultBootFor("windows", instanceId);
          return success(result);
        }
        case "pool-win-check": case "pool-win-start": case "pool-win-warm":
          if (!item.deployed) return fail("请先模拟部署独立引导。");
          if (op === "pool-win-warm") return success({ instanceId, status: "warming" });
          if (op === "pool-win-check") return success({ instanceId, status: "checked", defaultMode: item.defaultMode ?? "restore" });
          if (mode !== "persist" && mode !== "restore") return fail("Windows 启动模式无效。");
          if (mode !== (item.defaultMode ?? "restore")) return fail("Windows 启动模式已变化，请重新检查后启动。");
          if (mode === "persist") item.unmerged = true;
          return success({ instanceId, mode, status: "reboot-requested" });
        default: return unsupported();
      }
    }
    const hasV1 = item.revision > 1;
    const conflictWithV1 = hasV1 && item.persistentSlot === "v0";
    const nextRevision = item.revision + 1;
    const publish = () => {
      item.revision = nextRevision;
      item.slot = "v1";
    };
    switch (op) {
      case "pool-p3-layers":
        return success({ instanceId, defaultSlot: item.slot, defaultMode: item.mode, hasV1, currentRevision: item.revision, nextRevision,
          hasPersistentLayer: !!item.persistentSlot, persistentSlot: item.persistentSlot, conflictWithV1, draftArmed: false,
          ...(conflictWithV1 && { conflictReason: "工作层基于 V0，不能覆盖现有 V1。" }),
          ...(item.draft && { draft: { baseSlot: hasV1 ? "v1" : "v0", baseRevision: item.revision, baseDigest: item.instanceId.repeat(2) } }) });
      case "pool-p3-mode":
        if (mode !== "persist" && mode !== "restore") return fail("Linux 启动模式无效。");
        if (action === "cancel") return success(row(item));
        if (mode === "restore" && item.persistentSlot) {
          if (action !== "save" && action !== "discard") return fail("请选择合并或放弃工作层。");
          if (action === "save") {
            if (conflictWithV1 || item.draft) return fail("工作层与已发布的 V1 或草稿冲突。");
            publish();
          }
          delete item.persistentSlot;
        }
        item.mode = mode;
        if (defaultBoot.configured && defaultBoot.kind === "linux" && defaultBoot.instanceId === instanceId) {
          defaultBoot = { ...defaultBoot, slot: item.slot, mode: item.mode, label: item.name };
        }
        break;
      case "pool-p3-slot":
        if (item.draft || (slot !== "v0" && !(slot === "v1" && hasV1))) return fail("此还原点不可切换。");
        item.slot = slot;
        if (defaultBoot.configured && defaultBoot.kind === "linux" && defaultBoot.instanceId === instanceId) {
          defaultBoot = { ...defaultBoot, slot: item.slot, label: item.name };
        }
        break;
      case "pool-p3-draft":
        if (action === "begin") item.draft = true;
        else if (item.draft && (action === "publish" || action === "discard")) {
          if (action === "publish") {
            publish();
            item.mode = "restore";
          }
          delete item.draft;
        } else return fail("没有可处理的草稿。");
        if (action === "begin") clearDefaultBootFor("linux", instanceId);
        break;
      case "pool-p3-check": case "pool-p3-start":
        if (source !== "linux-p3") return fail("请核对 Linux 实例来源。");
        if (op === "pool-p3-check") return success({ source, instanceId, status: "checked", ...(slot ? { slot } : {}) });
        if (mode === "draft" ? !item.draft : mode !== item.mode) return { ok: false, errorCode: "p3-not-submitted", message: "请重新检查 Linux 启动模式。" };
        if (mode === "persist") item.persistentSlot ??= item.slot;
        return success({ source, instanceId, mode, status: "reboot-requested" });
      case "pool-p3-export":
        if (item.draft || device !== usb.id || typeof file !== "string" || !file.endsWith(".cloudos.qcow2")) return fail("请核对导出目标和草稿状态。");
        return success({ instanceId, file, manifestSha256: item.instanceId.repeat(2) });
      case "pool-p3-update-preview": case "pool-p3-update":
        if (item.draft || !bundle || bundle.sourceSystem !== item.lineage || bundle.revision !== nextRevision) return fail("请先处理草稿，并选择此系统的下一修订映像。");
        if (op === "pool-p3-update-preview") return success({ ...bundle, bytes: bundle.sizeBytes, slot: "V1" });
        if (args.manifestSha256 !== bundle.manifestSha256) return fail("清单摘要不匹配，请重新预览。");
        publish();
        break;
      default: return unsupported();
    }
    return success(row(item));
  };
}

function menuTransfers(instances: PreviewInstance[], state: Record<string, CloudOSDesktopStatus>, systems: CloudOSSystem[], nextId: () => string): CloudOSPortableRuntimeApi & Pick<CloudOSRuntimeApi, "desktopLan"> {
  const idle: CloudOSLanSnapshot = { role: "off", phase: "idle", interfaces: [{ name: "preview0", ip: "192.0.2.10" }],
    peers: [], offers: [], revision: 0, completedBytes: 0, totalBytes: 0, message: "内存预览，不连接真实网络。" };
  let lan = idle;
  let invitation = 0;
  const incomingRevision = () => lan.linuxInstance === "new" ? 2 : lan.windowsFirstInstall ? 3 : lan.revision + 1;
  function advanceReceiver() {
    const isNew = lan.linuxInstance === "new" || lan.windowsFirstInstall;
    const revision = incomingRevision();
    switch (lan.phase) {
      case "ready": case "cancelled":
        if (!lan.offers.length) lan = { ...lan, phase: lan.phase === "ready" ? "waiting" : "cancelled", offers: [{
          id: `preview-offer-${++invitation}`, sender: "预览发送端", ip: "192.0.2.11", fingerprint: "f".repeat(64),
          action: isNew ? "full" : "delta", revision, behind: isNew ? 0 : 1, totalBytes: GIB
        }] };
        break;
      case "receiving": {
        const completedBytes = Math.min(lan.totalBytes, lan.completedBytes + GIB / 2);
        lan = { ...lan, completedBytes, phase: completedBytes === lan.totalBytes ? "verifying" : "receiving" };
        break;
      }
      case "verifying":
        lan = { ...lan, phase: "installing" };
        break;
      case "installing": {
        if (lan.linuxInstance === "new") {
          instances.push(linuxInstance(nextId(), "Fedora 42", revision));
        } else if (lan.linuxInstance) {
          const item = instances.find(entry => entry.instanceId === lan.linuxInstance);
          if (item?.osType !== "linux" || item.draft || item.revision !== lan.revision) {
            lan = { ...lan, phase: "failed", message: "目标已变化或存在草稿，未安装映像。" };
            return;
          }
          item.revision = revision;
          item.slot = "v1";
        } else {
          const updates = state.lab.imageUpdates!;
          if ((lan.windowsFirstInstall && systems.length) || updates.draft || state.lab.mode === "keep") {
            lan = { ...lan, phase: "failed", message: "Windows 目标已变化、处于不还原模式或存在草稿，未安装映像。" };
            return;
          }
          if (lan.windowsFirstInstall) systems.push({ id: "lab", name: "Windows 11", osType: "windows", bootMode: "uefi", version: `V1 r${revision}`, ready: true });
          state.lab = { ...state.lab, imageUpdates: { ...updates, version: "V1", publishedRevision: revision, publishedReleaseId: "f".repeat(64) } };
        }
        lan = { ...lan, phase: "done", revision };
        break;
      }
    }
  }
  const file = { name: "windows.cloudos.qcow2", sizeBytes: 12 * GIB };
  const token = "a".repeat(64);
  const validDevice = (id: string, device: string) => id === state.lab.systemId && device === usb.id;
  return {
    desktopLan: async (verb, args) => {
      if (verb === "enter" && "role" in args) {
        const { role, linuxInstance, windowsFirstInstall } = args;
        if (lan.role !== "off" || !idle.interfaces.some(nic => nic.name === args.interface) ||
          (linuxInstance === "new" || windowsFirstInstall) && role !== "receiver" ||
          windowsFirstInstall && (linuxInstance || systems.length) || !windowsFirstInstall && !linuxInstance && !systems.length) return unsupported();
        const target = instances.find(item => item.osType === "linux" && item.instanceId === linuxInstance);
        if (linuxInstance && !target && linuxInstance !== "new") return unsupported();
        const revision = windowsFirstInstall ? 0 : linuxInstance ? target?.revision ?? 0 : state.lab.imageUpdates?.publishedRevision ?? 0;
        lan = { ...idle, role, phase: "ready", linuxInstance, windowsFirstInstall, revision, fingerprint: "a".repeat(64) };
      } else if (verb === "leave") lan = idle;
      else if (verb === "status" && lan.role === "receiver") advanceReceiver();
      else if ((verb === "accept" || verb === "reject") && "offerId" in args && lan.role === "receiver") {
        const offer = lan.offers.find(item => item.id === args.offerId);
        if (!offer) return unsupported();
        lan = verb === "reject" ? { ...lan, offers: [], phase: "rejected" } :
          { ...lan, offers: [], phase: "receiving", totalBytes: offer.totalBytes, resumedBytes: lan.completedBytes };
      } else if (verb === "cancel" && lan.role === "receiver" && ["receiving", "verifying", "installing"].includes(lan.phase)) {
        lan = { ...lan, phase: "cancelled" };
      } else if (verb === "discard" && lan.role === "receiver" && ["cancelled", "failed"].includes(lan.phase)) {
        lan = { ...lan, phase: "ready", offers: [], completedBytes: 0, resumedBytes: 0, totalBytes: 0, message: idle.message };
      } else if (verb === "discover" && lan.role === "sender") {
        lan = { ...lan, peers: [{ id: "preview-peer", ip: "192.0.2.11", name: "预览接收端", revision: 0, action: "full", behind: lan.revision,
          totalBytes: GIB, completedBytes: 0, phase: "ready" }] };
      } else if (verb === "send" && lan.peers.length) {
        lan = { ...lan, phase: "done", completedBytes: GIB, totalBytes: GIB,
          peers: lan.peers.map(peer => ({ ...peer, revision: lan.revision, phase: "done", completedBytes: GIB })) };
      } else if (verb !== "status" && verb !== "interfaces") return unsupported();
      return { ok: true, result: structuredClone(lan) };
    },
    desktopPortableDevices: async id => id === state.lab.systemId ? { ok: true, devices: [{ ...usb }] } : unsupported(),
    desktopPortableList: async (id, device) => validDevice(id, device) ? { ok: true, files: [{ ...file }] } : unsupported(),
    desktopPortablePreview: async (id, device, name) => validDevice(id, device) && name === file.name ?
      { ok: true, systemId: id, slots: ["V0", "V1"], defaultSlot: "V1", sizeBytes: file.sizeBytes, canInstall: true, token } : unsupported(),
    desktopPortableExport: async (id, device) => validDevice(id, device) ? { ok: true, jobId: "preview-export" } : unsupported(),
    desktopPortableImport: async (id, device, name, ticket) => validDevice(id, device) && state.lab.mode === "restore" && !state.lab.imageUpdates?.draft && name === file.name && ticket === token ?
      { ok: true, jobId: "preview-import" } : unsupported(),
    desktopPortableStatus: async (id, jobId) => id === state.lab.systemId && ["preview-export", "preview-import"].includes(jobId) ?
      { ok: true, jobId, state: "done", phase: "done", completedBytes: file.sizeBytes, totalBytes: file.sizeBytes, message: "仅模拟完成，未读写设备。" } : unsupported(),
    desktopPortableCancel: unsupported
  };
}
