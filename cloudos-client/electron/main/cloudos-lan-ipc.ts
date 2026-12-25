import { ipcMain } from "electron";
import { canDiscardLanStaging, canRegisterLanReference, isLanTransferAction } from "../../src/contracts/lan-types";
import { formatLanAction, formatLanEstimate, formatLanRevision } from "../../src/adapters/confirmation-text";
import type { CloudOSLanRequests, CloudOSLanSnapshot, CloudOSLanVerb } from "../../src/contracts/lan-types";
import { CLOUDOS_LAN_IPC_CHANNELS } from "../cloudos-ipc";
import type { DesktopAuthorization } from "./cloudos-desktop-ipc";
import { runCloudOSLan, validLanRequest } from "./cloudos-lan-runtime";

const invalid = { ok: false, errorCode: "invalid-request", message: "局域网同传请求参数无效。" } as const;
const previewRequired = { ok: false, errorCode: "lan-preview-required", message: "同传预览已变化或不可用，请重新核对。" } as const;
const busy = { ok: false, errorCode: "lan-busy", message: "正在处理另一项局域网同传操作。" } as const;

function sendPreview(snapshot: CloudOSLanSnapshot, { peers, topology }: CloudOSLanRequests["send"]) {
  if (snapshot.role !== "sender") return;
  const targets = peers.map((id) => snapshot.peers.find((peer) => peer.id === id));
  if (!targets.every((peer) => peer !== undefined) || !targets.every(({ action }) => isLanTransferAction(action))) return;
  const details = targets.map(({ name, ip, revision, action, behind, totalBytes, fingerprint }) =>
    `${name} (${ip})：${formatLanRevision(revision)}，${formatLanAction(action)}${behind ? `，落后 ${behind} 个修订` : ""}，${formatLanEstimate(action, totalBytes)}${fingerprint ? `\n指纹：${fingerprint}` : ""}`);
  return {
    title: "发送局域网映像邀请",
    detail: [`目标发布：${formatLanRevision(snapshot.revision)}`, `拓扑：${topology === "chain" ? "手拉手（以下方顺序为准）" : "P2P"}`,
      ...details, "请在接收设备现场核对列出的指纹。接收端必须另外确认才能安装。"].join("\n"),
    identity: JSON.stringify([snapshot.revision, targets.map(({ id, name, ip, revision, action, behind, totalBytes, fingerprint }) =>
      [id, name, ip, revision, action, behind, totalBytes, fingerprint])])
  };
}

function acceptPreview(snapshot: CloudOSLanSnapshot, { offerId }: CloudOSLanRequests["accept"]) {
  if (snapshot.role !== "receiver") return;
  const offer = snapshot.offers.find(({ id }) => id === offerId);
  if (!offer?.fingerprint || !isLanTransferAction(offer.action)) return;
  const destination = snapshot.windowsFirstInstall ? "Windows 首装（空白系统分区）" : snapshot.linuxInstance === "new" ? "新增 Linux 系统" :
    snapshot.linuxInstance ? `Linux 实例 ${snapshot.linuxInstance}` : "本机 Windows 系统";
  return {
    title: "接收并安装局域网映像",
    detail: [`来源：${offer.sender} (${offer.ip})`, `来源指纹：${offer.fingerprint}`, "必须与发送设备上显示的本机指纹一致。不一致或无法核实请取消。",
      `接收位置：${destination}`, `本机：${formatLanRevision(snapshot.revision)} → 目标：${offer.revision ? formatLanRevision(offer.revision) : "V0"}`,
      `安装方式：${formatLanAction(offer.action)}；${formatLanEstimate(offer.action, offer.totalBytes)}`,
      "将按预览更新本机映像；首次安装可能需要初始化本机系统存储。完成后不会自动重启。"].join("\n"),
    identity: JSON.stringify([snapshot.linuxInstance, snapshot.windowsFirstInstall, snapshot.revision, offer.id, offer.sender, offer.ip, offer.revision, offer.action, offer.behind, offer.totalBytes, offer.fingerprint])
  };
}

function referencePreview(snapshot: CloudOSLanSnapshot) {
  if (!canRegisterLanReference(snapshot)) return;
  return { title: "登记参考映像 V1 r1", detail: "只应在选定的参考机执行。将校验本机已发布的旧版 V1 及其 V0 母版，并登记为 V1 r1。不会传输映像或自动重启。校验可能需要较长时间。",
    identity: JSON.stringify([snapshot.role, snapshot.revision, snapshot.message]) };
}

