import { hasText, isByteCount, isRecord } from "./validation";

export { hasText, isByteCount, isRecord, isUniqueList } from "./validation";

export type MaintenanceOperation = "pool-inventory" | "pool-list" | "pool-delete" | "pool-rename" | "pool-devices" | "pool-files" | "pool-preview" | "pool-add" | "status" | "install-preview" | "install-apply" | "capture-list" | "capture-export" |
  "pool-recover" | "pool-inspect" | "pool-deploy-boot" | "pool-p3-check" | "pool-p3-start" |
  "pool-p3-layers" | "pool-p3-rename" | "pool-p3-slot" | "pool-p3-mode" | "pool-p3-draft" | "pool-p3-delete" | "pool-p3-export" | "pool-p3-update-preview" | "pool-p3-update" |
  "pool-win-warm" | "pool-win-check" | "pool-win-start" | "pool-win-return" | "pool-win-slot" | "pool-win-mode" | "pool-win-resolve" | "pool-cache-repair" |
  "pool-datadisk-list" | "pool-datadisk-create" | "pool-datadisk-bind" | "pool-datadisk-unbind" |
  "factory-rename" | "systems-list" | "systems-rename" | "systems-default" | "systems-delete" | "storage-preview" | "storage-expand" |
  "default-boot-status" | "default-boot-set" | "default-boot-clear";

export interface MaintenanceReply {
  ok: boolean;
  data?: unknown;
  message?: string;
  errorCode?: string;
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

export function isMaintenanceDisk(value: unknown): value is MaintenanceDisk {
  return isRecord(value) && hasText(value.id) && typeof value.model === "string" && typeof value.serial === "string" &&
    isByteCount(value.sizeBytes) && value.sizeBytes > 0;
}

export const GIB = 1024 ** 3;
