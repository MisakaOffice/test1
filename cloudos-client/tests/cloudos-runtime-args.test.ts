import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";
import { __test__, CLOUDOS_RUNTIME_SCRIPT, cloudOSRuntime } from "../electron/main/cloudos-runtime";

const { execRuntimeFile } = vi.hoisted(() => {
  vi.stubEnv("CLOUDOS_RUNTIME_SUDO", "0");
  return { execRuntimeFile: vi.fn() };
});

vi.mock("node:child_process", () => {
  const execFile = Object.assign(vi.fn(), { [Symbol.for("nodejs.util.promisify.custom")]: execRuntimeFile });
  return { execFile, default: { execFile } };
});

function runtimeOutput(command: string, result: object) {
  return { stdout: JSON.stringify({ protocol: 1, command, ok: true, result }), stderr: "" };
}

const invalidRequest = { ok: false, errorCode: "invalid-request", message: expect.any(String) };

beforeEach(() => {
  execRuntimeFile.mockReset();
});
afterAll(() => vi.unstubAllEnvs());

describe("CloudOS Go runtime arguments", () => {
  it("recognizes an imported disk image without a status field", () => {
    expect(__test__.normalizeSystem({ id: "lab", image_path: "/tci/systems/lab/image.qcow2", materialization_mode: "disk" })).toMatchObject({ ready: true, status: "ready" });
    expect(__test__.normalizeSystem({ id: "legacy", image_path: "/tci/systems/legacy/image.qcow2", materialization_mode: "qemu" })).toMatchObject({ ready: false });
  });
  it("passes boolean flags in Go flag syntax so physical writes are not silently dry-run", () => {
    const args = __test__.commandArguments("materialize", {
      imagePath: "/tci/systems/win/image.qcow2",
      targetDisk: "/dev/sdb",
      dryRun: false,
      destructiveAcknowledged: true
    });
    expect(args).toContain("--dry-run=false");
    expect(args).toContain("--allow-destructive=true");
    expect(args).not.toContain("0");
  });

  it("defaults to dry-run when the request does not explicitly disable it", () => {
    const args = __test__.commandArguments("restore-snapshot", { snapshotId: "s1", targetDisk: "/dev/sdb" });
    expect(args).toContain("--dry-run=true");
    expect(args).toContain("--allow-destructive=false");
  });

  it("keeps the runtime ok flag authoritative over result fields", () => {
    const parsed = __test__.parseRuntimeOutput(JSON.stringify({ protocol: 1, ok: true, result: { ok: false, message: "done" } }));
    expect(parsed.ok).toBe(true);
    expect(parsed.message).toBe("done");
  });

  it("discovers an imported image from a Go SystemRecord", async () => {
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("discover", { systems: [{
      id: "school-win",
      name: "学校镜像",
      os_type: "windows",
      boot_mode: "UEFI",
      materialization_mode: "disk",
      image_path: "/tci/systems/school-win/image.qcow2"
    }] }));

    await expect(cloudOSRuntime.discover()).resolves.toMatchObject({ systems: [{
      id: "school-win",
      name: "学校镜像",
      osType: "windows",
      bootMode: "UEFI",
      imagePath: "/tci/systems/school-win/image.qcow2",
      ready: true,
      status: "ready"
    }] });
  });
});

