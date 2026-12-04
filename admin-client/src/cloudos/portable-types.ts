import type { CloudOSImageSlot } from "./simple-types";
import type { CloudOSImportMediaDevice, CloudOSOperationFailure } from "./types";

export const CLOUDOS_PORTABLE_ACTIONS = { export: "导出系统映像", import: "导入系统映像" } as const;
export type CloudOSPortableAction = keyof typeof CLOUDOS_PORTABLE_ACTIONS;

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

const sizeUnits = ["B", "KiB", "MiB", "GiB", "TiB"];
const sizeFormat = new Intl.NumberFormat("zh-CN", { maximumFractionDigits: 1 });

export function formatPortableSize(bytes: number): string {
  const unit = bytes < 1024 ? 0 : Math.min(Math.floor(Math.log2(bytes) / 10), sizeUnits.length - 1);
  return `${sizeFormat.format(bytes / 1024 ** unit)} ${sizeUnits[unit]}`;
}

export function describePortableDevice(device: CloudOSImportMediaDevice): string {
  const filesystem = device.filesystem === "vfat" ? "FAT32" : device.filesystem;
  return `${device.label || "未命名卷"}（${filesystem} · ${formatPortableSize(device.sizeBytes)}）`;
}
