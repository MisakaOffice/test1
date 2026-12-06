export type MaintenanceOperation = "pool-inventory" | "pool-list" | "pool-delete" | "pool-rename" | "pool-devices" | "pool-files" | "pool-preview" | "pool-add" | "status" | "install-preview" | "install-apply" | "capture-list" | "capture-export" |
  "pool-recover" | "factory-rename" |
  "systems-list" | "systems-rename" | "systems-default" | "systems-delete" | "storage-preview" | "storage-expand";

export interface MaintenanceReply {
  ok: boolean;
  data?: unknown;
  message?: string;
}

export interface MaintenanceDisk {
  id: string;
  model: string;
  sizeBytes: number;
  serial: string;
}

export interface MaintenanceStatus {
  environment: "live" | "installed";
  capabilities: string[];
  disks: MaintenanceDisk[];
}

declare global {
  interface Window {
    cloudosMaintenance?: {
      request(op: MaintenanceOperation, args: Record<string, unknown>): Promise<MaintenanceReply>;
    };
  }
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

export function hasText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

export function isByteCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

export function isUniqueList<Item>(value: unknown, isItem: (item: unknown) => item is Item, key: (item: Item) => string): value is Item[] {
  return Array.isArray(value) && value.every(isItem) && new Set(value.map(key)).size === value.length;
}

function isDisk(value: unknown): value is MaintenanceDisk {
  return isRecord(value) && hasText(value.id) && typeof value.model === "string" && typeof value.serial === "string" &&
    isByteCount(value.sizeBytes) && value.sizeBytes > 0;
}

export async function requestMaintenance(op: MaintenanceOperation, args: Record<string, unknown> = {}): Promise<unknown> {
  const bridge = window.cloudosMaintenance;
  if (typeof bridge?.request !== "function") throw new Error("本机维护接口不可用，请配对升级 CloudOS 界面和运行时。");
  const reply = await bridge.request(op, args);
  if (reply?.ok !== true) throw new Error(typeof reply?.message === "string" && reply.message.trim() ? reply.message : "本机未确认此操作。");
  return reply.data;
}

export async function readMaintenanceStatus(): Promise<MaintenanceStatus> {
  const data = await requestMaintenance("status");
  if (!isRecord(data) || (data.environment !== "live" && data.environment !== "installed") ||
    !Array.isArray(data.capabilities) || !data.capabilities.every(hasText) ||
    (data.disks !== undefined && !isUniqueList(data.disks, isDisk, (disk) => disk.id))) {
    throw new Error("运行时未返回可验证的启动环境和设备列表。");
  }
  return { environment: data.environment, capabilities: data.capabilities, disks: data.disks ?? [] };
}

export function maintenanceError(error: unknown): string {
  return error instanceof Error && error.message ? error.message : "本机未返回有效结果，请重新检查。";
}
export const GIB = 1024 ** 3;
