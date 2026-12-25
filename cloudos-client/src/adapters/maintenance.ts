import { hasText, isMaintenanceDisk, isRecord, isUniqueList, type MaintenanceOperation, type MaintenanceReply, type MaintenanceStatus } from "../contracts/maintenance";

declare global {
  interface Window {
    cloudosMaintenance?: {
      request(op: MaintenanceOperation, args: Record<string, unknown>): Promise<MaintenanceReply>;
      openDeveloper?(url: string): Promise<unknown>;
      loginAdmin?(password: string): Promise<{ ok: boolean; authenticated: boolean; message?: string }>;
      logoutAdmin?(): Promise<{ ok: boolean; authenticated: boolean; message?: string }>;
      adminStatus?(): Promise<{ ok: boolean; authenticated: boolean; message?: string }>;
    };
  }
}

export class P3NotSubmitted extends Error {}

export async function requestMaintenance(op: MaintenanceOperation, args: Record<string, unknown> = {}): Promise<unknown> {
  const bridge = typeof window === "undefined" ? undefined : window.cloudosMaintenance;
  if (typeof bridge?.request !== "function") throw new Error("本机维护接口不可用，请配对升级 CloudOS 界面和运行时。");
  const reply = await bridge.request(op, args);
  if ((op === "pool-p3-start" || op === "pool-win-start") && reply?.ok === false && reply.errorCode === "p3-not-submitted") throw new P3NotSubmitted(reply.message);
  if (reply?.ok !== true) throw new Error(typeof reply?.message === "string" && reply.message.trim() ? reply.message : "本机未确认此操作。");
  return reply.data;
}

export async function readMaintenanceStatus(): Promise<MaintenanceStatus> {
  const data = await requestMaintenance("status");
  if (!isRecord(data) || (data.environment !== "live" && data.environment !== "installed") ||
    !Array.isArray(data.capabilities) || !data.capabilities.every(hasText) ||
    (data.disks !== undefined && !isUniqueList(data.disks, isMaintenanceDisk, (disk) => disk.id))) {
    throw new Error("运行时未返回可验证的启动环境和设备列表。");
  }
  return { environment: data.environment, capabilities: data.capabilities, disks: data.disks ?? [] };
}

export function maintenanceError(error: unknown): string {
  return error instanceof Error && error.message ? error.message : "本机未返回有效结果，请重新检查。";
}
