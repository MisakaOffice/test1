import { app, BrowserWindow, dialog, ipcMain, shell } from "electron";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { OPEN_DEVELOPER_CHANNEL, isDeveloperURL } from "../../src/contracts/about";
import { CLOUDOS_ADMIN_AUTH_CHANNELS, CLOUDOS_IPC_CHANNELS } from "../cloudos-ipc";
import type { CloudOSLayerRequest, CloudOSOperationFailure } from "../../src/contracts/types";
import { cloudOSRuntime, invalidImportMediaRequest, invalidLayerRequest, runCloudOSLayerCommand } from "./cloudos-runtime";
import { registerCloudOSBootIpcHandlers } from "./cloudos-boot-ipc";
import { adminAuth } from "./cloudos-admin-auth";

export { CLOUDOS_IPC_CHANNELS } from "../cloudos-ipc";
export { isAllowedCloudOSCommand } from "./cloudos-runtime";

const rendererPath = join(__dirname, "../renderer/index.html");
const rendererUrl = pathToFileURL(rendererPath).href;
const bootRenderers = new WeakMap<Electron.WebContents, { generation: number; navigating: boolean }>();
const requestGenerations = new WeakMap<Electron.IpcMainInvokeEvent, number>();

export function isCloudOSBootSelectorMode(env: NodeJS.ProcessEnv = process.env): boolean {
  return env.CLOUDOS_UI_MODE === "boot-selector";
}

export function createCloudOSWindowOptions(preloadPath: string): Electron.BrowserWindowConstructorOptions {
  return {
    show: false,
    frame: false,
    fullscreen: true,
    kiosk: true,
    resizable: false,
    closable: false,
    autoHideMenuBar: true,
    webPreferences: {
      preload: preloadPath,
      contextIsolation: true,
      sandbox: true,
      nodeIntegration: false,
      additionalArguments: ["--cloudos-ui-mode=boot-selector"]
    }
  };
}

export function isAllowedCloudOSNavigation(url: string): boolean {
  return url === rendererUrl || url.startsWith(`${rendererUrl}#`);
}

function hasTrustedRenderer(event: Electron.IpcMainInvokeEvent): boolean {
  try {
    const document = bootRenderers.get(event.sender);
    if (!document || document.navigating || event.sender.isDestroyed()) return false;
    const frame = event.senderFrame;
    if (!frame || frame.detached !== false || frame !== event.sender.mainFrame || !isAllowedCloudOSNavigation(frame.url)) return false;
    const generation = requestGenerations.get(event);
    if (generation !== undefined) return generation === document.generation;
    requestGenerations.set(event, document.generation);
    return true;
  } catch {
    return false;
  }
}

function untrustedRenderer(): CloudOSOperationFailure {
  return { ok: false, errorCode: "untrusted-renderer", message: "此 CloudOS 操作只允许从本机选单发起。" };
}

function layerConfirmation(event: Electron.IpcMainInvokeEvent, sameDocument: () => boolean) {
  return async (request: CloudOSLayerRequest & { version: string }, newVersion: string | undefined): Promise<CloudOSOperationFailure | undefined> => {
    if (!sameDocument()) return untrustedRenderer();
    const title = newVersion ? "发布新版本" : "重置角色差分层";
    const effect = newVersion ? `将管理员差分层发布为新版本：${newVersion}` : "所选角色的差分磁盘修改将被丢弃。";
    const options: Electron.MessageBoxOptions = {
      type: "warning",
      title,
      message: `确认${title}？`,
      detail: `系统：${request.systemId}\n版本：${request.version}\n角色：${request.role}\n${effect}\n不会覆盖物理磁盘或重启。`,
      buttons: ["取消", title],
      defaultId: 0,
      cancelId: 0
    };
    try {
      const parent = BrowserWindow.fromWebContents(event.sender);
      const { response } = parent ? await dialog.showMessageBox(parent, options) : await dialog.showMessageBox(options);
      if (!sameDocument()) return untrustedRenderer();
      if (response !== 1) return { ok: false, errorCode: "cancelled", message: `已取消${title}。` };
    } catch {
      return { ok: false, errorCode: "confirmation-unavailable", message: "无法显示系统确认对话框，未执行操作。" };
    }
  };
}

