import { isCloudOSNativeDiskGb, isCloudOSNativeIdentifier, isCloudOSNativeSizeGib } from "../../src/contracts/native-types";
import type {
  CloudOSNativeExportRequest, CloudOSNativeLayout, CloudOSNativeLayoutResult, CloudOSNativeRuntimeApi, CloudOSNativeSelection,
  CloudOSNativeStatus, CloudOSNativeStatusResult
} from "../../src/contracts/native-types";
import { isLayerRole, type CloudOSOperationFailure } from "../../src/contracts/types";
import { isByteCount, isRecord } from "../../src/contracts/validation";
import type { NativeCommand, NativeSelectionCommand } from "./cloudos-runtime-commands";
import { execRuntimeCommand } from "./cloudos-runtime-exec";

export function invalidNativeRequest(): CloudOSOperationFailure {
  return { ok: false, errorCode: "invalid-request", message: "单盘原生桌面参数无效。" };
}

export function parseNativeSelection(payload: unknown): CloudOSNativeSelection | undefined {
  if (!isRecord(payload) || Object.keys(payload).some((key) => !["systemId", "version", "role"].includes(key))) return;
  const { systemId, version, role } = payload;
  if (!isCloudOSNativeIdentifier(systemId) || (version !== undefined && !isCloudOSNativeIdentifier(version)) ||
    (role !== undefined && !isLayerRole(role))) return;
  return { systemId, ...(version === undefined ? {} : { version }), ...(role === undefined ? {} : { role }) };
}

export function parseNativeExport(payload: unknown): CloudOSNativeExportRequest | undefined {
  if (!isRecord(payload)) return;
  const { name, ...source } = payload;
  const selection = parseNativeSelection(source);
  if (selection?.role !== "admin" || !selection.version || !isCloudOSNativeIdentifier(name)) return;
  return { ...selection, role: "admin", version: selection.version, name };
}

function parseNativeStatus(result: Record<string, unknown>, selection?: CloudOSNativeSelection, exportName?: string): CloudOSNativeStatus | undefined {
  const { status, reason, ready, boot_next, data_state, data_size_gib, system_id, version, role, versions } = result;
  if (typeof status !== "string" || !status.trim() || (reason !== undefined && typeof reason !== "string") ||
    typeof ready !== "boolean" || typeof boot_next !== "boolean" ||
    (data_state !== "unavailable" && data_state !== "not-created" && data_state !== "available" && data_state !== "error") ||
    (data_size_gib !== undefined && !isCloudOSNativeSizeGib(data_size_gib)) ||
    (system_id !== undefined && (!isCloudOSNativeIdentifier(system_id) || (selection && selection.systemId !== system_id))) ||
    (version !== undefined && (!isCloudOSNativeIdentifier(version) || (selection?.version && selection.version !== version && exportName !== version))) ||
    (role !== undefined && (!isLayerRole(role) || (selection?.role && selection.role !== role))) ||
    (versions !== undefined && (!Array.isArray(versions) || !versions.every(isCloudOSNativeIdentifier)))) return;
  return {
    status, ready, boot_next, data_state,
    ...(reason === undefined ? {} : { reason }), ...(data_size_gib === undefined ? {} : { data_size_gib }),
    ...(system_id === undefined ? {} : { system_id }), ...(version === undefined ? {} : { version }),
    ...(role === undefined ? {} : { role }), ...(versions === undefined ? {} : { versions })
  };
}

function parseNativeLayout(result: Record<string, unknown>, diskGb: number): CloudOSNativeLayout | undefined {
  const { capacity_bytes, partitions } = result;
  if (capacity_bytes !== diskGb * 1_000_000_000 || !Array.isArray(partitions) || !partitions.length) return;
  const publicPartitions: CloudOSNativeLayout["partitions"] = [];
  const numbers = new Set<number>();
  let remainingBytes = capacity_bytes;
  for (const partition of partitions) {
    if (!isRecord(partition)) return;
    const { number, role, filesystem, size_bytes } = partition;
    if (!isByteCount(number) || number === 0 || numbers.has(number) || typeof role !== "string" || !role.trim() ||
      typeof filesystem !== "string" || !isByteCount(size_bytes) || size_bytes === 0 || size_bytes > remainingBytes) return;
    numbers.add(number);
    remainingBytes -= size_bytes;
    publicPartitions.push({ number, role, filesystem, size_bytes });
  }
  return { capacity_bytes, partitions: publicPartitions };
}

