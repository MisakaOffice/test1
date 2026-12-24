import { isByteCount } from "./validation";
import type { CloudOSOperationFailure } from "./types";

export type CloudOSDesktopMode = "keep" | "restore";

export interface CloudOSDesktopSnapshot {
  id: string;
  name: string;
  createdAt: string;
}

export const CLOUDOS_FACTORY_BASELINE_ID = "factory-baseline";

export interface CloudOSFactoryBaseline {
  id: typeof CLOUDOS_FACTORY_BASELINE_ID;
  name: string;
}

const imageOperations = ["update", "resume", "publish", "discard", "persist-publish", "persist-discard", "rollback", "reclaim", "compact-base", "compact-base-rollback"] as const;
export type CloudOSDesktopImageOperation = (typeof imageOperations)[number];
export type PersistentImageOperation = "persist-publish" | "persist-discard";
export type CloudOSImageSlot = "V0" | "V1";

export interface CloudOSDesktopStorage {
  cacheTotalBytes: number;
  cacheFreeBytes: number;
  baseBytes: number;
  activeBytes: number;
  publishedBytes: number;
  reclaimableBytes: number;
  orphanBytes: number;
  baseDynamic: boolean;
  baseVirtualBytes: number;
  baseCompactEstimateBytes?: number;
}

export const CLOUDOS_DESKTOP_STORAGE_KEYS = ["cacheTotalBytes", "cacheFreeBytes", "baseBytes", "activeBytes", "publishedBytes", "reclaimableBytes", "orphanBytes", "baseVirtualBytes"] as const;
const CLOUDOS_DESKTOP_STORAGE_OPTIONAL_KEYS = ["baseDynamic", "baseCompactEstimateBytes"] as const;

export interface CloudOSDesktopReclaimReport {
  files: string[];
  bytes: number;
  skipped: string[];
}

export interface CloudOSDesktopImageUpdates {
  debugNoGrant?: true;
  updateWorkflowNoGrant?: true;
  version: CloudOSImageSlot;
  draft: boolean;
  persistent?: true;
  previous: CloudOSImageSlot | "";
  publishedRevision?: number;
  publishedReleaseId?: string;
  storage?: CloudOSDesktopStorage;
  storageWarning?: string;
  reclaimed?: CloudOSDesktopReclaimReport;
  compactedBytes?: number;
}

export function isCloudOSDesktopImageOperation(value: unknown): value is CloudOSDesktopImageOperation {
  return typeof value === "string" && imageOperations.some(operation => operation === value);
}

function isFileList(value: unknown): value is string[] {
  return Array.isArray(value) && value.length <= 1024 && value.every((item) => typeof item === "string" && item !== "" && item.length <= 255);
}

export function isCloudOSDesktopStorage(value: unknown): value is CloudOSDesktopStorage {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const keys = Object.keys(value);
  const allowed: readonly string[] = [...CLOUDOS_DESKTOP_STORAGE_KEYS, ...CLOUDOS_DESKTOP_STORAGE_OPTIONAL_KEYS];
  if (!CLOUDOS_DESKTOP_STORAGE_KEYS.every((key) => Object.hasOwn(value, key)) || !Object.hasOwn(value, "baseDynamic") || keys.some((key) => !allowed.includes(key))) return false;
  const record = value as Record<string, unknown>;
  if (!CLOUDOS_DESKTOP_STORAGE_KEYS.every((key) => isByteCount(record[key])) || typeof record.baseDynamic !== "boolean") return false;
  const estimate = record.baseCompactEstimateBytes;
  if (estimate !== undefined && (!isByteCount(estimate) || estimate === 0 || record.baseDynamic === true || estimate > (record.baseBytes as number))) return false;
  return (record.cacheFreeBytes as number) <= (record.cacheTotalBytes as number);
}

export function isCloudOSDesktopReclaimReport(value: unknown): value is CloudOSDesktopReclaimReport {
  if (typeof value !== "object" || value === null || Array.isArray(value) ||
    Object.keys(value).some((key) => key !== "files" && key !== "bytes" && key !== "skipped")) return false;
  const { files, bytes, skipped } = value as Record<string, unknown>;
  return isFileList(files) && isByteCount(bytes) && isFileList(skipped);
}

export function cloudOSDesktopReclaimableBytes(storage: CloudOSDesktopStorage | undefined): number {
  return storage ? storage.reclaimableBytes + storage.orphanBytes : 0;
}

export function cloudOSDesktopCompactEstimateBytes(storage: CloudOSDesktopStorage | undefined): number {
  return storage && !storage.baseDynamic ? storage.baseCompactEstimateBytes ?? 0 : 0;
}

