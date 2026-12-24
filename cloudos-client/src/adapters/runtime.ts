import type { CloudOSDesktopRuntimeApi } from "../contracts/simple-types";
import type { CloudOSPortableRuntimeApi } from "../contracts/portable-types";
import type { CloudOSLanRuntimeApi } from "../contracts/lan-types";
import type {
  CloudOSMaterializeRequest,
  CloudOSOperationFailure,
  CloudOSRestoreSnapshotRequest,
  CloudOSRuntimeApi
} from "../contracts/types";

declare global {
  interface Window {
    cloudos?: CloudOSRuntimeApi;
  }
}

const unsupportedMessage = "CloudOS native runtime is unavailable in this environment";

function unsupportedOperation(): CloudOSOperationFailure {
  return {
    ok: false,
    errorCode: "unsupported-runtime",
    message: unsupportedMessage
  };
}

const unsupportedDesktop: CloudOSDesktopRuntimeApi & CloudOSPortableRuntimeApi & CloudOSLanRuntimeApi = {
  desktopStatus: async () => unsupportedOperation(),
  desktopMode: async () => unsupportedOperation(),
  desktopCreate: async () => unsupportedOperation(),
  desktopRollback: async () => unsupportedOperation(),
  desktopStart: async () => unsupportedOperation(),
  desktopImage: async () => unsupportedOperation(),
  desktopLan: async () => unsupportedOperation(),
  desktopPortableDevices: async () => unsupportedOperation(),
  desktopPortableList: async () => unsupportedOperation(),
  desktopPortablePreview: async () => unsupportedOperation(),
  desktopPortableExport: async () => unsupportedOperation(),
  desktopPortableImport: async () => unsupportedOperation(),
  desktopPortableStatus: async () => unsupportedOperation(),
  desktopPortableCancel: async () => unsupportedOperation()
};

function getNativeRuntime(): CloudOSRuntimeApi | undefined {
  if (typeof window === "undefined") return undefined;
  return window.cloudos;
}

export function getCloudOSRuntime(): CloudOSRuntimeApi {
  const nativeRuntime = getNativeRuntime();
  if (nativeRuntime) return { ...unsupportedDesktop, ...nativeRuntime };

  return {
    ...unsupportedDesktop,
    discover: async () => unsupportedOperation(),
    materialize: async (_request: CloudOSMaterializeRequest) => unsupportedOperation(),
    restoreSnapshot: async (_request: CloudOSRestoreSnapshotRequest) => unsupportedOperation(),
    importSystem: async (_source: string) => unsupportedOperation(),
    listImportMedia: async () => unsupportedOperation(),
    browseImportMedia: async () => unsupportedOperation(),
    importMediaImage: async () => unsupportedOperation(),
    layerList: async () => unsupportedOperation(),
    layerPrepare: async () => unsupportedOperation(),
    layerPublish: async () => unsupportedOperation(),
    layerReset: async () => unsupportedOperation(),
    layerBootPlan: async () => unsupportedOperation(),
    nativeStatus: async () => unsupportedOperation(),
    nativeLayout: async () => unsupportedOperation(),
    nativePrepare: async () => unsupportedOperation(),
    nativeStart: async () => unsupportedOperation(),
    nativeReset: async () => unsupportedOperation(),
    nativeDataCreate: async () => unsupportedOperation(),
    nativeSnapshot: async () => unsupportedOperation(),
    nativePublish: async () => unsupportedOperation(),
    collectDiagnostics: async () => unsupportedOperation(),
    reboot: async () => unsupportedOperation(),
    shutdown: async () => unsupportedOperation()
  };
}