const invalidNativeResponse: CloudOSOperationFailure = {
  ok: false, errorCode: "invalid-runtime-response", message: "单盘原生桌面运行时未返回有效结果。"
};

function parseNativeOutput<Result extends object>(
  stdout: string, command: NativeCommand, parseResult: (result: Record<string, unknown>) => Result | undefined
): ({ ok: true } & Result) | CloudOSOperationFailure {
  let envelope: unknown;
  try {
    envelope = JSON.parse(stdout);
  } catch {
    return invalidNativeResponse;
  }
  if (!isRecord(envelope) || envelope.protocol !== 1 || envelope.command !== command) return invalidNativeResponse;
  if (envelope.ok === false && isRecord(envelope.error) &&
    typeof envelope.error.code === "string" && typeof envelope.error.message === "string") {
    if (envelope.error.code === "invalid-request" && envelope.error.message.startsWith("unknown command ")) {
      return { ok: false, errorCode: "unsupported-runtime", message: "当前 CloudOS 运行时不支持单盘原生桌面。" };
    }
    return { ok: false, errorCode: envelope.error.code, message: envelope.error.message };
  }
  if (envelope.ok !== true || envelope.error != null || !isRecord(envelope.result)) return invalidNativeResponse;
  const result = parseResult(envelope.result);
  return result ? { ...result, ok: true } : invalidNativeResponse;
}

async function runNativeCommand<Result extends object>(
  command: NativeCommand, flags: string[], parseResult: (result: Record<string, unknown>) => Result | undefined
): Promise<({ ok: true } & Result) | CloudOSOperationFailure> {
  try {
    const timeout = command === "native-status" || command === "native-layout" ? 15_000 : undefined;
    const { stdout } = await execRuntimeCommand(command, flags, timeout);
    return parseNativeOutput(stdout, command, parseResult);
  } catch (error) {
    const failed = error as NodeJS.ErrnoException & { stdout?: string };
    const response = failed.stdout ? parseNativeOutput(failed.stdout, command, parseResult) : undefined;
    if (response && !response.ok) return response;
    return failed.code === "ENOENT"
      ? { ok: false, errorCode: "unsupported-runtime", message: "单盘原生桌面运行时不可用。" }
      : { ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED", message: "单盘原生桌面运行时执行失败。" };
  }
}

async function runNativeSelection(command: NativeSelectionCommand, payload: unknown): Promise<CloudOSNativeStatusResult> {
  const request = parseNativeSelection(payload);
  if (!request) return invalidNativeRequest();
  const flags = ["--system-id", request.systemId];
  if (request.version) flags.push("--version", request.version);
  if (request.role) flags.push("--role", request.role);
  return runNativeCommand(command, flags, (result) => parseNativeStatus(result, request));
}

async function runNativeExport(command: "native-snapshot" | "native-publish", payload: unknown): Promise<CloudOSNativeStatusResult> {
  const request = parseNativeExport(payload);
  if (!request) return invalidNativeRequest();
  const flags = ["--system-id", request.systemId, "--version", request.version, "--role", "admin", "--name", request.name];
  return runNativeCommand(command, flags, (result) => parseNativeStatus(result, request, request.name));
}

export const cloudOSNativeRuntime: CloudOSNativeRuntimeApi = {
  nativeStatus: (request) => runNativeSelection("native-status", request),
  nativePrepare: (request) => runNativeSelection("native-prepare", request),
  nativeStart: (request) => runNativeSelection("native-start", request),
  nativeReset: (request) => runNativeSelection("native-reset", request),
  nativeSnapshot: (request) => runNativeExport("native-snapshot", request),
  nativePublish: (request) => runNativeExport("native-publish", request),
  nativeLayout: async (diskGb = 128): Promise<CloudOSNativeLayoutResult> => isCloudOSNativeDiskGb(diskGb)
    ? runNativeCommand("native-layout", ["--disk-gb", String(diskGb)], (result) => parseNativeLayout(result, diskGb))
    : invalidNativeRequest(),
  nativeDataCreate: async (sizeGib) => isCloudOSNativeSizeGib(sizeGib)
    ? runNativeCommand("native-data-create", ["--size-gib", String(sizeGib)], parseNativeStatus)
    : invalidNativeRequest()
};
