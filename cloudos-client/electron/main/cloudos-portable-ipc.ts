import { ipcMain } from "electron";
import { CLOUDOS_PORTABLE_ACTIONS, describePortableDevice, formatPortableSize } from "../../src/adapters/confirmation-text";
import type { CloudOSPortablePreview } from "../../src/contracts/portable-types";
import { cloudOSPublishedSlots } from "../../src/contracts/simple-types";
import type { CloudOSOperationFailure } from "../../src/contracts/types";
import { CLOUDOS_PORTABLE_IPC_CHANNELS } from "../cloudos-ipc";
import type { DesktopAuthorization } from "./cloudos-desktop-ipc";
import { unsupportedDesktopRuntime } from "./cloudos-desktop-protocol";
import { invalidPortableRequest, parsePortableRequest, PORTABLE_COMMANDS } from "./cloudos-portable-protocol";
import { runCloudOSDesktopCommand, runCloudOSPortableCommand } from "./cloudos-runtime";

type Authorization = Omit<DesktopAuthorization, "markBootRequested">;

interface PreviewSelection {
  frame: Electron.IpcMainInvokeEvent["senderFrame"];
  generation?: number;
  systemId: string;
  deviceId: string;
  file: string;
  preview?: CloudOSPortablePreview;
}

function failure(errorCode: string, message: string): CloudOSOperationFailure {
  return { ok: false, errorCode, message };
}

