import { EventEmitter } from "node:events";
import { pathToFileURL } from "node:url";
import { join } from "node:path";
import { execFile } from "node:child_process";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BrowserWindow, ipcMain, ipcRenderer, app } from "electron";
import {
  createCloudOSAdminAuth, maintenanceRequiresAdmin, DEFAULT_ADMIN_PASSWORD
} from "../electron/main/cloudos-admin-auth";

const { execRuntimeFile } = vi.hoisted(() => {
  process.argv.push("--cloudos-ui-mode=boot-selector");
  return { execRuntimeFile: vi.fn() };
});

vi.mock("node:child_process", () => {
  const execFile = Object.assign(vi.fn(), { [Symbol.for("nodejs.util.promisify.custom")]: execRuntimeFile });
  return { execFile, spawn: vi.fn(), default: { execFile, spawn: vi.fn() } };
});

vi.mock("electron", () => ({
  app: { isPackaged: false, whenReady: () => new Promise<void>(() => undefined), on: vi.fn() },
  BrowserWindow: Object.assign(vi.fn(), { fromWebContents: vi.fn(), getAllWindows: () => [] }),
  dialog: { showOpenDialog: vi.fn(), showMessageBox: vi.fn() },
  ipcMain: { handle: vi.fn() },
  ipcRenderer: { invoke: vi.fn() },
  shell: {}
}));

import { registerCloudOSIpcHandlers } from "../electron/main/index";

function invokeEvent() {
  const frame = { url: "file:///selector.html", detached: false };
  const sender = Object.assign(new EventEmitter(), { isDestroyed: () => false });
  return { event: { sender, senderFrame: frame } as unknown as Electron.IpcMainInvokeEvent, frame };
}

describe("CloudOS admin session", () => {
  it("authenticates the default password and binds the session to the document frame", () => {
    const auth = createCloudOSAdminAuth();
    const { event } = invokeEvent();
    expect(auth.isAuthenticated(event)).toBe(false);
    expect(auth.login(event, "wrong-password")).toMatchObject({ ok: false, authenticated: false });
    expect(auth.isAuthenticated(event)).toBe(false);

    const result = auth.login(event, DEFAULT_ADMIN_PASSWORD);
    expect(result).toEqual({ ok: true, authenticated: true });
    expect(JSON.stringify(result)).not.toContain(DEFAULT_ADMIN_PASSWORD);
    expect(auth.isAuthenticated(event)).toBe(true);

    const sibling = invokeEvent();
    expect(auth.isAuthenticated(sibling.event)).toBe(false);

    auth.clear(event);
    expect(auth.isAuthenticated(event)).toBe(false);
  });

  it("rejects malformed passwords and invalidates on navigation or sender destruction", () => {
    const auth = createCloudOSAdminAuth();
    const { event, frame } = invokeEvent();
    expect(auth.login(event, "").ok).toBe(false);
    expect(auth.login(event, 123).ok).toBe(false);
    expect(auth.login(event, "x".repeat(300)).ok).toBe(false);

    expect(auth.login(event, DEFAULT_ADMIN_PASSWORD).ok).toBe(true);
    (event.sender as Electron.WebContents).emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
    expect(auth.isAuthenticated(event)).toBe(false);

    auth.login(event, DEFAULT_ADMIN_PASSWORD);
    frame.detached = true;
    expect(auth.isAuthenticated(event)).toBe(false);
  });

  it("keeps startup and discovery operations public while protecting management operations", () => {
    for (const op of ["status", "pool-inventory", "pool-inspect", "pool-p3-check", "pool-win-check", "pool-p3-start", "pool-win-start", "pool-win-warm", "pool-win-return", "pool-p3-layers"]) {
      expect(maintenanceRequiresAdmin(op), op).toBe(false);
    }
    for (const op of ["default-boot-set", "default-boot-clear", "default-boot-status", "pool-delete", "pool-rename", "pool-add", "pool-recover", "pool-p3-mode", "pool-p3-start-extra", "systems-rename", "storage-expand", "factory-rename", "pool-deploy-boot"]) {
      expect(maintenanceRequiresAdmin(op), op).toBe(true);
    }
  });
});

const ipcRendererUrl = pathToFileURL(join(__dirname, "../electron/renderer/index.html")).href;

