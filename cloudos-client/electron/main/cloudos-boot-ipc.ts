import { BrowserWindow, dialog, ipcMain } from "electron";
import { CLOUDOS_IPC_CHANNELS as channels } from "../cloudos-ipc";
import { isCloudOSNativeDiskGb, isCloudOSNativeSizeGib } from "../../src/contracts/native-types";
import type { CloudOSNativeSelection, CloudOSNativeStatus } from "../../src/contracts/native-types";
import type { CloudOSOperationFailure } from "../../src/contracts/types";
import { cloudOSNativeRuntime, cloudOSRuntime, invalidNativeRequest, parseNativeExport, parseNativeSelection } from "./cloudos-runtime";
import { registerCloudOSDesktopIpcHandlers } from "./cloudos-desktop-ipc";
import { registerCloudOSPortableIpcHandlers } from "./cloudos-portable-ipc";
import { registerCloudOSLanIpcHandlers } from "./cloudos-lan-ipc";
import { maintenanceInput, maintenanceMutations, maintenanceRun } from "./cloudos-maintenance";
import { maintenanceRequiresAdmin, type adminAuth as defaultAdminAuthType } from "./cloudos-admin-auth";

type InvokeEvent = Electron.IpcMainInvokeEvent;
type NativeAction = "nativePrepare" | "nativeStart" | "nativeReset" | "nativeSnapshot" | "nativePublish";
type LegacyAction = "materialize" | "restoreSnapshot";

const rebootWindowMs = 120_000;
const actionDetails = {
  nativePrepare: ["准备原生桌面", "准备本机 NTFS 上的系统缓存，不会启动或创建数据盘。"],
  nativeStart: ["安排原生启动", "只安排下一次引导，不会创建数据盘或重启。若终端启用了访客自动还原，访客 C: 会在启动前重置。"],
  nativeReset: ["还原原生系统", "所选 C: 的未保存修改将被丢弃；保留个人数据盘，不会覆盖物理磁盘。"],
  nativeSnapshot: ["新增原生快照", "需要匹配且受信任的 WinPE 导出交接；不包含个人数据盘，也不切换默认版本。"],
  nativePublish: ["发布原生版本", "需要匹配且受信任的 WinPE 导出交接；发布会更新默认版本，不包含个人数据盘。"]
} as const;

function failure(errorCode: string, message: string): CloudOSOperationFailure {
  return { ok: false, errorCode, message };
}

function resolveSelection(request: CloudOSNativeSelection, status: CloudOSNativeStatus): CloudOSNativeSelection {
  return {
    ...request,
    ...(status.version ? { version: status.version } : {}),
    ...(status.role ? { role: status.role } : {})
  };
}

function describeSelection(request: CloudOSNativeSelection): string {
  return `系统：${request.systemId}\n版本：${request.version ?? "当前版本"}\n角色：${request.role ?? "运行时默认角色"}`;
}

