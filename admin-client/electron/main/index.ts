import { app, BrowserWindow, dialog, ipcMain, shell } from "electron";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { CLOUDOS_IPC_CHANNELS } from "../cloudos-ipc";
import type { CloudOSLayerRequest, CloudOSOperationFailure } from "../../src/cloudos/types";
import { cloudOSRuntime, invalidImportMediaRequest, invalidLayerRequest, runCloudOSLayerCommand } from "./cloudos-runtime";
import { registerCloudOSBootIpcHandlers } from "./cloudos-boot-ipc";

export { CLOUDOS_IPC_CHANNELS } from "../cloudos-ipc";
export { isAllowedCloudOSCommand } from "./cloudos-runtime";

const isDev = !app.isPackaged;
const rendererPath = join(__dirname, "../renderer/index.html");
const bootRenderers = new WeakMap<Electron.WebContents, { generation: number; navigating: boolean }>();

export function isCloudOSBootSelectorMode(env: NodeJS.ProcessEnv = process.env): boolean {
  return env.CLOUDOS_UI_MODE === "boot-selector";
}

export function createCloudOSWindowOptions(
  preloadPath: string,
  cloudOSMode: boolean
): Electron.BrowserWindowConstructorOptions {
  return cloudOSMode
    ? {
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
          nodeIntegration: false,
          additionalArguments: ["--cloudos-ui-mode=boot-selector"]
        }
      }
    : {
        width: 1360,
        height: 860,
        minWidth: 1120,
        minHeight: 720,
        show: false,
        autoHideMenuBar: true,
        resizable: true,
        closable: true,
        fullscreen: false,
        kiosk: false,
        webPreferences: {
          preload: preloadPath,
          contextIsolation: true,
          nodeIntegration: false,
          additionalArguments: ["--cloudos-ui-mode=admin"]
        }
      };
}

export function isAllowedCloudOSNavigation(
  url: string,
  cloudOSMode: boolean,
  rendererUrl?: string
): boolean {
  if (!cloudOSMode) return true;
  if (url.startsWith("file:")) return true;
  return Boolean(rendererUrl && url === rendererUrl);
}

function hasTrustedRenderer(event: Electron.IpcMainInvokeEvent): boolean {
  const frame = event.senderFrame;
  if (!frame || frame !== event.sender.mainFrame) return false;
  try {
    const actual = new URL(frame.url);
    const expected = new URL((isDev && process.env.ELECTRON_RENDERER_URL) || pathToFileURL(rendererPath));
    actual.hash = expected.hash = "";
    actual.search = expected.search = "";
    return actual.href === expected.href;
  } catch {
    return false;
  }
}

function hasTrustedDesktopRenderer(event: Electron.IpcMainInvokeEvent): boolean {
  const document = bootRenderers.get(event.sender);
  return !!document && !document.navigating && !event.sender.isDestroyed() &&
    event.senderFrame?.detached === false && hasTrustedRenderer(event);
}

function untrustedLayerRenderer(): CloudOSOperationFailure {
  return { ok: false, errorCode: "untrusted-renderer", message: "此 CloudOS 操作只允许从本机选单发起。" };
}

function layerConfirmation(event: Electron.IpcMainInvokeEvent, sameDocument: () => boolean) {
  return async (request: CloudOSLayerRequest & { version: string }, newVersion: string | undefined): Promise<CloudOSOperationFailure | undefined> => {
    if (!sameDocument()) return untrustedLayerRenderer();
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
      if (!sameDocument()) return untrustedLayerRenderer();
      if (response !== 1) return { ok: false, errorCode: "cancelled", message: `已取消${title}。` };
    } catch {
      return { ok: false, errorCode: "confirmation-unavailable", message: "无法显示系统确认对话框，未执行操作。" };
    }
  };
}

