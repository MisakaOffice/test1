import { isCloudOSLayerIdentifier, isLayerRole } from "../../src/contracts/types";
import type { CloudOSLayerBootPlanResult, CloudOSLayerRequest, CloudOSLayerResult, CloudOSOperationFailure } from "../../src/contracts/types";
import { isRecord } from "../../src/contracts/validation";
import { isMediaRelativePath } from "./cloudos-runtime-args";
import { isLayerCommand, type LayerCommand } from "./cloudos-runtime-commands";
import { execRuntimeCommand } from "./cloudos-runtime-exec";

const CLOUDOS_SYSTEMS_DIR = "/tci/systems";
type LayerResult = CloudOSLayerResult | CloudOSLayerBootPlanResult;
type ConfirmedLayerRequest = CloudOSLayerRequest & { version: string };

type LayerConfirmation = (request: ConfirmedLayerRequest, newVersion: string | undefined) => Promise<CloudOSOperationFailure | undefined>;

export function invalidLayerRequest(): CloudOSOperationFailure {
  return { ok: false, errorCode: "invalid-request", message: "分层参数无效：请使用受管系统、角色和版本标识。" };
}

function isLayerBasename(value: unknown, allowEmpty: boolean): value is string {
  return (allowEmpty && value === "") || (isMediaRelativePath(value) && !value.includes("/"));
}

function parseLayerOutput(
  stdout: string, command: LayerCommand, request: CloudOSLayerRequest, newVersion?: string
): LayerResult {
  const invalid = { ok: false, errorCode: "invalid-runtime-response", message: "分层运行时未返回有效结果。" } as const;
  let envelope: unknown;
  try {
    envelope = JSON.parse(stdout);
  } catch {
    return invalid;
  }
  if (!isRecord(envelope) || (envelope.command !== undefined && envelope.command !== command) ||
    (envelope.protocol !== undefined && envelope.protocol !== 1)) return invalid;
  if (envelope.ok === false && isRecord(envelope.error) &&
    typeof envelope.error.code === "string" && typeof envelope.error.message === "string") {
    return { ok: false, errorCode: envelope.error.code, message: envelope.error.message };
  }
  if (envelope.ok !== true || envelope.error != null || !isRecord(envelope.result)) return invalid;

  if (command === "layer-boot-plan") {
    const { status, ready, reason } = envelope.result;
    if (typeof status !== "string" || typeof ready !== "boolean" || typeof reason !== "string") return invalid;
    return { ok: true, status, ready, reason };
  }

  const { system_id, versions, version, role, image } = envelope.result;
  const expectedVersion = newVersion || request.version;
  if (system_id !== request.systemId || !isLayerRole(role) || role !== request.role ||
    !Array.isArray(versions) || !versions.every(isCloudOSLayerIdentifier) ||
    (!isCloudOSLayerIdentifier(version) && !(command === "layer-list" && version === "")) ||
    (expectedVersion && version !== expectedVersion) ||
    !isLayerBasename(image, command === "layer-list")) return invalid;
  return { ok: true, system_id, versions, version, role, image };
}

export async function runCloudOSLayerCommand(
  command: LayerCommand, payload: unknown, confirm?: LayerConfirmation
): Promise<LayerResult> {
  if (!isLayerCommand(command) || !isRecord(payload)) return invalidLayerRequest();
  const publishing = command === "layer-publish";
  const allowedKeys = ["systemId", "role", "version", ...(publishing ? ["newVersion"] : [])];
  if (Object.keys(payload).some((key) => !allowedKeys.includes(key))) return invalidLayerRequest();
  const { systemId, role, version } = payload;
  const newVersion = publishing ? payload.newVersion : undefined;
  if (!isCloudOSLayerIdentifier(systemId) || !isLayerRole(role) ||
    (version !== undefined && version !== "" && !isCloudOSLayerIdentifier(version)) ||
    (publishing && (role !== "admin" || !isCloudOSLayerIdentifier(newVersion)))) return invalidLayerRequest();

  const request = { systemId, role, version };
  if (!publishing && command !== "layer-reset") return executeLayerCommand(command, request);

  if (!confirm) return { ok: false, errorCode: "confirmation-unavailable", message: "此操作需要本机确认。" };
  let resolvedVersion = version;
  if (!resolvedVersion) {
    const listed = await executeLayerCommand("layer-list", request);
    if (!listed.ok) return listed;
    if (!("version" in listed) || !listed.version) {
      return { ok: false, errorCode: "layer-not-prepared", message: "尚无当前版本，请先准备 L2 差分层。" };
    }
    resolvedVersion = listed.version;
  }
  const publishVersion = typeof newVersion === "string" ? newVersion : undefined;
  const confirmedRequest = { ...request, version: resolvedVersion };
  const declined = await confirm(confirmedRequest, publishVersion);
  return declined ?? executeLayerCommand(command, confirmedRequest, publishVersion);
}

async function executeLayerCommand(command: LayerCommand, request: CloudOSLayerRequest, newVersion?: string): Promise<LayerResult> {
  const flags = ["--systems-dir", CLOUDOS_SYSTEMS_DIR, "--system-id", request.systemId, "--role", request.role];
  if (request.version) flags.push("--version", request.version);
  if (newVersion) flags.push("--new-version", newVersion);

  try {
    const { stdout } = await execRuntimeCommand(command, flags);
    return parseLayerOutput(stdout, command, request, newVersion);
  } catch (error) {
    const failed = error as NodeJS.ErrnoException & { stdout?: string; stderr?: string };
    const parsed = failed.stdout ? parseLayerOutput(failed.stdout, command, request, newVersion) : undefined;
    if (parsed?.ok === false && parsed.errorCode !== "invalid-runtime-response") return parsed;
    return {
      ok: false,
      errorCode: typeof failed.code === "string" ? failed.code : "CLOUDOS_RUNTIME_FAILED",
      message: failed.stderr?.trim() || failed.message || "分层操作失败。"
    };
  }
}
