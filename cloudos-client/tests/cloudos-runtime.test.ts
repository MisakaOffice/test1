import { beforeEach, describe, expect, it, vi } from "vitest";

import type {
  CloudOSDiscovery,
  CloudOSMaterializeRequest,
  CloudOSRestoreSnapshotRequest,
  CloudOSRuntimeApi
} from "../src/contracts/types";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import { fixtureDiscovery } from "../src/preview/discovery";

const discovery: CloudOSDiscovery = {
  systems: [
    {
      id: "windows-10",
      name: "Windows 10",
      osType: "windows",
      bootMode: "uefi",
      version: "22H2",
      snapshotId: "snapshot-001",
      ready: true
    }
  ],
  snapshots: [
    {
      id: "snapshot-001",
      name: "Windows 10 base",
      status: "published",
      createdAt: "2026-11-21T00:00:00Z",
      sizeBytes: 1024,
      sha256: "abc123"
    }
  ],
  targetDisks: [
    {
      path: "/dev/nvme1n1",
      model: "VMware Virtual NVMe Disk",
      serial: "disk-001",
      sizeBytes: 100000,
      systemDisk: false
    }
  ]
};

const mediaDevices = { ok: true, devices: [{ id: "USB_1", label: "U 盘", filesystem: "exfat", sizeBytes: 1024 }] } as const;
const mediaListing = {
  ok: true,
  entries: [{ name: "win.qcow2", path: "学校 镜像/win.qcow2", kind: "image", sizeBytes: 100 }],
  truncated: false
} as const;

function installNativeApi(): {
  api: CloudOSRuntimeApi;
  materializeRequest: CloudOSMaterializeRequest;
  restoreRequest: CloudOSRestoreSnapshotRequest;
} {
  const api: CloudOSRuntimeApi = {
    ...getCloudOSRuntime(),
    discover: vi.fn().mockResolvedValue(discovery),
    materialize: vi.fn().mockResolvedValue({ ok: true, message: "Materialization started" }),
    restoreSnapshot: vi.fn().mockResolvedValue({ ok: true, message: "Snapshot restore started" }),
    importSystem: vi.fn().mockResolvedValue({ ok: true, message: "System imported" }),
    listImportMedia: vi.fn().mockResolvedValue(mediaDevices),
    browseImportMedia: vi.fn().mockResolvedValue(mediaListing),
    importMediaImage: vi.fn().mockResolvedValue({ ok: true, message: "Media image imported" }),
    layerList: vi.fn(),
    layerPrepare: vi.fn(),
    layerPublish: vi.fn(),
    layerReset: vi.fn(),
    layerBootPlan: vi.fn(),
    collectDiagnostics: vi.fn().mockResolvedValue({ ok: true, message: "Diagnostics collected" }),
    reboot: vi.fn().mockResolvedValue({ ok: true, message: "Reboot requested" }),
    shutdown: vi.fn().mockResolvedValue({ ok: true, message: "Shutdown requested" })
  };

  window.cloudos = api;

  return {
    api,
    materializeRequest: {
      systemId: "windows-10",
      targetDisk: "/dev/nvme1n1",
      dryRun: false,
      allowDestructive: true,
      destructiveAcknowledged: true
    },
    restoreRequest: {
      snapshotId: "snapshot-001",
      targetDisk: "/dev/nvme1n1",
      dryRun: false,
      allowDestructive: true,
      destructiveAcknowledged: true
    }
  };
}

beforeEach(() => {
  delete window.cloudos;
});

