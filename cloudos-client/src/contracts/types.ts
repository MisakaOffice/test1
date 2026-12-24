import type { CloudOSNativeRuntimeApi } from "./native-types";
import type { CloudOSDesktopRuntimeApi } from "./simple-types";
import type { CloudOSPortableRuntimeApi } from "./portable-types";
import type { CloudOSLanRuntimeApi } from "./lan-types";

export type CloudOSSystemType = "windows" | "linux" | "other";
export type CloudOSSnapshotStatus = "draft" | "verifying" | "published" | "failed" | "archived";

export interface CloudOSSystem {
  id: string;
  name: string;
  osType: CloudOSSystemType;
  bootMode: "uefi" | "legacy" | string;
  version?: string;
  snapshotId?: string;
  imagePath?: string;
  status?: string;
  ready: boolean;
}

export interface CloudOSSnapshot {
  id: string;
  name: string;
  status: CloudOSSnapshotStatus;
  createdAt: string;
  sizeBytes?: number;
  sha256?: string;
  parentSnapshotId?: string;
}

export interface CloudOSTargetDisk {
  path: string;
  model: string;
  serial: string;
  sizeBytes: number;
  systemDisk: boolean;
}

export interface CloudOSDiscovery {
  systems: CloudOSSystem[];
  snapshots: CloudOSSnapshot[];
  targetDisks: CloudOSTargetDisk[];
}

export type CloudOSDiscoveryResult = CloudOSDiscovery | (CloudOSOperationResult & { ok: false });

export interface CloudOSMaterializeRequest {
  systemId: string;
  imagePath?: string;
  targetDisk: string;
  confirmTargetDisk?: string;
  bootMode?: string;
  dryRun: boolean;
  allowDestructive: boolean;
  destructiveAcknowledged: boolean;
}

export interface CloudOSRestoreSnapshotRequest {
  snapshotId: string;
  targetDisk: string;
  confirmTargetDisk?: string;
  dryRun: boolean;
  allowDestructive: boolean;
  destructiveAcknowledged: boolean;
}

export interface CloudOSImportSystemRequest {
  source: string;
  systemId?: string;
  systemName?: string;
  osType?: string;
  bootMode?: string;
  materializationMode?: string;
  sha256?: string;
  setCurrent?: boolean;
}

export interface CloudOSOperationResult {
  ok: boolean;
  message: string;
  errorCode?: string;
  operationId?: string;
  stage?: string;
  progress?: number;
  recoveryPath?: string;
  boot_entry?: { boot_next?: boolean };
  details?: unknown;
}

export type CloudOSOperationFailure = CloudOSOperationResult & { ok: false };

export interface CloudOSImportMediaDevice {
  id: string;
  label: string;
  filesystem: string;
  sizeBytes: number;
}

export interface CloudOSImportMediaEntry {
  name: string;
  path: string;
  kind: "directory" | "image";
  sizeBytes: number;
}

export type CloudOSImportMediaDevicesResult =
  | { ok: true; devices: CloudOSImportMediaDevice[] }
  | CloudOSOperationFailure;

export type CloudOSImportMediaListingResult =
  | { ok: true; entries: CloudOSImportMediaEntry[]; truncated: boolean }
  | CloudOSOperationFailure;

export type CloudOSLayerRole = "guest" | "user" | "admin";

export function isLayerRole(value: unknown): value is CloudOSLayerRole {
  return value === "guest" || value === "user" || value === "admin";
}

export function isCloudOSLayerIdentifier(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value) && !value.endsWith(".");
}

export interface CloudOSLayerRequest {
  systemId: string;
  version?: string;
  role: CloudOSLayerRole;
}

export interface CloudOSLayerPublishRequest extends CloudOSLayerRequest {
  role: "admin";
  newVersion: string;
}

export interface CloudOSLayerInfo {
  system_id: string;
  versions: string[];
  version: string;
  role: CloudOSLayerRole;
  image: string;
}

export interface CloudOSLayerBootPlan {
  status: string;
  ready: boolean;
  reason: string;
}

export type CloudOSLayerResult = ({ ok: true } & CloudOSLayerInfo) | CloudOSOperationFailure;
export type CloudOSLayerBootPlanResult = ({ ok: true } & CloudOSLayerBootPlan) | CloudOSOperationFailure;

export interface CloudOSRuntimeApi extends CloudOSNativeRuntimeApi, CloudOSDesktopRuntimeApi, CloudOSPortableRuntimeApi, CloudOSLanRuntimeApi {
  uiMode?: "boot-selector";
  discover: () => Promise<CloudOSDiscoveryResult>;
  materialize: (request: CloudOSMaterializeRequest) => Promise<CloudOSOperationResult>;
  restoreSnapshot: (request: CloudOSRestoreSnapshotRequest) => Promise<CloudOSOperationResult>;
  importSystem: (source: string) => Promise<CloudOSOperationResult>;
  listImportMedia: () => Promise<CloudOSImportMediaDevicesResult>;
  browseImportMedia: (deviceId: string, directory: string) => Promise<CloudOSImportMediaListingResult>;
  importMediaImage: (deviceId: string, relativePath: string) => Promise<CloudOSOperationResult>;
  layerList: (request: CloudOSLayerRequest) => Promise<CloudOSLayerResult>;
  layerPrepare: (request: CloudOSLayerRequest) => Promise<CloudOSLayerResult>;
  layerPublish: (request: CloudOSLayerPublishRequest) => Promise<CloudOSLayerResult>;
  layerReset: (request: CloudOSLayerRequest) => Promise<CloudOSLayerResult>;
  layerBootPlan: (request: CloudOSLayerRequest) => Promise<CloudOSLayerBootPlanResult>;
  collectDiagnostics: () => Promise<CloudOSOperationResult>;
  reboot: () => Promise<CloudOSOperationResult>;
  shutdown: () => Promise<CloudOSOperationResult>;
}
