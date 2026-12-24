import { isByteCount, isRecord } from "./validation";

export type WindowsResolveTarget = { instanceId: string; slot: "V0" | "V1"; revision: number; activeId: string };
export type WindowsResolveRequest = WindowsResolveTarget & { action: "save" | "discard" };
export type WindowsResolveResult = { instanceId: string; defaultMode: "restore"; defaultSlot: "V0" | "V1"; v1Revision: number };

export function isWindowsResolveTarget(value: unknown): value is WindowsResolveTarget {
  return isRecord(value) && typeof value.instanceId === "string" && /^[a-f0-9]{32}$/.test(value.instanceId) &&
    typeof value.activeId === "string" && /^[a-f0-9]{64}$/.test(value.activeId) && isByteCount(value.revision) &&
    (value.slot === "V0" || (value.slot === "V1" && value.revision > 0));
}

export function canMergeWindows(target: WindowsResolveTarget): boolean {
  return (target.slot === "V1" || target.revision === 0) && Number.isSafeInteger(target.revision + 1);
}

export function isWindowsResolveRequest(value: unknown): value is WindowsResolveRequest {
  if (!isRecord(value) || Object.keys(value).length !== 5) return false;
  const { action } = value;
  return isWindowsResolveTarget(value) && (action === "discard" || (action === "save" && canMergeWindows(value)));
}

export function windowsResolveResult(request: WindowsResolveRequest): WindowsResolveResult {
  const { instanceId, action, slot, revision } = request;
  return { instanceId, defaultMode: "restore", defaultSlot: action === "save" ? "V1" : slot, v1Revision: action === "save" ? revision + 1 : revision };
}
