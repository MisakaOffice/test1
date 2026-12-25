import { ipcMain } from "electron";
import { CLOUDOS_DESKTOP_IMAGE_ACTIONS } from "../../src/adapters/confirmation-text";
import { canRunCloudOSDesktopImage, cloudOSDesktopImageStartsWindows, cloudOSImageUpdateSource, cloudOSPendingRollbackId, isPersistentImageOperation, matchesPersistentImageResult, samePublishedImage } from "../../src/contracts/simple-types";
import type { CloudOSOperationFailure } from "../../src/contracts/types";
import { CLOUDOS_DESKTOP_IPC_CHANNELS, CLOUDOS_DESKTOP_RESTORE_PROGRESS_CHANNEL, CLOUDOS_DESKTOP_SNAPSHOT_PROGRESS_CHANNEL } from "../cloudos-ipc";
import { DESKTOP_COMMANDS, invalidDesktopResponse, parseDesktopRequest, unsupportedDesktopRuntime } from "./cloudos-desktop-protocol";
import { runCloudOSDesktopCommand } from "./cloudos-runtime";

type InvokeEvent = Electron.IpcMainInvokeEvent;

export interface DesktopAuthorization {
  isTrustedRenderer: (event: InvokeEvent) => boolean;
  isAdminAuthenticated?: (event: InvokeEvent) => boolean;
  documentGeneration: (event: InvokeEvent) => number | undefined;
  untrusted: () => CloudOSOperationFailure;
  adminRequired?: () => CloudOSOperationFailure;
  confirm: (event: InvokeEvent, title: string, detail: string) => Promise<CloudOSOperationFailure | undefined>;
  withoutPendingBoot: <Result>(operation: () => Promise<Result>) => Promise<Result | CloudOSOperationFailure>;
  markBootRequested: () => void;
}

const legacyDesktopUnavailable: CloudOSOperationFailure = {
  ok: false, errorCode: "versioned-baseline", message: "此系统使用已发布还原点，请在「映像管理」中操作。"
};