describe("CloudOS Go media import", () => {
  it("lists media without flags and normalizes only the public device fields", async () => {
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("list-import-media", { devices: [{
      id: "D",
      label: "学校 U 盘",
      filesystem: "exfat",
      sizeBytes: 1024,
      mountpoint: "/media/secret"
    }] }));

    await expect(cloudOSRuntime.listImportMedia()).resolves.toEqual({
      ok: true,
      devices: [{ id: "D", label: "学校 U 盘", filesystem: "exfat", sizeBytes: 1024 }]
    });
    expect(execRuntimeFile).toHaveBeenCalledWith(CLOUDOS_RUNTIME_SCRIPT, ["list-import-media"], expect.any(Object));
  });

  it("omits the directory flag at the root and passes Unicode subdirectories verbatim", async () => {
    const directory = "学校 镜像/实验 班";
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("browse-import-media", { entries: [], truncated: false }))
      .mockResolvedValueOnce(runtimeOutput("browse-import-media", { entries: [
        { name: "备份", path: `${directory}/备份`, kind: "directory", sizeBytes: 0 },
        { name: "win.qcow2", path: `${directory}/win.qcow2`, kind: "image", sizeBytes: 100 }
      ], truncated: true }));

    await expect(cloudOSRuntime.browseImportMedia("USB_1", "")).resolves.toEqual({ ok: true, entries: [], truncated: false });
    await expect(cloudOSRuntime.browseImportMedia("USB_1", directory)).resolves.toEqual({ ok: true, entries: [
      { name: "备份", path: `${directory}/备份`, kind: "directory", sizeBytes: 0 },
      { name: "win.qcow2", path: `${directory}/win.qcow2`, kind: "image", sizeBytes: 100 }
    ], truncated: true });
    expect(execRuntimeFile.mock.calls.map(([, args]) => args)).toEqual([
      ["browse-import-media", "--device-id", "USB_1"],
      ["browse-import-media", "--device-id", "USB_1", "--directory", directory]
    ]);
  });

  it("imports with only the device ID and relative image path as literal arguments", async () => {
    const deviceId = "A".repeat(128);
    const relativePath = "学校 镜像/win & lab.qcow2";
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("import-media-image", {
      id: "school-win", image_path: "/tci/systems/school-win/image.qcow2"
    }));

    await expect(cloudOSRuntime.importMediaImage(deviceId, relativePath)).resolves.toMatchObject({ ok: true, message: expect.any(String) });
    expect(execRuntimeFile).toHaveBeenCalledWith(CLOUDOS_RUNTIME_SCRIPT,
      ["import-media-image", "--device-id", deviceId, "--relative-path", relativePath], expect.any(Object));
  });

  it.each([undefined, null, 123, {}, "", "A".repeat(129), "学校", "USB 1", "a/b", "-disk", "a\n"])(
    "rejects invalid device ID %j before launching Go", async (deviceId) => {
      await expect(cloudOSRuntime.browseImportMedia(deviceId, "")).resolves.toEqual(invalidRequest);
      await expect(cloudOSRuntime.importMediaImage(deviceId, "win.qcow2")).resolves.toEqual(invalidRequest);
      expect(execRuntimeFile).not.toHaveBeenCalled();
    }
  );

  it.each([
    undefined, null, 123, {}, "/mnt/win.qcow2", "C:/win.qcow2", "C:win.qcow2", "\\\\server\\win.qcow2",
    "a\\win.qcow2", "..", "images/../win.qcow2", "./win.qcow2", "a//win.qcow2", "a/", "dir/a:b", "a\0b", "a\nb", "a\u0085b", "a\ud800b"
  ])("rejects unsafe media path %j before launching Go", async (relativePath) => {
    await expect(cloudOSRuntime.browseImportMedia("USB_1", relativePath)).resolves.toEqual(invalidRequest);
    await expect(cloudOSRuntime.importMediaImage("USB_1", relativePath)).resolves.toEqual(invalidRequest);
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("requires a nonempty relative path when importing an image", async () => {
    await expect(cloudOSRuntime.importMediaImage("USB_1", "")).resolves.toEqual(invalidRequest);
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("rejects paths over the Go byte limit without penalizing valid Unicode paths", async () => {
    const directory = Array.from({ length: 16 }, () => "中".repeat(85)).join("/");
    execRuntimeFile.mockResolvedValue(runtimeOutput("browse-import-media", { entries: [], truncated: false }));

    await expect(cloudOSRuntime.browseImportMedia("USB_1", directory)).resolves.toMatchObject({ ok: true });
    await expect(cloudOSRuntime.browseImportMedia("USB_1", `${directory} `)).resolves.toEqual(invalidRequest);
    expect(execRuntimeFile).toHaveBeenCalledTimes(1);
  });

  it("only routes .qcow and .qcow2 image paths to import-media-image", async () => {
    const acceptedPath = "镜像目录/Windows.QCOW";
    execRuntimeFile.mockResolvedValue(runtimeOutput("import-media-image", { id: "example" }));

    await expect(cloudOSRuntime.importMediaImage("USB_1", acceptedPath)).resolves.toMatchObject({ ok: true });
    await expect(cloudOSRuntime.importMediaImage("USB_1", "images/win.iso")).resolves.toEqual(invalidRequest);
    expect(execRuntimeFile).toHaveBeenCalledTimes(1);
  });

  it("preserves Go failures and never treats a nonzero exit as a success", async () => {
    const failure = {
      protocol: 1, command: "browse-import-media", ok: false,
      error: { code: "media-unavailable", message: "Device disconnected" }
    };
    execRuntimeFile
      .mockRejectedValueOnce(Object.assign(new Error("exit"), { code: 1, stdout: JSON.stringify(failure) }))
      .mockRejectedValueOnce(Object.assign(new Error("exit"), { code: 1, ...runtimeOutput("import-media-image", {}) }));

    await expect(cloudOSRuntime.browseImportMedia("USB_1", "")).resolves.toEqual({
      ok: false, errorCode: "media-unavailable", message: "Device disconnected"
    });
    await expect(cloudOSRuntime.importMediaImage("USB_1", "win.qcow2")).resolves.toMatchObject({ ok: false });
  });

  it.each(["", "not JSON", '{"devices":[]}', '{"ok":"true","result":{}}', '{"ok":true}', '{"ok":true,"result":null}'])(
    "fails closed on malformed runtime output %j", async (stdout) => {
      execRuntimeFile.mockResolvedValue({ stdout, stderr: "" });

      await expect(cloudOSRuntime.listImportMedia()).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
      await expect(cloudOSRuntime.importMediaImage("USB_1", "win.qcow2")).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    }
  );

  it("rejects malformed device records and listings rather than silently reporting partial results", async () => {
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("list-import-media", { devices: [{ id: "USB_1", label: "Drive", filesystem: "ntfs", sizeBytes: "100" }] }))
      .mockResolvedValueOnce(runtimeOutput("browse-import-media", { entries: [], truncated: "false" }))
      .mockResolvedValueOnce(runtimeOutput("browse-import-media", {
        entries: [{ name: "win.qcow2", path: "/mnt/win.qcow2", kind: "image", sizeBytes: 100 }], truncated: false
      }));

    await expect(cloudOSRuntime.listImportMedia()).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    await expect(cloudOSRuntime.browseImportMedia("USB_1", "")).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    await expect(cloudOSRuntime.browseImportMedia("USB_1", "")).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
  });
});
