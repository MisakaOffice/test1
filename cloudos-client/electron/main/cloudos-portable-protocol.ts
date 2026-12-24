import { isCloudOSNativeIdentifier } from "../../src/contracts/native-types";
import type { CloudOSImportMediaDevice, CloudOSOperationFailure } from "../../src/contracts/types";
import type { CloudOSPortableFile, CloudOSPortableJob, CloudOSPortablePreview, CloudOSPortableResult } from "../../src/contracts/portable-types";
import { CLOUDOS_PORTABLE_IPC_CHANNELS } from "../cloudos-ipc";
import { hasOnlyKeys, invalidDesktopResponse, parseDesktopEnvelope } from "./cloudos-desktop-protocol";

export type PortableCommand = keyof typeof CLOUDOS_PORTABLE_IPC_CHANNELS;
export const PORTABLE_COMMANDS = Object.keys(CLOUDOS_PORTABLE_IPC_CHANNELS) as PortableCommand[];

export type PortableRequest = { systemId: string } & (
  | { command: "desktop-portable-devices" }
  | { command: "desktop-portable-list"; deviceId: string }
  | { command: "desktop-portable-export"; deviceId: string }
  | { command: "desktop-portable-preview"; deviceId: string; file: string }
  | { command: "desktop-portable-import"; deviceId: string; file: string; token: string }
  | { command: "desktop-portable-status" | "desktop-portable-cancel"; jobId: string }
);

interface PortableResults {
  "desktop-portable-devices": { devices: CloudOSImportMediaDevice[] };
  "desktop-portable-list": { files: CloudOSPortableFile[] };
  "desktop-portable-preview": CloudOSPortablePreview;
  "desktop-portable-export": { jobId: string };
  "desktop-portable-import": { jobId: string };
  "desktop-portable-status": CloudOSPortableJob;
  "desktop-portable-cancel": CloudOSPortableJob;
}

export type PortableReply<Command extends PortableCommand = PortableCommand> = CloudOSPortableResult<PortableResults[Command]>;

export const invalidPortableRequest: CloudOSOperationFailure = {
  ok: false, errorCode: "invalid-request", message: "移动盘系统映像参数无效。"
};

function isDeviceId(value: unknown): value is string {
  return typeof value === "string" && /^media-[0-9a-f]{64}$/.test(value);
}

function isJobId(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{32}$/.test(value);
}

function isToken(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{64}$/.test(value);
}

function isPortableFile(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.cloudos\.(qcow2|index)$/.test(value) &&
    isCloudOSNativeIdentifier(value.split(".", 1)[0]);
}

export function parsePortableRequest(command: PortableCommand, args: unknown[]): PortableRequest | undefined {
  const [systemId, selection, file, token] = args;
  if (!isCloudOSNativeIdentifier(systemId)) return;
  switch (command) {
    case "desktop-portable-devices":
      if (args.length === 1) return { command, systemId };
      break;
    case "desktop-portable-list":
    case "desktop-portable-export":
      if (args.length === 2 && isDeviceId(selection)) return { command, systemId, deviceId: selection };
      break;
    case "desktop-portable-preview":
      if (args.length === 3 && isDeviceId(selection) && isPortableFile(file)) return { command, systemId, deviceId: selection, file };
      break;
    case "desktop-portable-import":
      if (args.length === 4 && isDeviceId(selection) && isPortableFile(file) && isToken(token)) return { command, systemId, deviceId: selection, file, token };
      break;
    case "desktop-portable-status":
    case "desktop-portable-cancel":
      if (args.length === 2 && isJobId(selection)) return { command, systemId, jobId: selection };
  }
}

export function portableCommandArgs(request: PortableRequest): string[] {
  const args = [request.systemId];
  if ("deviceId" in request) args.push(request.deviceId);
  if ("file" in request) args.push(request.file);
  if ("token" in request) args.push(request.token);
  if ("jobId" in request) args.push(request.jobId);
  return args;
}

function isByteCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function isList<Entry, Key>(value: unknown, check: (entry: unknown) => entry is Entry, key: (entry: Entry) => Key): value is Entry[] {
  return Array.isArray(value) && value.every(check) && new Set(value.map(key)).size === value.length;
}

function isDevice(entry: unknown): entry is CloudOSImportMediaDevice {
  return hasOnlyKeys(entry, ["id", "label", "filesystem", "sizeBytes"]) && isDeviceId(entry.id) &&
    typeof entry.label === "string" && (entry.filesystem === "ntfs" || entry.filesystem === "exfat" ||
      entry.filesystem === "ext4" || entry.filesystem === "vfat") && isByteCount(entry.sizeBytes);
}

function isFile(entry: unknown): entry is CloudOSPortableFile {
  return hasOnlyKeys(entry, ["name", "sizeBytes"]) && isPortableFile(entry.name) && isByteCount(entry.sizeBytes);
}

function isPreview(value: unknown, systemId: string): value is CloudOSPortablePreview {
  if (!hasOnlyKeys(value, ["systemId", "slots", "defaultSlot", "sizeBytes", "canInstall", "reason", "token"])) return false;
  const { slots, defaultSlot, sizeBytes, canInstall, reason, token } = value;
  return typeof value.systemId === "string" && /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(value.systemId) &&
    Array.isArray(slots) && slots[0] === "V0" && (slots.length === 1 || slots.length === 2 && slots[1] === "V1") &&
    slots.includes(defaultSlot) && isByteCount(sizeBytes) && sizeBytes > 0 && isToken(token) &&
    typeof canInstall === "boolean" && (!canInstall || value.systemId === systemId) && (reason === undefined || typeof reason === "string");
}

function isJob(value: unknown, jobId: string): value is CloudOSPortableJob {
  if (!hasOnlyKeys(value, ["jobId", "state", "phase", "completedBytes", "totalBytes", "message"])) return false;
  const { state, phase, completedBytes, totalBytes, message } = value;
  return value.jobId === jobId && (state === "running" || state === "done" || state === "failed" || state === "cancelled") &&
    typeof phase === "string" && !!phase.trim() && isByteCount(completedBytes) && isByteCount(totalBytes) && completedBytes <= totalBytes &&
    (message === undefined || typeof message === "string");
}

export function parsePortableOutput(stdout: string, request: PortableRequest): PortableReply {
  const envelope = parseDesktopEnvelope(stdout, request.command);
  if (!envelope.ok) return envelope;
  const { result } = envelope;
  switch (request.command) {
    case "desktop-portable-devices":
      if (hasOnlyKeys(result, ["devices"]) && isList(result.devices, isDevice, ({ id }) => id)) return { ok: true, devices: result.devices };
      break;
    case "desktop-portable-list":
      if (hasOnlyKeys(result, ["files"]) && isList(result.files, isFile, ({ name }) => name)) return { ok: true, files: result.files };
      break;
    case "desktop-portable-preview":
      if (isPreview(result, request.systemId)) return { ...result, ok: true };
      break;
    case "desktop-portable-export":
    case "desktop-portable-import":
      if (hasOnlyKeys(result, ["jobId"]) && isJobId(result.jobId)) return { ok: true, jobId: result.jobId };
      break;
    case "desktop-portable-status":
    case "desktop-portable-cancel":
      if (isJob(result, request.jobId)) return { ...result, ok: true };
  }
  return invalidDesktopResponse;
}
