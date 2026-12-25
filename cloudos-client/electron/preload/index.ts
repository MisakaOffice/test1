import { contextBridge, ipcRenderer } from "electron";
import { OPEN_DEVELOPER_CHANNEL } from "../../src/contracts/about";
import { CLOUDOS_ADMIN_AUTH_CHANNELS, CLOUDOS_LAN_IPC_CHANNELS } from "../cloudos-ipc";
import type { CloudOSLanRuntimeApi } from "../../src/contracts/lan-types";
import {
  CLOUDOS_DESKTOP_IPC_CHANNELS, CLOUDOS_DESKTOP_RESTORE_PROGRESS_CHANNEL, CLOUDOS_DESKTOP_SNAPSHOT_PROGRESS_CHANNEL, CLOUDOS_IPC_CHANNELS, CLOUDOS_PORTABLE_IPC_CHANNELS,
  type DesktopProgressCommand
} from "../cloudos-ipc";
import type {
  CloudOSNativeExportRequest, CloudOSNativeLayoutResult, CloudOSNativeSelection, CloudOSNativeStatusResult
} from "../../src/contracts/native-types";
import { isCloudOSDesktopRestoreProgress, isCloudOSDesktopSnapshotProgress } from "../../src/contracts/simple-types";
import type { CloudOSDesktopRestoreProgress, CloudOSDesktopResult } from "../../src/contracts/simple-types";
import type { CloudOSPortableResult } from "../../src/contracts/portable-types";
import type {
  CloudOSImportMediaDevicesResult,
  CloudOSImportMediaListingResult,
  CloudOSLayerBootPlanResult,
  CloudOSLayerRequest,
  CloudOSLayerResult,
  CloudOSOperationFailure,
  CloudOSOperationResult,
  CloudOSRuntimeApi
} from "../../src/contracts/types";

type ImportMediaChannel = typeof CLOUDOS_IPC_CHANNELS["listImportMedia" | "browseImportMedia" | "importMediaImage"];

const invokeLan: CloudOSLanRuntimeApi["desktopLan"] = async (verb, request) => {
  if (!Object.hasOwn(CLOUDOS_LAN_IPC_CHANNELS, verb)) return { ok: false, errorCode: "invalid-request", message: "不支持此局域网同传操作。" };
  try {
    return await ipcRenderer.invoke(CLOUDOS_LAN_IPC_CHANNELS[verb], request);
  } catch {
    return { ok: false, errorCode: "ipc-error", message: "局域网同传连接不可用，未能确认操作结果。" };
  }
};

async function invokeImportMedia<Result>(channel: ImportMediaChannel, ...args: string[]): Promise<Result | CloudOSOperationFailure> {
  try {
    return await ipcRenderer.invoke(channel, ...args);
  } catch {
    return { ok: false, errorCode: "ipc-error", message: "CloudOS import media IPC is unavailable" };
  }
}

type LayerChannel = typeof CLOUDOS_IPC_CHANNELS["layerList" | "layerPrepare" | "layerPublish" | "layerReset" | "layerBootPlan"];

async function invokeLayer<Result>(channel: LayerChannel, request: CloudOSLayerRequest): Promise<Result | CloudOSOperationFailure> {
  try {
    return await ipcRenderer.invoke(channel, request);
  } catch {
    return { ok: false, errorCode: "ipc-error", message: "分层运行时连接不可用。" };
  }
}

type NativeChannel = typeof CLOUDOS_IPC_CHANNELS[
  "nativeStatus" | "nativeLayout" | "nativePrepare" | "nativeStart" | "nativeReset" |
  "nativeDataCreate" | "nativeSnapshot" | "nativePublish"
];

async function invokeNative<Result>(channel: NativeChannel, request: CloudOSNativeSelection | CloudOSNativeExportRequest | number): Promise<Result | CloudOSOperationFailure> {
  try {
    return await ipcRenderer.invoke(channel, request);
  } catch {
    return { ok: false, errorCode: "ipc-error", message: "单盘原生桌面运行时连接不可用。" };
  }
}