export function isCloudOSDesktopImageUpdates(value: unknown, mode: unknown): value is CloudOSDesktopImageUpdates {
  if (typeof value !== "object" || value === null || Array.isArray(value) ||
    Object.keys(value).some((key) => !["version", "draft", "persistent", "previous", "debugNoGrant", "updateWorkflowNoGrant", "publishedRevision", "publishedReleaseId", "storage", "storageWarning", "reclaimed", "compactedBytes"].includes(key)) ||
    (Object.hasOwn(value, "debugNoGrant") && (value as Record<string, unknown>).debugNoGrant !== true) ||
    ("updateWorkflowNoGrant" in value && (!Object.hasOwn(value, "updateWorkflowNoGrant") || value.updateWorkflowNoGrant !== true)) ||
    !["version", "draft", "previous"].every((key) => Object.hasOwn(value, key))) return false;
  const { version, draft, previous, publishedRevision, publishedReleaseId, storage, storageWarning, reclaimed, compactedBytes } = value as Record<string, unknown>;
  if ("persistent" in value && (!Object.hasOwn(value, "persistent") || value.persistent !== true || draft || mode !== "keep")) return false;
  if (storage !== undefined && !isCloudOSDesktopStorage(storage)) return false;
  if (storageWarning !== undefined && (typeof storageWarning !== "string" || storageWarning === "" || storageWarning.length > 400 || storage !== undefined)) return false;
  if (reclaimed !== undefined && !isCloudOSDesktopReclaimReport(reclaimed)) return false;
  if (compactedBytes !== undefined && (!isByteCount(compactedBytes) || compactedBytes === 0 || reclaimed !== undefined)) return false;
  if ((publishedRevision !== undefined || publishedReleaseId !== undefined) &&
    (!previous || typeof publishedRevision !== "number" || !Number.isSafeInteger(publishedRevision) || publishedRevision < 1 ||
      typeof publishedReleaseId !== "string" || !/^[a-f0-9]{64}$/.test(publishedReleaseId) || /^0+$/.test(publishedReleaseId))) return false;
  return typeof draft === "boolean" && (version === "V0" && (previous === "" || previous === "V1") ||
    version === "V1" && previous === "V0");
}

export function cloudOSPublishedSlots(updates: CloudOSDesktopImageUpdates): CloudOSImageSlot[] {
  return updates.previous ? ["V0", "V1"] : ["V0"];
}

export const CLOUDOS_DESKTOP_REPAIR_PHASES = ["scheduled", "completed", "failed"] as const;
export type CloudOSDesktopRepairPhase = (typeof CLOUDOS_DESKTOP_REPAIR_PHASES)[number];

export interface CloudOSDesktopRepair {
  phase: CloudOSDesktopRepairPhase;
  message?: string;
}

export function isCloudOSDesktopRepair(value: unknown): value is CloudOSDesktopRepair {
  if (typeof value !== "object" || value === null || Array.isArray(value) ||
    Object.keys(value).some((key) => key !== "phase" && key !== "message")) return false;
  const { phase, message } = value as Record<string, unknown>;
  return (CLOUDOS_DESKTOP_REPAIR_PHASES as readonly unknown[]).includes(phase) &&
    (message === undefined || (typeof message === "string" && message.length <= 512));
}

const CLOUDOS_RECOVERABLE_CACHE_MARKERS = [
  "unsupported NTFS journal 2.0",
  "needs recovery; fully shut down Windows",
  "is dirty (flags",
  "WINCACHE needs one Windows boot"
];

export function isCloudOSRecoverableCacheReason(reason: string | undefined): boolean {
  return !!reason && CLOUDOS_RECOVERABLE_CACHE_MARKERS.some((marker) => reason.includes(marker));
}

export function cloudOSImageUpdateSource(updates: CloudOSDesktopImageUpdates): CloudOSImageSlot {
  return updates.previous ? "V1" : "V0";
}

export function isPersistentImageOperation(operation: CloudOSDesktopImageOperation): operation is PersistentImageOperation {
  return operation === "persist-publish" || operation === "persist-discard";
}

export function samePublishedImage(before: CloudOSDesktopImageUpdates, after: CloudOSDesktopImageUpdates): boolean {
  return after.version === before.version && after.previous === before.previous &&
    after.publishedRevision === before.publishedRevision && after.publishedReleaseId === before.publishedReleaseId;
}

export function matchesPersistentImageResult(before: CloudOSDesktopImageUpdates, operation: PersistentImageOperation, result: CloudOSDesktopStatus): boolean {
  const after = result.imageUpdates;
  if (result.mode !== "restore" || !after || after.persistent || after.draft) return false;
  if (operation === "persist-discard") return samePublishedImage(before, after);
  return after.version === "V1" && (before.publishedRevision === undefined
    ? after.publishedRevision === undefined || after.publishedRevision === 1
    : after.publishedRevision === before.publishedRevision + 1 && after.publishedReleaseId !== before.publishedReleaseId);
}

export function canRunCloudOSDesktopImage(updates: CloudOSDesktopImageUpdates, operation: CloudOSDesktopImageOperation, mode: CloudOSDesktopMode): boolean {
  if (isPersistentImageOperation(operation)) {
    return mode === "keep" && updates.persistent === true && !updates.draft &&
      (operation === "persist-discard" || !(updates.version === "V0" && updates.previous === "V1"));
  }
  if (mode !== "restore" || updates.persistent) return false;
  if (operation === "rollback") return updates.previous !== "";
  if (operation === "reclaim") return !updates.draft && cloudOSDesktopReclaimableBytes(updates.storage) > 0;
  if (operation === "compact-base") return !updates.draft && !!updates.storage && !updates.storage.baseDynamic;
  if (operation === "compact-base-rollback") return false;
  if (operation === "update") return !updates.draft;
  return (operation === "resume" || operation === "publish" || operation === "discard") && updates.draft;
}

