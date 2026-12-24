import { isLanTransferAction } from "../contracts/lan-types";
import type { CloudOSPortableAction } from "../contracts/portable-types";
import type { CloudOSDesktopImageOperation } from "../contracts/simple-types";
import type { CloudOSImportMediaDevice } from "../contracts/types";

export const CLOUDOS_DESKTOP_IMAGE_ACTIONS = {
  update: "更新映像",
  resume: "继续更新",
  publish: "发布为新还原点",
  discard: "放弃更新",
  "persist-publish": "保存不还原期间的更改并切回还原模式",
  "persist-discard": "放弃不还原期间的更改并切回还原模式",
  rollback: "回退还原点",
  reclaim: "清理空间",
  "compact-base": "压缩母盘",
  "compact-base-rollback": "回退母盘压缩"
} as const satisfies Record<CloudOSDesktopImageOperation, string>;

export const CLOUDOS_PORTABLE_ACTIONS = { export: "导出系统映像", import: "导入系统映像" } as const satisfies Record<CloudOSPortableAction, string>;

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

export function formatLanRevision(revision: number): string {
  return revision > 0 ? `V1 r${revision}` : "无已登记 V1 修订";
}

export const LAN_ACTIONS: Readonly<Record<string, string>> = {
  full: "全量首装", "v1-only": "仅传 V1", delta: "增量更新", adopt: "认领相同发布", "up-to-date": "已同步",
  ahead: "目标较新", conflict: "分支冲突", legacy: "旧版／待比对", "base-mismatch": "母版不同", blocked: "不可执行"
};

export function formatLanAction(action: string): string {
  return Object.hasOwn(LAN_ACTIONS, action) ? LAN_ACTIONS[action] : action || "待预览";
}

export function formatLanEstimate(action: string, bytes: number): string {
  return !isLanTransferAction(action) ? "不传输" : bytes === 0 && action !== "up-to-date" && action !== "adopt" ?
    "传输量待核算" : `预计传输 ${formatPortableSize(bytes)}`;
}
