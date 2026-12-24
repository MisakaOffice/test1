import { type Operation } from "../../shared/useOperationGate";

const windowsExit = "请在 Windows 保存工作后选择「重启」，或按住 Shift 点击「关机」以完全关机；不要使用休眠或快速启动关机。";
const offlineInspection = "请联系管理员脱机检查 C:。";
const readOnlyRecheck = "处理后回到 CloudOS，点击「重新检查」（只读）。";
const legacySnapshotRefusals = new Map([
  ["C: Windows is hibernated or the hibernation header is not verifiably inactive; fully shut down Windows", {
    reason: "C: 的休眠状态未解除或无法确认。",
    nextStep: `${windowsExit}${readOnlyRecheck}若仍无法通过检查，${offlineInspection}`
  }],
  ["C: NTFS journal is dirty, cached for Fast Startup, or unsupported; fully shut down Windows", {
    reason: "C: 的 NTFS 日志未通过检查（可能是快速启动、日志未清理或格式不受支持）。",
    nextStep: `${windowsExit}${readOnlyRecheck}若已完全关机仍被拒绝，${offlineInspection}`
  }],
  ["C: NTFS volume flags indicate a dirty or unsupported state", {
    reason: "C: 的 NTFS 卷标志异常，无法确认卷是否干净或受支持。",
    nextStep: `${offlineInspection}${readOnlyRecheck}`
  }]
]);

export function describeSnapshotRefusal(raw?: string): { reason: string; nextStep: string; detail?: string } {
  const detail = raw?.trim();
  const legacy = detail && legacySnapshotRefusals.get(detail);
  if (legacy) return { ...legacy, detail };
  if (detail && /\p{Script=Han}/u.test(detail)) return { reason: detail, nextStep: readOnlyRecheck };
  return { reason: "无法确认 C: 可安全执行快照操作。", nextStep: `${offlineInspection}${readOnlyRecheck}`, detail };
}
function snapshotFailure(name: string, message: string, code: unknown): string {
  const diskFull = ["insufficient-space", "disk-full", "ENOSPC", "EDQUOT"].some((candidate) => candidate === code) ||
    /空间不足|no space left|disk quota exceeded|insufficient (?:[^\n]* )?space|repository needs at least .+ free/i.test(message);
  const nextStep = diskFull
    ? "请联系管理员释放快照仓库空间并保留系统所需余量，然后重新检查系统再试。"
    : "请重新检查系统，并确认快照列表后再试；如问题仍在，请联系管理员。";
  return `快照「${name}」创建未确认：${message} ${nextStep}`;
}

export function failureMessage(operation: Operation, message: string, code: unknown, imageNeedsGrant: boolean, snapshotName?: string): string {
  if (operation === "image") return imageNeedsGrant ? `${message} 请重新检查映像状态；如需重试，请确认本地授权仍有效。` : `${message} 请重新检查映像状态。`;
  if (operation !== "discover" && (code === "snapshot-blocked" || legacySnapshotRefusals.has(message.trim()))) {
    const refusal = describeSnapshotRefusal(message);
    return `${refusal.reason} ${refusal.nextStep}`;
  }
  return operation === "create" && snapshotName ? snapshotFailure(snapshotName, message, code) : message;
}
