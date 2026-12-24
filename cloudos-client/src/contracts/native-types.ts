import { isCloudOSLayerIdentifier } from "./types";
import type { CloudOSLayerRole, CloudOSOperationFailure } from "./types";

export const CLOUDOS_NATIVE_DISK_GB = [128, 256, 512, 1024] as const;
export type CloudOSNativeDiskGb = (typeof CLOUDOS_NATIVE_DISK_GB)[number];

export function isCloudOSNativeDiskGb(value: unknown): value is CloudOSNativeDiskGb {
  return CLOUDOS_NATIVE_DISK_GB.some((capacity) => capacity === value);
}

export function isCloudOSNativeSizeGib(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 1 && value <= 1024;
}

export function isCloudOSNativeIdentifier(value: unknown): value is string {
  return isCloudOSLayerIdentifier(value) && !/^(?:CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(?:\.|$)/i.test(value);
}

export interface CloudOSNativeSelection {
  systemId: string;
  version?: string;
  role?: CloudOSLayerRole;
}

export interface CloudOSNativeExportRequest extends CloudOSNativeSelection {
  version: string;
  role: "admin";
  name: string;
}

export type CloudOSNativeDataState = "unavailable" | "not-created" | "available" | "error";

export interface CloudOSNativeStatus {
  status: string;
  reason?: string;
  ready: boolean;
  boot_next: boolean;
  data_state: CloudOSNativeDataState;
  data_size_gib?: number;
  system_id?: string;
  version?: string;
  role?: CloudOSLayerRole;
  versions?: string[];
}

export interface CloudOSNativeLayout {
  capacity_bytes: number;
  partitions: { number: number; role: string; filesystem: string; size_bytes: number }[];
}

export type CloudOSNativeStatusResult = ({ ok: true } & CloudOSNativeStatus) | CloudOSOperationFailure;
export type CloudOSNativeLayoutResult = ({ ok: true } & CloudOSNativeLayout) | CloudOSOperationFailure;

export interface CloudOSNativeRuntimeApi {
  nativeStatus: (request: CloudOSNativeSelection) => Promise<CloudOSNativeStatusResult>;
  nativeLayout: (diskGb?: CloudOSNativeDiskGb) => Promise<CloudOSNativeLayoutResult>;
  nativePrepare: (request: CloudOSNativeSelection) => Promise<CloudOSNativeStatusResult>;
  nativeStart: (request: CloudOSNativeSelection) => Promise<CloudOSNativeStatusResult>;
  nativeReset: (request: CloudOSNativeSelection) => Promise<CloudOSNativeStatusResult>;
  nativeDataCreate: (sizeGib: number) => Promise<CloudOSNativeStatusResult>;
  nativeSnapshot: (request: CloudOSNativeExportRequest) => Promise<CloudOSNativeStatusResult>;
  nativePublish: (request: CloudOSNativeExportRequest) => Promise<CloudOSNativeStatusResult>;
}