async function invokeDesktop(command: keyof typeof CLOUDOS_DESKTOP_IPC_CHANNELS, ...args: (string | number)[]): Promise<CloudOSDesktopResult> {
  try {
    return await ipcRenderer.invoke(CLOUDOS_DESKTOP_IPC_CHANNELS[command], ...args);
  } catch {
    return { ok: false, errorCode: "ipc-error", message: "CloudOS 桌面运行时连接不可用。" };
  }
}

async function invokePortable<Result extends object>(
  command: keyof typeof CLOUDOS_PORTABLE_IPC_CHANNELS, ...args: string[]
): Promise<CloudOSPortableResult<Result>> {
  try {
    return await ipcRenderer.invoke(CLOUDOS_PORTABLE_IPC_CHANNELS[command], ...args);
  } catch {
    return { ok: false, errorCode: "ipc-error", message: "移动盘映像运行时连接不可用，未能确认操作结果。" };
  }
}

let desktopProgressId = 0;
async function invokeDesktopWithProgress<Progress>(
  command: DesktopProgressCommand,
  args: string[],
  isProgress: (value: unknown) => value is Progress,
  onProgress?: (progress: Progress) => void
): Promise<CloudOSDesktopResult> {
  if (typeof onProgress !== "function") return invokeDesktop(command, ...args);

  const id = ++desktopProgressId;
  const channel = command === "desktop-create" ? CLOUDOS_DESKTOP_SNAPSHOT_PROGRESS_CHANNEL : CLOUDOS_DESKTOP_RESTORE_PROGRESS_CHANNEL;
  const receive = (_event: Electron.IpcRendererEvent, requestId: unknown, progress: unknown): void => {
    if (requestId !== id || !isProgress(progress)) return;
    try {
      onProgress(progress);
    } catch {
      ipcRenderer.removeListener(channel, receive);
    }
  };
  ipcRenderer.on(channel, receive);
  try {
    return await invokeDesktop(command, ...args, id);
  } finally {
    ipcRenderer.removeListener(channel, receive);
  }
}

function isRollbackProgress(value: unknown): value is CloudOSDesktopRestoreProgress {
  return isCloudOSDesktopRestoreProgress(value, false);
}

