import type { CloudOSImageSlot } from "./simple-types";
import type { CloudOSImportMediaDevice, CloudOSOperationFailure } from "./types";

export type CloudOSPortableAction = "export" | "import";

export interface CloudOSPortableFile {
  name: string;
  sizeBytes: number;
}

export interface CloudOSPortablePreview {
  systemId: string;
  slots: CloudOSImageSlot[];
  defaultSlot: CloudOSImageSlot;
  sizeBytes: number;
  canInstall: boolean;
  reason?: string;
  token: string;
}

export interface CloudOSPortableJob {
  jobId: string;
  state: "running" | "done" | "failed" | "cancelled";
  phase: string;
  completedBytes: number;
  totalBytes: number;
  message?: string;
}

export type CloudOSPortableResult<Result extends object> = ({ ok: true } & Result) | CloudOSOperationFailure;

export interface CloudOSPortableRuntimeApi {
  desktopPortableDevices: (systemId: string) => Promise<CloudOSPortableResult<{ devices: CloudOSImportMediaDevice[] }>>;
  desktopPortableList: (systemId: string, deviceId: string) => Promise<CloudOSPortableResult<{ files: CloudOSPortableFile[] }>>;
  desktopPortablePreview: (systemId: string, deviceId: string, file: string) => Promise<CloudOSPortableResult<CloudOSPortablePreview>>;
  desktopPortableExport: (systemId: string, deviceId: string) => Promise<CloudOSPortableResult<{ jobId: string }>>;
  desktopPortableImport: (systemId: string, deviceId: string, file: string, token: string) => Promise<CloudOSPortableResult<{ jobId: string }>>;
  desktopPortableStatus: (systemId: string, jobId: string) => Promise<CloudOSPortableResult<CloudOSPortableJob>>;
  desktopPortableCancel: (systemId: string, jobId: string) => Promise<CloudOSPortableResult<CloudOSPortableJob>>;
}
