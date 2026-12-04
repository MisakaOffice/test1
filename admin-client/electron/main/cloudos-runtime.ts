import { Buffer } from "node:buffer";
import { execFile, spawn } from "node:child_process";
import { promisify } from "node:util";
import { isCloudOSLayerIdentifier } from "../../src/cloudos/types";
import { isCloudOSNativeDiskGb, isCloudOSNativeIdentifier, isCloudOSNativeSizeGib } from "../../src/cloudos/native-types";
import type {
  CloudOSNativeExportRequest, CloudOSNativeLayout, CloudOSNativeLayoutResult, CloudOSNativeRuntimeApi, CloudOSNativeSelection,
  CloudOSNativeStatus, CloudOSNativeStatusResult
} from "../../src/cloudos/native-types";
import type { CloudOSDesktopProgress, CloudOSDesktopResult } from "../../src/cloudos/simple-types";
import type {
  CloudOSImportMediaDevice,
  CloudOSImportMediaDevicesResult,
  CloudOSImportMediaEntry,
  CloudOSImportMediaListingResult,
  CloudOSLayerBootPlanResult,
  CloudOSLayerRequest,
  CloudOSLayerResult,
  CloudOSLayerRole,
  CloudOSOperationFailure,
  CloudOSOperationResult
} from "../../src/cloudos/types";
import {
  DESKTOP_COMMANDS, desktopCommandFlags, parseDesktopOutput, unsupportedDesktopRuntime,
  type DesktopCommand, type DesktopRequest
} from "./cloudos-desktop-protocol";
import { desktopProgressReader } from "./cloudos-desktop-progress";
import {
  PORTABLE_COMMANDS, parsePortableOutput, portableCommandArgs, type PortableCommand, type PortableReply, type PortableRequest
} from "./cloudos-portable-protocol";
import type { DesktopProgressCommand } from "../cloudos-ipc";

export type { CloudOSOperationResult } from "../../src/cloudos/types";

const execFileAsync = promisify(execFile);
const maxRuntimeOutputBytes = 16 * 1024 * 1024;

export const CLOUDOS_RUNTIME_SCRIPT = process.env.CLOUDOS_RUNTIME ?? "/usr/local/libexec/cloudos-runtime";
const CLOUDOS_RUNTIME_USE_SUDO = process.env.CLOUDOS_RUNTIME_SUDO === "1";
const IMPORT_MEDIA_COMMANDS = ["list-import-media", "browse-import-media", "import-media-image"] as const;
const IMPORT_MEDIA_MAX_PATH_BYTES = 4095;
const LAYER_COMMANDS = ["layer-list", "layer-prepare", "layer-publish", "layer-reset", "layer-boot-plan"] as const;
const NATIVE_SELECTION_COMMANDS = ["native-status", "native-prepare", "native-start", "native-reset"] as const;
const NATIVE_COMMANDS = [...NATIVE_SELECTION_COMMANDS, "native-layout", "native-data-create", "native-snapshot", "native-publish"] as const;
const CLOUDOS_SYSTEMS_DIR = "/tci/systems";

export const CLOUDOS_COMMANDS = [
  "discover",
  "materialize",
  "restore-snapshot",
  "import-system",
  ...IMPORT_MEDIA_COMMANDS,
  ...LAYER_COMMANDS,
  ...NATIVE_COMMANDS,
  ...DESKTOP_COMMANDS,
  ...PORTABLE_COMMANDS,
  "diagnostics",
  "reboot",
  "shutdown"
] as const;

export type CloudOSCommand = (typeof CLOUDOS_COMMANDS)[number];
type ImportMediaCommand = (typeof IMPORT_MEDIA_COMMANDS)[number];
type LayerCommand = (typeof LAYER_COMMANDS)[number];
type NativeSelectionCommand = (typeof NATIVE_SELECTION_COMMANDS)[number];
type NativeCommand = (typeof NATIVE_COMMANDS)[number];
type LayerResult = CloudOSLayerResult | CloudOSLayerBootPlanResult;
type ConfirmedLayerRequest = CloudOSLayerRequest & { version: string };

