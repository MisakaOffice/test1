import type { CloudOSOperationFailure } from "./types";
import { formatPortableSize } from "./portable-types";

export type CloudOSLanRole = "sender" | "receiver";
export type CloudOSLanTopology = "p2p" | "chain";
type EmptyLanRequest = Record<string, never>;

export interface CloudOSLanRequests {
  status: EmptyLanRequest;
  interfaces: EmptyLanRequest;
  enter: { role: CloudOSLanRole; interface: string };
  discover: EmptyLanRequest;
  lookup: { ip: string };
  send: { peers: string[]; topology: CloudOSLanTopology };
  accept: { offerId: string };
  reject: { offerId: string };
  cancel: EmptyLanRequest;
  leave: EmptyLanRequest;
  reference: EmptyLanRequest;
  discard: EmptyLanRequest;
}

export type CloudOSLanVerb = keyof CloudOSLanRequests;

interface CloudOSLanPreview {
  id: string;
  ip: string;
  revision: number;
  action: string;
  behind: number;
  totalBytes: number;
  fingerprint?: string;
}

export interface CloudOSLanMetrics {
  forwardedBytes?: number;
  resumedBytes?: number;
  retryCount?: number;
  bytesPerSecond?: number;
}

export interface CloudOSLanPeer extends CloudOSLanPreview, CloudOSLanMetrics {
  name: string;
  completedBytes: number;
  phase: string;
  message?: string;
  freeBytes?: number;
}

export interface CloudOSLanOffer extends CloudOSLanPreview {
  sender: string;
}

export interface CloudOSLanSnapshot extends CloudOSLanMetrics {
  role: "off" | CloudOSLanRole;
  phase: string;
  interfaces: { name: string; ip: string }[];
  peers: CloudOSLanPeer[];
  offers: CloudOSLanOffer[];
  revision: number;
  completedBytes: number;
  totalBytes: number;
  message?: string;
  fingerprint?: string;
}

export type CloudOSLanReply = { ok: true; result: CloudOSLanSnapshot } | CloudOSOperationFailure;

export interface CloudOSLanRuntimeApi {
  desktopLan<Verb extends CloudOSLanVerb>(verb: Verb, request: CloudOSLanRequests[Verb]): Promise<CloudOSLanReply>;
}

export function formatLanRevision(revision: number): string {
  return revision > 0 ? `V1 r${revision}` : "无已登记 V1 修订";
}

export const LAN_ACTIONS: Readonly<Record<string, string>> = {
  full: "全量首装", "v1-only": "仅传 V1", delta: "增量更新", adopt: "认领相同发布", "up-to-date": "已同步",
  ahead: "目标较新", conflict: "分支冲突", legacy: "旧版／待比对", "base-mismatch": "母版不同", blocked: "不可执行"
};

export function formatLanAction(action: string): string {
  return Object.hasOwn(LAN_ACTIONS, action) ? LAN_ACTIONS[action] : action || "待预览";
}

export function isLanTransferAction(action: string): boolean {
  return ["full", "v1-only", "delta", "up-to-date", "adopt"].includes(action);
}

export function formatLanEstimate(action: string, bytes: number): string {
  return !isLanTransferAction(action) ? "不传输" : bytes === 0 && action !== "up-to-date" && action !== "adopt" ?
    "传输量待核算" : `预计传输 ${formatPortableSize(bytes)}`;
}

export function canRegisterLanReference(snapshot: CloudOSLanSnapshot): boolean {
  return snapshot.revision === 0 && (snapshot.role === "sender" || snapshot.role === "off" &&
    /旧版 V1|旧发布|legacy/i.test(snapshot.message ?? ""));
}

export function canDiscardLanStaging(snapshot: CloudOSLanSnapshot): boolean {
  return snapshot.role === "receiver" && (snapshot.phase === "cancelled" || snapshot.phase === "failed");
}

export function formatLanMetrics({ forwardedBytes, retryCount, bytesPerSecond }: CloudOSLanMetrics): string {
  return [bytesPerSecond === undefined ? "" : `${formatPortableSize(bytesPerSecond)}/s`,
    retryCount === undefined ? "" : `重试 ${retryCount} 次`,
    forwardedBytes === undefined ? "" : `已转发 ${formatPortableSize(forwardedBytes)}`].filter(Boolean).join(" · ");
}

export function formatLanResume(resumedBytes?: number): string {
  return resumedBytes ? `续传已校验 ${formatPortableSize(resumedBytes)}（未重复下载）` : "";
}