function discardPreview(snapshot: CloudOSLanSnapshot) {
  if (!canDiscardLanStaging(snapshot)) return;
  return { title: "清除未完成的接收暂存", detail: "会永久删除本机未完成的同传暂存和续传记录。已发布映像与个人数据不会被清除。",
    identity: JSON.stringify([snapshot.role, snapshot.phase, snapshot.revision, snapshot.completedBytes, snapshot.totalBytes]) };
}

export function registerCloudOSLanIpcHandlers(authorization: Omit<DesktopAuthorization, "markBootRequested">, platform = process.platform) {
  const { isTrustedRenderer, documentGeneration, untrusted, confirm, withoutPendingBoot } = authorization;
  const isAdminAuthenticated = authorization.isAdminAuthenticated ?? (() => true);
  const adminRequired = authorization.adminRequired ?? (() => ({ ok: false, errorCode: "admin-auth-required", message: "请先使用管理员密码登录。" }));
  let mutating = false;
  let active = false;
  let latestStateRead = 0;
  for (const verb of Object.keys(CLOUDOS_LAN_IPC_CHANNELS) as CloudOSLanVerb[]) {
    ipcMain.handle(CLOUDOS_LAN_IPC_CHANNELS[verb], async (event, ...args: unknown[]) => {
      if (!isTrustedRenderer(event)) return untrusted();
      if (args.length !== 1 || !validLanRequest(verb, args[0])) return invalid;
      if (verb !== "status" && verb !== "interfaces" && !isAdminAuthenticated(event)) return adminRequired();
      if (platform !== "linux") return { ok: false, errorCode: "unsupported-runtime", message: "局域网同传仅可在 CloudOS 本机使用。" };
      const frame = event.senderFrame;
      const generation = documentGeneration(event);
      const sameDocument = () => isTrustedRenderer(event) && event.senderFrame === frame && documentGeneration(event) === generation;
      const execute = async () => {
        if (!sameDocument()) return untrusted();
        const stateRead = verb === "interfaces" ? latestStateRead : ++latestStateRead;
        const preview = verb === "send" ? (snapshot: CloudOSLanSnapshot) => sendPreview(snapshot, args[0] as CloudOSLanRequests["send"]) :
          verb === "accept" ? (snapshot: CloudOSLanSnapshot) => acceptPreview(snapshot, args[0] as CloudOSLanRequests["accept"]) :
          verb === "reference" ? referencePreview : verb === "discard" ? discardPreview : undefined;
        if (preview) {
          const before = await runCloudOSLan("status", {});
          if (!sameDocument()) return untrusted();
          if (!before.ok) return before;
          const selection = preview(before.result);
          if (!selection) return previewRequired;
          const denied = await confirm(event, selection.title, selection.detail);
          if (!sameDocument()) return untrusted();
          if (denied) return denied;
          if (verb === "discard") {
            const declined = await confirm(event, "永久清除续传数据", "清除后，此任务下次需要从头接收缺少的块。仅在确定不需要续传时继续。");
            if (!sameDocument()) return untrusted();
            if (declined) return declined;
          }
          const after = await runCloudOSLan("status", {});
          if (!sameDocument()) return untrusted();
          if (!after.ok) return after;
          if (preview(after.result)?.identity !== selection.identity) return previewRequired;
        }
        const result = await runCloudOSLan(verb, args[0]);
        if (result.ok && verb !== "interfaces" && stateRead === latestStateRead) {
          active = result.result.role !== "off" || result.result.phase === "registering";
        }
        if (!result.ok && verb === "enter" && result.errorCode === "lan-runtime-unavailable") {
          const status = await runCloudOSLan("status", {});
          active = !status.ok || status.result.role !== "off" || status.result.phase === "registering";
        }
        return sameDocument() ? result : untrusted();
      };
      if (mutating) return busy;
      if (verb === "status" || verb === "interfaces") return execute();
      mutating = true;
      try {
        return await ((verb === "enter" || verb === "send" || verb === "accept" || verb === "reference" || verb === "discard") ? withoutPendingBoot(execute) : execute());
      } finally {
        mutating = false;
      }
    });
  }
  return () => active ? { ok: false, errorCode: "lan-active", message: "请先在「局域网同传」中退出发送或接收模式。" } as const : undefined;
}