export function cloudOSDesktopImageNeedsGrant(updates: CloudOSDesktopImageUpdates, operation: CloudOSDesktopImageOperation): boolean {
  if (updates.debugNoGrant === true) return false;
  switch (operation) {
    case "update":
    case "resume":
    case "publish":
    case "discard":
    case "persist-publish":
    case "persist-discard":
    case "reclaim":
    case "compact-base":
    case "compact-base-rollback":
      return updates.updateWorkflowNoGrant !== true;
    default:
      return true;
  }
}

export function cloudOSDesktopImageStartsWindows(operation: CloudOSDesktopImageOperation): boolean {
  return operation === "update" || operation === "resume";
}

export interface CloudOSDesktopSnapshotProgress {
  event: "snapshot-progress";
  phase: "capture" | "verify" | "finalize";
  done: number;
  total: number;
}

export const CLOUDOS_DESKTOP_RESTORE_PHASES = ["checksum", "validate", "apply", "flush", "readback", "boot"] as const;

export interface CloudOSDesktopRestoreProgress {
  event: "restore-progress";
  phase: (typeof CLOUDOS_DESKTOP_RESTORE_PHASES)[number];
  done: number;
  total: number;
}

export type CloudOSDesktopProgress = CloudOSDesktopSnapshotProgress | CloudOSDesktopRestoreProgress;

function hasDesktopProgressFields(value: unknown): value is { event: unknown; phase: unknown; done: number; total: number } {
  if (typeof value !== "object" || value === null || Object.keys(value).length !== 4 ||
    !["event", "phase", "done", "total"].every((key) => Object.hasOwn(value, key))) return false;
  const { done, total } = value as Record<string, unknown>;
  return typeof done === "number" && Number.isSafeInteger(done) && done >= 0 &&
    typeof total === "number" && Number.isSafeInteger(total) && total > 0 && done <= total;
}

export function isCloudOSDesktopSnapshotProgress(value: unknown): value is CloudOSDesktopSnapshotProgress {
  return hasDesktopProgressFields(value) && value.event === "snapshot-progress" &&
    (value.phase === "capture" || value.phase === "verify" || value.phase === "finalize");
}

export function isCloudOSDesktopRestoreProgress(value: unknown, allowBoot = true): value is CloudOSDesktopRestoreProgress {
  if (!hasDesktopProgressFields(value) || value.event !== "restore-progress" ||
    !CLOUDOS_DESKTOP_RESTORE_PHASES.some((phase) => phase === value.phase)) return false;
  if (value.phase === "boot") return allowBoot && value.total === 1;
  return value.phase !== "flush" || value.total === 1;
}

export function isCloudOSDesktopSnapshotName(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.length <= 128 && [...value].length <= 64 &&
    !/\p{Cc}|\p{Cs}|^\p{White_Space}|\p{White_Space}$/u.test(value);
}

export interface CloudOSDesktopStatus {
  systemId: string;
  mode: CloudOSDesktopMode;
  baseline: string;
  snapshots: CloudOSDesktopSnapshot[];
  ready: boolean;
  canSnapshot: boolean;
  reason?: string;
  factoryBaseline?: CloudOSFactoryBaseline;
  imageUpdates?: CloudOSDesktopImageUpdates;
  repair?: CloudOSDesktopRepair;
}

export function cloudOSPendingRollbackId(status: CloudOSDesktopStatus): string | undefined {
  if (status.ready || status.canSnapshot || !status.reason) return;
  const matches = status.snapshots.filter(({ name }) => status.reason === `上次回滚未完成，请在快照管理中重试「${name}」。`);
  return matches.length === 1 ? matches[0].id : undefined;
}

export type CloudOSDesktopResult = ({ ok: true } & CloudOSDesktopStatus) | CloudOSOperationFailure;

export interface CloudOSDesktopRuntimeApi {
  desktopStatus: (systemId: string) => Promise<CloudOSDesktopResult>;
  desktopMode: (systemId: string, mode: CloudOSDesktopMode, snapshotId?: string) => Promise<CloudOSDesktopResult>;
  desktopCreate: (systemId: string, name: string, onProgress?: (progress: CloudOSDesktopSnapshotProgress) => void) => Promise<CloudOSDesktopResult>;
  desktopRollback: (systemId: string, snapshotId: string, onProgress?: (progress: CloudOSDesktopRestoreProgress) => void) => Promise<CloudOSDesktopResult>;
  desktopStart: (systemId: string, onProgress?: (progress: CloudOSDesktopRestoreProgress) => void) => Promise<CloudOSDesktopResult>;
  desktopImage: (systemId: string, operation: CloudOSDesktopImageOperation) => Promise<CloudOSDesktopResult>;
}