describe("CloudOS runtime adapter", () => {
  it("delegates discovery and operations to the native CloudOS bridge", async () => {
    const { api, materializeRequest, restoreRequest } = installNativeApi();
    const runtime = getCloudOSRuntime();

    await expect(runtime.discover()).resolves.toEqual(discovery);
    await expect(runtime.materialize(materializeRequest)).resolves.toEqual({
      ok: true,
      message: "Materialization started"
    });
    await expect(runtime.restoreSnapshot(restoreRequest)).resolves.toEqual({
      ok: true,
      message: "Snapshot restore started"
    });
    await expect(runtime.importSystem("/tmp/windows.qcow2")).resolves.toEqual({ ok: true, message: "System imported" });
    await expect(runtime.collectDiagnostics()).resolves.toEqual({
      ok: true,
      message: "Diagnostics collected"
    });
    await expect(runtime.reboot()).resolves.toEqual({ ok: true, message: "Reboot requested" });
    await expect(runtime.shutdown()).resolves.toEqual({ ok: true, message: "Shutdown requested" });

    expect(api.discover).toHaveBeenCalledWith();
    expect(api.materialize).toHaveBeenCalledWith(materializeRequest);
    expect(api.restoreSnapshot).toHaveBeenCalledWith(restoreRequest);
    expect(api.importSystem).toHaveBeenCalledWith("/tmp/windows.qcow2");
    expect(api.collectDiagnostics).toHaveBeenCalledWith();
    expect(api.reboot).toHaveBeenCalledWith();
    expect(api.shutdown).toHaveBeenCalledWith();
  });

  it("fails discovery without a native bridge instead of listing fake systems", async () => {
    await expect(getCloudOSRuntime().discover()).resolves.toMatchObject({ ok: false, errorCode: "unsupported-runtime" });
  });

  it("uses fixture discovery only when explicitly supplied", async () => {
    window.cloudos = { ...getCloudOSRuntime(), discover: async () => fixtureDiscovery };
    const runtime = getCloudOSRuntime();

    await expect(runtime.discover()).resolves.toMatchObject({
      systems: expect.arrayContaining([
        expect.objectContaining({ id: "fixture-windows", osType: "windows" })
      ]),
      snapshots: expect.any(Array),
      targetDisks: expect.any(Array)
    });
  });

  it("delegates media import operations to the native bridge without converting paths", async () => {
    const { api } = installNativeApi();
    const runtime = getCloudOSRuntime();

    await expect(runtime.listImportMedia()).resolves.toEqual(mediaDevices);
    await expect(runtime.browseImportMedia("USB_1", "学校 镜像")).resolves.toEqual(mediaListing);
    await expect(runtime.importMediaImage("USB_1", "学校 镜像/win.qcow2")).resolves.toEqual({ ok: true, message: "Media image imported" });
    expect(api.listImportMedia).toHaveBeenCalledWith();
    expect(api.browseImportMedia).toHaveBeenCalledWith("USB_1", "学校 镜像");
    expect(api.importMediaImage).toHaveBeenCalledWith("USB_1", "学校 镜像/win.qcow2");
  });

  it("reports media import as unavailable rather than emulating it without Electron", async () => {
    const runtime = getCloudOSRuntime();
    const unsupported = { ok: false, errorCode: "unsupported-runtime", message: expect.stringContaining("unavailable") };

    await expect(runtime.listImportMedia()).resolves.toMatchObject(unsupported);
    await expect(runtime.browseImportMedia("USB_1", "")).resolves.toMatchObject(unsupported);
    await expect(runtime.importMediaImage("USB_1", "win.qcow2")).resolves.toMatchObject(unsupported);
  });

  it("does not simulate layer mutations or boot readiness without Electron", async () => {
    const runtime = getCloudOSRuntime();
    const request = { systemId: "fixture-windows", role: "admin" } as const;
    const unsupported = { ok: false, errorCode: "unsupported-runtime" };

    await expect(runtime.layerList(request)).resolves.toMatchObject(unsupported);
    await expect(runtime.layerPrepare(request)).resolves.toMatchObject(unsupported);
    await expect(runtime.layerPublish({ ...request, newVersion: "v2" })).resolves.toMatchObject(unsupported);
    await expect(runtime.layerReset(request)).resolves.toMatchObject(unsupported);
    await expect(runtime.layerBootPlan(request)).resolves.toMatchObject(unsupported);
  });

  it("does not emulate single-disk state, layout or writes in a browser", async () => {
    const runtime = getCloudOSRuntime();
    const request = { systemId: "fixture-windows" };
    const unsupported = { ok: false, errorCode: "unsupported-runtime" };

    await expect(runtime.nativeStatus(request)).resolves.toMatchObject(unsupported);
    await expect(runtime.nativeLayout()).resolves.toMatchObject(unsupported);
    await expect(runtime.nativePrepare(request)).resolves.toMatchObject(unsupported);
    await expect(runtime.nativeStart(request)).resolves.toMatchObject(unsupported);
    await expect(runtime.nativeReset(request)).resolves.toMatchObject(unsupported);
    await expect(runtime.nativeDataCreate(8)).resolves.toMatchObject(unsupported);
    const exportRequest = { ...request, version: "v1", role: "admin", name: "v2" } as const;
    await expect(runtime.nativeSnapshot(exportRequest)).resolves.toMatchObject(unsupported);
    await expect(runtime.nativePublish(exportRequest)).resolves.toMatchObject(unsupported);
  });

  it("rejects every operation without native support using an explicit error code", async () => {
    const runtime = getCloudOSRuntime();
    const materializeRequest: CloudOSMaterializeRequest = {
      systemId: "fixture-windows",
      targetDisk: "/dev/fixture",
      dryRun: false,
      allowDestructive: true,
      destructiveAcknowledged: true
    };
    const restoreRequest: CloudOSRestoreSnapshotRequest = {
      snapshotId: "fixture-snapshot",
      targetDisk: "/dev/fixture",
      dryRun: false,
      allowDestructive: true,
      destructiveAcknowledged: true
    };

    await expect(runtime.materialize(materializeRequest)).resolves.toMatchObject({
      ok: false,
      errorCode: "unsupported-runtime"
    });
    await expect(runtime.restoreSnapshot(restoreRequest)).resolves.toMatchObject({
      ok: false,
      errorCode: "unsupported-runtime"
    });
    await expect(runtime.collectDiagnostics()).resolves.toMatchObject({
      ok: false,
      errorCode: "unsupported-runtime"
    });
    await expect(runtime.reboot()).resolves.toMatchObject({
      ok: false,
      errorCode: "unsupported-runtime"
    });
    await expect(runtime.shutdown()).resolves.toMatchObject({
      ok: false,
      errorCode: "unsupported-runtime"
    });
    await expect(runtime.importSystem("/tmp/windows.qcow2")).resolves.toMatchObject({ errorCode: "unsupported-runtime" });
  });
});