export function registerCloudOSBootIpcHandlers(
  isTrustedRenderer: (event: InvokeEvent) => boolean,
  isTrustedDesktopRenderer: (event: InvokeEvent) => boolean,
  documentGeneration: (event: InvokeEvent) => number | undefined,
  adminAuth?: Pick<typeof defaultAdminAuthType, "isAuthenticated">
) {
  const isAdminAuthenticated = (event: InvokeEvent) => adminAuth?.isAuthenticated(event) ?? false;
  const adminRequired = (): CloudOSOperationFailure => failure("admin-auth-required", "此操作需要先使用管理员密码登录。");
  const userSelections = new WeakMap<InvokeEvent["sender"], { frame: InvokeEvent["senderFrame"]; request: CloudOSNativeSelection }>();
  let writing = false;
  let scheduledBoot: { sender: InvokeEvent["sender"]; frame: InvokeEvent["senderFrame"]; expires: number; detail: string } | undefined;
  let desktopBootRequested = false;

  const untrusted = () => failure("untrusted-renderer", "此 CloudOS 操作只允许从本机选单发起。");
  const dataUnavailable = () => failure("native-data-unavailable", "当前终端未绑定个人盘、个人盘已存在或状态不可用。请刷新用户角色状态。");

  function handle<Result>(channel: string, handler: (event: InvokeEvent, args: unknown[]) => Result): void {
    ipcMain.handle(channel, (event, ...args: unknown[]) => isTrustedRenderer(event) ? handler(event, args) : untrusted());
  }

  async function withWrite<Result>(operation: () => Promise<Result>): Promise<Result | CloudOSOperationFailure> {
    if (writing) return failure("native-busy", "正在处理另一项启动或磁盘操作，请稍后重试。");
    writing = true;
    try {
      return await operation();
    } finally {
      writing = false;
    }
  }

  function withoutPendingBoot<Result>(operation: () => Promise<Result>, lanOperation = false): Promise<Result | CloudOSOperationFailure> {
    return withWrite(async () => {
      if (desktopBootRequested) return failure("boot-next-pending", "已提交启动请求，请先确认本机状态，不要重复操作。");
      if (scheduledBoot) return failure("boot-next-pending", "已经安排一次性引导，请先处理重启确认。不会覆盖已安排的引导项。");
      const lanBlocked = !lanOperation && checkActiveLan();
      if (lanBlocked) return lanBlocked;
      const activeTransfer = checkActiveTransfer();
      if (activeTransfer) {
        const blocked = await activeTransfer;
        if (blocked) return blocked;
      }
      return operation();
    });
  }

  async function confirm(event: InvokeEvent, title: string, detail: string): Promise<CloudOSOperationFailure | undefined> {
    if (!isTrustedRenderer(event)) return untrusted();
    const frame = event.senderFrame;
    const options: Electron.MessageBoxOptions = {
      type: "warning", title, message: `确认${title}？`, detail,
      buttons: ["取消", title], defaultId: 0, cancelId: 0, noLink: true
    };
    const parent = BrowserWindow.fromWebContents(event.sender);
    try {
      const { response } = parent ? await dialog.showMessageBox(parent, options) : await dialog.showMessageBox(options);
      if (event.senderFrame !== frame || !isTrustedRenderer(event)) return untrusted();
      if (response !== 1) return failure("cancelled", `已取消${title}。`);
    } catch {
      return failure("confirmation-unavailable", "无法显示系统确认对话框，未执行操作。");
    }
  }

  function armReboot(event: InvokeEvent, detail: string): void {
    if (isTrustedRenderer(event)) {
      scheduledBoot = { sender: event.sender, frame: event.senderFrame, detail, expires: Date.now() + rebootWindowMs };
    }
  }

  const desktopAuthorization = { isTrustedRenderer: isTrustedDesktopRenderer, isAdminAuthenticated, documentGeneration, untrusted, adminRequired, confirm, withoutPendingBoot };
  const checkActiveTransfer = registerCloudOSPortableIpcHandlers(desktopAuthorization);
  ipcMain.handle("cloudos:maintenance", async (event, operation, args) => {
    if (!isTrustedDesktopRenderer(event)) return untrusted();
    const input = maintenanceInput(operation, args);
    if (typeof operation !== "string" || input === undefined) return failure("invalid-request", "维护请求无效。");
    if (maintenanceRequiresAdmin(operation) && !isAdminAuthenticated(event)) return adminRequired();
    if (!maintenanceMutations.has(operation)) return maintenanceRun(operation, input);
    const frame = event.senderFrame;
    const generation = documentGeneration(event);
    let dispatched = false;
    const reply = await withoutPendingBoot(async () => {
      if (!isTrustedDesktopRenderer(event) || event.senderFrame !== frame || documentGeneration(event) !== generation) return untrusted();
      if (operation !== "pool-p3-start") return maintenanceRun(operation, input);
      dispatched = true;
      desktopBootRequested = true;
      const result = await maintenanceRun(operation, input);
      if (!result.ok && result.errorCode === "p3-not-submitted") desktopBootRequested = false;
      return result;
    });
    if (operation === "pool-p3-start" && !dispatched && !desktopBootRequested && !scheduledBoot && !reply.ok && reply.errorCode !== "untrusted-renderer") return failure("p3-not-submitted", reply.message);
    return reply;
  });
  const checkActiveLan = registerCloudOSLanIpcHandlers({ ...desktopAuthorization, withoutPendingBoot: (operation) => withoutPendingBoot(operation, true) });
  registerCloudOSDesktopIpcHandlers({ ...desktopAuthorization, markBootRequested: () => { desktopBootRequested = true; } });

  handle(channels.nativeLayout, (_event, args) => {
    const diskGb = args[0] === undefined ? 128 : args[0];
    return args.length <= 1 && isCloudOSNativeDiskGb(diskGb) ? cloudOSNativeRuntime.nativeLayout(diskGb) : invalidNativeRequest();
  });

  handle(channels.nativeStatus, async (event, args) => {
    const request = args.length === 1 ? parseNativeSelection(args[0]) : undefined;
    if (!request) return invalidNativeRequest();
    const frame = event.senderFrame;
    userSelections.delete(event.sender);
    const result = await cloudOSNativeRuntime.nativeStatus(request);
    if (result.ok && event.senderFrame === frame && isTrustedRenderer(event)) {
      const resolved = resolveSelection(request, result);
      if (resolved.role === "user") userSelections.set(event.sender, { frame, request: resolved });
    }
    return result;
  });

  function handleNativeAction(action: NativeAction): void {
    handle(channels[action], (event, args) => {
      if (!isAdminAuthenticated(event)) return adminRequired();
      if (args.length !== 1) return invalidNativeRequest();
      const exporting = action === "nativeSnapshot" || action === "nativePublish";
      const exportRequest = exporting ? parseNativeExport(args[0]) : undefined;
      const request = exporting ? exportRequest : parseNativeSelection(args[0]);
      if (!request) return invalidNativeRequest();
      const frame = event.senderFrame;
      const generation = documentGeneration(event);
      const sameDocument = () => isTrustedRenderer(event) && event.senderFrame === frame && documentGeneration(event) === generation;

      return withoutPendingBoot(async () => {
        if (!sameDocument()) return untrusted();
        let selected = request;
        if (action === "nativeStart" || (action === "nativeReset" && !request.version)) {
          const current = await cloudOSNativeRuntime.nativeStatus(request);
          if (!current.ok) return current;
          if (action === "nativeStart" && !current.ready) return failure("native-not-ready", current.reason || "原生启动条件尚未通过核验。");
          selected = resolveSelection(request, current);
        }
        if (!sameDocument()) return untrusted();
        if (action === "nativeReset" && !selected.version) {
          return failure("native-version-required", "无法确认要还原的版本，请先明确选择一个版本。");
        }

        const [title, effect] = actionDetails[action];
        const name = exportRequest ? `\n新标识：${exportRequest.name}` : "";
        const denied = await confirm(event, title, `${describeSelection(selected)}${name}\n${effect}`);
        if (!sameDocument()) return untrusted();
        if (denied) return denied;
        if (action === "nativeSnapshot" || action === "nativePublish") {
          return exportRequest ? cloudOSNativeRuntime[action](exportRequest) : invalidNativeRequest();
        }
        const result = await cloudOSNativeRuntime[action](selected);
        if (action === "nativeStart" && result.ok && result.ready && result.boot_next) {
          armReboot(event, describeSelection(selected));
        }
        return result;
      });
    });
  }

  for (const action of ["nativePrepare", "nativeStart", "nativeReset", "nativeSnapshot", "nativePublish"] as const) {
    handleNativeAction(action);
  }

  handle(channels.nativeDataCreate, (event, args) => {
    if (!isAdminAuthenticated(event)) return adminRequired();
    const [sizeGib] = args;
    if (args.length !== 1 || !isCloudOSNativeSizeGib(sizeGib)) return invalidNativeRequest();
    const previous = userSelections.get(event.sender);
    if (!previous || previous.frame !== event.senderFrame) return dataUnavailable();

    return withoutPendingBoot(async () => {
      const current = await cloudOSNativeRuntime.nativeStatus(previous.request);
      if (!current.ok) return current;
      if (current.data_state !== "not-created" || userSelections.get(event.sender) !== previous) return dataUnavailable();
      const denied = await confirm(event, "创建我的数据盘", [
        `目标容量：${sizeGib} GiB（虚拟磁盘容量上限，实际能否创建由终端核验）。`,
        "文件系统：NTFS，仅格式化新建 VHDX 内的数据卷，用于保存个人文件。",
        "仅为本机绑定用户创建；Windows 登录核验通过且 D: 空闲时才挂载为 D:。",
        "不重新分区或格式化物理磁盘，不会启动或还原系统。"
      ].join("\n"));
      if (denied) return denied;
      if (userSelections.get(event.sender) !== previous) return dataUnavailable();
      return cloudOSNativeRuntime.nativeDataCreate(sizeGib);
    });
  });

  function handleLegacyAction(action: LegacyAction): void {
    handle(channels[action], (event, args) => {
      if (!isAdminAuthenticated(event)) return adminRequired();
      if (args.length !== 1) return failure("invalid-request", "整盘操作参数无效。");
      const payload = args[0] as Record<string, unknown> | undefined;
      if (payload?.dryRun !== false) {
        return action === "restoreSnapshot" ? withoutPendingBoot(() => cloudOSRuntime[action](payload)) : cloudOSRuntime[action](payload);
      }
      if (payload.allowDestructive !== true || payload.destructiveAcknowledged !== true) {
        return failure("disk-confirmation-required", "必须确认目标磁盘可以被覆盖。");
      }

      return withoutPendingBoot(async () => {
        const result = await cloudOSRuntime[action](payload);
        if (result.ok && result.boot_entry?.boot_next === true) {
          armReboot(event, "旧版整盘操作已安排下一次启动。");
        }
        return result;
      });
    });
  }

  handleLegacyAction("materialize");
  handleLegacyAction("restoreSnapshot");

  handle(channels.reboot, (event, args) => {
    if (args.length !== 0) return failure("invalid-request", "重启操作不接受额外参数。");
    if (!isAdminAuthenticated(event)) return adminRequired();
    return withWrite(async () => {
      const boot = scheduledBoot;
      const noBoot = () => failure("boot-next-not-armed", "没有有效的一次性启动确认，请重新安排启动。");
      const pendingWarning = "固件的一次性 BootNext 未清除。请勿直接关机或重启，除非希望使用该引导项。";
      if (!boot || boot.sender !== event.sender || boot.frame !== event.senderFrame) return noBoot();
      scheduledBoot = undefined;
      if (boot.expires < Date.now()) return failure("boot-next-not-armed", `重启确认已过期；${pendingWarning}`);
      const denied = await confirm(event, "立即重启", `${boot.detail}\n下次启动将使用刚安排的一次性引导项。`);
      if (denied) return { ...denied, message: `${denied.message} ${pendingWarning}` };
      if (boot.expires < Date.now()) return failure("boot-next-not-armed", `重启确认已过期；${pendingWarning}`);
      const result = await cloudOSRuntime.reboot();
      return result.ok ? result : { ...result, message: `${result.message} ${pendingWarning}` };
    });
  });

  return withoutPendingBoot;
}
