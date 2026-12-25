import { EventEmitter } from "node:events";
import { pathToFileURL } from "node:url";
import { join } from "node:path";
import { PassThrough } from "node:stream";
import { execFile } from "node:child_process";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BrowserWindow, contextBridge, dialog, ipcMain, ipcRenderer } from "electron";
import type { CloudOSRuntimeApi } from "../src/contracts/types";
import { getCloudOSRuntime } from "../src/adapters/runtime";

const { execRuntimeFile, spawnRuntimeFile, appOn } = vi.hoisted(() => {
  vi.stubEnv("CLOUDOS_RUNTIME_SUDO", "0");
  process.argv.push("--cloudos-ui-mode=boot-selector");
  return { execRuntimeFile: vi.fn(), spawnRuntimeFile: vi.fn(), appOn: vi.fn<(event: string, listener: () => void) => void>() };
});

vi.mock("node:child_process", () => {
  const execFile = Object.assign(vi.fn(), { [Symbol.for("nodejs.util.promisify.custom")]: execRuntimeFile });
  return { execFile, spawn: spawnRuntimeFile, default: { execFile, spawn: spawnRuntimeFile } };
});

vi.mock("electron", () => ({
  app: { isPackaged: false, whenReady: () => new Promise<void>(() => undefined), on: appOn },
  BrowserWindow: Object.assign(vi.fn(), { fromWebContents: vi.fn(), getAllWindows: () => [] }),
  contextBridge: { exposeInMainWorld: vi.fn() },
  dialog: { showMessageBox: vi.fn() },
  ipcMain: { handle: vi.fn() },
  ipcRenderer: { invoke: vi.fn(), on: vi.fn(), removeListener: vi.fn() },
  shell: {}
}));

import { isAllowedCloudOSCommand, registerCloudOSIpcHandlers } from "../electron/main/index";
import { runCloudOSCommand, runCloudOSDesktopCommand } from "../electron/main/cloudos-runtime";
import "../electron/preload/index";

process.argv.pop();

const bridge = vi.mocked(contextBridge.exposeInMainWorld).mock.calls
  .find(([key]) => key === "cloudos")?.[1] as CloudOSRuntimeApi;
const activate = appOn.mock.calls.find(([event]) => event === "activate")![1];
const rendererUrl = pathToFileURL(join(__dirname, "../electron/renderer/index.html")).href;
const originalPlatform = Object.getOwnPropertyDescriptor(process, "platform")!;
const systemId = "school-win";
const first = { id: "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ", name: "第一节课 🪟", createdAt: "2026-12-04T08:30:20.123456789Z" };
const second = { id: "s-BCDEFGHIJKLMNOPQRSTUVWXYZA", name: "课后", createdAt: "2026-12-04T08:45:20Z" };
const status = { systemId, mode: "keep", baseline: "", snapshots: [], ready: true, canSnapshot: true };
const restored = { ...status, mode: "restore", baseline: first.id, snapshots: [first, second] };
const approved = { response: 1, checkboxChecked: false };
const cancelled = { response: 0, checkboxChecked: false };
const invalidRequest = { ok: false, errorCode: "invalid-request" };
const invalidResponse = { ok: false, errorCode: "invalid-runtime-response" };
const unavailable = { ok: false, errorCode: "unsupported-runtime" };
const untrusted = { ok: false, errorCode: "untrusted-renderer" };
const busy = { ok: false, errorCode: "native-busy" };
const bootPending = { ok: false, errorCode: "boot-next-pending" };
const progressChannel = "cloudos:desktop-snapshot-progress";
const restoreProgressChannel = "cloudos:desktop-restore-progress";
const rendererEvents = new EventEmitter();

function sender(url = rendererUrl) {
  return Object.assign(new EventEmitter(), {
    mainFrame: {
      url, detached: false,
      send: vi.fn((channel: string, ...args: unknown[]) => rendererEvents.emit(channel, { sender: ipcRenderer }, ...args))
    },
    isDestroyed: vi.fn(() => false), setWindowOpenHandler: vi.fn(), send: vi.fn()
  });
}

function connect(contents: ReturnType<typeof sender>, frame = contents.mainFrame) {
  const event = { sender: contents, senderFrame: frame };
  vi.mocked(ipcRenderer.invoke).mockImplementation(async (channel, ...args) => {
    const handler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => channel === name)?.[1];
    if (!handler) throw new Error(`No IPC handler for ${channel}`);
    return handler({ ...event } as unknown as Electron.IpcMainInvokeEvent, ...args);
  });
}

function connectWindow(url = rendererUrl) {
  const contents = sender(url);
  const parent = { webContents: contents, on: vi.fn(), loadFile: vi.fn() } as unknown as BrowserWindow;
  vi.mocked(BrowserWindow).mockImplementation(() => parent);
  vi.mocked(BrowserWindow.fromWebContents).mockReturnValue(parent);
  activate();
  contents.emit("did-navigate");
  connect(contents);
  loginHandlerFor(contents);
  return { contents, parent };
}

function loginHandlerFor(contents: ReturnType<typeof sender>) {
  const loginHandler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === "cloudos:admin-login")?.[1];
  return loginHandler?.({ sender: contents, senderFrame: contents.mainFrame } as unknown as Electron.IpcMainInvokeEvent, "OpenTCI@123");
}

function stdout(command: string, result: object) {
  return { stdout: JSON.stringify({ protocol: 1, ok: true, command, result }), stderr: "" };
}

function processFailure(command: string, code: string, message: string) {
  return Object.assign(new Error("exit"), {
    code: 1, stdout: JSON.stringify({ protocol: 1, ok: false, command, error: { code, message } })
  });
}

function desktopChild(output?: string, exitCode: number | null = 0) {
  const child = Object.assign(new EventEmitter(), { stdout: new PassThrough(), stderr: new PassThrough() });
  spawnRuntimeFile.mockImplementationOnce(() => {
    if (output !== undefined) queueMicrotask(() => {
      child.stdout.write(output);
      child.emit("close", exitCode, null);
    });
    return child;
  });
  return child;
}

function snapshotProgress(phase = "capture", done = 16, total = 32) {
  return { event: "snapshot-progress", phase, done, total };
}

function restoreProgress(phase = "checksum", done = 512, total = 1024) {
  return { event: "restore-progress", phase, done, total };
}

function deferred<Result>() {
  let resolve!: (result: Result) => void;
  const promise = new Promise<Result>((complete) => { resolve = complete; });
  return { promise, resolve };
}

function executedArgs(): string[][] {
  return execRuntimeFile.mock.calls.map(([, args]) => args);
}

function spawnedArgs(): string[][] {
  return spawnRuntimeFile.mock.calls.map(([, args]) => args);
}

beforeEach(() => {
  vi.stubEnv("CLOUDOS_UI_MODE", "boot-selector");
  vi.stubEnv("ELECTRON_RENDERER_URL", undefined);
  Object.defineProperty(process, "platform", { value: "linux" });
  execRuntimeFile.mockReset();
  spawnRuntimeFile.mockReset().mockImplementation(() => { throw new Error("Unexpected desktop child"); });
  vi.mocked(dialog.showMessageBox).mockReset();
  vi.mocked(ipcMain.handle).mockClear();
  vi.mocked(ipcRenderer.invoke).mockReset();
  vi.mocked(ipcRenderer.on).mockImplementation((channel, listener) => {
    rendererEvents.on(channel, listener);
    return ipcRenderer;
  });
  vi.mocked(ipcRenderer.removeListener).mockImplementation((channel, listener) => {
    rendererEvents.removeListener(channel, listener);
    return ipcRenderer;
  });
  delete window.cloudos;
  registerCloudOSIpcHandlers();
});

afterEach(() => {
  Object.defineProperty(process, "platform", originalPlatform);
  rendererEvents.removeAllListeners();
  vi.unstubAllEnvs();
  delete window.cloudos;
});

