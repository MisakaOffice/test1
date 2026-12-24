import { isCloudOSNativeIdentifier } from "../../src/contracts/native-types";
import { CLOUDOS_FACTORY_BASELINE_ID, isCloudOSDesktopImageOperation, isCloudOSDesktopImageUpdates, isCloudOSDesktopRepair, isCloudOSDesktopSnapshotName, isPersistentImageOperation } from "../../src/contracts/simple-types";
import type { CloudOSDesktopImageOperation, CloudOSDesktopResult, CloudOSDesktopSnapshot, CloudOSFactoryBaseline } from "../../src/contracts/simple-types";
import type { CloudOSOperationFailure } from "../../src/contracts/types";
import { CLOUDOS_DESKTOP_IPC_CHANNELS } from "../cloudos-ipc";

export type DesktopCommand = keyof typeof CLOUDOS_DESKTOP_IPC_CHANNELS;
export const DESKTOP_COMMANDS = Object.keys(CLOUDOS_DESKTOP_IPC_CHANNELS) as DesktopCommand[];

export type DesktopRequest = { systemId: string } & (
  | { command: "desktop-status" }
  | { command: "desktop-start" }
  | { command: "desktop-mode"; mode: "keep" }
  | { command: "desktop-mode"; mode: "restore"; snapshotId: string }
  | { command: "desktop-create"; name: string }
  | { command: "desktop-rollback"; snapshotId: string }
  | { command: "desktop-image"; operation: CloudOSDesktopImageOperation }
);

export const invalidDesktopResponse: CloudOSOperationFailure = {
  ok: false, errorCode: "invalid-runtime-response", message: "CloudOS 桌面运行时未返回有效结果。"
};

export const unsupportedDesktopRuntime: CloudOSOperationFailure = {
  ok: false, errorCode: "unsupported-runtime", message: "当前 CloudOS 桌面运行时不可用，或不支持简明启动页。"
};

function isSnapshotId(value: unknown): value is string {
  return typeof value === "string" && /^s-[A-Z2-7]{26}$/.test(value);
}

export function parseDesktopRequest(command: DesktopCommand, args: unknown[]): DesktopRequest | undefined {
  const [systemId, value, snapshotId] = args;
  if (!isCloudOSNativeIdentifier(systemId)) return;
  switch (command) {
    case "desktop-status":
    case "desktop-start":
      if (args.length === 1) return { command, systemId };
      break;
    case "desktop-mode":
      if (args.length === 2 && value === "keep") return { command, systemId, mode: value };
      if (args.length === 3 && value === "restore" && (snapshotId === CLOUDOS_FACTORY_BASELINE_ID || isSnapshotId(snapshotId))) {
        return { command, systemId, mode: value, snapshotId };
      }
      break;
    case "desktop-create":
      if (args.length === 2 && isCloudOSDesktopSnapshotName(value)) return { command, systemId, name: value };
      break;
    case "desktop-rollback":
      if (args.length === 2 && isSnapshotId(value)) return { command, systemId, snapshotId: value };
      break;
    case "desktop-image":
      if (args.length === 2 && isCloudOSDesktopImageOperation(value)) return { command, systemId, operation: value };
  }
}

export function desktopCommandFlags(request: DesktopRequest): string[] {
  const flags = ["--system-id", request.systemId];
  if (request.command === "desktop-mode") flags.push("--mode", request.mode);
  if ("snapshotId" in request) flags.push("--snapshot", request.snapshotId);
  if (request.command === "desktop-create") flags.push("--name", request.name);
  if (request.command === "desktop-image") flags.push("--operation", request.operation);
  return flags;
}

export function hasOnlyKeys(value: unknown, keys: string[]): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value) &&
    Object.keys(value).every((key) => keys.includes(key));
}

function isSnapshotDate(value: unknown): value is string {
  if (typeof value !== "string" ||
    !/^\d{4}-(?:0[1-9]|1[0-2])-(?:0[1-9]|[12]\d|3[01])T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+\-](?:[01]\d|2[0-3]):[0-5]\d)$/.test(value)) return false;
  const day = value.slice(0, 10);
  const date = new Date(`${day}T00:00:00Z`);
  return Number.isFinite(date.getTime()) && date.toISOString().startsWith(day);
}

export function parseDesktopEnvelope(stdout: string, command: string): { ok: true; result: unknown } | CloudOSOperationFailure {
  let envelope: unknown;
  try {
    envelope = JSON.parse(stdout);
  } catch {
    return invalidDesktopResponse;
  }
  if (!hasOnlyKeys(envelope, ["protocol", "command", "ok", "result", "error"]) ||
    envelope.protocol !== 1 || envelope.command !== command) return invalidDesktopResponse;
  if (envelope.ok === false && !("result" in envelope) && hasOnlyKeys(envelope.error, ["code", "message"])) {
    const { code, message } = envelope.error;
    if (typeof code !== "string" || !code.trim() || typeof message !== "string" || !message.trim()) return invalidDesktopResponse;
    return code === "invalid-request" && message === `unknown command "${command}"`
      ? unsupportedDesktopRuntime
      : { ok: false, errorCode: code, message };
  }
  if (envelope.ok !== true || "error" in envelope || !("result" in envelope)) return invalidDesktopResponse;
  return { ok: true, result: envelope.result };
}

