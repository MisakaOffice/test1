import type {
  CloudOSImportMediaDevice,
  CloudOSImportMediaDevicesResult,
  CloudOSImportMediaEntry,
  CloudOSImportMediaListingResult,
  CloudOSOperationResult
} from "../../src/contracts/types";
import { isByteCount, isRecord } from "../../src/contracts/validation";
import type { DesktopCommand } from "./cloudos-desktop-protocol";
import type { PortableCommand } from "./cloudos-portable-protocol";
import { commandArguments, invalidImportMediaRequest, isMediaDeviceId, isMediaRelativePath } from "./cloudos-runtime-args";
import {
  isAllowedCloudOSCommand, isDesktopCommand, isImportMediaCommand, isLayerCommand, isNativeCommand, isPortableCommand,
  type CloudOSCommand, type LayerCommand, type NativeCommand
} from "./cloudos-runtime-commands";
import { execRuntimeCommand } from "./cloudos-runtime-exec";
import { invalidImportMediaResponse, normalizeDisk, normalizeSnapshot, normalizeSystem, parseImportMediaOutput, parseRuntimeOutput } from "./cloudos-runtime-output";

export type { CloudOSOperationResult } from "../../src/contracts/types";
export { CLOUDOS_COMMANDS, isAllowedCloudOSCommand, type CloudOSCommand } from "./cloudos-runtime-commands";
export { CLOUDOS_RUNTIME_SCRIPT } from "./cloudos-runtime-exec";
export { invalidImportMediaRequest } from "./cloudos-runtime-args";
export { invalidLayerRequest, runCloudOSLayerCommand } from "./cloudos-layer-runtime";
export { cloudOSNativeRuntime, invalidNativeRequest, parseNativeExport, parseNativeSelection } from "./cloudos-native-runtime";
export { runCloudOSDesktopCommand } from "./cloudos-desktop-runtime";
export { runCloudOSPortableCommand } from "./cloudos-portable-runtime";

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

export const __test__ = { commandArguments, parseRuntimeOutput, normalizeSystem };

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