interface LayerAuthorization {
  check: () => CloudOSOperationFailure | undefined;
  confirm: (request: ConfirmedLayerRequest, newVersion: string | undefined) => Promise<CloudOSOperationFailure | undefined>;
}

export function isAllowedCloudOSCommand(command: string): command is CloudOSCommand {
  return (CLOUDOS_COMMANDS as readonly string[]).includes(command);
}

function isImportMediaCommand(command: CloudOSCommand): command is ImportMediaCommand {
  return (IMPORT_MEDIA_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

function isLayerCommand(command: CloudOSCommand): command is LayerCommand {
  return (LAYER_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

function isNativeCommand(command: CloudOSCommand): command is NativeCommand {
  return (NATIVE_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

function isDesktopCommand(command: CloudOSCommand): command is DesktopCommand {
  return (DESKTOP_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

function isPortableCommand(command: CloudOSCommand): command is PortableCommand {
  return (PORTABLE_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isMediaDeviceId(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value);
}

function isMediaRelativePath(value: unknown): value is string {
  return typeof value === "string" && Buffer.byteLength(value, "utf8") <= IMPORT_MEDIA_MAX_PATH_BYTES &&
    !/[\\:\p{Cc}\p{Cs}]/u.test(value) &&
    value.split("/").every((part) => part !== "" && part !== "." && part !== "..");
}

function isMediaImagePath(value: unknown): value is string {
  return isMediaRelativePath(value) && /\.qcow2?$/i.test(value);
}

export function invalidImportMediaRequest(): CloudOSOperationFailure {
  return { ok: false, errorCode: "invalid-request", message: "Invalid CloudOS import media arguments" };
}

function invalidImportMediaResponse(): CloudOSOperationFailure {
  return { ok: false, errorCode: "invalid-runtime-response", message: "Invalid CloudOS import media response" };
}

function parseImportMediaOutput(stdout: string): CloudOSOperationResult {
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

function parseRuntimeOutput(stdout: string): CloudOSOperationResult {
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

function runtimeInvocation(command: CloudOSCommand, flags: string[]) {
  const args = [command, ...flags];
  const executable = CLOUDOS_RUNTIME_USE_SUDO ? "/usr/bin/sudo" : CLOUDOS_RUNTIME_SCRIPT;
  const executableArgs = CLOUDOS_RUNTIME_USE_SUDO ? ["-n", CLOUDOS_RUNTIME_SCRIPT, ...args] : args;
  return { executable, executableArgs };
}

function execRuntimeCommand(command: CloudOSCommand, flags: string[], timeout?: number) {
  const { executable, executableArgs } = runtimeInvocation(command, flags);
  return execFileAsync(executable, executableArgs, {
    windowsHide: true,
    maxBuffer: maxRuntimeOutputBytes,
    timeout
  });
}

export async function runCloudOSCommand(
  command: Exclude<CloudOSCommand, LayerCommand | NativeCommand | DesktopCommand | PortableCommand>,
  payload?: unknown
): Promise<CloudOSOperationResult> {
  if (!isAllowedCloudOSCommand(command) || isLayerCommand(command) || isNativeCommand(command) || isDesktopCommand(command) || isPortableCommand(command)) {
    return {
      ok: false,
      message: "CloudOS command is not allowed",
      errorCode: "CLOUDOS_COMMAND_NOT_ALLOWED"
    };
  }

  const mediaCommand = isImportMediaCommand(command);
  const parseOutput = mediaCommand ? parseImportMediaOutput : parseRuntimeOutput;

  try {
    const flags = commandArguments(command, payload);
    if (!flags) return invalidImportMediaRequest();
    const { stdout, stderr } = await execRuntimeCommand(command, flags);
    const result = parseOutput(stdout);
    if (!mediaCommand && stderr.trim() && result.ok) {
      return { ...result, details: { ...(typeof result.details === "object" && result.details ? result.details : {}), stderr: stderr.trim() } };
    }
    return result;
  } catch (error) {
    const processError = error as NodeJS.ErrnoException & {
      stdout?: string;
      stderr?: string;
      code?: string | number;
    };
    const response = processError.stdout ? parseOutput(processError.stdout) : undefined;
    const parsed = mediaCommand && response?.ok ? undefined : response;
    return {
      ok: false,
      message: parsed?.message ?? processError.stderr?.trim() ?? processError.message ?? "CloudOS operation failed",
      errorCode: parsed?.errorCode ?? (typeof processError.code === "string" ? processError.code : "CLOUDOS_RUNTIME_FAILED"),
      ...(parsed?.details !== undefined ? { details: parsed.details } : {})
    };
  }
}

const desktopRuntimeFailed: CloudOSOperationFailure = {
  ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED", message: "CloudOS 桌面运行时执行失败。"
};

function runStreamingDesktopCommand(
  request: Extract<DesktopRequest, { command: DesktopProgressCommand }>,
  onProgress?: (progress: CloudOSDesktopProgress) => void
): Promise<CloudOSDesktopResult> {
  const { executable, executableArgs } = runtimeInvocation(request.command, desktopCommandFlags(request));
  const child = spawn(executable, executableArgs, { shell: false, windowsHide: true, stdio: ["ignore", "pipe", "pipe"] });
  return new Promise((resolve) => {
    const output: Buffer[] = [];
    let outputBytes = 0;
    let oversized = false;
    let processError: NodeJS.ErrnoException | undefined;
    const parseProgress = onProgress && desktopProgressReader(request.command, onProgress);
    const readProgress = (chunk: Buffer): void => {
      if (!processError && !oversized) parseProgress?.(chunk);
    };

    const readOutput = (chunk: Buffer): void => {
      if (oversized) return;
      outputBytes += chunk.length;
      if (outputBytes > maxRuntimeOutputBytes) {
        oversized = true;
        output.length = 0;
      } else {
        output.push(chunk);
      }
    };
    const recordError = (error: NodeJS.ErrnoException): void => { processError ??= error; };

    child.on("error", recordError);
    child.stdout.on("error", recordError);
    child.stderr.on("error", recordError);
    child.stdout.on("data", readOutput);
    if (parseProgress) child.stderr.on("data", readProgress);
    else child.stderr.resume();

    child.once("close", (exitCode, signal) => {
      child.off("error", recordError);
      child.stdout.off("error", recordError);
      child.stderr.off("error", recordError);
      child.stdout.off("data", readOutput);
      if (parseProgress) child.stderr.off("data", readProgress);

      if (processError?.code === "ENOENT") return resolve(unsupportedDesktopRuntime);
      if (processError || signal || exitCode === null || (exitCode !== 0 && outputBytes === 0)) return resolve(desktopRuntimeFailed);
      const result = parseDesktopOutput(oversized ? "" : Buffer.concat(output, outputBytes).toString("utf8"), request);
      resolve(exitCode !== 0 && result.ok ? desktopRuntimeFailed : result);
    });
  });
}

export async function runCloudOSDesktopCommand(
  request: DesktopRequest, onProgress?: (progress: CloudOSDesktopProgress) => void
): Promise<CloudOSDesktopResult> {
  if (process.platform !== "linux") return unsupportedDesktopRuntime;
  try {
    if (request.command === "desktop-create" || request.command === "desktop-start" || request.command === "desktop-rollback") {
      return await runStreamingDesktopCommand(request, onProgress);
    }
    const timeout = request.command === "desktop-status" ? 15_000 : undefined;
    const { stdout } = await execRuntimeCommand(request.command, desktopCommandFlags(request), timeout);
    return parseDesktopOutput(stdout, request);
  } catch (error) {
    const failed = error as NodeJS.ErrnoException & { stdout?: string };
    if (failed.stdout) {
      const response = parseDesktopOutput(failed.stdout, request);
      if (!response.ok) return response;
    }
    return failed.code === "ENOENT" ? unsupportedDesktopRuntime : desktopRuntimeFailed;
  }
}

export function runCloudOSPortableCommand<Command extends PortableCommand>(
  request: PortableRequest & { command: Command }
): Promise<PortableReply<Command>>;
export async function runCloudOSPortableCommand(request: PortableRequest): Promise<PortableReply> {
  if (process.platform !== "linux") return unsupportedDesktopRuntime;
  try {
    const timeout = request.command === "desktop-portable-preview" ? 90_000 :
      request.command === "desktop-portable-devices" || request.command === "desktop-portable-list" ? 40_000 : 15_000;
    const { stdout } = await execRuntimeCommand(request.command, portableCommandArgs(request), timeout);
    return parsePortableOutput(stdout, request);
  } catch (error) {
    const failed = error as NodeJS.ErrnoException & { stdout?: string; stderr?: string; killed?: boolean };
    if (failed.stdout) {
      const response = parsePortableOutput(failed.stdout, request);
      if (!response.ok && response.errorCode !== "invalid-runtime-response") return response;
    }
    if (failed.code === "ENOENT") return unsupportedDesktopRuntime;
    if (failed.killed || failed.code === "ETIMEDOUT") {
      return { ok: false, errorCode: "portable-timeout", message: "移动盘映像操作等待超时，未能确认结果。请检查设备和任务状态。" };
    }
    const detail = failed.stderr?.trim().slice(0, 1800);
    return { ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED", message: `移动盘映像运行时执行失败。${detail ? ` ${detail}` : ""}` };
  }
}

export function invalidLayerRequest(): CloudOSOperationFailure {
  return { ok: false, errorCode: "invalid-request", message: "分层参数无效：请使用受管系统、角色和版本标识。" };
}

function isLayerRole(value: unknown): value is CloudOSLayerRole {
  return value === "guest" || value === "user" || value === "admin";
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
  command: LayerCommand, payload: unknown, authorization?: LayerAuthorization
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

  if (!authorization) return { ok: false, errorCode: "layer-admin-required", message: "此操作需要管理员确认。" };
  const denied = authorization.check();
  if (denied) return denied;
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
  const declined = await authorization.confirm(confirmedRequest, publishVersion);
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

function commandArguments(command: CloudOSCommand, payload: unknown): string[] | undefined {
  if (isNativeCommand(command) || isDesktopCommand(command) || isPortableCommand(command)) return undefined;
  if (command === "list-import-media") return payload === undefined ? [] : undefined;
  if (command === "browse-import-media" || command === "import-media-image") {
    if (!isRecord(payload) || !isMediaDeviceId(payload.deviceId)) return undefined;
    const args = ["--device-id", payload.deviceId];
    if (command === "browse-import-media") {
      if (payload.directory === "") return args;
      return isMediaRelativePath(payload.directory) ? [...args, "--directory", payload.directory] : undefined;
    }
    return isMediaImagePath(payload.relativePath) ? [...args, "--relative-path", payload.relativePath] : undefined;
  }
  if (payload === undefined) return [];
  const request = (payload && typeof payload === "object" ? payload : {}) as Record<string, unknown>;
  const args: string[] = [];
  const add = (flag: string, value: unknown): void => {
    if (value !== undefined && value !== null && value !== "") args.push(flag, String(value));
  };
  const addBool = (flag: string, value: boolean): void => {
    args.push(`${flag}=${value ? "true" : "false"}`);
  };
  if (command === "materialize") {
    add("--image-path", request.imagePath);
    add("--target-disk", request.targetDisk);
    add("--confirm-target-disk", request.confirmTargetDisk ?? request.targetDisk);
    add("--boot-mode", request.bootMode ?? "UEFI");
    addBool("--dry-run", request.dryRun !== false);
    addBool("--allow-destructive", request.destructiveAcknowledged === true);
  }
  if (command === "restore-snapshot") {
    add("--snapshot-id", request.snapshotId);
    add("--target-disk", request.targetDisk);
    add("--confirm-target-disk", request.confirmTargetDisk ?? request.targetDisk);
    addBool("--dry-run", request.dryRun !== false);
    addBool("--allow-destructive", request.destructiveAcknowledged === true);
  }
  if (command === "import-system") {
    add("--source", request.source);
    add("--id", request.systemId);
    add("--name", request.systemName);
    add("--os-type", request.osType ?? "windows");
    add("--boot-mode", request.bootMode ?? "UEFI");
    add("--materialization-mode", request.materializationMode ?? "disk");
    add("--sha256", request.sha256);
    addBool("--set-current", request.setCurrent !== false);
  }
  return args;
}

export const __test__ = { commandArguments, parseRuntimeOutput, normalizeSystem };

function isByteCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

async function listImportMedia(): Promise<CloudOSImportMediaDevicesResult> {
  const result = await runCloudOSCommand("list-import-media");
  if (!result.ok) return { ...result, ok: false };
  const { devices } = result as CloudOSOperationResult & { devices?: unknown };
  if (!Array.isArray(devices)) return invalidImportMediaResponse();

  const publicDevices: CloudOSImportMediaDevice[] = [];
  for (const device of devices) {
    if (!isRecord(device) || !isMediaDeviceId(device.id) || typeof device.label !== "string" ||
      typeof device.filesystem !== "string" || !isByteCount(device.sizeBytes)) return invalidImportMediaResponse();
    publicDevices.push({ id: device.id, label: device.label, filesystem: device.filesystem, sizeBytes: device.sizeBytes });
  }
  return { ok: true, devices: publicDevices };
}

async function browseImportMedia(deviceId: unknown, directory: unknown): Promise<CloudOSImportMediaListingResult> {
  const result = await runCloudOSCommand("browse-import-media", { deviceId, directory });
  if (!result.ok) return { ...result, ok: false };
  const { entries, truncated } = result as CloudOSOperationResult & { entries?: unknown; truncated?: unknown };
  if (!Array.isArray(entries) || typeof truncated !== "boolean") return invalidImportMediaResponse();

  const publicEntries: CloudOSImportMediaEntry[] = [];
  for (const entry of entries) {
    if (!isRecord(entry) || typeof entry.name !== "string" || !isMediaRelativePath(entry.path) ||
      (entry.kind !== "directory" && entry.kind !== "image") || !isByteCount(entry.sizeBytes)) return invalidImportMediaResponse();
    publicEntries.push({ name: entry.name, path: entry.path, kind: entry.kind, sizeBytes: entry.sizeBytes });
  }
  return { ok: true, entries: publicEntries, truncated };
}

export const cloudOSRuntime = {
  discover: async () => {
    const result = await runCloudOSCommand("discover");
    if (!result.ok) return result;
    const data = result as CloudOSOperationResult & { systems?: unknown[]; snapshots?: unknown[]; disks?: unknown[] };
    return {
      ...result,
      systems: (data.systems ?? []).map(normalizeSystem),
      snapshots: (data.snapshots ?? []).map(normalizeSnapshot),
      targetDisks: (data.disks ?? []).filter((disk: any) => disk.type === "disk" && disk.in_use !== true).map(normalizeDisk)
    };
  },
  materialize: (payload: unknown) => runCloudOSCommand("materialize", payload),
  restoreSnapshot: (payload: unknown) => runCloudOSCommand("restore-snapshot", payload),
  importSystem: (source: string) => runCloudOSCommand("import-system", { source }),
  listImportMedia,
  browseImportMedia,
  importMediaImage: (deviceId: unknown, relativePath: unknown) => runCloudOSCommand("import-media-image", { deviceId, relativePath }),
  collectDiagnostics: () => runCloudOSCommand("diagnostics"),
  reboot: () => runCloudOSCommand("reboot"),
  shutdown: () => runCloudOSCommand("shutdown")
};

function normalizeSystem(value: any): Record<string, unknown> {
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

function normalizeSnapshot(value: any): Record<string, unknown> {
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

function normalizeDisk(value: any): Record<string, unknown> {
  return {
    path: value.path ?? `/dev/${value.name ?? ""}`,
    model: value.model ?? "Unknown disk",
    serial: value.serial ?? "",
    sizeBytes: Number(value.size ?? value.sizeBytes ?? 0),
    systemDisk: value.in_use === true
  };
}
