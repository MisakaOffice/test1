import { execFile } from "node:child_process";

const operations = new Set(["status", "install-preview", "install-apply", "capture-list", "capture-export", "systems-list", "systems-rename", "systems-default", "systems-delete", "storage-preview", "storage-expand", "factory-rename"]);
export const maintenanceMutations = new Set(["install-apply", "capture-export", "systems-rename", "systems-default", "systems-delete", "storage-expand", "factory-rename"]);
type Reply = { ok: true; data: unknown } | { ok: false; message: string };
for (const verb of ["inventory", "list", "delete", "rename", "devices", "files", "preview", "add", "recover"]) operations.add(`pool-${verb}`);
for (const verb of ["delete", "rename", "add", "recover"]) maintenanceMutations.add(`pool-${verb}`);
const unavailable: Reply = { ok: false, message: "维护程序不可用或未返回有效回执。" };

export function maintenanceInput(operation: unknown, args: unknown): string | undefined {
  if (typeof operation !== "string" || !operations.has(operation) || !args || typeof args !== "object" || Array.isArray(args)) return undefined;
  try {
    const input = JSON.stringify(args);
    if (Buffer.byteLength(input) <= 8192) return input;
  } catch { return undefined; }
}

export function maintenanceReply(output: string, failed: boolean): Reply {
  try {
    const reply = JSON.parse(output);
    if (reply?.protocol !== 1 || reply.command !== "maintenance") return unavailable;
    if (!failed && reply.ok === true && Object.hasOwn(reply, "result")) return { ok: true, data: reply.result };
    if (reply.ok === false && typeof reply.error?.message === "string") return { ok: false, message: reply.error.message.slice(0, 2048) };
  } catch { return unavailable; }
  return unavailable;
}

export function maintenanceRun(operation: string, input: string): Promise<Reply> {
  if (process.platform !== "linux" || !operations.has(operation)) return Promise.resolve(unavailable);
  return new Promise((resolve) => {
    const child = execFile("/usr/bin/sudo", ["-n", "/usr/local/libexec/cloudos-runtime", "maintenance", operation], {
      shell: false, maxBuffer: 2 * 1024 * 1024, windowsHide: true, ...(maintenanceMutations.has(operation) ? {} : { timeout: 30000 })
    }, (error, stdout) => resolve(maintenanceReply(stdout, !!error)));
    child.stdin?.on("error", () => undefined);
    child.stdin?.end(input);
  });
}