export function registerCloudOSPortableIpcHandlers(authorization: Authorization) {
  const { isTrustedRenderer, documentGeneration, untrusted, confirm, withoutPendingBoot } = authorization;
  const isAdminAuthenticated = authorization.isAdminAuthenticated ?? (() => true);
  const adminRequired = authorization.adminRequired ?? (() => ({ ok: false, errorCode: "admin-auth-required", message: "请先使用管理员密码登录。" }));
  const previews = new WeakMap<Electron.WebContents, PreviewSelection>();
  const previewRequired = failure("portable-preview-required", "请重新预览所选映像并确认安装影响。");
  let activeJob: { systemId: string; jobId: string } | undefined;

  for (const command of PORTABLE_COMMANDS) {
    ipcMain.handle(CLOUDOS_PORTABLE_IPC_CHANNELS[command], async (event, ...args: unknown[]) => {
      if (!isTrustedRenderer(event)) return untrusted();
      const request = parsePortableRequest(command, args);
      if (!request) return invalidPortableRequest;
      if (!isAdminAuthenticated(event)) return adminRequired();
      if (process.platform !== "linux") return unsupportedDesktopRuntime;
      const frame = event.senderFrame;
      const generation = documentGeneration(event);
      const sameDocument = () => isTrustedRenderer(event) && event.senderFrame === frame && documentGeneration(event) === generation;
      const { systemId } = request;

      if (request.command === "desktop-portable-devices" || request.command === "desktop-portable-list") {
        previews.delete(event.sender);
        const result = await runCloudOSPortableCommand(request);
        return sameDocument() ? result : untrusted();
      }
      if (request.command === "desktop-portable-preview") {
        const selection: PreviewSelection = { frame, generation, systemId, deviceId: request.deviceId, file: request.file };
        previews.set(event.sender, selection);
        const result = await runCloudOSPortableCommand(request);
        if (!sameDocument()) return untrusted();
        if (previews.get(event.sender) === selection && result.ok) selection.preview = result;
        return result;
      }
      if ("jobId" in request) {
        const result = await runCloudOSPortableCommand(request);
        if (result.ok && result.state !== "running" && activeJob?.systemId === systemId && activeJob.jobId === request.jobId) {
          activeJob = undefined;
        }
        return sameDocument() ? result : untrusted();
      }

      if (request.command !== "desktop-portable-import" && request.command !== "desktop-portable-export") return invalidPortableRequest;
      return withoutPendingBoot(async () => {
        const selection = previews.get(event.sender);
        const preview = selection?.preview;
        if (request.command === "desktop-portable-import" &&
          (!selection || selection.frame !== frame || selection.generation !== generation || selection.systemId !== systemId ||
            selection.deviceId !== request.deviceId || selection.file !== request.file || !preview?.canInstall || preview.token !== request.token)) {
          return previewRequired;
        }

        const current = await runCloudOSDesktopCommand({ command: "desktop-status", systemId });
        if (!sameDocument()) return untrusted();
        if (!current.ok) return current;
        const updates = current.imageUpdates;
        if (!updates || !current.ready) return failure("image-operation-unavailable", current.reason || "无法确认本机已发布映像，请重新检查。");
        const slots = cloudOSPublishedSlots(updates);
        if (request.command === "desktop-portable-import" && current.mode === "keep") {
          return failure("image-operation-unavailable", "请先切回还原模式，再重新预览并导入映像。");
        }
        if (request.command === "desktop-portable-import" && updates.draft) {
          return failure("portable-draft-present", "本机有未发布草稿，请处理草稿后重新预览，不能直接覆盖。");
        }

        const media = await runCloudOSPortableCommand({ command: "desktop-portable-devices", systemId });
        if (!sameDocument()) return untrusted();
        if (!media.ok) return media;
        const device = media.devices.find(({ id }) => id === request.deviceId);
        if (!device) return failure("portable-device-unavailable", "所选移动盘已断开或不可用。请重新连接并刷新设备。");

        let title: string;
        let detail: string[];
        if (request.command === "desktop-portable-import" && preview) {
          if (previews.get(event.sender) !== selection) return previewRequired;
          title = CLOUDOS_PORTABLE_ACTIONS.import;
          detail = [
            `来源：${describePortableDevice(device)} / ${request.file}`,
            `包内系统：${preview.systemId}；安装目标：本机 ${systemId}`,
            `安装后保留：${preview.slots.join("、")}；默认启动：${preview.defaultSlot}；映像大小：${formatPortableSize(preview.sizeBytes)}`,
            slots.includes("V1") && !preview.slots.includes("V1") ? "此映像包仅有 V0，导入将移除本机已发布的 V1。" :
              "导入将按预览结果更新本机已发布映像及默认启动选择。",
            "不会重启或改动个人数据盘。"
          ];
        } else {
          title = CLOUDOS_PORTABLE_ACTIONS.export;
          detail = [
            `来源系统：${systemId}；已发布槽位：${slots.join("、")}；默认启动：${updates.version}`,
            updates.persistent ? "不还原期间的更改不随映像导出。" : updates.draft ? "有未发布的更新草稿，草稿不随映像导出。" : "没有未发布的更新草稿。",
            `导出目标：${describePortableDevice(device)}`,
            "不包含个人数据盘或普通会话，不覆盖移动盘上的现有文件。"
          ];
        }
        const denied = await confirm(event, title, detail.join("\n"));
        if (!sameDocument()) return untrusted();
        if (denied) return denied;
        if (request.command === "desktop-portable-import") {
          if (previews.get(event.sender) !== selection) return previewRequired;
          previews.delete(event.sender);
        }
        const result = await runCloudOSPortableCommand(request);
        if (result.ok) activeJob = { systemId, jobId: result.jobId };
        return sameDocument() ? result : untrusted();
      });
    });
  }

  return function checkActiveTransfer(): Promise<CloudOSOperationFailure | undefined> | undefined {
    const job = activeJob;
    if (!job) return;
    return runCloudOSPortableCommand({ command: "desktop-portable-status", ...job }).then((result) => {
      if (activeJob !== job) return;
      if (result.ok && result.state !== "running") {
        activeJob = undefined;
        return;
      }
      return failure("portable-busy", result.ok ? "系统映像传输仍在进行，请等待任务结束。" : `未能确认系统映像传输已结束：${result.message}`);
    });
  };
}
