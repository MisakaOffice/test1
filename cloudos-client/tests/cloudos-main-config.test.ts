import { beforeEach, describe, expect, it, vi } from "vitest";
import { EventEmitter } from "node:events";
import { pathToFileURL } from "node:url";
import { join } from "node:path";
import { app, BrowserWindow, contextBridge, dialog, ipcMain, ipcRenderer, shell } from "electron";
import type { CloudOSRuntimeApi } from "../src/contracts/types";

const { execRuntimeFile } = vi.hoisted(() => {
  process.argv.push("--cloudos-ui-mode=boot-selector");
  return { execRuntimeFile: vi.fn() };
});

vi.mock("node:child_process", () => {
  const execFile = Object.assign(vi.fn(), { [Symbol.for("nodejs.util.promisify.custom")]: execRuntimeFile });
  return { execFile, default: { execFile } };
});

vi.mock("electron", () => ({
  app: {
    isPackaged: false,
    whenReady: vi.fn(() => new Promise<void>(() => undefined)),
    on: vi.fn(),
    quit: vi.fn()
  },
  BrowserWindow: Object.assign(vi.fn(), { fromWebContents: vi.fn(() => null), getAllWindows: () => [] }),
  dialog: { showOpenDialog: vi.fn(), showMessageBox: vi.fn() },
  shell: { openExternal: vi.fn(async () => undefined) },
  contextBridge: { exposeInMainWorld: vi.fn() },
  ipcRenderer: { invoke: vi.fn() },
  ipcMain: {
    handle: vi.fn(),
    removeHandler: vi.fn()
  }
}));

import {
  CLOUDOS_IPC_CHANNELS,
  createCloudOSWindowOptions,
  isAllowedCloudOSCommand,
  isCloudOSBootSelectorMode,
  isAllowedCloudOSNavigation,
  registerCloudOSIpcHandlers
} from "../electron/main/index";
import "../electron/preload/index";

process.argv.pop();
const exposed = [...vi.mocked(contextBridge.exposeInMainWorld).mock.calls];
const bridge = exposed.find(([key]) => key === "cloudos")?.[1] as CloudOSRuntimeApi;
const activate = vi.mocked(app.on).mock.calls.find(([name]) => String(name) === "activate")![1] as () => void;
const rendererUrl = pathToFileURL(join(__dirname, "../electron/renderer/index.html")).href;

function connectIpc(frameUrl = rendererUrl, mainFrame = true, register = true) {
  if (register) registerCloudOSIpcHandlers();
  const frame = { url: frameUrl, detached: false };
  const sender = Object.assign(new EventEmitter(), { mainFrame: mainFrame ? frame : {}, isDestroyed: () => false, setWindowOpenHandler: vi.fn() });
  const parent = { webContents: sender, on: vi.fn(), loadFile: vi.fn(), loadURL: vi.fn() };
  vi.mocked(BrowserWindow).mockReturnValue(parent as unknown as BrowserWindow);
  activate();
  sender.emit("did-navigate");
  const event = { sender, senderFrame: frame } as unknown as Electron.IpcMainInvokeEvent;
  vi.mocked(ipcRenderer.invoke).mockImplementation(async (channel, ...args) => {
    const handler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === channel)?.[1];
    if (!handler) throw new Error(`No IPC handler for ${channel}`);
    return handler({ ...event }, ...args);
  });
  const loginHandler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === "cloudos:admin-login")?.[1];
  loginHandler?.({ ...event }, "OpenTCI@123");
  return parent;
}

function runtimeOutput(command: string, result: object) {
  return { stdout: JSON.stringify({ protocol: 1, command, ok: true, result }), stderr: "" };
}

const layerSelection = { systemId: "school-win", role: "guest" } as const;
const layerInfo = { system_id: "school-win", versions: ["v1", "v2"], version: "v2", role: "guest", image: "v2-guest.qcow2" };
const nativeSelection = { systemId: "school-win" };
const nativePending = { status: "needs-winpe", ready: false, boot_next: false, data_state: "not-created", system_id: "school-win" };
const nativeReady = { ...nativePending, status: "ready", ready: true, version: "v2", role: "guest" };
const nativeBoot = { ...nativeReady, boot_next: true };
const nativeLayout = {
  capacity_bytes: 128_000_000_000,
  partitions: [
    { number: 1, role: "ESP", filesystem: "FAT32", size_bytes: 536_870_912 },
    { number: 2, role: "MSR", filesystem: "", size_bytes: 16_777_216 },
    { number: 3, role: "CLOUDOS", filesystem: "ext4", size_bytes: 12_884_901_888 },
    { number: 4, role: "WINCACHE", filesystem: "NTFS", size_bytes: 114_000_000_000 }
  ]
};
const invalidNative = { ok: false, errorCode: "invalid-request" };
const confirm = { response: 1, checkboxChecked: false };
const cancel = { response: 0, checkboxChecked: false };

function executedArgs(): string[][] {
  return execRuntimeFile.mock.calls.map(([, args]) => args);
}

