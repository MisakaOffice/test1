import { execFile } from "node:child_process";
import { isWindowsResolveRequest } from "../../src/contracts/windows-resolve";

const operations = new Set(["status", "install-preview", "install-apply", "capture-list", "capture-export", "systems-list", "systems-rename", "systems-default", "systems-delete", "storage-preview", "storage-expand", "factory-rename", "default-boot-status", "default-boot-set", "default-boot-clear"]);
export const maintenanceMutations = new Set(["install-apply", "capture-export", "systems-rename", "systems-default", "systems-delete", "storage-expand", "factory-rename", "default-boot-set", "default-boot-clear"]);
const READ_TIMEOUT_MS = 60_000;
type Reply = { ok: true; data: unknown } | { ok: false; message: string; errorCode?: "p3-not-submitted" };
for (const verb of [
  "inventory", "inspect", "deploy-boot", "p3-check", "p3-start",
  "p3-layers", "p3-rename", "p3-slot", "p3-mode", "p3-draft", "p3-delete", "p3-export", "p3-update-preview", "p3-update",
  "win-warm", "win-check", "win-start", "win-return", "win-slot", "win-mode", "win-resolve", "cache-repair",
  "datadisk-list", "datadisk-create", "datadisk-bind", "datadisk-unbind",
  "list", "delete", "rename", "devices", "files", "preview", "add", "recover"
]) operations.add(`pool-${verb}`);
for (const verb of [
  "delete", "rename", "add", "recover", "deploy-boot", "p3-start",
  "p3-rename", "p3-slot", "p3-mode", "p3-draft", "p3-delete", "p3-export", "p3-update",
  "win-start", "win-return", "win-slot", "win-mode", "win-resolve", "cache-repair",
  "datadisk-create", "datadisk-bind", "datadisk-unbind"
]) maintenanceMutations.add(`pool-${verb}`);
const unavailable: Reply = { ok: false, message: "维护程序不可用或未返回有效回执。" };

export function maintenanceInput(operation: unknown, args: unknown): string | undefined {
  if (typeof operation !== "string" || !operations.has(operation) || !args || typeof args !== "object" || Array.isArray(args)) return undefined;
  try {
    const input = JSON.stringify(args);
    if (Buffer.byteLength(input) > 8192) return undefined;
    if (operation === "pool-win-resolve" && !isWindowsResolveRequest(JSON.parse(input))) return undefined;
    return input;
  } catch { return undefined; }
}

export function maintenanceReply(output: string, failed: boolean, operation?: string): Reply {
  try {
    const reply = JSON.parse(output);
    if (reply?.protocol !== 1 || reply.command !== "maintenance") return unavailable;
    if (!failed && reply.ok === true && Object.hasOwn(reply, "result")) return { ok: true, data: reply.result };
    if (reply.ok === false && typeof reply.error?.message === "string") return { ok: false, message: reply.error.message.slice(0, 2048), ...(failed && (operation === "pool-p3-start" || operation === "pool-win-start") && reply.error.code === "p3-not-submitted" ? {errorCode: "p3-not-submitted" as const} : {}) };
  } catch { return unavailable; }
  return unavailable;
}

export function maintenanceTimeoutMs(operation: string): number | undefined {
  return operations.has(operation) && !maintenanceMutations.has(operation) ? READ_TIMEOUT_MS : undefined;
}

export function maintenanceRun(operation: string, input: string): Promise<Reply> {
  if (process.platform !== "linux" || !operations.has(operation)) return Promise.resolve(unavailable);
  return new Promise((resolve) => {
    const timeout = maintenanceTimeoutMs(operation);
    const child = execFile("/usr/bin/sudo", ["-n", "/usr/local/libexec/cloudos-runtime", "maintenance", operation], {
      shell: false, maxBuffer: 2 * 1024 * 1024, windowsHide: true, ...(timeout === undefined ? {} : { timeout })
    }, (error, stdout) => resolve(maintenanceReply(stdout, !!error, operation)));
    child.stdin?.on("error", () => undefined);
    child.stdin?.end(input);
  });
}
