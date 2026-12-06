import type { CloudOSRuntimeApi, CloudOSSystem } from "./types";
import type { CloudOSDesktopStatus, CloudOSDesktopMode } from "./simple-types";
import type { MaintenanceOperation, MaintenanceReply } from "./maintenance";

const previewSystems: CloudOSSystem[] = [
  { id: "office", name: "办公 Windows 10 LTSC", osType: "windows", bootMode: "uefi", version: "V1 r3", ready: true },
  { id: "lab", name: "实验桌面", osType: "windows", bootMode: "uefi", version: "V0", ready: true }
];

const state: Record<string, CloudOSDesktopStatus> = {
  office: {
    systemId: "office", mode: "keep", baseline: "", ready: true, canSnapshot: true,
    snapshots: [
      { id: "snap-1", name: "装完办公软件", createdAt: "2026-12-01T08:00:00Z" },
      { id: "snap-2", name: "更新驱动后", createdAt: "2026-12-04T09:30:00Z" }
    ]
  },
  lab: {
    systemId: "lab", mode: "restore", baseline: "factory-baseline", ready: true, canSnapshot: false, snapshots: [],
    factoryBaseline: { id: "factory-baseline", name: "出厂母版" },
    imageUpdates: { debugNoGrant: true, updateWorkflowNoGrant: true, version: "V1", draft: false, previous: "V0", publishedRevision: 3, publishedReleaseId: "a".repeat(64) }
  }
};

const imported = [
  { instanceId: "b".repeat(32), name: "考试系统", osType: "windows", version: "V1 r3", defaultSlot: "V0", bootable: false, canDelete: true, bootReason: "未配置独立原生引导", deleteReason: "" }
];

const delay = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
const unsupported = async () => ({ ok: false as const, errorCode: "preview", message: "预览模式不执行真实操作。" });
const ok = (status: CloudOSDesktopStatus) => ({ ok: true as const, ...status });

export function previewRuntime(base: CloudOSRuntimeApi): CloudOSRuntimeApi {
  return {
    ...base,
    uiMode: "boot-selector",
    discover: async () => { await delay(); return { systems: previewSystems, snapshots: [], targetDisks: [] }; },
    desktopStatus: async (id) => { await delay(); return state[id] ? ok(state[id]) : unsupported(); },
    desktopMode: async (id, mode: CloudOSDesktopMode, snapshotId) => {
      await delay(); state[id] = { ...state[id], mode, baseline: snapshotId ?? state[id].baseline }; return ok(state[id]);
    },
    desktopCreate: async (id, name, onProgress) => {
      for (const done of [256, 768, 1024]) { await delay(300); onProgress?.({ event: "snapshot-progress", phase: done < 1024 ? "capture" : "finalize", done, total: 1024 }); }
      state[id] = { ...state[id], snapshots: [...state[id].snapshots, { id: `snap-${Date.now()}`, name, createdAt: new Date().toISOString() }] };
      return ok(state[id]);
    },
    desktopRollback: async (id, snapshotId, onProgress) => {
      for (const phase of ["checksum", "apply", "flush"] as const) { await delay(300); onProgress?.({ event: "restore-progress", phase, done: 1, total: 1 }); }
      state[id] = { ...state[id], baseline: snapshotId }; return ok(state[id]);
    },
    desktopStart: async (id) => { await delay(600); return ok(state[id]); },
    desktopImage: async (id, operation) => {
      await delay(400);
      const updates = state[id].imageUpdates!;
      if (operation === "update" || operation === "resume") state[id] = { ...state[id], imageUpdates: { ...updates, draft: true } };
      if (operation === "discard") state[id] = { ...state[id], imageUpdates: { ...updates, draft: false } };
      if (operation === "publish") state[id] = { ...state[id], imageUpdates: { ...updates, draft: false, version: "V1", previous: "V0", publishedRevision: (updates.publishedRevision ?? 0) + 1, publishedReleaseId: "c".repeat(64) } };
      if (operation === "rollback") state[id] = { ...state[id], imageUpdates: { ...updates, version: updates.previous as "V0" | "V1", previous: updates.version } };
      return ok(state[id]);
    },
    reboot: unsupported,
    shutdown: unsupported
  } as CloudOSRuntimeApi;
}

export async function previewMaintenance(op: MaintenanceOperation, args: Record<string, unknown>): Promise<MaintenanceReply> {
  await delay();
  const list = () => ({ ok: true as const, data: { schemaVersion: 1, defaultInstanceId: "", systems: imported } });
  switch (op) {
    case "status":
      return { ok: true, data: { environment: "installed", capabilities: ["storage-preview", "systems-list", "pool-inventory", "pool-list", "pool-delete", "pool-rename", "pool-devices", "pool-files", "pool-preview", "pool-add", "pool-recover", "factory-rename"], disks: [] } };
    case "factory-rename": {
      const system = previewSystems.find((item) => item.id === args.systemId);
      if (!system) return { ok: false, message: "所选系统与本机出厂桌面登记不符" };
      system.name = String(args.name);
      return { ok: true, data: { id: system.id, name: system.name, osType: system.osType, bootMode: "UEFI", materializationMode: "factory-native" } };
    }
    case "pool-inventory": case "pool-list": case "systems-list":
      return list();
    case "pool-rename":
      imported.forEach((item) => { if (item.instanceId === args.instanceId) item.name = String(args.name); }); return list();
    case "pool-delete":
      imported.splice(0, imported.length, ...imported.filter((item) => item.instanceId !== args.instanceId)); return list();
    case "pool-devices":
      return { ok: true, data: [{ id: "media-" + "1".repeat(64), label: "预览 U 盘", filesystem: "ntfs", sizeBytes: 64e9 }] };
    case "pool-files":
      return { ok: true, data: [{ name: "考试系统.cloudos.qcow2", sizeBytes: 12e9 }] };
    case "storage-preview":
      return { ok: true, data: { targetDisk: "/dev/nvme0n1", currentPartitionBytes: 100e9, currentVolumeBytes: 99e9, volumeFreeBytes: 40e9, layoutSystemReserveBytes: 16e9, expandableBytes: 0, applySupported: false, applyBlockedReason: "预览模式" } };
    default:
      return { ok: false, message: `预览模式不执行 ${op}。` };
  }
}