export function registerCloudOSIpcHandlers(): void {
  function handle(channel: string, handler: (event: Electron.IpcMainInvokeEvent, ...args: unknown[]) => unknown) {
    ipcMain.handle(channel, (event, ...args) => hasTrustedRenderer(event) ? handler(event, ...args) : untrustedRenderer());
  }

  const withoutPendingBoot = registerCloudOSBootIpcHandlers(
    hasTrustedRenderer, hasTrustedRenderer, (event) => bootRenderers.get(event.sender)?.generation, adminAuth
  );
  function write<Result>(event: Electron.IpcMainInvokeEvent, operation: () => Promise<Result>) {
    return withoutPendingBoot(async () => hasTrustedRenderer(event) ? operation() : untrustedRenderer());
  }
  function requireAdmin(event: Electron.IpcMainInvokeEvent): CloudOSOperationFailure | undefined {
    return adminAuth.isAuthenticated(event) ? undefined : { ok: false, errorCode: "admin-auth-required", message: "此操作需要先使用管理员密码登录。" };
  }

  handle(CLOUDOS_ADMIN_AUTH_CHANNELS.login, (event, ...args) => {
    if (args.length !== 1) return { ok: false, authenticated: false, message: "管理员登录请求无效。" };
    return adminAuth.login(event, args[0]);
  });
  handle(CLOUDOS_ADMIN_AUTH_CHANNELS.status, (_event, ...args) =>
    args.length === 0 ? adminAuth.status(_event) : { ok: false, authenticated: false, message: "管理员状态请求无效。" });
  handle(CLOUDOS_ADMIN_AUTH_CHANNELS.logout, (event, ...args) =>
    args.length === 0 ? adminAuth.logout(event) : { ok: false, authenticated: false, message: "退出管理员请求无效。" });

  handle(CLOUDOS_IPC_CHANNELS.discover, () => cloudOSRuntime.discover());
  handle(CLOUDOS_IPC_CHANNELS.importSystem, async (event) => {
    const denied = requireAdmin(event);
    if (denied) return denied;
    const options: Electron.OpenDialogOptions = {
      properties: ["openFile"],
      filters: [{ name: "QCOW2 镜像", extensions: ["qcow2", "qcow"] }]
    };
    const parent = BrowserWindow.fromWebContents(event.sender);
    const selected = parent ? await dialog.showOpenDialog(parent, options) : await dialog.showOpenDialog(options);
    if (!hasTrustedRenderer(event)) return untrustedRenderer();
    if (selected.canceled || selected.filePaths.length === 0) {
      return { ok: false, errorCode: "cancelled", message: "已取消导入" };
    }
    return write(event, () => cloudOSRuntime.importSystem(selected.filePaths[0]));
  });
  handle(CLOUDOS_IPC_CHANNELS.listImportMedia, (_event, ...args) =>
    args.length === 0 ? cloudOSRuntime.listImportMedia() : invalidImportMediaRequest());
  handle(CLOUDOS_IPC_CHANNELS.browseImportMedia, (_event, ...args) =>
    args.length === 2 ? cloudOSRuntime.browseImportMedia(args[0], args[1]) : invalidImportMediaRequest());
  handle(CLOUDOS_IPC_CHANNELS.importMediaImage, (event, ...args) =>
    args.length !== 2 ? invalidImportMediaRequest() : requireAdmin(event) ?? write(event, () => cloudOSRuntime.importMediaImage(args[0], args[1])));
  handle(CLOUDOS_IPC_CHANNELS.layerList, (_event, ...args) =>
    args.length === 1 ? runCloudOSLayerCommand("layer-list", args[0]) : invalidLayerRequest());
  for (const [channel, command] of [[CLOUDOS_IPC_CHANNELS.layerPrepare, "layer-prepare"],
    [CLOUDOS_IPC_CHANNELS.layerPublish, "layer-publish"], [CLOUDOS_IPC_CHANNELS.layerReset, "layer-reset"]] as const) {
    handle(channel, (event, ...args) => {
      const denied = requireAdmin(event);
      if (denied) return denied;
      const legacyArgs = command !== "layer-prepare" && args.length === 2 && typeof args[1] === "string" && args[1].length <= 1024;
      if (args.length !== 1 && !legacyArgs) return invalidLayerRequest();
      return write(event, () => runCloudOSLayerCommand(command, args[0], layerConfirmation(event, () => hasTrustedRenderer(event))));
    });
  }
  handle(CLOUDOS_IPC_CHANNELS.layerBootPlan, (_event, ...args) =>
    args.length === 1 ? runCloudOSLayerCommand("layer-boot-plan", args[0]) : invalidLayerRequest());
  handle(CLOUDOS_IPC_CHANNELS.collectDiagnostics, () => cloudOSRuntime.collectDiagnostics());
  handle(OPEN_DEVELOPER_CHANNEL, async (_event, ...args) => {
    if (args.length !== 1 || !isDeveloperURL(args[0])) {
      return { ok: false, errorCode: "invalid-request", message: "不支持的外部链接。" };
    }
    await shell.openExternal(args[0]);
    return { ok: true };
  });
  handle(CLOUDOS_IPC_CHANNELS.shutdown, (event) => requireAdmin(event) ?? write(event, () => cloudOSRuntime.shutdown()));
}

function createWindow(): void {
  if (!isCloudOSBootSelectorMode()) return;
  const win = new BrowserWindow(createCloudOSWindowOptions(join(__dirname, "../preload/index.js")));

  const document = { generation: 0, navigating: true };
  bootRenderers.set(win.webContents, document);
  const invalidate = () => {
    document.generation++;
    document.navigating = true;
  };
  win.webContents.on("did-start-navigation", (event, _url, isInPlace, isMainFrame) => {
    if ((event.isMainFrame ?? isMainFrame) && !(event.isSameDocument ?? isInPlace)) invalidate();
  });
  win.webContents.on("did-navigate", () => { document.navigating = false; });
  win.webContents.on("render-process-gone", invalidate);

  win.on("ready-to-show", () => win.show());
  win.webContents.on("will-frame-navigate", (event) => {
    if (!event.isMainFrame || !isAllowedCloudOSNavigation(event.url)) event.preventDefault();
  });
  win.webContents.setWindowOpenHandler(() => ({ action: "deny" }));
  win.loadFile(rendererPath);
}

app.whenReady().then(() => {
  if (!isCloudOSBootSelectorMode()) return app.quit();
  registerCloudOSIpcHandlers();
  createWindow();
});

app.on("window-all-closed", () => {
  if (process.platform !== "darwin") {
    app.quit();
  }
});

app.on("activate", () => {
  if (BrowserWindow.getAllWindows().length === 0) {
    createWindow();
  }
});