export function parseDesktopOutput(stdout: string, request: DesktopRequest): CloudOSDesktopResult {
  const envelope = parseDesktopEnvelope(stdout, request.command);
  if (!envelope.ok) return envelope;
  const invalidResponse = invalidDesktopResponse;
  if (!hasOnlyKeys(envelope.result, ["systemId", "mode", "baseline", "snapshots", "ready", "canSnapshot", "reason", "factoryBaseline", "imageUpdates", "repair"])) return invalidResponse;

  const { systemId, mode, baseline, snapshots, ready, canSnapshot, reason, factoryBaseline, imageUpdates, repair } = envelope.result;
  if (imageUpdates !== undefined && !isCloudOSDesktopImageUpdates(imageUpdates, mode)) return invalidResponse;
  if ((imageUpdates?.storage || imageUpdates?.storageWarning) &&
    request.command !== "desktop-status" && request.command !== "desktop-mode") return invalidResponse;
  if (imageUpdates?.reclaimed && !(request.command === "desktop-image" && request.operation === "reclaim")) return invalidResponse;
  if (imageUpdates?.compactedBytes !== undefined && !(request.command === "desktop-image" && request.operation === "compact-base")) return invalidResponse;
  if (repair !== undefined && (!isCloudOSDesktopRepair(repair) || !imageUpdates ||
    (request.command !== "desktop-status" && request.command !== "desktop-start") ||
    (request.command === "desktop-start" && repair.phase !== "scheduled") ||
    (request.command === "desktop-status" && repair.phase === "scheduled"))) return invalidResponse;
  if (request.command === "desktop-image" && (!imageUpdates || mode !== "restore" ||
    (isPersistentImageOperation(request.operation) && (imageUpdates.draft || (request.operation === "persist-publish" && imageUpdates.version !== "V1"))))) return invalidResponse;
  if (imageUpdates && request.command !== "desktop-status" && request.command !== "desktop-start" && request.command !== "desktop-image" &&
    request.command !== "desktop-mode") return invalidResponse;
  if (imageUpdates && request.command === "desktop-mode" && "snapshotId" in request && request.snapshotId !== CLOUDOS_FACTORY_BASELINE_ID) return invalidResponse;
  if (systemId !== request.systemId || (mode !== "keep" && mode !== "restore") ||
    typeof baseline !== "string" || (!imageUpdates && mode === "restore" && baseline === "") ||
    typeof ready !== "boolean" || typeof canSnapshot !== "boolean" || (reason !== undefined && typeof reason !== "string") ||
    !Array.isArray(snapshots) || snapshots.length > 256) return invalidResponse;

  let publicFactoryBaseline: CloudOSFactoryBaseline | undefined;
  if (factoryBaseline !== undefined) {
    if (!hasOnlyKeys(factoryBaseline, ["id", "name"]) || factoryBaseline.id !== CLOUDOS_FACTORY_BASELINE_ID ||
      !isCloudOSDesktopSnapshotName(factoryBaseline.name) || canSnapshot || snapshots.length !== 0 ||
      (!imageUpdates && baseline !== (mode === "restore" ? factoryBaseline.id : "")) ||
      request.command === "desktop-create" || request.command === "desktop-rollback") return invalidResponse;
    publicFactoryBaseline = { id: factoryBaseline.id, name: factoryBaseline.name };
  }

  const publicSnapshots: CloudOSDesktopSnapshot[] = [];
  const ids = new Set<string>();
  for (const entry of snapshots) {
    if (!hasOnlyKeys(entry, ["id", "name", "createdAt"])) return invalidResponse;
    const { id, name, createdAt } = entry;
    if (!isSnapshotId(id) || ids.has(id) || !isCloudOSDesktopSnapshotName(name) || !isSnapshotDate(createdAt)) return invalidResponse;
    ids.add(id);
    publicSnapshots.push({ id, name, createdAt });
  }
  if ((!imageUpdates && !publicFactoryBaseline && baseline !== "" && !ids.has(baseline)) ||
    (request.command === "desktop-mode" && mode !== request.mode) ||
    ("snapshotId" in request && baseline !== request.snapshotId) ||
    (request.command === "desktop-start" && !ready && !repair) ||
    (request.command === "desktop-create" && !publicSnapshots.some(({ name }) => name === request.name))) return invalidResponse;

  return {
    ok: true, systemId, mode, baseline, snapshots: publicSnapshots, ready, canSnapshot,
    ...(reason === undefined ? {} : { reason }), ...(publicFactoryBaseline ? { factoryBaseline: publicFactoryBaseline } : {}),
    ...(imageUpdates ? { imageUpdates } : {}),
    ...(repair ? { repair: { phase: repair.phase, ...(repair.message === undefined ? {} : { message: repair.message }) } } : {})
  };
}