export function registerCloudOSDesktopIpcHandlers(authorization: DesktopAuthorization): void {
  const { isTrustedRenderer, documentGeneration, untrusted, confirm, withoutPendingBoot, markBootRequested } = authorization;
  const isAdminAuthenticated = authorization.isAdminAuthenticated ?? (() => true);
  const adminRequired = authorization.adminRequired ?? (() => ({ ok: false, errorCode: "admin-auth-required", message: "请先使用管理员密码登录。" }));
  for (const command of DESKTOP_COMMANDS) {
    ipcMain.handle(CLOUDOS_DESKTOP_IPC_CHANNELS[command], async (event, ...args: unknown[]) => {
      if (!isTrustedRenderer(event)) return untrusted();
      const hasProgressId = (command === "desktop-start" && args.length === 2) ||
        ((command === "desktop-create" || command === "desktop-rollback") && args.length === 3);
      const progressId = hasProgressId ? args.pop() : undefined;
      const request = parseDesktopRequest(command, args);
      if (!request || (hasProgressId && (typeof progressId !== "number" || !Number.isSafeInteger(progressId) || progressId <= 0))) {
        return { ok: false, errorCode: "invalid-request", message: "CloudOS 桌面操作参数无效。" };
      }
      if (process.platform !== "linux") return unsupportedDesktopRuntime;
      if (request.command === "desktop-status") return runCloudOSDesktopCommand(request);
      if (!isAdminAuthenticated(event)) return adminRequired();

      const frame = event.senderFrame;
      const generation = documentGeneration(event);
      const sameDocument = () => isTrustedRenderer(event) && event.senderFrame === frame && documentGeneration(event) === generation;
      return withoutPendingBoot(async () => {
        if (request.command === "desktop-image") {
          const current = await runCloudOSDesktopCommand({ command: "desktop-status", systemId: request.systemId });
          if (!sameDocument()) return untrusted();
          if (!current.ok) return current;
          const { imageUpdates } = current;
          if (!imageUpdates) return unsupportedDesktopRuntime;
          const { operation } = request;
          if (!canRunCloudOSDesktopImage(imageUpdates, operation, current.mode)) {
            return { ok: false, errorCode: "image-operation-unavailable", message: "映像状态已变化，请重新检查后再试。" };
          }
          const bootsWindows = cloudOSDesktopImageStartsWindows(operation);
          if (operation !== "resume") {
            const effect = {
              update: `将从 ${cloudOSImageUpdateSource(imageUpdates)} 创建独立更新草稿，并重启进入 Windows；不会立即更改普通启动的默认槽位。`,
              publish: "脱机验证通过后，草稿将成为最新 V1，并设为默认启动；V0 保持不变。",
              discard: "草稿中的更改将丢失，当前已发布还原点保持不变。",
              "persist-publish": "将把不还原期间的 C: 更改合并到新 V1，设为默认启动并切回还原模式。V0 保持不变。",
              "persist-discard": `不还原期间的 C: 更改将永久丢失，无法撤销。将切回还原模式，默认还原点仍为 ${imageUpdates.version}。`,
              rollback: `普通启动将从 ${imageUpdates.version} 改为 ${imageUpdates.previous}；不会删除已发布槽位。`,
              reclaim: "将删除未被任何还原点引用的残留子盘文件；不会改动 V0、已发布还原点或默认启动。",
              "compact-base": "将把 V0 母盘重写为动态（稀疏）VHDX，丢弃全零与 NTFS 空闲块；内容、子盘链与默认启动不变。过程需要临时空间，耗时数分钟，请勿断电。",
              "compact-base-rollback": "将把 V0 母盘恢复为压缩前的固定格式文件；仅在旧母盘尚未回收时可用。"
            }[operation];
            const title = operation === "rollback" ? `切换到 ${imageUpdates.previous}` : CLOUDOS_DESKTOP_IMAGE_ACTIONS[operation];
            const denied = await confirm(event, title, [
              `系统：${request.systemId}`, `当前还原点：${imageUpdates.version}`, effect,
              bootsWindows ? "个人数据盘不受影响。" : "不会重启或改动个人数据盘。"
            ].join("\n"));
            if (!sameDocument()) return untrusted();
            if (denied) return denied;
          }
          const result = await runCloudOSDesktopCommand(request);
          if (result.ok && isPersistentImageOperation(operation) && !matchesPersistentImageResult(imageUpdates, operation, result)) return invalidDesktopResponse;
          if (bootsWindows && result.ok) markBootRequested();
          return result;
        }

        if ("snapshotId" in request) {
          const current = await runCloudOSDesktopCommand({ command: "desktop-status", systemId: request.systemId });
          if (!sameDocument()) return untrusted();
          if (!current.ok) return current;
          if (current.imageUpdates) {
            if (request.command !== "desktop-mode" || request.snapshotId !== current.factoryBaseline?.id) return legacyDesktopUnavailable;
            if (current.imageUpdates.persistent) return { ok: false, errorCode: "image-operation-unavailable", message: "请先选择保存或放弃不还原期间的更改。" };
            const result = await runCloudOSDesktopCommand(request);
            if (result.ok && (!result.imageUpdates || result.imageUpdates.draft !== current.imageUpdates.draft ||
              !samePublishedImage(current.imageUpdates, result.imageUpdates))) return invalidDesktopResponse;
            return result;
          }
          const settingBaseline = request.command === "desktop-mode";
          const factory = settingBaseline && current.factoryBaseline?.id === request.snapshotId ? current.factoryBaseline : undefined;
          const point = factory ?? current.snapshots.find(({ id }) => id === request.snapshotId);
          if (!point) return { ok: false, errorCode: "snapshot-not-found", message: "此系统没有所选还原项，请重新检查。" };
          if (factory && !current.ready) {
            return { ok: false, errorCode: "factory-baseline-unavailable", message: current.reason?.trim() || "根还原点暂不可用，请重新检查。" };
          }
          if (!factory && !current.canSnapshot && (settingBaseline || cloudOSPendingRollbackId(current) !== request.snapshotId)) {
            return { ok: false, errorCode: "snapshot-blocked", message: current.reason?.trim() || "无法确认 C: 的快照条件，请重新检查。" };
          }
          if (settingBaseline && current.mode === "restore" && current.baseline === request.snapshotId) return current;
          const title = settingBaseline ? "设置启动时还原" : "手动回滚 C: 快照";
          const effect = factory
            ? "以后从 CloudOS 启动时，C: 将还原到根还原点，之后的 C: 修改会丢失。现在不会还原或重启。"
            : settingBaseline
              ? "以后从 CloudOS 启动时，C: 将还原到此快照，快照之后的 C: 修改会丢失。现在不会还原或重启。"
              : "现在将 C: 回滚到此快照，快照之后的 C: 修改会丢失。本操作不会启动或重启。";
          const denied = await confirm(event, title, [
            `系统：${request.systemId}`, `${factory ? "还原项" : "快照"}：${point.name}（${point.id}）`, effect, "不会改动 D: 个人数据盘。"
          ].join("\n"));
          if (!sameDocument()) return untrusted();
          if (denied) return denied;
        }

        const progressChannel = command === "desktop-create" ? CLOUDOS_DESKTOP_SNAPSHOT_PROGRESS_CHANNEL : CLOUDOS_DESKTOP_RESTORE_PROGRESS_CHANNEL;
        let deliverProgress = typeof progressId === "number";
        const result = await runCloudOSDesktopCommand(request, deliverProgress ? (progress) => {
          if (!deliverProgress) return;
          try {
            if (frame && sameDocument()) {
              frame.send(progressChannel, progressId, progress);
            } else {
              deliverProgress = false;
            }
          } catch {
            deliverProgress = false;
          }
        } : undefined);
        if (request.command === "desktop-start" && result.ok) markBootRequested();
        return result;
      });
    });
  }
}
