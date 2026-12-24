import type { CloudOSOperationFailure } from "./types";

export type CloudOSLanRole = "sender" | "receiver";
export type CloudOSLanTopology = "p2p" | "chain";
type EmptyLanRequest = Record<string, never>;

export interface CloudOSLanRequests {
  status: EmptyLanRequest;
  interfaces: EmptyLanRequest;
  enter: { role: CloudOSLanRole; interface: string; linuxInstance?: string; windowsFirstInstall?: true };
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
  linuxInstance?: string;
  windowsFirstInstall?: true;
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

export function isLanTransferAction(action: string): boolean {
  return ["full", "v1-only", "delta", "up-to-date", "adopt"].includes(action);
}

export function canRegisterLanReference(snapshot: CloudOSLanSnapshot): boolean {
  return snapshot.revision === 0 && (snapshot.role === "sender" || snapshot.role === "off" &&
    /旧版 V1|旧发布|legacy/i.test(snapshot.message ?? ""));
}

export function canDiscardLanStaging(snapshot: CloudOSLanSnapshot): boolean {
  return snapshot.role === "receiver" && (snapshot.phase === "cancelled" || snapshot.phase === "failed");
}