describe("CloudOS desktop IPC", () => {
  it("releases the P3 session latch only on confirmed pre-write failure", async () => {
    connectWindow();
    const processRun = vi.mocked(execFile) as unknown as ReturnType<typeof vi.fn>;
    const run = () => ipcRenderer.invoke("cloudos:maintenance", "pool-p3-start", {source:"linux-p3",instanceId:"a".repeat(32),mode:"restore"});
    const respond = (code: string) => processRun.mockImplementationOnce((_file, _args, _options, callback) => {
      callback(new Error("exit"), JSON.stringify({protocol:1, command:"maintenance", ok:false, error:{code,message:"failed"}})); return {};
    });
    respond("p3-not-submitted");
    await expect(run()).resolves.toMatchObject({ok:false,errorCode:"p3-not-submitted"});
    respond("invalid-request");
    await expect(run()).resolves.toEqual({ok:false,message:"failed"});
    await expect(run()).resolves.toMatchObject(bootPending);
  });
  it("lets a locally busy P3 start be checked again without running maintenance", async () => {
    connectWindow();
    const running = deferred<ReturnType<typeof stdout>>();
    execRuntimeFile.mockReturnValueOnce(running.promise);
    const write = bridge.desktopMode(systemId, "keep");
    await vi.waitFor(() => expect(execRuntimeFile).toHaveBeenCalled());
    const reply = await ipcRenderer.invoke("cloudos:maintenance", "pool-p3-start", {source:"linux-p3",instanceId:"a".repeat(32),mode:"restore"});
    running.resolve(stdout("desktop-status",status)); await write;
    expect(reply).toMatchObject({ok:false,errorCode:"p3-not-submitted"});
  });
  const modern = { ...status, mode: "restore", baseline: "factory-baseline", canSnapshot: false,
    factoryBaseline: { id: "factory-baseline", name: "V1" }, imageUpdates: { version: "V1", draft: true, previous: "V0" } };
  const clean = { ...modern, imageUpdates: { ...modern.imageUpdates, draft: false } };
  const working = { ...clean, mode: "keep", imageUpdates: { ...clean.imageUpdates, persistent: true } };

  it("accepts persistent starts but rejects inconsistent or fleet-only metadata", async () => {
    connectWindow();
    const identity = { lineageId: "1".repeat(32), v0Sha256: "2".repeat(64), contentSha256: "3".repeat(64) };
    const updates = { ...working.imageUpdates, publishedRevision: 2, publishedReleaseId: "4".repeat(64) };
    for (const invalid of [{ ...working, mode: "restore" }, ...[
      { persistent: false }, { persistent: "true" }, { draft: true }, identity, { lineageId: identity.lineageId },
      { v0Sha256: identity.v0Sha256 }, { contentSha256: identity.contentSha256 }
    ].map(change => ({ ...working, imageUpdates: { ...updates, ...change } }))]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", invalid));
      await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    }
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...working, imageUpdates: updates }));
    desktopChild(stdout("desktop-start", working).stdout);
    await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...working, imageUpdates: updates });
    await expect(bridge.desktopStart(systemId)).resolves.toEqual({ ok: true, ...working });
  });

  it.each(["persist-publish", "persist-discard"] as const)("confirms %s without treating changes as a draft", async operation => {
    connectWindow();
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", working)).mockResolvedValueOnce(stdout("desktop-status", working))
      .mockResolvedValueOnce(stdout("desktop-image", clean));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancelled).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, operation)).resolves.toMatchObject({ errorCode: "cancelled" });
    expect(executedArgs().map(([command]) => command)).toEqual(["desktop-status"]);
    await expect(bridge.desktopImage(systemId, operation)).resolves.toEqual({ ok: true, ...clean });
    const confirmation = vi.mocked(dialog.showMessageBox).mock.calls.at(-1)?.at(-1);
    expect(JSON.stringify(confirmation)).toContain("不还原");
    expect(JSON.stringify(confirmation)).not.toContain("草稿");
    expect(executedArgs().map(([command]) => command)).toEqual(["desktop-status", "desktop-status", "desktop-image"]);
    expect(executedArgs().at(-1)).toEqual(["desktop-image", "--system-id", systemId, "--operation", operation]);
    const wrongSlot = { ...clean, imageUpdates: { version: "V0", previous: "V1", draft: false } };
    for (const invalid of [working, modern, { ...clean, mode: "keep" }, { ...clean, imageUpdates: undefined }, wrongSlot]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", working)).mockResolvedValueOnce(stdout("desktop-image", invalid));
      vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
      await expect(bridge.desktopImage(systemId, operation)).resolves.toMatchObject(invalidResponse);
    }
  });

  it("rechecks keep restrictions before confirmation or mutation", async () => {
    connectWindow();
    for (const current of [working, { ...clean, mode: "keep" }, { ...modern, mode: "keep" }]) {
      for (const operation of ["update", "resume", "rollback", "publish", "discard"] as const) {
        execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", current));
        await expect(bridge.desktopImage(systemId, operation)).resolves.toMatchObject({ errorCode: "image-operation-unavailable" });
      }
    }
    for (const current of [modern, clean, { ...modern, mode: "keep" }, { ...clean, mode: "keep" }]) {
      for (const operation of ["persist-publish", "persist-discard"] as const) {
        execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", current));
        await expect(bridge.desktopImage(systemId, operation)).resolves.toMatchObject({ errorCode: "image-operation-unavailable" });
      }
    }
    const fork = { ...working, imageUpdates: { ...working.imageUpdates, version: "V0", previous: "V1" } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", fork)).mockResolvedValueOnce(stdout("desktop-status", fork));
    await expect(bridge.desktopImage(systemId, "persist-publish")).resolves.toMatchObject({ errorCode: "image-operation-unavailable" });
    await expect(bridge.desktopMode(systemId, "restore", "factory-baseline")).resolves.toMatchObject({ ok: false });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(executedArgs().every(([command]) => command === "desktop-status")).toBe(true);
  });

  it("accepts only literal true for the optional update workflow capability and keeps native confirmation", async () => {
    connectWindow();
    const capable = { ...modern, imageUpdates: { ...modern.imageUpdates, updateWorkflowNoGrant: true } };
    for (const runtimeStatus of [modern, capable, { ...capable, imageUpdates: { ...capable.imageUpdates, debugNoGrant: true } }]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", runtimeStatus));
      await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...runtimeStatus });
    }
    for (const updateWorkflowNoGrant of [false, null, 1, "true", [], {}]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...modern, imageUpdates: { ...modern.imageUpdates, updateWorkflowNoGrant } }));
      await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    }
    const published = { ...capable, imageUpdates: { ...capable.imageUpdates, draft: false } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", capable)).mockResolvedValueOnce(stdout("desktop-image", published));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, "publish")).resolves.toEqual({ ok: true, ...published });
    expect(dialog.showMessageBox).toHaveBeenCalledTimes(1);
    expect(executedArgs().at(-1)).toEqual(["desktop-image", "--system-id", systemId, "--operation", "publish"]);
  });

  it.each(["publish", "discard", "rollback"] as const)("requires native confirmation before %s", async (operation) => {
    connectWindow();
    const version = operation === "rollback" ? "V0" : "V1";
    const updated = { ...modern, factoryBaseline: { ...modern.factoryBaseline, name: version }, imageUpdates: { version,
      draft: operation === "rollback", previous: operation === "rollback" ? "V1" : "V0" } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", modern))
      .mockResolvedValueOnce(stdout("desktop-status", modern)).mockResolvedValueOnce(stdout("desktop-image", updated));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancelled).mockResolvedValueOnce(approved);

    await expect(bridge.desktopImage(systemId, operation)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(executedArgs().map(([command]) => command)).toEqual(["desktop-status"]);
    await expect(bridge.desktopImage(systemId, operation)).resolves.toEqual({ ok: true, ...updated });
    expect(executedArgs().at(-1)).toEqual(["desktop-image", "--system-id", systemId, "--operation", operation]);
    expect(dialog.showMessageBox).toHaveBeenLastCalledWith(expect.anything(), expect.objectContaining({
      detail: expect.stringMatching(operation === "rollback" ? /V1.*V0/s : /V1/), defaultId: 0
    }));
  });

  it("toggles the persistent keep policy of an image-managed system without native confirmation", async () => {
    connectWindow();
    const kept = { ...clean, mode: "keep" };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-mode", kept));
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toEqual({ ok: true, ...kept });
    expect(executedArgs().at(-1)).toEqual(["desktop-mode", "--system-id", systemId, "--mode", "keep"]);
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", kept)).mockResolvedValueOnce(stdout("desktop-mode", clean));
    await expect(bridge.desktopMode(systemId, "restore", "factory-baseline")).resolves.toEqual({ ok: true, ...clean });
    expect(executedArgs().at(-1)).toEqual(["desktop-mode", "--system-id", systemId, "--mode", "restore", "--snapshot", "factory-baseline"]);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-mode", { ...modern, mode: "keep" }));
    await expect(bridge.desktopMode(systemId, "restore", "factory-baseline")).resolves.toMatchObject(invalidResponse);
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", kept));
    await expect(bridge.desktopMode(systemId, "restore", "s-ABCDEFGHIJKLMNOPQRSTUVWXYZ")).resolves.toMatchObject({ ok: false, errorCode: "versioned-baseline" });
  });

  it("requires an old keep draft to survive a policy-only restore", async () => {
    connectWindow();
    const legacy = { ...modern, mode: "keep" };
    for (const result of [clean, modern]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", legacy)).mockResolvedValueOnce(stdout("desktop-mode", result));
      await expect(bridge.desktopMode(systemId, "restore", "factory-baseline")).resolves.toMatchObject(result === modern ? { ok: true, ...modern } : invalidResponse);
    }
    expect(executedArgs().map(([command]) => command)).toEqual(["desktop-status", "desktop-mode", "desktop-status", "desktop-mode"]);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("switches ordinary startup back from V0 to the still-published V1", async () => {
    connectWindow();
    const current = { ...modern, imageUpdates: { version: "V0", draft: true, previous: "V1" } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", current)).mockResolvedValueOnce(stdout("desktop-image", modern));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, "rollback")).resolves.toEqual({ ok: true, ...modern });
    expect(dialog.showMessageBox).toHaveBeenLastCalledWith(expect.anything(), expect.objectContaining({ detail: expect.stringMatching(/V0.*V1/s) }));
  });

  it.each(["update", "resume"] as const)("runs %s without passing a password and locks after boot", async (operation) => {
    connectWindow();
    const current = { ...modern, imageUpdates: { version: "V0", draft: operation === "resume", previous: "V1" } };
    const next = { ...current, imageUpdates: { ...current.imageUpdates, draft: true } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", current)).mockResolvedValueOnce(stdout("desktop-image", next));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, operation)).resolves.toEqual({ ok: true, ...next });
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject(bootPending);
    expect(executedArgs().at(-1)).toEqual(["desktop-image", "--system-id", systemId, "--operation", operation]);
    if (operation === "update") {
      expect(dialog.showMessageBox).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ detail: expect.stringMatching(/从.*V1.*草稿/) }));
    } else {
      expect(dialog.showMessageBox).not.toHaveBeenCalled();
    }
  });

  it("validates image metadata and refuses image actions on legacy replies", async () => {
    connectWindow();
    for (const imageUpdates of [null, {}, { ...modern.imageUpdates, version: "v1" }, { ...modern.imageUpdates, version: "V2" },
      { ...modern.imageUpdates, previous: "" },
      { ...modern.imageUpdates, previous: "../V0" }, { ...modern.imageUpdates, previous: "V1" },
      { ...modern.imageUpdates, draft: 1 }, { ...modern.imageUpdates, path: "/private" }]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...modern, imageUpdates }));
      await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    }
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", status));
    await expect(bridge.desktopImage(systemId, "update")).resolves.toMatchObject(unavailable);
    expect(executedArgs().every(([command]) => command === "desktop-status")).toBe(true);
  });

  it("passes through storage usage on status and runs reclaim with native confirmation", async () => {
    connectWindow();
    const storage = { cacheTotalBytes: 500, cacheFreeBytes: 120, baseBytes: 30, activeBytes: 12, publishedBytes: 45, reclaimableBytes: 8, orphanBytes: 2, baseDynamic: false, baseVirtualBytes: 38, baseCompactEstimateBytes: 20 };
    const sized = { ...modern, imageUpdates: { ...modern.imageUpdates, draft: false, storage } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", sized));
    await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...sized });
    const kept = { ...sized, mode: "keep" };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-mode", kept));
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toEqual({ ok: true, ...kept });
    const restored = { ...modern, imageUpdates: { ...modern.imageUpdates, draft: false, storageWarning: "WINCACHE unavailable" } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", kept)).mockResolvedValueOnce(stdout("desktop-mode", restored));
    await expect(bridge.desktopMode(systemId, "restore", "factory-baseline")).resolves.toEqual({ ok: true, ...restored });
    for (const bad of [
      { ...storage, cacheFreeBytes: 501 }, { ...storage, orphanBytes: -1 }, { ...storage, baseBytes: 1.5 }, { ...storage, baseBytes: "30" },
      { ...storage, extra: 1 }, (({ orphanBytes: _omit, ...rest }) => rest)(storage), (({ baseDynamic: _omit, ...rest }) => rest)(storage),
      { ...storage, baseDynamic: true }, { ...storage, baseCompactEstimateBytes: 31 }, { ...storage, baseCompactEstimateBytes: 0 }, { ...storage, baseDynamic: "no" }, null, []
    ]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...sized, imageUpdates: { ...sized.imageUpdates, storage: bad } }));
      await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    }
    const reclaimed = { ...modern, imageUpdates: { ...modern.imageUpdates, draft: false, reclaimed: { files: ["retired-3.vhdx"], bytes: 10, skipped: [] } } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", sized)).mockResolvedValueOnce(stdout("desktop-image", reclaimed));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, "reclaim")).resolves.toEqual({ ok: true, ...reclaimed });
    expect(executedArgs().at(-1)).toEqual(["desktop-image", "--system-id", systemId, "--operation", "reclaim"]);
    expect(dialog.showMessageBox).toHaveBeenLastCalledWith(expect.anything(), expect.objectContaining({ detail: expect.stringMatching(/残留子盘/) }));
    await expect(bridge.desktopMode(systemId, "keep")).resolves.not.toMatchObject(bootPending);

    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...sized, imageUpdates: { ...sized.imageUpdates, storage: { ...storage, reclaimableBytes: 0, orphanBytes: 0 } } }));
    await expect(bridge.desktopImage(systemId, "reclaim")).resolves.toMatchObject({ ok: false, errorCode: "image-operation-unavailable" });
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...sized, imageUpdates: { ...sized.imageUpdates, draft: true } }));
    await expect(bridge.desktopImage(systemId, "reclaim")).resolves.toMatchObject({ ok: false, errorCode: "image-operation-unavailable" });

    for (const bad of [{ files: ["a"], bytes: -1, skipped: [] }, { files: "a", bytes: 1, skipped: [] }, { files: [""], bytes: 1, skipped: [] }, { files: [], bytes: 0 }, { files: [], bytes: 0, skipped: [], extra: 1 }]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", sized)).mockResolvedValueOnce(stdout("desktop-image", { ...reclaimed, imageUpdates: { ...reclaimed.imageUpdates, reclaimed: bad } }));
      vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
      await expect(bridge.desktopImage(systemId, "reclaim")).resolves.toMatchObject(invalidResponse);
    }
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", reclaimed));
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);

    const compacted = { ...modern, imageUpdates: { ...modern.imageUpdates, draft: false, compactedBytes: 20 } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", sized)).mockResolvedValueOnce(stdout("desktop-image", compacted));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, "compact-base")).resolves.toEqual({ ok: true, ...compacted });
    expect(executedArgs().at(-1)).toEqual(["desktop-image", "--system-id", systemId, "--operation", "compact-base"]);
    expect(dialog.showMessageBox).toHaveBeenLastCalledWith(expect.anything(), expect.objectContaining({ detail: expect.stringMatching(/动态（稀疏）VHDX/) }));
    const { baseCompactEstimateBytes: _estimate, ...dynamicStorage } = storage;
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...sized, imageUpdates: { ...sized.imageUpdates, storage: { ...dynamicStorage, baseDynamic: true } } }));
    await expect(bridge.desktopImage(systemId, "compact-base")).resolves.toMatchObject({ ok: false, errorCode: "image-operation-unavailable" });
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", compacted));
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", sized)).mockResolvedValueOnce(stdout("desktop-image", { ...compacted, imageUpdates: { ...compacted.imageUpdates, compactedBytes: 0 } }));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, "compact-base")).resolves.toMatchObject(invalidResponse);
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", modern)).mockResolvedValueOnce(stdout("desktop-image", sized));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    await expect(bridge.desktopImage(systemId, "discard")).resolves.toMatchObject(invalidResponse);
  });

  it("passes through a validated repair handshake and rejects malformed or misplaced ones", async () => {
    connectWindow();
    const completed = { ...modern, imageUpdates: { ...modern.imageUpdates, draft: false }, repair: { phase: "completed", message: "自动修复完成" } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", completed));
    await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...completed });
    const failed = { ...modern, ready: false, reason: "unsupported NTFS journal 2.0", repair: { phase: "failed" } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", failed));
    await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...failed });
    for (const repair of [null, {}, { phase: "done" }, { phase: "scheduled" }, { phase: "completed", message: 1 }, { phase: "completed", extra: true }]) {
      execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...modern, repair }));
      await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    }
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...status, repair: { phase: "completed" } }));
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    const scheduled = { ...modern, ready: false, reason: "unsupported NTFS journal 2.0", repair: { phase: "scheduled" } };
    desktopChild(stdout("desktop-start", { ...scheduled, repair: { phase: "completed" } }).stdout);
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(invalidResponse);
    desktopChild(stdout("desktop-start", scheduled).stdout);
    await expect(bridge.desktopStart(systemId)).resolves.toEqual({ ok: true, ...scheduled });
  });

  it("preserves a runtime grant refusal without falling back or marking a boot", async () => {
    connectWindow();
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", modern))
      .mockRejectedValueOnce(processFailure("desktop-image", "grant-required", "请从本地授权"));
    await expect(bridge.desktopImage(systemId, "resume")).resolves.toEqual({ ok: false, errorCode: "grant-required", message: "请从本地授权" });
    desktopChild(stdout("desktop-start", modern).stdout);
    await expect(bridge.desktopStart(systemId)).resolves.toEqual({ ok: true, ...modern });
    expect(executedArgs()).toEqual([["desktop-status", "--system-id", systemId], ["desktop-image", "--system-id", systemId, "--operation", "resume"]]);
    expect(spawnedArgs()).toEqual([["desktop-start", "--system-id", systemId]]);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("confirms selecting the immutable factory baseline and starts only through desktop-start", async () => {
    connectWindow();
    const factory = { ...status, canSnapshot: false, factoryBaseline: { id: "factory-baseline", name: "根还原点" } };
    const mode = { ...factory, mode: "restore", baseline: "factory-baseline" };
    execRuntimeFile
      .mockResolvedValueOnce(stdout("desktop-status", factory))
      .mockResolvedValueOnce(stdout("desktop-mode", mode));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved);
    desktopChild(stdout("desktop-start", mode).stdout);

    await expect(bridge.desktopMode(systemId, "restore", factory.factoryBaseline.id)).resolves.toEqual({ ok: true, ...mode });
    expect(dialog.showMessageBox).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({
      detail: expect.stringMatching(/根还原点.*\n.*现在不会还原或重启/)
    }));
    await expect(bridge.desktopStart(systemId)).resolves.toEqual({ ok: true, ...mode });
    expect(executedArgs()).toEqual([
      ["desktop-status", "--system-id", systemId],
      ["desktop-mode", "--system-id", systemId, "--mode", "restore", "--snapshot", "factory-baseline"]
    ]);
    expect(spawnedArgs()).toEqual([["desktop-start", "--system-id", systemId]]);
  });

  it("does not treat the factory baseline as a writable snapshot or allow manual rollback", async () => {
    connectWindow();
    const factory = { ...status, canSnapshot: false, factoryBaseline: { id: "factory-baseline", name: "根还原点" } };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...factory, canSnapshot: true }));
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    await expect(bridge.desktopRollback(systemId, factory.factoryBaseline.id)).resolves.toMatchObject(invalidRequest);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(spawnRuntimeFile).not.toHaveBeenCalled();
  });

  it("connects status, keep mode and snapshot creation to fixed commands without confirmation", async () => {
    connectWindow();
    expect(bridge).toHaveProperty("desktopStatus");
    const name = "--name 第一节课 " + "🪟".repeat(52);
    const persisted = { ...status, baseline: first.id, snapshots: [first] };
    const added = { ...persisted, snapshots: [first, { ...second, name }] };
    execRuntimeFile
      .mockResolvedValueOnce(stdout("desktop-status", restored))
      .mockResolvedValueOnce(stdout("desktop-mode", persisted));
    desktopChild(stdout("desktop-create", added).stdout);

    await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...restored });
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toEqual({ ok: true, ...persisted });
    await expect(bridge.desktopCreate(systemId, name)).resolves.toEqual({ ok: true, ...added });
    expect(executedArgs()).toEqual([
      ["desktop-status", "--system-id", systemId],
      ["desktop-mode", "--system-id", systemId, "--mode", "keep"]
    ]);
    expect(spawnRuntimeFile).toHaveBeenCalledWith(expect.any(String),
      ["desktop-create", "--system-id", systemId, "--name", name], expect.objectContaining({ shell: false }));
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("rechecks blocked snapshot status through the read-only command and preserves its Chinese reason", async () => {
    connectWindow();
    const blocked = { ...status, canSnapshot: false, reason: "C: 的 NTFS 状态无法核实，请联系管理员检查。", snapshots: [first] };
    execRuntimeFile
      .mockResolvedValueOnce(stdout("desktop-status", blocked))
      .mockResolvedValueOnce(stdout("desktop-status", { ...status, snapshots: [first] }));

    await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...blocked });
    await expect(bridge.desktopStatus(systemId)).resolves.toEqual({ ok: true, ...status, snapshots: [first] });
    expect(executedArgs()).toEqual(Array.from({ length: 2 }, () => ["desktop-status", "--system-id", systemId]));
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(spawnRuntimeFile).not.toHaveBeenCalled();
  });

  it("streams split stderr lines in order before exit and discards malformed and oversized lines", async () => {
    const { contents } = connectWindow();
    const child = desktopChild();
    const progress = vi.fn();
    const request = bridge.desktopCreate(systemId, first.name, progress);
    expect(spawnRuntimeFile).toHaveBeenCalledTimes(1);
    const progressId = vi.mocked(ipcRenderer.invoke).mock.calls[0][3];
    expect(progressId).toEqual(expect.any(Number));

    const capture = snapshotProgress();
    const verify = snapshotProgress("verify", 0, 12);
    const finalize = snapshotProgress("finalize", 12, 12);
    const record = JSON.stringify(capture);
    child.stderr.write(record.slice(0, 21));
    expect(progress).not.toHaveBeenCalled();
    child.stderr.write(`${record.slice(21)}\r`);
    expect(progress).not.toHaveBeenCalled();
    child.stderr.write("\n");
    expect(progress.mock.calls).toEqual([[capture]]);

    const rejected = [
      snapshotProgress("restore"), snapshotProgress("capture", 33), snapshotProgress("capture", -1),
      snapshotProgress("capture", 0, 0), snapshotProgress("capture", 0.5),
      snapshotProgress("capture", 1, Number.MAX_SAFE_INTEGER + 1), { ...capture, done: "16" },
      { ...capture, event: "different" }, { ...capture, path: "/private" }
    ];
    child.stderr.write(`not json\n{\n${rejected.map((event) => JSON.stringify(event)).join("\n")}\n`);
    child.stderr.write(" ".repeat(64 * 1024));
    child.stderr.write(`${record}\n${JSON.stringify(verify)}\n${JSON.stringify(finalize)}\n`);
    expect(progress.mock.calls).toEqual([[capture], [verify], [finalize]]);
    expect(contents.mainFrame.send).toHaveBeenCalledTimes(3);
    expect(contents.send).not.toHaveBeenCalled();

    rendererEvents.emit(progressChannel, {}, Number(progressId) + 1, verify);
    rendererEvents.emit(progressChannel, {}, progressId, rejected[0]);
    child.stderr.write(record);
    const saved = { ...status, snapshots: [first] };
    child.stdout.write(stdout("desktop-create", saved).stdout);
    expect(rendererEvents.listenerCount(progressChannel)).toBe(1);
    child.emit("close", 0);

    await expect(request).resolves.toEqual({ ok: true, ...saved });
    expect(child.stderr.listenerCount("data")).toBe(0);
    expect(child.stdout.listenerCount("data")).toBe(0);
    expect(rendererEvents.listenerCount(progressChannel)).toBe(0);
    rendererEvents.emit(progressChannel, {}, progressId, capture);
    expect(progress.mock.calls).toEqual([[capture], [verify], [finalize]]);
  });

  it.each(["navigation", "destruction", "renderer crash"])("stops progress after %s without releasing the write lock early", async (lifecycle) => {
    const { contents } = connectWindow();
    const child = desktopChild();
    const progress = vi.fn();
    const request = bridge.desktopCreate(systemId, first.name, progress);
    expect(spawnRuntimeFile).toHaveBeenCalledTimes(1);
    const other = connectWindow().contents;
    const line = `${JSON.stringify(snapshotProgress())}\n`;
    child.stderr.write(line);
    expect(progress).toHaveBeenCalledTimes(1);
    expect(other.mainFrame.send).not.toHaveBeenCalled();
    const concurrentProgress = vi.fn();
    await expect(bridge.desktopCreate(systemId, second.name, concurrentProgress)).resolves.toMatchObject(busy);

    if (lifecycle === "navigation") {
      contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false }, rendererUrl, false, true);
      contents.emit("did-navigate");
    } else if (lifecycle === "destruction") {
      contents.isDestroyed.mockReturnValue(true);
    } else {
      contents.emit("render-process-gone");
    }
    child.stderr.write(line);
    expect(contents.mainFrame.send).toHaveBeenCalledTimes(1);
    expect(other.mainFrame.send).not.toHaveBeenCalled();
    expect(concurrentProgress).not.toHaveBeenCalled();
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(busy);

    child.stdout.write(stdout("desktop-create", { ...status, snapshots: [first] }).stdout);
    child.emit("close", 0);
    await expect(request).resolves.toMatchObject({ ok: true });
    expect(rendererEvents.listenerCount(progressChannel)).toBe(0);
  });

  it("preserves structured snapshot failures and does not treat unsuccessful exit as committed success", async () => {
    connectWindow();
    const failure = processFailure("desktop-create", "insufficient-space", "Repository is full");
    desktopChild(failure.stdout, 1);
    desktopChild(stdout("desktop-create", { ...status, snapshots: [first] }).stdout, 1);
    await expect(bridge.desktopCreate(systemId, first.name, vi.fn())).resolves.toMatchObject({
      ok: false, errorCode: "insufficient-space", message: "Repository is full"
    });
    await expect(bridge.desktopCreate(systemId, first.name, vi.fn())).resolves.toMatchObject({ ok: false });
    expect(rendererEvents.listenerCount(progressChannel)).toBe(0);
  });

  it("streams only valid restore events from start stderr to the initiating frame and request", async () => {
    const { contents } = connectWindow();
    const child = desktopChild();
    const progress = vi.fn();
    const request = bridge.desktopStart(systemId, progress);
    const [, , progressId] = vi.mocked(ipcRenderer.invoke).mock.calls[0];
    expect(progressId).toEqual(expect.any(Number));
    expect(spawnRuntimeFile).toHaveBeenCalledWith(expect.any(String), ["desktop-start", "--system-id", systemId],
      expect.objectContaining({ shell: false }));
    expect(executedArgs()).toEqual([]);

    const other = connectWindow().contents;
    const checksum = restoreProgress();
    const apply = restoreProgress("apply", 0, 2048);
    const flush = restoreProgress("flush", 0, 1);
    const readback = restoreProgress("readback", 2048, 2048);
    const boot = restoreProgress("boot", 1, 1);
    const rejected = [
      snapshotProgress(), restoreProgress("capture"), restoreProgress("checksum", -1), restoreProgress("checksum", 1025),
      restoreProgress("checksum", 1.5), restoreProgress("checksum", 0, 0), restoreProgress("checksum", 0, Number.MAX_SAFE_INTEGER + 1),
      { ...checksum, done: "512" }, { ...checksum, path: "/private" }, restoreProgress("flush", 1, 2), restoreProgress("boot", 2, 2)
    ];
    child.stderr.write(`raw stderr\n${rejected.map((event) => JSON.stringify(event)).join("\n")}\n`);
    child.stderr.write(" ".repeat(2048));
    child.stderr.write(`${JSON.stringify(checksum)}\n`);
    expect(progress).not.toHaveBeenCalled();
    const line = JSON.stringify(checksum);
    child.stderr.write(line.slice(0, 20));
    expect(progress).not.toHaveBeenCalled();
    child.stderr.write(`${line.slice(20)}\r\n`);
    rendererEvents.emit(restoreProgressChannel, {}, Number(progressId) + 1, apply);
    rendererEvents.emit(restoreProgressChannel, {}, progressId, restoreProgress("flush", 1, 2));
    rendererEvents.emit(progressChannel, {}, progressId, snapshotProgress());
    for (const event of [apply, checksum, restoreProgress("apply", 1, 4096), apply, flush, readback, boot]) {
      child.stderr.write(`${JSON.stringify(event)}\n`);
    }
    expect(progress.mock.calls).toEqual([[checksum], [apply], [flush], [readback], [boot]]);
    expect(contents.mainFrame.send.mock.calls.every(([channel, id]) => channel === restoreProgressChannel && id === progressId)).toBe(true);
    expect(contents.send).not.toHaveBeenCalled();
    expect(other.mainFrame.send).not.toHaveBeenCalled();

    await expect(bridge.desktopStart(systemId, vi.fn())).resolves.toMatchObject(busy);
    child.stdout.write(stdout("desktop-start", restored).stdout);
    child.emit("close", 0, null);
    await expect(request).resolves.toEqual({ ok: true, ...restored });
    expect(child.stderr.listenerCount("data")).toBe(0);
    expect(child.stdout.listenerCount("data")).toBe(0);
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
    rendererEvents.emit(restoreProgressChannel, {}, progressId, boot);
    expect(progress).toHaveBeenCalledTimes(5);
    await expect(bridge.desktopStart(systemId, vi.fn())).resolves.toMatchObject(bootPending);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("streams manual rollback only after native approval and never sends a boot stage", async () => {
    connectWindow();
    const current = { ...status, snapshots: [first] };
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", current));
    const child = desktopChild();
    const modal = deferred<Electron.MessageBoxReturnValue>();
    vi.mocked(dialog.showMessageBox).mockReturnValueOnce(modal.promise);
    const progress = vi.fn();
    const request = bridge.desktopRollback(systemId, first.id, progress);
    const [, , , progressId] = vi.mocked(ipcRenderer.invoke).mock.calls[0];
    expect(progressId).toEqual(expect.any(Number));
    await vi.waitFor(() => expect(dialog.showMessageBox).toHaveBeenCalledTimes(1));
    expect(spawnRuntimeFile).not.toHaveBeenCalled();
    expect(progress).not.toHaveBeenCalled();
    modal.resolve(approved);
    await vi.waitFor(() => expect(spawnRuntimeFile).toHaveBeenCalledTimes(1));
    expect(spawnRuntimeFile).toHaveBeenCalledWith(expect.any(String), ["desktop-rollback", "--system-id", systemId, "--snapshot", first.id],
      expect.objectContaining({ shell: false }));

    const boot = restoreProgress("boot", 0, 1);
    const apply = restoreProgress("apply", 2048, 2048);
    rendererEvents.emit(restoreProgressChannel, {}, progressId, boot);
    child.stderr.write(`${JSON.stringify(boot)}\n${JSON.stringify(apply)}\n`);
    expect(progress.mock.calls).toEqual([[apply]]);
    const saved = { ...current, baseline: first.id };
    child.stdout.write(stdout("desktop-rollback", saved).stdout);
    child.emit("close", 0, null);
    await expect(request).resolves.toEqual({ ok: true, ...saved });
    expect(executedArgs()).toEqual([["desktop-status", "--system-id", systemId]]);
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
  });

  it("retains the write lock but stops restore progress after the initiating document navigates", async () => {
    const { contents } = connectWindow();
    const child = desktopChild();
    const progress = vi.fn();
    const request = bridge.desktopStart(systemId, progress);
    expect(spawnRuntimeFile).toHaveBeenCalledTimes(1);
    child.stderr.write(`${JSON.stringify(restoreProgress())}\n`);
    expect(progress).toHaveBeenCalledTimes(1);
    contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false }, rendererUrl, false, true);
    contents.emit("did-navigate");
    child.stderr.write(`${JSON.stringify(restoreProgress("apply"))}\n`);
    expect(contents.mainFrame.send).toHaveBeenCalledTimes(1);
    loginHandlerFor(contents);
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject(busy);
    child.emit("close", null, "SIGTERM");
    await expect(request).resolves.toMatchObject({ ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED" });
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
    expect(child.stderr.listenerCount("data")).toBe(0);
  });

  it("preserves a Go restore failure and never accepts terminal progress or nonzero exit as a handoff", async () => {
    connectWindow();
    const failure = processFailure("desktop-start", "rollback-failed", "启动前还原失败");
    desktopChild(failure.stdout, 1);
    await expect(bridge.desktopStart(systemId, vi.fn())).resolves.toEqual({ ok: false, errorCode: "rollback-failed", message: "启动前还原失败" });

    const child = desktopChild();
    const onProgress = vi.fn();
    const request = bridge.desktopStart(systemId, onProgress);
    expect(spawnRuntimeFile).toHaveBeenCalledTimes(2);
    const boot = restoreProgress("boot", 1, 1);
    child.stderr.write(`${JSON.stringify(boot)}\n`);
    expect(onProgress.mock.calls).toEqual([[boot]]);
    child.stdout.write(stdout("desktop-start", restored).stdout);
    child.emit("close", 1, null);
    await expect(request).resolves.toMatchObject({ ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED" });
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-mode", status));
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject({ ok: true });
  });

  it("stops delivery on pipe failure, ignores a success reply, and cleans up on close", async () => {
    connectWindow();
    const child = desktopChild();
    const progress = vi.fn();
    const request = bridge.desktopStart(systemId, progress);
    expect(spawnRuntimeFile).toHaveBeenCalledTimes(1);
    child.stderr.emit("error", new Error("pipe failed"));
    child.stderr.write(`${JSON.stringify(restoreProgress("boot", 1, 1))}\n`);
    expect(progress).not.toHaveBeenCalled();
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject(busy);
    child.stdout.write(stdout("desktop-start", restored).stdout);
    child.emit("close", 0, null);
    await expect(request).resolves.toMatchObject({ ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED" });
    for (const stream of [child, child.stdout, child.stderr]) expect(stream.listenerCount("error")).toBe(0);
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
  });

  it.each(["desktop-create", "desktop-start"])("cleans up after a child launch error on %s and releases the write lock after close", async (command) => {
    connectWindow();
    const child = desktopChild();
    const progress = vi.fn();
    const request = command === "desktop-create" ? bridge.desktopCreate(systemId, first.name, progress) : bridge.desktopStart(systemId, progress);
    expect(spawnRuntimeFile).toHaveBeenCalledTimes(1);
    child.emit("error", Object.assign(new Error("missing"), { code: "ENOENT" }));
    child.emit("close", -1);
    await expect(request).resolves.toMatchObject(unavailable);
    expect(progress).not.toHaveBeenCalled();
    expect(child.stderr.listenerCount("data")).toBe(0);
    expect(rendererEvents.listenerCount(progressChannel)).toBe(0);
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-mode", status));
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject({ ok: true });
  });

  it.each(["desktop-start", "desktop-rollback"] as const)("drains %s progress without subscribing when no callback is passed", async (command) => {
    const request = command === "desktop-start" ? { command, systemId } : { command, systemId, snapshotId: first.id };
    const child = desktopChild();
    const result = runCloudOSDesktopCommand(request);
    expect(spawnRuntimeFile).toHaveBeenCalledTimes(1);
    expect(child.stderr.readableFlowing).toBe(true);
    expect(child.stderr.listenerCount("data")).toBe(0);
    child.stderr.write(`${JSON.stringify(restoreProgress())}\n`.repeat(1000));
    child.stdout.write(stdout(command, restored).stdout);
    child.emit("close", 0, null);
    await expect(result).resolves.toEqual({ ok: true, ...restored });
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("does not boot from a valid result after signaled exit or from oversized stdout", async () => {
    const request = { command: "desktop-start", systemId } as const;
    const killed = desktopChild();
    const killedResult = runCloudOSDesktopCommand(request, vi.fn());
    killed.stdout.write(stdout("desktop-start", restored).stdout);
    killed.emit("close", null, "SIGTERM");
    await expect(killedResult).resolves.toMatchObject({ ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED" });

    const oversized = desktopChild();
    const oversizedResult = runCloudOSDesktopCommand(request, vi.fn());
    oversized.stdout.write(stdout("desktop-start", restored).stdout);
    oversized.stdout.write(Buffer.alloc(16 * 1024 * 1024, 0x20));
    oversized.emit("close", 0, null);
    await expect(oversizedResult).resolves.toMatchObject(invalidResponse);
    expect(oversized.stdout.listenerCount("data")).toBe(0);
    expect(oversized.stderr.listenerCount("data")).toBe(0);
  });

  it("starts in the Go-managed mode without confirming, retrying, or separately rebooting", async () => {
    connectWindow();
    desktopChild(processFailure("desktop-start", "rollback-failed", "Rollback did not complete").stdout, 1);
    desktopChild(stdout("desktop-start", restored).stdout);

    await expect(bridge.desktopStart(systemId)).resolves.toEqual({ ok: false, errorCode: "rollback-failed", message: "Rollback did not complete" });
    expect(spawnedArgs()).toEqual([["desktop-start", "--system-id", systemId]]);
    await expect(bridge.desktopStart(systemId)).resolves.toEqual({ ok: true, ...restored });
    await expect(bridge.reboot()).resolves.toMatchObject({ ok: false, errorCode: "boot-next-not-armed" });
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject(bootPending);
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(bootPending);
    expect(spawnedArgs()).toEqual([
      ["desktop-start", "--system-id", systemId], ["desktop-start", "--system-id", systemId]
    ]);
    expect(executedArgs()).toEqual([]);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("only confirms a new restore policy, with the named C: snapshot and D: untouched", async () => {
    const { parent } = connectWindow();
    const keep = { ...restored, mode: "keep" };
    const changed = { ...restored, baseline: second.id };
    execRuntimeFile
      .mockResolvedValueOnce(stdout("desktop-status", keep))
      .mockResolvedValueOnce(stdout("desktop-status", keep))
      .mockResolvedValueOnce(stdout("desktop-mode", restored))
      .mockResolvedValueOnce(stdout("desktop-status", restored))
      .mockResolvedValueOnce(stdout("desktop-status", restored))
      .mockResolvedValueOnce(stdout("desktop-mode", changed));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancelled).mockResolvedValue(approved);

    await expect(bridge.desktopMode(systemId, "restore", first.id)).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    await expect(bridge.desktopMode(systemId, "restore", first.id)).resolves.toEqual({ ok: true, ...restored });
    await expect(bridge.desktopMode(systemId, "restore", first.id)).resolves.toEqual({ ok: true, ...restored });
    await expect(bridge.desktopMode(systemId, "restore", second.id)).resolves.toEqual({ ok: true, ...changed });
    expect(dialog.showMessageBox).toHaveBeenCalledTimes(3);
    expect(dialog.showMessageBox).toHaveBeenNthCalledWith(1, parent, expect.objectContaining({
      defaultId: 0, cancelId: 0, detail: expect.stringContaining(first.name)
    }));
    const options = vi.mocked(dialog.showMessageBox).mock.calls.at(-1)?.at(-1) as Electron.MessageBoxOptions;
    for (const value of [systemId, second.name, second.id, "C:", "D:"]) expect(options.detail).toContain(value);
    expect(executedArgs().filter(([command]) => command !== "desktop-status")).toEqual([
      ["desktop-mode", "--system-id", systemId, "--mode", "restore", "--snapshot", first.id],
      ["desktop-mode", "--system-id", systemId, "--mode", "restore", "--snapshot", second.id]
    ]);
  });

  it.each([true, false])("refuses confirmed snapshot writes while canSnapshot is false (ready: %s)", async (ready) => {
    connectWindow();
    const reason = "C: 的 NTFS 卷标志异常，请联系管理员脱机检查。";
    execRuntimeFile.mockResolvedValue(stdout("desktop-status", { ...status, ready, canSnapshot: false, reason, snapshots: [first] }));
    vi.mocked(dialog.showMessageBox).mockResolvedValue(approved);

    const blocked = { ok: false, errorCode: "snapshot-blocked", message: reason };
    await expect(bridge.desktopMode(systemId, "restore", first.id)).resolves.toEqual(blocked);
    await expect(bridge.desktopRollback(systemId, first.id)).resolves.toEqual(blocked);
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
    expect(executedArgs()).toEqual(Array.from({ length: 2 }, () => ["desktop-status", "--system-id", systemId]));
  });

  it("allows retrying only the pending snapshot, without changing boot policy or rebooting", async () => {
    connectWindow();
    const pending = {
      ...status, snapshots: [first, second], ready: false, canSnapshot: false,
      reason: `上次回滚未完成，请在快照管理中重试「${first.name}」。`
    };
    const recovered = { ...status, snapshots: [first, second], baseline: first.id };
    execRuntimeFile
      .mockResolvedValueOnce(stdout("desktop-status", pending))
      .mockResolvedValueOnce(stdout("desktop-status", pending))
      .mockResolvedValueOnce(stdout("desktop-status", pending));
    desktopChild(stdout("desktop-rollback", recovered).stdout);
    vi.mocked(dialog.showMessageBox).mockResolvedValue(approved);

    const blocked = { ok: false, errorCode: "snapshot-blocked", message: pending.reason };
    await expect(bridge.desktopMode(systemId, "restore", first.id)).resolves.toEqual(blocked);
    await expect(bridge.desktopRollback(systemId, second.id)).resolves.toEqual(blocked);
    await expect(bridge.desktopRollback(systemId, first.id)).resolves.toEqual({ ok: true, ...recovered });
    expect(dialog.showMessageBox).toHaveBeenCalledTimes(1);
    const options = vi.mocked(dialog.showMessageBox).mock.calls[0]?.at(-1) as Electron.MessageBoxOptions;
    for (const value of [systemId, first.name, first.id, "C:", "D:"]) expect(options.detail).toContain(value);
    expect(executedArgs()).toEqual([
      ["desktop-status", "--system-id", systemId],
      ["desktop-status", "--system-id", systemId],
      ["desktop-status", "--system-id", systemId]
    ]);
    expect(spawnedArgs()).toEqual([["desktop-rollback", "--system-id", systemId, "--snapshot", first.id]]);
  });

  it("does not confirm unlisted snapshots or write when a native rollback dialog fails", async () => {
    connectWindow();
    execRuntimeFile.mockResolvedValue(stdout("desktop-status", { ...status, snapshots: [first] }));
    await expect(bridge.desktopRollback(systemId, second.id)).resolves.toMatchObject({ ok: false, errorCode: "snapshot-not-found" });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();

    vi.mocked(dialog.showMessageBox).mockRejectedValueOnce(new Error("No dialog"));
    await expect(bridge.desktopRollback(systemId, first.id)).resolves.toMatchObject({ ok: false, errorCode: "confirmation-unavailable" });
    expect(executedArgs().map(([command]) => command)).toEqual(["desktop-status", "desktop-status"]);
  });

  it("binds every desktop channel to the boot window and its trusted main frame", async () => {
    const { contents } = connectWindow();
    const calls: [string, ...string[]][] = [
      ["cloudos:desktop-status", systemId], ["cloudos:desktop-mode", systemId, "keep"],
      ["cloudos:desktop-create", systemId, "name"], ["cloudos:desktop-rollback", systemId, first.id],
      ["cloudos:desktop-start", systemId], ["cloudos:desktop-image", systemId, "publish"]
    ];
    for (const source of [sender(), contents]) {
      connect(source, source === contents ? { ...source.mainFrame } : source.mainFrame);
      for (const call of calls) await expect(ipcRenderer.invoke(...call)).resolves.toMatchObject(untrusted);
    }
    contents.mainFrame.url = "http://localhost:5173/untrusted";
    connect(contents);
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(untrusted);
    contents.mainFrame.url = rendererUrl;
    contents.mainFrame.detached = true;
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(untrusted);
    for (const mode of [undefined, "admin", "invalid"]) {
      vi.stubEnv("CLOUDOS_UI_MODE", mode);
      connectWindow();
      await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(untrusted);
    }
    expect(execRuntimeFile).not.toHaveBeenCalled();
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("rechecks the document after confirming even when navigation reuses the frame and URL", async () => {
    const { contents } = connectWindow();
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", { ...status, snapshots: [first] }));
    const modal = deferred<Electron.MessageBoxReturnValue>();
    vi.mocked(dialog.showMessageBox).mockReturnValueOnce(modal.promise);
    const request = bridge.desktopRollback(systemId, first.id, vi.fn());
    await vi.waitFor(() => expect(dialog.showMessageBox).toHaveBeenCalledTimes(1));
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(1);
    contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false }, rendererUrl, false, true);
    modal.resolve(approved);
    await expect(request).resolves.toMatchObject(untrusted);
    expect(executedArgs()).toEqual([["desktop-status", "--system-id", systemId]]);
    expect(spawnRuntimeFile).not.toHaveBeenCalled();
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
  });

  it("does not start a new privileged operation from the old document while navigation commits", async () => {
    const { contents } = connectWindow();
    contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false }, rendererUrl, false, true);
    desktopChild(stdout("desktop-start", status).stdout);
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(untrusted);
    expect(spawnRuntimeFile).not.toHaveBeenCalled();
    contents.emit("did-navigate");
    loginHandlerFor(contents);
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject({ ok: true });
  });

  it("serializes desktop writes and maintenance writes during confirmation and command execution", async () => {
    connectWindow();
    const modal = deferred<Electron.MessageBoxReturnValue>();
    const running = deferred<ReturnType<typeof stdout>>();
    execRuntimeFile
      .mockResolvedValueOnce(stdout("desktop-status", { ...status, snapshots: [first] }))
      .mockReturnValueOnce(running.promise);
    vi.mocked(dialog.showMessageBox).mockReturnValueOnce(modal.promise);
    const request = bridge.desktopMode(systemId, "restore", first.id);
    await vi.waitFor(() => expect(dialog.showMessageBox).toHaveBeenCalledTimes(1));
    await expect(bridge.desktopCreate(systemId, "Concurrent")).resolves.toMatchObject(busy);
    await expect(bridge.nativeStart({ systemId })).resolves.toMatchObject(busy);
    await expect(bridge.layerPrepare({ systemId, role: "guest" })).resolves.toMatchObject(busy);
    await expect(bridge.shutdown()).resolves.toMatchObject(busy);
    modal.resolve(approved);
    await vi.waitFor(() => expect(execRuntimeFile).toHaveBeenCalledTimes(2));
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(busy);
    running.resolve(stdout("desktop-mode", restored));
    await expect(request).resolves.toMatchObject({ ok: true });
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-mode", status));
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject({ ok: true });
  });

  it("does not bypass a pending legacy reboot or race its native reboot confirmation", async () => {
    connectWindow();
    const nativeReady = { status: "ready", ready: true, boot_next: true, data_state: "unavailable" };
    execRuntimeFile
      .mockResolvedValueOnce(stdout("native-status", nativeReady))
      .mockResolvedValueOnce(stdout("native-start", nativeReady))
      .mockResolvedValueOnce(stdout("desktop-status", status));
    const rebootModal = deferred<Electron.MessageBoxReturnValue>();
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(approved).mockReturnValueOnce(rebootModal.promise);

    await expect(bridge.nativeStart({ systemId })).resolves.toMatchObject({ ok: true });
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject({ ok: true });
    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject(bootPending);
    await expect(bridge.desktopRollback(systemId, first.id)).resolves.toMatchObject(bootPending);
    await expect(bridge.desktopCreate(systemId, "Lesson")).resolves.toMatchObject(bootPending);
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(bootPending);
    const reboot = bridge.reboot();
    await vi.waitFor(() => expect(dialog.showMessageBox).toHaveBeenCalledTimes(2));
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(busy);
    rebootModal.resolve(cancelled);
    await expect(reboot).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(executedArgs().map(([command]) => command)).toEqual(["native-status", "native-start", "desktop-status"]);
  });

  it("rejects unsafe IDs, names, modes and extra data before reading status or confirming", async () => {
    connectWindow();
    const invalidCalls: [string, ...unknown[]][] = [
      ["cloudos:desktop-status"], ["cloudos:desktop-status", { systemId }],
      ["cloudos:desktop-image", "../school", "publish"], ["cloudos:desktop-image", systemId, "--help"],
      ["cloudos:desktop-image", systemId, "publish", "password"], ["cloudos:desktop-image", systemId, { operation: "update" }],
      ["cloudos:desktop-status", systemId, 1], ["cloudos:desktop-mode", systemId, "keep", 1],
      ["cloudos:desktop-start", systemId, "restore", first.id], ["cloudos:desktop-start", systemId, { target: "/dev/sda" }],
      ["cloudos:desktop-start", systemId, 0], ["cloudos:desktop-start", systemId, 1.5],
      ["cloudos:desktop-start", systemId, Number.MAX_SAFE_INTEGER + 1],
      ["cloudos:desktop-start", systemId, 1, 2],
      ["cloudos:desktop-mode", systemId, "keep", first.id], ["cloudos:desktop-mode", systemId, "restore"],
      ["cloudos:desktop-mode", systemId, "blind", first.id], ["cloudos:desktop-mode", systemId, "restore", first.id, true],
      ["cloudos:desktop-rollback", systemId, "snapshot-not-generated"], ["cloudos:desktop-rollback", systemId, "../snapshot"],
      ["cloudos:desktop-rollback", systemId, first.id, { confirmed: true }],
      ["cloudos:desktop-rollback", systemId, first.id, -1], ["cloudos:desktop-rollback", systemId, first.id, 1, 2],
      ["cloudos:desktop-create", systemId, "valid name", "channel"], ["cloudos:desktop-create", systemId, "valid name", 0],
      ["cloudos:desktop-create", systemId, "valid name", 1, true],
      ...["../lab", "--help", "lab.", "NUL.info", "a\n", "C:\\test", "a".repeat(129)].map((id): [string, string] => ["cloudos:desktop-status", id]),
      ...[null, "", " ", " trimmed", "trimmed\u0085", "before\u0000after", "before\u007fafter", "bad\ud800", "🪟".repeat(65)]
        .map((name): [string, string, unknown] => ["cloudos:desktop-create", systemId, name])
    ];
    for (const call of invalidCalls) await expect(ipcRenderer.invoke(...call)).resolves.toMatchObject(invalidRequest);
    expect(execRuntimeFile).not.toHaveBeenCalled();
    expect(spawnRuntimeFile).not.toHaveBeenCalled();
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("checks the exact Go envelope and validates the whole snapshot catalog", async () => {
    connectWindow();
    const malformed = [
      { ...restored, systemId: "other" }, { ...restored, systemId: "../school-win" }, { ...restored, mode: "blind" },
      { ...restored, baseline: "" }, { ...restored, baseline: second.id, snapshots: [first] },
      { ...status, baseline: first.id }, { ...restored, snapshots: null }, { ...restored, snapshots: [first, { ...first, name: second.name }] },
      { ...restored, snapshots: [first, { ...second, id: "../s2" }] }, { ...restored, snapshots: [first, { ...second, name: "bad\nname" }] },
      { ...restored, snapshots: [first, { ...second, createdAt: "2026-02-30T08:45:20Z" }] },
      { ...restored, snapshots: [first, { ...second, createdAt: "next week" }] },
      { ...restored, snapshots: [first, { ...second, imagePath: "/private/file" }] },
      { ...restored, ready: 1 }, { ...restored, canSnapshot: "true" }, { ...restored, reason: null }, { ...restored, ok: true }
    ];
    for (const output of [
      "", "ready", JSON.stringify({ ok: true, result: restored }),
      JSON.stringify({ protocol: 2, command: "desktop-status", ok: true, result: restored }),
      JSON.stringify({ protocol: 1, command: "desktop-status", ok: false, result: restored, error: { code: "bogus", message: "bogus" } }),
      stdout("desktop-start", restored).stdout, ...malformed.map((reply) => stdout("desktop-status", reply).stdout)
    ]) {
      execRuntimeFile.mockResolvedValueOnce({ stdout: output, stderr: "" });
      await expect(bridge.desktopStatus(systemId), output).resolves.toMatchObject(invalidResponse);
    }
  });

  it("checks command-specific outcomes instead of trusting a valid but unrelated status", async () => {
    connectWindow();
    vi.mocked(dialog.showMessageBox).mockResolvedValue(approved);
    desktopChild(stdout("desktop-create", restored).stdout);
    desktopChild(stdout("desktop-rollback", restored).stdout);
    desktopChild(stdout("desktop-start", { ...status, ready: false }).stdout);
    execRuntimeFile
      .mockResolvedValueOnce(stdout("desktop-mode", restored))
      .mockResolvedValueOnce(stdout("desktop-status", restored))
      .mockResolvedValueOnce(stdout("desktop-mode", restored))
      .mockResolvedValueOnce(stdout("desktop-status", restored));

    await expect(bridge.desktopMode(systemId, "keep")).resolves.toMatchObject(invalidResponse);
    await expect(bridge.desktopCreate(systemId, "Different name")).resolves.toMatchObject(invalidResponse);
    await expect(bridge.desktopMode(systemId, "restore", second.id)).resolves.toMatchObject(invalidResponse);
    await expect(bridge.desktopRollback(systemId, second.id)).resolves.toMatchObject(invalidResponse);
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject(invalidResponse);
  });

  it("never routes the fixed desktop command allowlist through the permissive legacy runner", async () => {
    for (const command of ["desktop-status", "desktop-mode", "desktop-create", "desktop-rollback", "desktop-start", "desktop-image"]) {
      expect(isAllowedCloudOSCommand(command)).toBe(true);
      await expect(runCloudOSCommand(command as Parameters<typeof runCloudOSCommand>[0])).resolves.toMatchObject({
        ok: false, errorCode: "CLOUDOS_COMMAND_NOT_ALLOWED"
      });
    }
    expect(isAllowedCloudOSCommand("desktop-admin")).toBe(false);
    expect(execRuntimeFile).not.toHaveBeenCalled();
  });

  it("reports unsupported platforms and older or missing runtimes without simulating success", async () => {
    connectWindow();
    Object.defineProperty(process, "platform", { value: "win32" });
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(unavailable);
    await expect(bridge.desktopRollback(systemId, first.id)).resolves.toMatchObject(unavailable);
    expect(execRuntimeFile).not.toHaveBeenCalled();

    Object.defineProperty(process, "platform", { value: "linux" });
    execRuntimeFile
      .mockRejectedValueOnce(Object.assign(new Error("missing"), { code: "ENOENT" }))
      .mockRejectedValueOnce(processFailure("desktop-status", "invalid-request", 'unknown command "desktop-status"'))
      .mockRejectedValueOnce(processFailure("desktop-mode", "unexpected", "wrong command"));
    desktopChild(stdout("desktop-start", restored).stdout, 1);
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(unavailable);
    await expect(bridge.desktopRollback(systemId, first.id)).resolves.toMatchObject(unavailable);
    await expect(bridge.desktopStatus(systemId)).resolves.toMatchObject(invalidResponse);
    await expect(bridge.desktopStart(systemId)).resolves.toMatchObject({ ok: false });
    expect(dialog.showMessageBox).not.toHaveBeenCalled();
  });

  it("converts rejected preload transport calls into operation failures", async () => {
    vi.mocked(ipcRenderer.invoke).mockRejectedValue(new Error("No IPC handler"));
    await expect(bridge.desktopCreate(systemId, "Name", vi.fn())).resolves.toMatchObject({ ok: false, errorCode: "ipc-error" });
    expect(rendererEvents.listenerCount(progressChannel)).toBe(0);
  });

  it("removes restore listeners on cancellation, transport failure and a throwing callback", async () => {
    connectWindow();
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", restored));
    vi.mocked(dialog.showMessageBox).mockResolvedValueOnce(cancelled);
    await expect(bridge.desktopRollback(systemId, first.id, vi.fn())).resolves.toMatchObject({ ok: false, errorCode: "cancelled" });
    expect(spawnRuntimeFile).not.toHaveBeenCalled();
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);

    const child = desktopChild();
    const onProgress = vi.fn(() => { throw new Error("callback failed"); });
    const request = bridge.desktopStart(systemId, onProgress);
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(1);
    child.stderr.write(`${JSON.stringify(restoreProgress())}\n${JSON.stringify(restoreProgress("apply"))}\n`);
    expect(onProgress).toHaveBeenCalledTimes(1);
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
    child.emit("close", 1, null);
    await expect(request).resolves.toMatchObject({ ok: false });

    vi.mocked(ipcRenderer.invoke).mockImplementationOnce(async () => {
      expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(1);
      throw new Error("No IPC handler");
    });
    await expect(bridge.desktopStart(systemId, vi.fn())).resolves.toMatchObject({ ok: false, errorCode: "ipc-error" });
    expect(rendererEvents.listenerCount(restoreProgressChannel)).toBe(0);
  });
});

describe("CloudOS desktop runtime adapter", () => {
  it.each([false, true])("reports unavailable without a desktop bridge (older preload: %s)", async (olderPreload) => {
    const discover = vi.fn();
    if (olderPreload) window.cloudos = { discover } as unknown as CloudOSRuntimeApi;
    const runtime = getCloudOSRuntime();

    await expect(runtime.desktopStatus(systemId)).resolves.toMatchObject(unavailable);
    await expect(runtime.desktopMode(systemId, "keep")).resolves.toMatchObject(unavailable);
    await expect(runtime.desktopCreate(systemId, "Name")).resolves.toMatchObject(unavailable);
    await expect(runtime.desktopRollback(systemId, first.id)).resolves.toMatchObject(unavailable);
    await expect(runtime.desktopStart(systemId)).resolves.toMatchObject(unavailable);
    await expect(runtime.desktopImage(systemId, "update")).resolves.toMatchObject(unavailable);
    await expect(runtime.desktopPortableDevices(systemId)).resolves.toMatchObject(unavailable);
    if (olderPreload) expect(runtime.discover).toBe(discover);
  });

  it("delegates through the installed bridge", async () => {
    connectWindow();
    window.cloudos = bridge;
    execRuntimeFile.mockResolvedValueOnce(stdout("desktop-status", status));
    await expect(getCloudOSRuntime().desktopStatus(systemId)).resolves.toEqual({ ok: true, ...status });
  });
});
