import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EventEmitter } from "node:events";
import { pathToFileURL } from "node:url";
import { join } from "node:path";
import { BrowserWindow, contextBridge, dialog, ipcMain, ipcRenderer } from "electron";
import type { CloudOSRuntimeApi } from "../src/contracts/types";

const { execRuntimeFile, appOn } = vi.hoisted(() => {
  vi.stubEnv("CLOUDOS_RUNTIME_SUDO", "1");
  process.argv.push("--cloudos-ui-mode=boot-selector");
  return { execRuntimeFile: vi.fn(), appOn: vi.fn<(event: string, listener: () => void) => void>() };
});

vi.mock("node:child_process", () => {
  const execFile = Object.assign(vi.fn(), { [Symbol.for("nodejs.util.promisify.custom")]: execRuntimeFile });
  const spawn = vi.fn();
  return { execFile, spawn, default: { execFile, spawn } };
});

vi.mock("electron", () => ({
  app: { isPackaged: false, whenReady: () => new Promise<void>(() => undefined), on: appOn },
  BrowserWindow: Object.assign(vi.fn(), { fromWebContents: vi.fn(), getAllWindows: () => [] }),
  contextBridge: { exposeInMainWorld: vi.fn() },
  dialog: { showMessageBox: vi.fn() },
  ipcMain: { handle: vi.fn() },
  ipcRenderer: { invoke: vi.fn() },
  shell: {}
}));

import { registerCloudOSIpcHandlers } from "../electron/main/index";
import { CLOUDOS_RUNTIME_SCRIPT, runCloudOSCommand } from "../electron/main/cloudos-runtime";
import "../electron/preload/index";

process.argv.pop();

const bridge = vi.mocked(contextBridge.exposeInMainWorld).mock.calls.find(([key]) => key === "cloudos")![1] as CloudOSRuntimeApi;
const activate = appOn.mock.calls.find(([event]) => event === "activate")![1];
const rendererUrl = pathToFileURL(join(__dirname, "../electron/renderer/index.html")).href;
const originalPlatform = Object.getOwnPropertyDescriptor(process, "platform")!;
const system = "school-win";
const device = { id: `media-${"a".repeat(64)}`, label: "课堂 U 盘", filesystem: "exfat", sizeBytes: 2 ** 30 };
const file = { name: "Win.backup-1.cloudos.index", sizeBytes: 256 };
const token = "b".repeat(64);
const jobId = "c".repeat(32);
const preview = { systemId: system, slots: ["V0"], defaultSlot: "V0", sizeBytes: 2 ** 30, canInstall: true, token };
const running = { jobId, state: "running", phase: "extract", completedBytes: 30, totalBytes: 100 };
const modern = { systemId: system, mode: "restore", baseline: "factory-baseline", snapshots: [], ready: true, canSnapshot: false,
  imageUpdates: { version: "V1", previous: "V0", draft: true } };
const approved = { response: 1, checkboxChecked: false };
const declined = { response: 0, checkboxChecked: false };

function connectWindow(mode = "boot-selector", url = rendererUrl, subframe = false) {
  vi.stubEnv("CLOUDOS_UI_MODE", mode);
  const frame = { url, detached: false };
  const contents = Object.assign(new EventEmitter(), { mainFrame: frame, isDestroyed: () => false, setWindowOpenHandler: vi.fn() });
  const parent = { webContents: contents, on: vi.fn(), loadFile: vi.fn() } as unknown as BrowserWindow;
  vi.mocked(BrowserWindow).mockReturnValue(parent);
  vi.mocked(BrowserWindow.fromWebContents).mockReturnValue(parent);
  activate();
  contents.emit("did-navigate");
  const event = { sender: contents, senderFrame: subframe ? { ...frame } : frame } as unknown as Electron.IpcMainInvokeEvent;
  vi.mocked(ipcRenderer.invoke).mockImplementation(async (channel, ...args) => {
    const handler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === channel)?.[1];
    if (!handler) throw new Error("Missing IPC handler");
    return handler({ ...event }, ...args);
  });
  if (!subframe && url === rendererUrl) {
    const loginHandler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === "cloudos:admin-login")?.[1];
    void loginHandler?.({ ...event }, "OpenTCI@123");
  }
  return contents;
}

