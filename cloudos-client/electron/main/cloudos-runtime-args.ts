import { Buffer } from "node:buffer";
import type { CloudOSOperationFailure } from "../../src/contracts/types";
import { isRecord } from "../../src/contracts/validation";
import { isDesktopCommand, isNativeCommand, isPortableCommand, type CloudOSCommand } from "./cloudos-runtime-commands";

const IMPORT_MEDIA_MAX_PATH_BYTES = 4095;

export function isMediaDeviceId(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value);
}

export function isMediaRelativePath(value: unknown): value is string {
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

export function commandArguments(command: CloudOSCommand, payload: unknown): string[] | undefined {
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
