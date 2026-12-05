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

export const CLOUDOS_DESKTOP_IMAGE_ACTIONS = {
  update: "更新映像",
  resume: "继续更新",
  publish: "发布为新基线",
  discard: "放弃更新",
  rollback: "回退基线"
} as const;

export type CloudOSDesktopImageOperation = keyof typeof CLOUDOS_DESKTOP_IMAGE_ACTIONS;
export type CloudOSImageSlot = "V0" | "V1";

export interface CloudOSDesktopImageUpdates {
  debugNoGrant?: true;
  updateWorkflowNoGrant?: true;
  version: CloudOSImageSlot;
  draft: boolean;
  previous: CloudOSImageSlot | "";
  publishedRevision?: number;
  publishedReleaseId?: string;
}

export function isCloudOSDesktopImageOperation(value: unknown): value is CloudOSDesktopImageOperation {
  return typeof value === "string" && Object.hasOwn(CLOUDOS_DESKTOP_IMAGE_ACTIONS, value);
}

export function isCloudOSDesktopImageUpdates(value: unknown): value is CloudOSDesktopImageUpdates {
  if (typeof value !== "object" || value === null || Array.isArray(value) ||
    Object.keys(value).some((key) => !["version", "draft", "previous", "debugNoGrant", "updateWorkflowNoGrant", "publishedRevision", "publishedReleaseId"].includes(key)) ||
    (Object.hasOwn(value, "debugNoGrant") && (value as Record<string, unknown>).debugNoGrant !== true) ||
    ("updateWorkflowNoGrant" in value && (!Object.hasOwn(value, "updateWorkflowNoGrant") || value.updateWorkflowNoGrant !== true)) ||
    !["version", "draft", "previous"].every((key) => Object.hasOwn(value, key))) return false;
  const { version, draft, previous, publishedRevision, publishedReleaseId } = value as Record<string, unknown>;
  if ((publishedRevision !== undefined || publishedReleaseId !== undefined) &&
    (!previous || typeof publishedRevision !== "number" || !Number.isSafeInteger(publishedRevision) || publishedRevision < 1 ||
      typeof publishedReleaseId !== "string" || !/^[a-f0-9]{64}$/.test(publishedReleaseId) || /^0+$/.test(publishedReleaseId))) return false;
  return typeof draft === "boolean" && (version === "V0" && (previous === "" || previous === "V1") ||
    version === "V1" && previous === "V0");
}

export function cloudOSPublishedSlots(updates: CloudOSDesktopImageUpdates): CloudOSImageSlot[] {
  return updates.previous ? ["V0", "V1"] : ["V0"];
}

export function cloudOSImageUpdateSource(updates: CloudOSDesktopImageUpdates): CloudOSImageSlot {
  return updates.previous ? "V1" : "V0";
}

export function canRunCloudOSDesktopImage(updates: CloudOSDesktopImageUpdates, operation: CloudOSDesktopImageOperation): boolean {
  if (operation === "rollback") return updates.previous !== "";
  return operation === "update" ? !updates.draft : updates.draft;
}

export function cloudOSDesktopImageNeedsGrant(updates: CloudOSDesktopImageUpdates, operation: CloudOSDesktopImageOperation): boolean {
  if (updates.debugNoGrant === true) return false;
  switch (operation) {
    case "update":
    case "resume":
    case "publish":
    case "discard":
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