beforeEach(() => {
  vi.unstubAllEnvs();
  vi.stubEnv("CLOUDOS_UI_MODE", "boot-selector");
  vi.stubEnv("ELECTRON_RENDERER_URL", "http://localhost:5173/");
  vi.stubEnv("CLOUDOS_NATIVE_ADMIN_AUTHORIZED", "");
  vi.clearAllMocks();
  execRuntimeFile.mockReset();
  vi.mocked(dialog.showMessageBox).mockReset();
});

describe("CloudOS Electron main configuration", () => {
  it("recognizes only the explicit boot-selector mode", () => {
    expect(isCloudOSBootSelectorMode({ CLOUDOS_UI_MODE: "boot-selector" })).toBe(true);
    expect(isCloudOSBootSelectorMode({ CLOUDOS_UI_MODE: "admin" })).toBe(false);
    expect(isCloudOSBootSelectorMode({})).toBe(false);
  });

  it("creates a locked-down fullscreen kiosk window", () => {
    const options = createCloudOSWindowOptions("/tmp/preload.js");

    expect(options).toMatchObject({
      frame: false,
      fullscreen: true,
      kiosk: true,
      resizable: false,
      closable: false,
      autoHideMenuBar: true,
      show: false,
      webPreferences: {
        contextIsolation: true,
        nodeIntegration: false,
        preload: "/tmp/preload.js",
        additionalArguments: ["--cloudos-ui-mode=boot-selector"]
      }
    });
  });

  it.each([undefined, "admin", "preview", "boot-selector "])("does not create a window for mode %s", (mode) => {
    vi.stubEnv("CLOUDOS_UI_MODE", mode);
    activate();
    expect(BrowserWindow).not.toHaveBeenCalled();
  });

  it("exposes only the two CloudOS bridges and loads only the local entry", () => {
    expect(exposed.map(([key]) => key)).toEqual(["cloudos", "cloudosMaintenance"]);
    expect(bridge.uiMode).toBe("boot-selector");
    const parent = connectIpc();
    expect(parent.loadURL).not.toHaveBeenCalled();
    expect(parent.loadFile).toHaveBeenCalledOnce();
    expect(parent.webContents.setWindowOpenHandler.mock.calls[0][0]({ url: "https://example.org" })).toEqual({ action: "deny" });
  });

  it.each([
    { args: [] },
    { args: ["--cloudos-ui-mode=invalid"] },
    { args: ["--cloudos-ui-mode=boot-selector", "--cloudos-ui-mode=invalid"] }
  ])(
    "does not expose preload bridges for missing or ambiguous mode arguments: $args", async ({ args }) => {
      const previous = process.argv;
      try {
        process.argv = [...previous, ...args];
        vi.resetModules();
        await import("../electron/preload/index");
        expect(contextBridge.exposeInMainWorld).not.toHaveBeenCalled();
      } finally {
        process.argv = previous;
      }
    }
  );

  it.each(["subframe", "navigating", "crashed", "invalid mode"])("denies every channel before dispatch for %s", async (source) => {
    if (source === "invalid mode") vi.stubEnv("CLOUDOS_UI_MODE", "invalid");
    const { webContents } = connectIpc(rendererUrl, source !== "subframe");
    if (source === "navigating") webContents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
    if (source === "crashed") webContents.emit("render-process-gone");
    for (const [channel] of vi.mocked(ipcMain.handle).mock.calls) {
      await expect(ipcRenderer.invoke(channel)).resolves.toMatchObject({ ok: false, errorCode: "untrusted-renderer" });
    }
    expect(dialog.showOpenDialog).not.toHaveBeenCalled();
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("discards a picker result if navigation replaced its requesting document", async () => {
    const { webContents } = connectIpc();
    vi.mocked(dialog.showOpenDialog).mockResolvedValueOnce({ canceled: false, filePaths: ["/media/local.qcow2"] });
    const pending = bridge.importSystem("");
    webContents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
    webContents.emit("did-navigate");
    await expect(pending).resolves.toMatchObject({ ok: false, errorCode: "untrusted-renderer" });
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("allows only fixed CloudOS operations", () => {
    expect(isAllowedCloudOSCommand("discover")).toBe(true);
    expect(isAllowedCloudOSCommand("materialize")).toBe(true);
    expect(isAllowedCloudOSCommand("restore-snapshot")).toBe(true);
    expect(isAllowedCloudOSCommand("list-import-media")).toBe(true);
    expect(isAllowedCloudOSCommand("browse-import-media")).toBe(true);
    expect(isAllowedCloudOSCommand("import-media-image")).toBe(true);
    for (const command of ["layer-list", "layer-prepare", "layer-publish", "layer-reset", "layer-boot-plan"]) {
      expect(isAllowedCloudOSCommand(command)).toBe(true);
    }
    for (const command of ["native-status", "native-layout", "native-prepare", "native-start", "native-reset", "native-data-create", "native-snapshot", "native-publish"]) {
      expect(isAllowedCloudOSCommand(command)).toBe(true);
    }
    expect(isAllowedCloudOSCommand("layer-boot")).toBe(false);
    expect(isAllowedCloudOSCommand("layer-stage")).toBe(false);
    expect(isAllowedCloudOSCommand("diagnostics")).toBe(true);
    expect(isAllowedCloudOSCommand("reboot")).toBe(true);
    expect(isAllowedCloudOSCommand("shutdown")).toBe(true);
    expect(isAllowedCloudOSCommand("rm -rf /")).toBe(false);
    expect(isAllowedCloudOSCommand("custom-script")).toBe(false);
  });

  it("exposes a fixed IPC channel allowlist", () => {
    expect(Object.values(CLOUDOS_IPC_CHANNELS)).toEqual([
      "cloudos:discover",
      "cloudos:materialize",
      "cloudos:restore-snapshot",
      "cloudos:import-system",
      "cloudos:list-import-media",
      "cloudos:browse-import-media",
      "cloudos:import-media-image",
      "cloudos:layer-list",
      "cloudos:layer-prepare",
      "cloudos:layer-publish",
      "cloudos:layer-reset",
      "cloudos:layer-boot-plan",
      "cloudos:native-status",
      "cloudos:native-layout",
      "cloudos:native-prepare",
      "cloudos:native-start",
      "cloudos:native-reset",
      "cloudos:native-data-create",
      "cloudos:native-snapshot",
      "cloudos:native-publish",
      "cloudos:collect-diagnostics",
      "cloudos:reboot",
      "cloudos:shutdown"
    ]);
  });

  it("connects the preload media API to three fixed main-process handlers", async () => {
    connectIpc();
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("list-import-media", { devices: [] }))
      .mockResolvedValueOnce(runtimeOutput("browse-import-media", { entries: [], truncated: false }))
      .mockResolvedValueOnce(runtimeOutput("import-media-image", { message: "Imported" }));

    await expect(bridge.listImportMedia()).resolves.toEqual({ ok: true, devices: [] });
    await expect(bridge.browseImportMedia("USB_1", "学校 镜像")).resolves.toEqual({ ok: true, entries: [], truncated: false });
    await expect(bridge.importMediaImage("USB_1", "学校 镜像/win.qcow2")).resolves.toEqual({ ok: true, message: "Imported" });

    expect(vi.mocked(ipcRenderer.invoke).mock.calls).toEqual([
      ["cloudos:list-import-media"],
      ["cloudos:browse-import-media", "USB_1", "学校 镜像"],
      ["cloudos:import-media-image", "USB_1", "学校 镜像/win.qcow2"]
    ]);
    expect(dialog.showOpenDialog).not.toHaveBeenCalled();
  });

  it("rejects malformed and extra IPC arguments without launching Go", async () => {
    connectIpc();
    const invalidRequest = { ok: false, errorCode: "invalid-request", message: expect.any(String) };

    await expect(ipcRenderer.invoke("cloudos:list-import-media", "/dev/sda")).resolves.toMatchObject(invalidRequest);
    await expect(ipcRenderer.invoke("cloudos:browse-import-media", "USB_1")).resolves.toMatchObject(invalidRequest);
    await expect(ipcRenderer.invoke("cloudos:browse-import-media", "USB_1", { directory: "images" })).resolves.toMatchObject(invalidRequest);
    await expect(ipcRenderer.invoke("cloudos:import-media-image", 1, "win.qcow2")).resolves.toMatchObject(invalidRequest);
    await expect(ipcRenderer.invoke("cloudos:import-media-image", "USB_1", "win.qcow2", { targetDisk: "/dev/sda" })).resolves.toMatchObject(invalidRequest);

    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("returns a failure when the media IPC transport rejects", async () => {
    vi.mocked(ipcRenderer.invoke).mockRejectedValue(new Error("No IPC handler registered"));
    const failure = { ok: false, errorCode: "ipc-error", message: expect.any(String) };

    await expect(bridge.listImportMedia()).resolves.toMatchObject(failure);
    await expect(bridge.browseImportMedia("USB_1", "")).resolves.toMatchObject(failure);
    await expect(bridge.importMediaImage("USB_1", "win.qcow2")).resolves.toMatchObject(failure);
  });

  it("connects list, prepare and read-only boot plan to their fixed Go commands", async () => {
    connectIpc();
    const plan = { status: "needs-handoff", ready: false, reason: "Windows storage driver is missing" };
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("layer-list", { ...layerInfo, image: "", path: "/private/path", ok: false }))
      .mockResolvedValueOnce(runtimeOutput("layer-prepare", layerInfo))
      .mockResolvedValueOnce(runtimeOutput("layer-boot-plan", { ...plan, image: "v2-guest.qcow2" }));

    await expect(bridge.layerList(layerSelection)).resolves.toEqual({ ...layerInfo, image: "", ok: true });
    await expect(bridge.layerPrepare({ ...layerSelection, version: "" })).resolves.toEqual({ ...layerInfo, ok: true });
    await expect(bridge.layerBootPlan({ ...layerSelection, version: "v2" })).resolves.toEqual({ ...plan, ok: true });

    expect(execRuntimeFile.mock.calls.map(([, args]) => args)).toEqual([
      ["layer-list", "--systems-dir", "/tci/systems", "--system-id", "school-win", "--role", "guest"],
      ["layer-prepare", "--systems-dir", "/tci/systems", "--system-id", "school-win", "--role", "guest"],
      ["layer-boot-plan", "--systems-dir", "/tci/systems", "--system-id", "school-win", "--role", "guest", "--version", "v2"]
    ]);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("rejects unsafe or extra layer arguments before invoking Go or asking for confirmation", async () => {
    connectIpc();
    const failure = { ok: false, errorCode: "invalid-request" };

    for (const payload of [
      undefined, [layerSelection], { ...layerSelection, systemId: "../school-win" },
      { ...layerSelection, systemId: "--help" }, { ...layerSelection, systemId: "school-win." },
      { ...layerSelection, version: "a\\b" }, { ...layerSelection, version: "v1." },
      { ...layerSelection, role: "root" }, { ...layerSelection, systemsDir: "/tmp/systems" },
      { ...layerSelection, targetDisk: "/dev/sda" }, { ...layerSelection, command: "reboot" },
      { ...layerSelection, newVersion: "v3" }
    ]) {
      await expect(ipcRenderer.invoke("cloudos:layer-prepare", payload)).resolves.toMatchObject(failure);
    }
    await expect(ipcRenderer.invoke("cloudos:layer-boot-plan", layerSelection, { image: "/tmp/image.qcow2" })).resolves.toMatchObject(failure);
    await expect(ipcRenderer.invoke("cloudos:layer-publish", { ...layerSelection, role: "admin", newVersion: "../v3" }, "secret")).resolves.toMatchObject(failure);
    await expect(ipcRenderer.invoke("cloudos:layer-publish", { ...layerSelection, newVersion: "v3" }, "secret")).resolves.toMatchObject(failure);
    expect(execRuntimeFile).not.toHaveBeenCalled();
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("confirms a concrete version before applying a destructive change to the default version", async () => {
    connectIpc();
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce({ response: 1, checkboxChecked: false });
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("layer-list", layerInfo))
      .mockResolvedValueOnce(runtimeOutput("layer-reset", layerInfo));

    await expect(bridge.layerReset(layerSelection)).resolves.toMatchObject({ ok: true, version: "v2" });
    expect(vi.mocked(dialog.showMessageBox).mock.calls[0]?.at(-1)).toMatchObject({ detail: expect.stringContaining("版本：v2") });
    expect(execRuntimeFile.mock.calls.map(([, args]) => args)).toEqual([
      ["layer-list", "--systems-dir", "/tci/systems", "--system-id", "school-win", "--role", "guest"],
      ["layer-reset", "--systems-dir", "/tci/systems", "--system-id", "school-win", "--role", "guest", "--version", "v2"]
    ]);
  });

  it("uses native confirmation, not operator credentials, for layer writes", async () => {
    connectIpc();
    const password = "test-admin-password";
    const publish = { ...layerSelection, role: "admin" as const, version: "v2", newVersion: "v3" };
    const reset = { ...layerSelection, role: "user" as const, version: "v1" };

    vi.stubEnv("CLOUDOS_LAYER_ADMIN_PASSWORD_SHA256", "");
    await expect(ipcRenderer.invoke("cloudos:layer-publish", { ...publish, confirmed: true }, password)).resolves.toMatchObject({ ok: false, errorCode: "invalid-request" });
    await expect(ipcRenderer.invoke("cloudos:layer-reset", reset, { confirmed: true })).resolves.toMatchObject({ ok: false, errorCode: "invalid-request" });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(execRuntimeFile).not.toHaveBeenCalled();

    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce({ response: 0, checkboxChecked: false });
    await expect(bridge.layerPublish(publish)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(execRuntimeFile).not.toHaveBeenCalled();

    vi.mocked(dialog.showMessageBox).mockResolvedValue({ response: 1, checkboxChecked: false });
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("layer-publish", { ...layerInfo, role: "admin", version: "v3", versions: ["v1", "v2", "v3"], image: "v3.qcow2" }))
      .mockResolvedValueOnce(runtimeOutput("layer-reset", { ...layerInfo, role: "user", version: "v1", image: "v1-user.qcow2" }));
    await expect(bridge.layerPublish(publish)).resolves.toMatchObject({ ok: true, version: "v3" });
    await expect(ipcRenderer.invoke("cloudos:layer-reset", reset, password)).resolves.toMatchObject({ ok: true, version: "v1", role: "user" });
    expect(vi.mocked(dialog.showMessageBox).mock.calls.map((args) => args.at(-1))).toEqual([
      expect.objectContaining({ title: "发布新版本", detail: expect.stringContaining("v3"), defaultId: 0, cancelId: 0 }),
      expect.objectContaining({ title: "发布新版本", detail: expect.stringContaining("v3"), defaultId: 0, cancelId: 0 }),
      expect.objectContaining({ title: "重置角色差分层", detail: expect.stringContaining("v1"), defaultId: 0, cancelId: 0 })
    ]);
    expect(execRuntimeFile.mock.calls.map(([, args]) => args)).toEqual([
      ["layer-publish", "--systems-dir", "/tci/systems", "--system-id", "school-win", "--role", "admin", "--version", "v2", "--new-version", "v3"],
      ["layer-reset", "--systems-dir", "/tci/systems", "--system-id", "school-win", "--role", "user", "--version", "v1"]
    ]);
  });

  it("rejects layer mutations from an untrusted renderer without showing confirmation", async () => {
    connectIpc("https://example.test/");
    await expect(ipcRenderer.invoke("cloudos:layer-reset", { ...layerSelection, version: "v2" }, "legacy"))
      .resolves.toMatchObject({ ok: false, errorCode: "untrusted-renderer" });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("fails closed on malformed layer output and preserves a structured Go failure", async () => {
    connectIpc();
    for (const stdout of ["", "prepared", '{"ok":true}', ...[
      { ...layerInfo, image: "/tci/systems/layer.qcow2" }, { ...layerInfo, image: "outside\\layer.qcow2" },
      { ...layerInfo, versions: [true] }, { ...layerInfo, role: "root" }, { ...layerInfo, system_id: "different" }
    ].map((result) => runtimeOutput("layer-prepare", result).stdout)]) {
      execRuntimeFile.mockResolvedValueOnce({ stdout, stderr: "" });
      await expect(bridge.layerPrepare(layerSelection)).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    }
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("layer-boot-plan", { status: "unchecked", ready: "true", reason: "invalid" }));
    await expect(bridge.layerBootPlan(layerSelection)).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });

    const error = { code: "chain-invalid", message: "Backing image is missing" };
    execRuntimeFile
      .mockRejectedValueOnce(Object.assign(new Error("exit"), { code: 1, stdout: JSON.stringify({ ok: false, error }) }))
      .mockRejectedValueOnce(Object.assign(new Error("exit"), { code: 1, ...runtimeOutput("layer-prepare", layerInfo) }));
    await expect(bridge.layerPrepare(layerSelection)).resolves.toEqual({ ok: false, errorCode: error.code, message: error.message });
    await expect(bridge.layerPrepare(layerSelection)).resolves.toMatchObject({ ok: false });
  });

  it("returns an explicit failure when layer IPC is unavailable", async () => {
    vi.mocked(ipcRenderer.invoke).mockRejectedValue(new Error("No IPC handler registered"));
    await expect(bridge.layerBootPlan(layerSelection)).resolves.toMatchObject({ ok: false, errorCode: "ipc-error" });
  });

  it("reads the fixed native status and layout, without returning private fields or scheduling reboot", async () => {
    connectIpc();
    const selected = { ...nativeSelection, version: "v2", role: "guest" } as const;
    const versions = ["v1", "v2", "before-update"];
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("native-status", { ...nativeBoot, versions, owner_id: "private-owner", path: "/private/data.vhdx" }))
      .mockResolvedValueOnce(runtimeOutput("native-layout", nativeLayout));

    await expect(bridge.nativeStatus(selected)).resolves.toEqual({ ok: true, ...nativeBoot, versions });
    await expect(bridge.nativeLayout()).resolves.toEqual({ ok: true, ...nativeLayout });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
    expect(executedArgs()).toEqual([
      ["native-status", "--system-id", "school-win", "--version", "v2", "--role", "guest"],
      ["native-layout", "--disk-gb", "128"]
    ]);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("rejects extra native keys, paths, accounts, unsupported capacity and non-integer size", async () => {
    connectIpc();
    for (const payload of [
      undefined, [], { systemId: "../school-win" }, { systemId: "--help" }, { systemId: "school-win." },
      { ...nativeSelection, version: "C:\\images\\v1" }, { ...nativeSelection, version: "" }, { ...nativeSelection, version: "NUL.tmp" },
      { ...nativeSelection, role: "root" }, { ...nativeSelection, resetFirst: true },
      { ...nativeSelection, ownerId: "other" }, { ...nativeSelection, username: "root" },
      { ...nativeSelection, targetDisk: "/dev/sda" }, { ...nativeSelection, imagePath: "/tmp/image.qcow2" },
      { ...nativeSelection, confirmed: true }, { ...nativeSelection, admin: true }
    ]) {
      await expect(ipcRenderer.invoke("cloudos:native-start", payload)).resolves.toMatchObject(invalidNative);
    }
    await expect(ipcRenderer.invoke("cloudos:native-prepare", nativeSelection, "renderer-password")).resolves.toMatchObject(invalidNative);
    await expect(ipcRenderer.invoke("cloudos:native-reset", nativeSelection, true)).resolves.toMatchObject(invalidNative);
    for (const diskGb of ["128", 127, 4096, { diskGb: 128 }, null]) {
      await expect(ipcRenderer.invoke("cloudos:native-layout", diskGb)).resolves.toMatchObject(invalidNative);
    }
    for (const size of [undefined, "8", 0, 8.5, 1025, { sizeGib: 8, ownerId: "other" }]) {
      await expect(ipcRenderer.invoke("cloudos:native-data-create", size)).resolves.toMatchObject(invalidNative);
    }
    await expect(ipcRenderer.invoke("cloudos:native-data-create", 8, "other-owner")).resolves.toMatchObject(invalidNative);
    expect(execRuntimeFile).not.toHaveBeenCalled();
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it.each([["https://example.test/", true], ["http://localhost:5173/", true], [rendererUrl, false]])(
    "rejects native IPC outside the trusted top-level renderer (%s, main=%s)", async (url, mainFrame) => {
      connectIpc(url, mainFrame);
      await expect(bridge.nativeStatus(nativeSelection)).resolves.toMatchObject({ ok: false, errorCode: "untrusted-renderer" });
      await expect(bridge.nativeStart(nativeSelection)).resolves.toMatchObject({ ok: false, errorCode: "untrusted-renderer" });
      expect(execRuntimeFile).not.toHaveBeenCalled();
      expect(dialog.showMessageBox).not.toHaveBeenCalled();
    }
  );

  it("requires fresh local confirmation, not an operator session, for prepare and reset", async () => {
    connectIpc();
    const selected = { ...nativeSelection, version: "v2", role: "guest" } as const;
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancel).mockResolvedValueOnce(confirm).mockResolvedValueOnce(confirm);
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("native-prepare", { ...nativePending, version: "v2", role: "guest" }))
      .mockResolvedValueOnce(runtimeOutput("native-reset", { ...nativeReady, boot_next: true }));

    await expect(bridge.nativePrepare(selected)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(execRuntimeFile).not.toHaveBeenCalled();
    await expect(bridge.nativePrepare(selected)).resolves.toMatchObject({ ok: true, ready: false });
    await expect(bridge.nativeReset(selected)).resolves.toMatchObject({ ok: true });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
    expect(executedArgs()).toEqual([
      ["native-prepare", "--system-id", "school-win", "--version", "v2", "--role", "guest"],
      ["native-reset", "--system-id", "school-win", "--version", "v2", "--role", "guest"]
    ]);
    expect(vi.mocked(dialog.showMessageBox).mock.calls.at(-1)?.at(-1)).toMatchObject({
      detail: expect.stringContaining("保留个人数据盘"), defaultId: 0, cancelId: 0
    });
  });

  it("confirms starting the admin work layer without a maintenance session", async () => {
    connectIpc();
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("native-status", { ...nativeReady, role: "admin" }));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancel);
    await expect(bridge.nativeStart({ ...nativeSelection, role: "admin" })).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(executedArgs()).toEqual([["native-status", "--system-id", "school-win", "--role", "admin"]]);
  });

  it("rechecks readiness and only arms a single confirmed reboot after native-start", async () => {
    connectIpc();
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("native-status", nativePending))
      .mockResolvedValueOnce(runtimeOutput("native-status", nativeReady))
      .mockResolvedValueOnce(runtimeOutput("native-status", nativeReady))
      .mockResolvedValueOnce(runtimeOutput("native-start", nativeBoot))
      .mockResolvedValueOnce(runtimeOutput("reboot", { message: "rebooting" }));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancel).mockResolvedValueOnce(confirm).mockResolvedValueOnce(confirm);

    await expect(bridge.nativeStart(nativeSelection)).resolves.toMatchObject({ ok: false, errorCode: "native-not-ready" });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    await expect(bridge.nativeStart(nativeSelection)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    await expect(bridge.nativeStart(nativeSelection)).resolves.toMatchObject({ ok: true, boot_next: true });
    expect(executedArgs()).toEqual([
      ["native-status", "--system-id", "school-win"],
      ["native-status", "--system-id", "school-win"],
      ["native-status", "--system-id", "school-win"],
      ["native-start", "--system-id", "school-win", "--version", "v2", "--role", "guest"]
    ]);
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: true });
    expect(executedArgs().at(-1)).toEqual(["reboot"]);
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
  });

  it("cannot replace a pending boot with a new mutation before explicit reboot consent", async () => {
    connectIpc();
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(confirm).mockResolvedValueOnce(confirm);
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("native-status", nativeReady))
      .mockResolvedValueOnce(runtimeOutput("native-start", nativeBoot))
      .mockResolvedValueOnce(runtimeOutput("reboot", { message: "rebooting" }));

    await expect(bridge.nativeStart(nativeSelection)).resolves.toMatchObject({ ok: true, boot_next: true });
    await expect(bridge.nativeStart(nativeSelection)).resolves.toMatchObject({ ok: false, errorCode: "boot-next-pending" });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: true });
    expect(executedArgs().map(([command]) => command)).toEqual(["native-status", "native-start", "reboot"]);
    expect(dialog.showMessageBox).toHaveBeenCalledTimes(2);
  });

  it("does not reset a moving default when the runtime cannot identify its current version", async () => {
    connectIpc();
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("native-status", nativePending));

    await expect(bridge.nativeReset(nativeSelection)).resolves.toMatchObject({ ok: false, errorCode: "native-version-required" });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(executedArgs()).toEqual([["native-status", "--system-id", "school-win"]]);
  });

  it("requires fresh reboot consent after explicit legacy confirmation and ignores BootNext from a dry run", async () => {
    connectIpc();
    const request = { ...nativeSelection, targetDisk: "/dev/sdb", dryRun: true, allowDestructive: false, destructiveAcknowledged: false };
    const result = { boot_entry: { boot_next: true } };
    execRuntimeFile.mockResolvedValue(runtimeOutput("materialize", result));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancel);

    await expect(bridge.materialize(request)).resolves.toMatchObject({ ok: true });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
    await expect(bridge.materialize({ ...request, dryRun: false, allowDestructive: true, destructiveAcknowledged: true })).resolves.toMatchObject({ ok: true });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "cancelled", message: expect.stringContaining("BootNext") });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
    expect(executedArgs().map(([command]) => command)).toEqual(["materialize", "materialize"]);
  });

  it("does not reuse a successful boot confirmation in another renderer or after its deadline", async () => {
    connectIpc();
    vi.useFakeTimers();
    try {
      vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(confirm);
      execRuntimeFile
        .mockResolvedValueOnce(runtimeOutput("native-status", nativeReady))
        .mockResolvedValueOnce(runtimeOutput("native-start", nativeBoot));
      await expect(bridge.nativeStart(nativeSelection)).resolves.toMatchObject({ ok: true });
      const ownRenderer = vi.mocked(ipcRenderer.invoke).getMockImplementation()!;
      connectIpc(rendererUrl, true, false);
      await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
      vi.mocked(ipcRenderer.invoke).mockImplementation(ownRenderer);
      vi.advanceTimersByTime(121_000);
      await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
      expect(executedArgs().map(([command]) => command)).toEqual(["native-status", "native-start"]);
      expect(dialog.showMessageBox).toHaveBeenCalledOnce();
    } finally {
      vi.useRealTimers();
    }
  });

  it("creates only after backend owner availability and confirmation; forwards only the numeric size", async () => {
    connectIpc();
    const user = { ...nativeSelection, role: "user" as const };
    const userReady = { ...nativeReady, role: "user" };
    const unavailable = { ...userReady, data_state: "unavailable" };
    execRuntimeFile
      .mockResolvedValueOnce(runtimeOutput("native-status", unavailable))
      .mockResolvedValueOnce(runtimeOutput("native-status", unavailable))
      .mockResolvedValueOnce(runtimeOutput("native-status", userReady))
      .mockResolvedValueOnce(runtimeOutput("native-status", userReady))
      .mockResolvedValueOnce(runtimeOutput("native-data-create", { ...userReady, data_state: "available", data_size_gib: 24 }));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancel).mockResolvedValueOnce(confirm);

    await expect(bridge.nativeDataCreate(8)).resolves.toMatchObject({ ok: false, errorCode: "native-data-unavailable" });
    await bridge.nativeStatus(user);
    await expect(bridge.nativeDataCreate(8)).resolves.toMatchObject({ ok: false, errorCode: "native-data-unavailable" });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    await expect(bridge.nativeDataCreate(8)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    await expect(bridge.nativeDataCreate(24)).resolves.toMatchObject({ ok: true, data_state: "available", data_size_gib: 24 });
    expect(executedArgs().filter(([command]) => command !== "native-status")).toEqual([["native-data-create", "--size-gib", "24"]]);
    const options = vi.mocked(dialog.showMessageBox).mock.calls.at(-1)?.at(-1) as Electron.MessageBoxOptions;
    expect(options).toMatchObject({
      title: "创建我的数据盘", defaultId: 0, cancelId: 0, detail: expect.stringContaining("目标容量：24 GiB")
    });
    expect(options.detail).toContain("文件系统：NTFS");
    expect(options.detail).toContain("个人文件");
    expect(options.detail).toContain("D: 空闲");
    expect(options.detail).toContain("不重新分区或格式化物理磁盘");
  });

  it("fails closed on malformed native replies or a successful JSON result from a failed process", async () => {
    connectIpc();
    for (const stdout of ["", "ready", '{"ok":true}', ...[
      { ...nativeBoot, boot_next: "true" }, { ...nativeBoot, data_state: "unknown" },
      { ...nativeBoot, system_id: "other" }, { ...nativeBoot, data_size_gib: 0 }, { ...nativeBoot, versions: ["../private"] }
    ].map((result) => runtimeOutput("native-status", result).stdout)]) {
      execRuntimeFile.mockResolvedValueOnce({ stdout, stderr: "" });
      await expect(bridge.nativeStatus(nativeSelection)).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    }
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("native-layout", { ...nativeLayout, capacity_bytes: 1 }));
    await expect(bridge.nativeLayout(128)).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    const error = { code: "bcd-unverified", message: "BCD verification failed" };
    execRuntimeFile
      .mockRejectedValueOnce(Object.assign(new Error("exit"), { code: 1, stdout: JSON.stringify({ protocol: 1, command: "native-status", ok: false, error }) }))
      .mockRejectedValueOnce(Object.assign(new Error("exit"), { code: 1, ...runtimeOutput("native-status", nativeBoot) }));
    await expect(bridge.nativeStatus(nativeSelection)).resolves.toEqual({ ok: false, errorCode: error.code, message: error.message });
    await expect(bridge.nativeStatus(nativeSelection)).resolves.toMatchObject({ ok: false });
  });

  it("requires an explicitly confirmed export from a concrete admin work layer", async () => {
    connectIpc();
    const source = { ...nativeSelection, version: "v2", role: "admin", name: "v3" } as const;
    for (const payload of [
      { ...source, role: "user" }, { ...source, version: undefined }, { ...source, name: "../v3" },
      { ...source, name: "--help" }, { ...source, handoff: "/tmp/export" }, { ...source, ownerId: "other" }
    ]) {
      await expect(ipcRenderer.invoke("cloudos:native-publish", payload)).resolves.toMatchObject(invalidNative);
    }
    expect(execRuntimeFile).not.toHaveBeenCalled();
    expect(dialog.showMessageBox).not.toHaveBeenCalled();

    const handoffError = { code: "export-required", message: "缺少匹配的可信 WinPE 交接" };
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancel).mockResolvedValueOnce(confirm).mockResolvedValueOnce(confirm);
    execRuntimeFile
      .mockRejectedValueOnce(Object.assign(new Error("exit"), { code: 1, stdout: JSON.stringify({ protocol: 1, command: "native-snapshot", ok: false, error: handoffError }) }))
      .mockResolvedValueOnce(runtimeOutput("native-publish", { ...nativeReady, role: "admin", version: "v3", boot_next: true }));

    await expect(bridge.nativePublish(source)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(execRuntimeFile).not.toHaveBeenCalled();
    await expect(bridge.nativeSnapshot({ ...source, name: "before-update" })).resolves.toEqual({ ok: false, errorCode: handoffError.code, message: handoffError.message });
    await expect(bridge.nativePublish(source)).resolves.toMatchObject({ ok: true, version: "v3" });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
    expect(executedArgs()).toEqual([
      ["native-snapshot", "--system-id", "school-win", "--version", "v2", "--role", "admin", "--name", "before-update"],
      ["native-publish", "--system-id", "school-win", "--version", "v2", "--role", "admin", "--name", "v3"]
    ]);
  });

  it("only imports a local path obtained from the Electron file picker", async () => {
    connectIpc();
    const selectedPath = "/media/Windows 10.qcow2";
    vi.mocked(dialog.showOpenDialog)
      .mockResolvedValueOnce({ canceled: true, filePaths: [] })
      .mockResolvedValueOnce({ canceled: false, filePaths: [selectedPath] });
    execRuntimeFile.mockResolvedValueOnce(runtimeOutput("import-system", { message: "Imported" }));

    await expect(bridge.importSystem("/untrusted/image.qcow2")).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(ipcRenderer.invoke).toHaveBeenCalledWith("cloudos:import-system");
    expect(execRuntimeFile).not.toHaveBeenCalled();

    await expect(ipcRenderer.invoke("cloudos:import-system", "/untrusted/image.qcow2")).resolves.toMatchObject({ ok: true });
    expect(dialog.showOpenDialog).toHaveBeenCalledTimes(2);
    expect(execRuntimeFile.mock.calls[0]?.[1]).toEqual(expect.arrayContaining(["import-system", "--source", selectedPath]));
    expect(execRuntimeFile.mock.calls[0]?.[1]).not.toContain("/untrusted/image.qcow2");
  });

  it("blocks external navigation in kiosk mode", () => {
    expect(isAllowedCloudOSNavigation(rendererUrl)).toBe(true);
    expect(isAllowedCloudOSNavigation("file:///elsewhere.html")).toBe(false);
    expect(isAllowedCloudOSNavigation("https://example.com")).toBe(false);
    expect(isAllowedCloudOSNavigation("http://localhost:5173/")).toBe(false);
  });

  it("opens only whitelisted developer links via system browser", async () => {
    connectIpc();
    await expect(ipcRenderer.invoke("cloudos:open-developer", "https://github.com/JiuXIa2025")).resolves.toEqual({ ok: true });
    await expect(ipcRenderer.invoke("cloudos:open-developer", "https://github.com/MatrixClass")).resolves.toEqual({ ok: true });
    expect(vi.mocked(shell.openExternal).mock.calls).toEqual([
      ["https://github.com/JiuXIa2025"],
      ["https://github.com/MatrixClass"]
    ]);

    for (const args of [
      ["https://github.com/other"],
      ["https://github.com/JiuXIa2025/"],
      ["http://github.com/JiuXIa2025"],
      [],
      ["https://github.com/JiuXIa2025", "extra"],
      [42]
    ]) {
      await expect(ipcRenderer.invoke("cloudos:open-developer", ...args)).resolves.toMatchObject({
        ok: false, errorCode: "invalid-request"
      });
    }
    expect(vi.mocked(shell.openExternal)).toHaveBeenCalledTimes(2);
  });
});
