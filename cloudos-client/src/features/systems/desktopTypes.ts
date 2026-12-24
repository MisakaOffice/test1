import { type SystemAction } from "./system-menu";
import type { CloudOSRuntimeApi, CloudOSSystem } from "../../contracts/types";

export type DesktopResult = Awaited<ReturnType<CloudOSRuntimeApi["desktopStatus"]>>;
export type DesktopStatus = Extract<DesktopResult, { ok: true }>;
export type SystemIdentity = Pick<CloudOSSystem, "id" | "name" | "osType" | "version">;
export type RestoreOperation = "start" | "rollback";
export type WindowsMode = "restore" | "persist";
export function isWindowsMode(mode: unknown): mode is WindowsMode { return mode === "restore" || mode === "persist"; }
export type ImportedSystem = {
  instanceId: string; name: string; osType: string; version: string; defaultMode?: WindowsMode;
  defaultSlot?: "V0" | "V1"; v1Revision?: number; activeId?: string; dataDiskId?: string; source?: "linux-p3";
  bootState?: string; bootReason?: string; activity?: string; bootDeploymentReserved?: boolean;
};
export const deploymentHint = "首次启动前，请在编辑菜单中点击「部署独立引导」。";
export function windowsStartBlock(state?: string): string | undefined {
  switch (state) {
    case "assets-missing": return "缺少 Windows 独立引导资源，请使用支持 Windows 引导的安装介质重新导入。";
    case "backing-invalid": return "系统映像缺失或已改变，请检查映像文件。";
    case "boot-assets-invalid": return "Windows 引导文件校验失败，请在编辑菜单查看信息。";
    case "firmware-unavailable": return "UEFI 固件启动项不可用，请在编辑菜单查看信息。";
    case "deployment-needed": return deploymentHint;
  }
}
export function importKey(item: ImportedSystem): string { return `${item.source ?? "pool"}:${item.instanceId}`; }
export type PanelSection = SystemAction | "restore-switch";
export type P3LayerInfo = {
  instanceId: string; defaultSlot: "v0" | "v1"; defaultMode: "restore" | "persist";
  hasV1: boolean; currentRevision: number; nextRevision: number;
  hasPersistentLayer: boolean; persistentSlot?: string;
  conflictWithV1: boolean; conflictReason?: string;
  draftArmed?: boolean;
  draft?: { baseSlot: string; baseRevision: number; baseDigest: string };
};
export type BootMode = "restore" | "persist" | "draft";
export type DesktopProps = { runtime: CloudOSRuntimeApi; capabilities?: string[]; initialSystemId?: string; listImports?: boolean; canInspect?: boolean; canDeploy?: boolean; p3Start?: boolean; p3Manage?: boolean; winStart?: boolean; canDatadisk?: boolean; canAdd?: boolean; canRename?: boolean; canDelete?: boolean; canRenameSystem?: boolean; canRecover?: boolean };