const cloudOS: CloudOSRuntimeApi = {
  uiMode: "boot-selector",
  discover: () => ipcRenderer.invoke(CLOUDOS_IPC_CHANNELS.discover),
  materialize: (payload) => ipcRenderer.invoke(CLOUDOS_IPC_CHANNELS.materialize, payload),
  restoreSnapshot: (payload) => ipcRenderer.invoke(CLOUDOS_IPC_CHANNELS.restoreSnapshot, payload),
  importSystem: () => ipcRenderer.invoke(CLOUDOS_IPC_CHANNELS.importSystem),
  listImportMedia: () => invokeImportMedia<CloudOSImportMediaDevicesResult>(CLOUDOS_IPC_CHANNELS.listImportMedia),
  browseImportMedia: (deviceId, directory) =>
    invokeImportMedia<CloudOSImportMediaListingResult>(CLOUDOS_IPC_CHANNELS.browseImportMedia, deviceId, directory),
  importMediaImage: (deviceId, relativePath) =>
    invokeImportMedia<CloudOSOperationResult>(CLOUDOS_IPC_CHANNELS.importMediaImage, deviceId, relativePath),
  layerList: (request) => invokeLayer<CloudOSLayerResult>(CLOUDOS_IPC_CHANNELS.layerList, request),
  layerPrepare: (request) => invokeLayer<CloudOSLayerResult>(CLOUDOS_IPC_CHANNELS.layerPrepare, request),
  layerPublish: (request) => invokeLayer<CloudOSLayerResult>(CLOUDOS_IPC_CHANNELS.layerPublish, request),
  layerReset: (request) => invokeLayer<CloudOSLayerResult>(CLOUDOS_IPC_CHANNELS.layerReset, request),
  layerBootPlan: (request) => invokeLayer<CloudOSLayerBootPlanResult>(CLOUDOS_IPC_CHANNELS.layerBootPlan, request),
  nativeStatus: (request) => invokeNative<CloudOSNativeStatusResult>(CLOUDOS_IPC_CHANNELS.nativeStatus, request),
  nativeLayout: (diskGb = 128) => invokeNative<CloudOSNativeLayoutResult>(CLOUDOS_IPC_CHANNELS.nativeLayout, diskGb),
  nativePrepare: (request) => invokeNative<CloudOSNativeStatusResult>(CLOUDOS_IPC_CHANNELS.nativePrepare, request),
  nativeStart: (request) => invokeNative<CloudOSNativeStatusResult>(CLOUDOS_IPC_CHANNELS.nativeStart, request),
  nativeReset: (request) => invokeNative<CloudOSNativeStatusResult>(CLOUDOS_IPC_CHANNELS.nativeReset, request),
  nativeDataCreate: (sizeGib) => invokeNative<CloudOSNativeStatusResult>(CLOUDOS_IPC_CHANNELS.nativeDataCreate, sizeGib),
  nativeSnapshot: (request) => invokeNative<CloudOSNativeStatusResult>(CLOUDOS_IPC_CHANNELS.nativeSnapshot, request),
  nativePublish: (request) => invokeNative<CloudOSNativeStatusResult>(CLOUDOS_IPC_CHANNELS.nativePublish, request),
  desktopStatus: (systemId) => invokeDesktop("desktop-status", systemId),
  desktopMode: (systemId, mode, snapshotId) => invokeDesktop("desktop-mode", systemId, mode, ...(snapshotId === undefined ? [] : [snapshotId])),
  desktopCreate: (systemId, name, onProgress) => invokeDesktopWithProgress("desktop-create", [systemId, name], isCloudOSDesktopSnapshotProgress, onProgress),
  desktopRollback: (systemId, snapshotId, onProgress) => invokeDesktopWithProgress("desktop-rollback", [systemId, snapshotId], isRollbackProgress, onProgress),
  desktopStart: (systemId, onProgress) => invokeDesktopWithProgress("desktop-start", [systemId], isCloudOSDesktopRestoreProgress, onProgress),
  desktopImage: (systemId, operation) => invokeDesktop("desktop-image", systemId, operation),
  desktopLan: invokeLan,
  desktopPortableDevices: (systemId) => invokePortable("desktop-portable-devices", systemId),
  desktopPortableList: (systemId, deviceId) => invokePortable("desktop-portable-list", systemId, deviceId),
  desktopPortablePreview: (systemId, deviceId, file) => invokePortable("desktop-portable-preview", systemId, deviceId, file),
  desktopPortableExport: (systemId, deviceId) => invokePortable("desktop-portable-export", systemId, deviceId),
  desktopPortableImport: (systemId, deviceId, file, token) => invokePortable("desktop-portable-import", systemId, deviceId, file, token),
  desktopPortableStatus: (systemId, jobId) => invokePortable("desktop-portable-status", systemId, jobId),
  desktopPortableCancel: (systemId, jobId) => invokePortable("desktop-portable-cancel", systemId, jobId),
  collectDiagnostics: () => ipcRenderer.invoke(CLOUDOS_IPC_CHANNELS.collectDiagnostics),
  reboot: () => ipcRenderer.invoke(CLOUDOS_IPC_CHANNELS.reboot),
  shutdown: () => ipcRenderer.invoke(CLOUDOS_IPC_CHANNELS.shutdown)
};

const modes = process.argv.filter(argument => argument.startsWith("--cloudos-ui-mode="));
if (modes.length === 1 && modes[0] === "--cloudos-ui-mode=boot-selector") {
  contextBridge.exposeInMainWorld("cloudos", cloudOS);
  contextBridge.exposeInMainWorld("cloudosMaintenance", {
    request: (operation: string, args: unknown = {}) => ipcRenderer.invoke("cloudos:maintenance", operation, args),
    openDeveloper: (url: string) => ipcRenderer.invoke(OPEN_DEVELOPER_CHANNEL, url),
    loginAdmin: (password: string) => ipcRenderer.invoke(CLOUDOS_ADMIN_AUTH_CHANNELS.login, password),
    logoutAdmin: () => ipcRenderer.invoke(CLOUDOS_ADMIN_AUTH_CHANNELS.logout),
    adminStatus: () => ipcRenderer.invoke(CLOUDOS_ADMIN_AUTH_CHANNELS.status)
  });
}