function output(command: string, result: object) {
  return { stdout: JSON.stringify({ protocol: 1, command, ok: true, result }), stderr: "" };
}

function allowLaunch(current = modern) {
  execRuntimeFile.mockResolvedValueOnce(output("desktop-status", current))
    .mockResolvedValueOnce(output("desktop-portable-devices", { devices: [device] }));
}

function args() {
  return execRuntimeFile.mock.calls.map(([, parameters]) => parameters);
}

beforeEach(() => {
  vi.stubEnv("ELECTRON_RENDERER_URL", undefined);
  Object.defineProperty(process, "platform", { value: "linux" });
  execRuntimeFile.mockReset();
  vi.mocked(dialog.showMessageBox).mockReset();
  vi.mocked(ipcMain.handle).mockClear();
  registerCloudOSIpcHandlers();
});

afterEach(() => {
  Object.defineProperty(process, "platform", originalPlatform);
  vi.unstubAllEnvs();
});

describe("CloudOS portable image IPC", () => {
  it("passes fixed verbs and exact positional arguments through noninteractive sudo", async () => {
    connectWindow();
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-devices", { devices: [device] }))
      .mockResolvedValueOnce(output("desktop-portable-list", { files: [file] }))
      .mockResolvedValueOnce(output("desktop-portable-preview", preview));
    await expect(bridge.desktopPortableDevices(system)).resolves.toEqual({ ok: true, devices: [device] });
    await expect(bridge.desktopPortableList(system, device.id)).resolves.toEqual({ ok: true, files: [file] });
    await expect(bridge.desktopPortablePreview(system, device.id, file.name)).resolves.toEqual({ ok: true, ...preview });
    expect(args()).toEqual([
      ["-n", CLOUDOS_RUNTIME_SCRIPT, "desktop-portable-devices", system],
      ["-n", CLOUDOS_RUNTIME_SCRIPT, "desktop-portable-list", system, device.id],
      ["-n", CLOUDOS_RUNTIME_SCRIPT, "desktop-portable-preview", system, device.id, file.name]
    ]);
    expect(execRuntimeFile.mock.calls.every(([exe]) => exe === "/usr/bin/sudo")).toBe(true);
    for (const [,, options] of execRuntimeFile.mock.calls.slice(0, 2)) expect(options.timeout).toBeGreaterThan(25_000);
    expect(execRuntimeFile.mock.calls[2][2].timeout).toBeGreaterThan(75_000);
  });

  it("requires a matching successful preview and explicit native confirmation before import", async () => {
    connectWindow();
    await expect(bridge.desktopPortableImport(system, device.id, file.name, token)).resolves.toMatchObject({ ok: false });
    expect(execRuntimeFile).not.toHaveBeenCalled();
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-preview", preview));
    await bridge.desktopPortablePreview(system, device.id, file.name);
    await expect(bridge.desktopPortableImport(system, device.id, "Other.cloudos.qcow2", token)).resolves.toMatchObject({ ok: false });
    await expect(bridge.desktopPortableImport(system, `media-${"d".repeat(64)}`, file.name, token)).resolves.toMatchObject({ ok: false });
    await expect(bridge.desktopPortableImport(system, device.id, file.name, "d".repeat(64))).resolves.toMatchObject({ ok: false });
    expect(execRuntimeFile).toHaveBeenCalledTimes(1);

    allowLaunch({ ...modern, imageUpdates: { ...modern.imageUpdates, draft: false } });
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(declined);
    await expect(bridge.desktopPortableImport(system, device.id, file.name, token)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(dialog.showMessageBox).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ defaultId: 0, cancelId: 0,
      detail: expect.stringMatching(/课堂 U 盘.*Win.backup-1.cloudos.index.*school-win.*V0.*移除.*V1/s) }));
    expect(args().some((parameters) => parameters.includes("desktop-portable-import"))).toBe(false);

    allowLaunch({ ...modern, imageUpdates: { ...modern.imageUpdates, draft: false } });
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-import", { jobId }));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopPortableImport(system, device.id, file.name, token)).resolves.toEqual({ ok: true, jobId });
    expect(args().at(-1)).toEqual(["-n", CLOUDOS_RUNTIME_SCRIPT, "desktop-portable-import", system, device.id, file.name, token]);
  });

  it("rejects portable overwrite if keep was selected after preview", async () => {
    connectWindow();
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-preview", preview));
    await bridge.desktopPortablePreview(system, device.id, file.name);
    for (const extra of [{}, { persistent: true }]) {
      execRuntimeFile.mockResolvedValueOnce(output("desktop-status", { ...modern, mode: "keep", imageUpdates: { ...modern.imageUpdates, draft: false, ...extra } }));
      await expect(bridge.desktopPortableImport(system, device.id, file.name, token)).resolves.toMatchObject({ ok: false, errorCode: "image-operation-unavailable" });
    }
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(args().some(parameters => parameters.includes("desktop-portable-import"))).toBe(false);
  });

  it("requires native export confirmation and locks competing writes until the background job stops", async () => {
    connectWindow();
    allowLaunch();
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-export", { jobId }));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopPortableExport(system, device.id)).resolves.toEqual({ ok: true, jobId });
    expect(args().at(-1)).toEqual(["-n", CLOUDOS_RUNTIME_SCRIPT, "desktop-portable-export", system, device.id]);
    expect(dialog.showMessageBox).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({
      detail: expect.stringMatching(/school-win.*V0.*V1.*默认.*V1.*草稿.*课堂 U 盘/s) }));
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-status", running));
    await expect(bridge.desktopStart(system)).resolves.toMatchObject({ ok: false, errorCode: "portable-busy" });
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-cancel", { ...running, message: "等待安全写入结束" }))
      .mockResolvedValueOnce(output("desktop-portable-status", { ...running, state: "cancelled" }));
    await expect(bridge.desktopPortableCancel(system, jobId)).resolves.toMatchObject({ ok: true, state: "running" });
    await expect(bridge.desktopPortableStatus(system, jobId)).resolves.toMatchObject({ ok: true, state: "cancelled" });
    expect(args().slice(-2)).toEqual([
      ["-n", CLOUDOS_RUNTIME_SCRIPT, "desktop-portable-cancel", system, jobId],
      ["-n", CLOUDOS_RUNTIME_SCRIPT, "desktop-portable-status", system, jobId]
    ]);
    allowLaunch();
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(declined);
    await expect(bridge.desktopPortableExport(system, device.id)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
  });

  it("rejects stale preview tokens after navigation or a new selection", async () => {
    const contents = connectWindow();
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-preview", preview));
    await bridge.desktopPortablePreview(system, device.id, file.name);
    contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
    contents.emit("did-navigate");
    await expect(bridge.desktopPortableImport(system, device.id, file.name, token)).resolves.toMatchObject({ ok: false });
    const loginHandler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === "cloudos:admin-login")?.[1];
    await loginHandler?.({ sender: contents, senderFrame: contents.mainFrame } as unknown as Electron.IpcMainInvokeEvent, "OpenTCI@123");
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-preview", preview))
      .mockResolvedValueOnce(output("desktop-portable-list", { files: [file] }));
    await bridge.desktopPortablePreview(system, device.id, file.name);
    await bridge.desktopPortableList(system, device.id);
    await expect(bridge.desktopPortableImport(system, device.id, file.name, token)).resolves.toMatchObject({ ok: false });
    expect(execRuntimeFile).toHaveBeenCalledTimes(3);
  });

  it("does not launch a transfer after the trusted document changes during native confirmation", async () => {
    const contents = connectWindow();
    allowLaunch();
    vi.mocked(dialog.showMessageBox).mockImplementationOnce(async () => {
      contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
      contents.emit("did-navigate");
      return approved;
    });
    await expect(bridge.desktopPortableExport(system, device.id)).resolves.toMatchObject({ ok: false, errorCode: "untrusted-renderer" });
    expect(execRuntimeFile).toHaveBeenCalledTimes(2);
  });

  it.each([["", rendererUrl, false], ["admin", rendererUrl, false], ["boot-selector", "file:///elsewhere.html", false], ["boot-selector", rendererUrl, true]] as const)(
    "rejects requests from %s at %s (subframe: %s)", async (mode, url, subframe) => {
      connectWindow(mode, url, subframe);
      await expect(bridge.desktopPortableDevices(system)).resolves.toMatchObject({ ok: false, errorCode: "untrusted-renderer" });
      expect(execRuntimeFile).not.toHaveBeenCalled();
    }
  );

  it.each([
    ["devices", [system, "--config"]], ["devices", ["--root"]], ["devices", ["school\n"]],
    ["list", [system, "/dev/sdb1"]], ["export", [system, `media-${"A".repeat(64)}`]],
    ["preview", [system, device.id, "a/Win.cloudos.qcow2"]], ["preview", [system, device.id, "Win.qcow2"]],
    ["preview", [system, device.id, "Win.cloudos.index\n"]], ["preview", [system, device.id, "NUL.cloudos.qcow2"]],
    ["preview", [system, device.id, `${"A".repeat(129)}.cloudos.index`]],
    ["import", [system, device.id, file.name, "invalid"]], ["status", [system, "../job"]],
    ["cancel", [system, jobId, "--force"]]
  ] as const)("rejects invalid %s arguments %j before sudo", async (action, parameters) => {
    connectWindow();
    await expect(ipcRenderer.invoke(`cloudos:desktop-portable-${action}`, ...parameters)).resolves.toMatchObject({ ok: false, errorCode: "invalid-request" });
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("cannot invoke portable verbs through the generic runtime path or run them on Windows", async () => {
    connectWindow();
    await expect(runCloudOSCommand("desktop-portable-export" as Parameters<typeof runCloudOSCommand>[0])).resolves.toMatchObject({ ok: false });
    Object.defineProperty(process, "platform", { value: "win32" });
    await expect(bridge.desktopPortableDevices(system)).resolves.toMatchObject({ ok: false, errorCode: "unsupported-runtime" });
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("preserves Go refusals, but never trusts stdout success on nonzero exit", async () => {
    connectWindow();
    allowLaunch();
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    const error = { code: "invalid-request", message: "此操作需要管理员在本机授权" };
    execRuntimeFile.mockRejectedValueOnce({ code: 1, stdout: JSON.stringify({ protocol: 1, command: "desktop-portable-export", ok: false, error }) })
      .mockRejectedValueOnce({ code: 1, ...output("desktop-portable-status", running) })
      .mockRejectedValueOnce({ code: 1, stdout: "", stderr: "sudo: a password is required" });
    await expect(bridge.desktopPortableExport(system, device.id)).resolves.toEqual({ ok: false, errorCode: error.code, message: error.message });
    await expect(bridge.desktopPortableStatus(system, jobId)).resolves.toMatchObject({ ok: false });
    await expect(bridge.desktopPortableStatus(system, jobId)).resolves.toMatchObject({ ok: false, message: expect.stringContaining("sudo: a password is required") });
  });

  it("rejects mismatched commands, job IDs, invalid progress and impossible previews", async () => {
    connectWindow();
    for (const reply of [output("desktop-portable-cancel", running), output("desktop-portable-status", { ...running, jobId: token.slice(0, 32) }),
      output("desktop-portable-status", { ...running, completedBytes: 101 }), output("desktop-portable-status", { ...running, state: "ok" })]) {
      execRuntimeFile.mockResolvedValueOnce(reply);
      await expect(bridge.desktopPortableStatus(system, jobId)).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    }
    execRuntimeFile.mockResolvedValueOnce(output("desktop-portable-preview", { ...preview, defaultSlot: "V1" }))
      .mockResolvedValueOnce(output("desktop-portable-preview", { ...preview, slots: ["V0", "V2"] }))
      .mockResolvedValueOnce(output("desktop-portable-preview", { ...preview, systemId: "other" }))
      .mockResolvedValueOnce(output("desktop-portable-preview", { ...preview, systemId: "other", canInstall: false, reason: "系统标识不同" }));
    for (let attempt = 0; attempt < 3; attempt++) {
      await expect(bridge.desktopPortablePreview(system, device.id, file.name)).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
    }
    await expect(bridge.desktopPortablePreview(system, device.id, file.name)).resolves.toMatchObject({ ok: true, canInstall: false, reason: "系统标识不同" });
    await expect(bridge.desktopPortableImport(system, device.id, file.name, token)).resolves.toMatchObject({ ok: false });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });
});
