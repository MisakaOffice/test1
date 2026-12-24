import type { CloudOSOperationFailure, CloudOSOperationResult } from "../../src/contracts/types";
import { isRecord } from "../../src/contracts/validation";

export function invalidImportMediaResponse(): CloudOSOperationFailure {
  return { ok: false, errorCode: "invalid-runtime-response", message: "Invalid CloudOS import media response" };
}

export function parseImportMediaOutput(stdout: string): CloudOSOperationResult {
  let response: unknown;
  try {
    response = JSON.parse(stdout);
  } catch {
    return invalidImportMediaResponse();
  }
  if (!isRecord(response)) return invalidImportMediaResponse();
  if (response.ok === false) {
    const error = isRecord(response.error) ? response.error : response;
    const code = error.code ?? error.errorCode;
    return {
      ok: false,
      message: typeof error.message === "string" ? error.message : "CloudOS import media operation failed",
      ...(typeof code === "string" ? { errorCode: code } : {})
    };
  }
  if (response.ok !== true || response.error != null || !isRecord(response.result)) {
    return invalidImportMediaResponse();
  }
  return {
    ...response.result,
    ok: true,
    message: typeof response.result.message === "string" ? response.result.message : "CloudOS operation completed"
  };
}

export function parseRuntimeOutput(stdout: string): CloudOSOperationResult {
  const output = stdout.trim();
  if (!output) {
    return { ok: true, message: "CloudOS operation completed" };
  }

  try {
    const parsed = JSON.parse(output) as Partial<CloudOSOperationResult> & Record<string, unknown>;
    if (parsed.error && typeof parsed.error === "object") {
      const error = parsed.error as Record<string, unknown>;
      return { ok: false, message: String(error.message ?? "CloudOS operation failed"), errorCode: String(error.code ?? "CLOUDOS_RUNTIME_FAILED") };
    }
    const result = parsed.result && typeof parsed.result === "object" ? parsed.result as Record<string, unknown> : parsed;
    return {
      ...result,
      ok: parsed.ok !== false,
      message: String(result.message ?? parsed.message ?? "CloudOS operation completed"),
      ...(parsed.errorCode ? { errorCode: String(parsed.errorCode) } : {}),
      ...(result.details !== undefined ? { details: result.details } : {})
    };
  } catch {
    return { ok: true, message: output };
  }
}

export function normalizeSystem(value: any): Record<string, unknown> {
  const diskMode = value.materialization_mode == null || value.materialization_mode === "disk";
  const ready = diskMode && (value.status === "ready" || value.ready === true ||
    (value.status == null && value.ready == null && typeof value.image_path === "string" && value.image_path !== ""));
  return {
    id: value.id ?? value.system_id ?? "",
    name: value.name ?? value.id ?? "Unnamed system",
    osType: value.os_type ?? value.osType ?? "other",
    bootMode: value.boot_mode ?? value.bootMode ?? "UEFI",
    version: value.image_version ?? value.version,
    imagePath: value.image_path,
    snapshotId: value.snapshot_id ?? value.current_snapshot_id,
    ready,
    status: diskMode ? value.status ?? (ready ? "ready" : "unknown") : "unsupported"
  };
}

export function normalizeSnapshot(value: any): Record<string, unknown> {
  return {
    id: value.snapshot_id ?? value.id ?? "",
    name: value.name ?? value.snapshot_id ?? value.id ?? "Unnamed snapshot",
    status: value.status ?? "unknown",
    createdAt: value.created_at ?? value.createdAt ?? "",
    sizeBytes: value.actual_size ?? value.sizeBytes,
    sha256: value.sha256,
    parentSnapshotId: value.parent_snapshot_id ?? value.parentSnapshotId
  };
}

export function normalizeDisk(value: any): Record<string, unknown> {
  return {
    path: value.path ?? `/dev/${value.name ?? ""}`,
    model: value.model ?? "Unknown disk",
    serial: value.serial ?? "",
    sizeBytes: Number(value.size ?? value.sizeBytes ?? 0),
    systemDisk: value.in_use === true
  };
}