export function registerCloudOSIpcHandlers(): void {
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.discover, () => cloudOSRuntime.discover());
  const withoutPendingBoot = registerCloudOSBootIpcHandlers(
    hasTrustedRenderer, hasTrustedDesktopRenderer, (event) => bootRenderers.get(event.sender)?.generation
  );
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.importSystem, async (event) => {
    const options: Electron.OpenDialogOptions = {
      properties: ["openFile"],
      filters: [{ name: "QCOW2 镜像", extensions: ["qcow2", "qcow"] }]
    };
    const parent = BrowserWindow.fromWebContents(event.sender);
    const selected = parent ? await dialog.showOpenDialog(parent, options) : await dialog.showOpenDialog(options);
    if (selected.canceled || selected.filePaths.length === 0) {
      return { ok: false, errorCode: "cancelled", message: "已取消导入" };
    }
    return withoutPendingBoot(() => cloudOSRuntime.importSystem(selected.filePaths[0]));
  });
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.listImportMedia, (_event, ...args: unknown[]) =>
    args.length === 0 ? cloudOSRuntime.listImportMedia() : invalidImportMediaRequest());
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.browseImportMedia, (_event, ...args: unknown[]) =>
    args.length === 2 ? cloudOSRuntime.browseImportMedia(args[0], args[1]) : invalidImportMediaRequest());
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.importMediaImage, (_event, ...args: unknown[]) =>
    args.length === 2 ? withoutPendingBoot(() => cloudOSRuntime.importMediaImage(args[0], args[1])) : invalidImportMediaRequest());
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.layerList, (_event, ...args: unknown[]) =>
    args.length === 1 ? runCloudOSLayerCommand("layer-list", args[0]) : invalidLayerRequest());
  for (const [channel, command] of [[CLOUDOS_IPC_CHANNELS.layerPrepare, "layer-prepare"],
    [CLOUDOS_IPC_CHANNELS.layerPublish, "layer-publish"], [CLOUDOS_IPC_CHANNELS.layerReset, "layer-reset"]] as const) {
    ipcMain.handle(channel, (event, ...args: unknown[]) => {
      const frame = event.senderFrame;
      const document = bootRenderers.get(event.sender);
      const generation = document?.generation;
      const sameDocument = () => event.senderFrame === frame && !document?.navigating && document?.generation === generation && hasTrustedRenderer(event);
      if (!sameDocument()) return untrustedLayerRenderer();
      const legacyArgs = command !== "layer-prepare" && args.length === 2 && typeof args[1] === "string" && args[1].length <= 1024;
      if (args.length !== 1 && !legacyArgs) return invalidLayerRequest();
      return withoutPendingBoot(async () => sameDocument()
        ? runCloudOSLayerCommand(command, args[0], layerConfirmation(event, sameDocument)) : untrustedLayerRenderer());
    });
  }
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.layerBootPlan, (_event, ...args: unknown[]) =>
    args.length === 1 ? runCloudOSLayerCommand("layer-boot-plan", args[0]) : invalidLayerRequest());
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.collectDiagnostics, () => cloudOSRuntime.collectDiagnostics());
  ipcMain.handle(CLOUDOS_IPC_CHANNELS.shutdown, () => withoutPendingBoot(() => cloudOSRuntime.shutdown()));
}

function createWindow(): void {
  const cloudOSMode = isCloudOSBootSelectorMode();
  const rendererUrl = isDev ? process.env.ELECTRON_RENDERER_URL : undefined;
  const win = new BrowserWindow({
    ...createCloudOSWindowOptions(join(__dirname, "../preload/index.js"), cloudOSMode)
  });

  if (cloudOSMode) {
    const document = { generation: 0, navigating: false };
    bootRenderers.set(win.webContents, document);
    win.webContents.on("did-start-navigation", (event, _url, isInPlace, isMainFrame) => {
      if ((event.isMainFrame ?? isMainFrame) && !(event.isSameDocument ?? isInPlace)) {
        document.generation++;
        document.navigating = true;
      }
    });
    win.webContents.on("did-navigate", () => { document.navigating = false; });
    win.webContents.on("render-process-gone", () => {
      document.generation++;
      document.navigating = true;
    });
  }

  win.on("ready-to-show", () => win.show());
  win.webContents.on("will-navigate", (event, url) => {
    if (!isAllowedCloudOSNavigation(url, cloudOSMode, rendererUrl)) {
      event.preventDefault();
    }
  });
  win.webContents.setWindowOpenHandler(({ url }) => {
    if (!cloudOSMode) shell.openExternal(url);
    return { action: "deny" };
  });

  if (rendererUrl) {
    win.loadURL(rendererUrl);
  } else {
    win.loadFile(rendererPath);
  }
}

app.whenReady().then(() => {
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