function connectAdminIpc(login = false) {
  registerCloudOSIpcHandlers();
  const frame = { url: ipcRendererUrl, detached: false };
  const sender = Object.assign(new EventEmitter(), {
    mainFrame: frame,
    isDestroyed: () => false,
    setWindowOpenHandler: vi.fn()
  });
  const parent = { webContents: sender, on: vi.fn(), loadFile: vi.fn(), show: vi.fn() };
  vi.mocked(BrowserWindow).mockImplementation(() => parent as unknown as BrowserWindow);
  vi.mocked(BrowserWindow.fromWebContents).mockReturnValue(parent as unknown as BrowserWindow);
  const activate = vi.mocked(app.on).mock.calls.find(([name]) => String(name) === "activate")![1] as () => void;
  activate();
  sender.emit("did-navigate");
  const event = { sender, senderFrame: frame } as unknown as Electron.IpcMainInvokeEvent;
  vi.mocked(ipcRenderer.invoke).mockImplementation(async (channel, ...args) => {
    const handler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === channel)?.[1];
    if (!handler) throw new Error(`No IPC handler for ${channel}`);
    return handler(event, ...args);
  });
  const invoke = (channel: string, ...args: unknown[]) => vi.mocked(ipcRenderer.invoke)(channel, ...args);
  return { invoke, login: () => invoke("cloudos:admin-login", DEFAULT_ADMIN_PASSWORD) };
}

describe("CloudOS IPC admin enforcement", () => {
  beforeEach(() => {
    vi.stubEnv("CLOUDOS_UI_MODE", "boot-selector");
    vi.stubEnv("CLOUDOS_NATIVE_ADMIN_AUTHORIZED", "");
    vi.mocked(ipcMain.handle).mockClear();
    vi.mocked(ipcRenderer.invoke).mockReset();
    execRuntimeFile.mockReset();
    execRuntimeFile.mockResolvedValue({
      stdout: JSON.stringify({ protocol: 1, ok: true, command: "reboot", result: { message: "rebooting" } }),
      stderr: ""
    });
  });

  afterEach(() => {
    vi.unstubAllEnvs();
  });

  it("blocks management IPC before login and allows it after default-password login", async () => {
    const originalPlatform = Object.getOwnPropertyDescriptor(process, "platform")!;
    Object.defineProperty(process, "platform", { value: "linux" });
    try {
    const client = connectAdminIpc();
    await expect(client.invoke("cloudos:maintenance", "default-boot-set", {})).resolves.toMatchObject({ ok: false, errorCode: "admin-auth-required" });
    await expect(client.invoke("cloudos:maintenance", "default-boot-status", {})).resolves.toMatchObject({ ok: false, errorCode: "admin-auth-required" });
    await expect(client.invoke("cloudos:desktop-mode", "school-win", "keep")).resolves.toMatchObject({ ok: false, errorCode: "admin-auth-required" });
    await expect(client.invoke("cloudos:reboot")).resolves.toMatchObject({ ok: false, errorCode: "admin-auth-required" });
    await expect(client.invoke("cloudos:shutdown")).resolves.toMatchObject({ ok: false, errorCode: "admin-auth-required" });
    await expect(client.invoke("cloudos:import-system")).resolves.toMatchObject({ ok: false, errorCode: "admin-auth-required" });
    expect(execRuntimeFile).not.toHaveBeenCalled();

    await expect(client.invoke("cloudos:admin-login", "bad")).resolves.toMatchObject({ ok: false, authenticated: false });
    await expect(client.login()).resolves.toEqual({ ok: true, authenticated: true });
    const maintenanceReply = { ok: true, data: { configured: false } };
    (execFile as unknown as ReturnType<typeof vi.fn>).mockImplementationOnce((...args: unknown[]) => {
      const cb = args.at(-1) as (err: null, stdout: string, stderr: string) => void;
      cb(null, JSON.stringify({ protocol: 1, command: "maintenance", ok: true, result: maintenanceReply.data }), "");
      return { stdin: null };
    });
    await expect(client.invoke("cloudos:maintenance", "default-boot-status", {})).resolves.toEqual(maintenanceReply);

    await client.invoke("cloudos:admin-logout");
    await expect(client.invoke("cloudos:reboot")).resolves.toMatchObject({ ok: false, errorCode: "admin-auth-required" });
    } finally {
      Object.defineProperty(process, "platform", originalPlatform);
    }
  });

  it("keeps startup discovery and desktop status available without admin login", async () => {
    const client = connectAdminIpc();
    execRuntimeFile.mockResolvedValueOnce({
      stdout: JSON.stringify({ protocol: 1, ok: true, command: "discover", result: { systems: [], snapshots: [], targetDisks: [] } }),
      stderr: ""
    });
    await expect(client.invoke("cloudos:discover")).resolves.toMatchObject({ ok: true });
    await expect(client.invoke("cloudos:desktop-status", "school-win")).resolves.not.toMatchObject({ errorCode: "admin-auth-required" });
    await expect(client.invoke("cloudos:maintenance", "status", {})).resolves.not.toMatchObject({ errorCode: "admin-auth-required" });
  });
});
