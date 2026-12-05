import type { CloudOSDesktopRuntimeApi } from "./simple-types";
import type { CloudOSPortableRuntimeApi } from "./portable-types";
import type { CloudOSLanRuntimeApi } from "./lan-types";
import type {
  CloudOSDiscovery,
  CloudOSMaterializeRequest,
  CloudOSOperationFailure,
  CloudOSRestoreSnapshotRequest,
  CloudOSRuntimeApi
} from "./types";

const unsupportedMessage = "CloudOS native runtime is unavailable in this environment";

const fixtureDiscovery: CloudOSDiscovery = {
  systems: [
    {
      id: "fixture-windows",
      name: "Windows 10 (fixture)",
      osType: "windows",
      bootMode: "uefi",
      version: "fixture",
      snapshotId: "fixture-snapshot",
      ready: false
    }
  ],
  snapshots: [
    {
      id: "fixture-snapshot",
      name: "Fixture snapshot",
      status: "published",
      createdAt: "2026-01-01T00:00:00Z",
      sizeBytes: 0,
      sha256: "fixture"
    }
  ],
  targetDisks: [
    {
      path: "/dev/fixture",
      model: "Fixture disk",
      serial: "fixture",
      sizeBytes: 0,
      systemDisk: true
    }
  ]
};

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
    discover: async () => fixtureDiscovery,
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

