import { execFile } from "node:child_process";
import { isIP } from "node:net";
import type { CloudOSLanOffer, CloudOSLanPeer, CloudOSLanReply, CloudOSLanRequests, CloudOSLanSnapshot, CloudOSLanVerb } from "../../src/contracts/lan-types";
import { hasOnlyKeys } from "./cloudos-desktop-protocol";

const command = "desktop-lan";
const runtime = "/usr/local/libexec/cloudos-runtime";
const maximumPeers = 128;
const metrics = ["forwardedBytes", "retryCount", "bytesPerSecond", "resumedBytes"] as const;
const maximumResumedBytes = 256 * 1024 ** 3;
const invalidRequest = { ok: false, errorCode: "invalid-request", message: "局域网同传请求参数无效。" } as const;
const invalidResponse = { ok: false, errorCode: "invalid-runtime-response", message: "局域网同传运行时未返回有效结果。" } as const;
const unavailable = { ok: false, errorCode: "lan-runtime-unavailable", message: "无法连接局域网同传运行时；请检查状态后再试。" } as const;

function isID(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(value);
}

function isInterface(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$/.test(value);
}

function isAddress(value: unknown): value is string {
  return typeof value === "string" && value.length <= 15 && isIP(value) === 4 &&
    value !== "0.0.0.0" && !/^2(?:2[4-9]|3\d)\./.test(value);
}

function parseRequest(verb: CloudOSLanVerb, value: unknown): CloudOSLanRequests[CloudOSLanVerb] | undefined {
  if (typeof value !== "object" || value === null || ![Object.prototype, null].includes(Object.getPrototypeOf(value))) return;
  switch (verb) {
    case "status": case "interfaces": case "discover": case "cancel": case "leave": case "reference": case "discard":
      return hasOnlyKeys(value, []) ? {} : undefined;
    case "enter":
      if (hasOnlyKeys(value, ["role", "interface", "linuxInstance", "windowsFirstInstall"]) && (value.role === "sender" || value.role === "receiver") && isInterface(value.interface)) {
        if ("windowsFirstInstall" in value) {
          if (value.windowsFirstInstall !== true || value.role !== "receiver" || "linuxInstance" in value) return;
          return { role: value.role, interface: value.interface, windowsFirstInstall: true };
        }
        if ("linuxInstance" in value) {
          const target = value.linuxInstance;
          if (typeof target !== "string" || !((target === "new" && value.role === "receiver") || /^(?!0{32}$)[a-f0-9]{32}$/.test(target))) return;
          return { role: value.role, interface: value.interface, linuxInstance: target };
        }
        return { role: value.role, interface: value.interface };
      }
      break;
    case "lookup":
      if (hasOnlyKeys(value, ["ip"]) && isAddress(value.ip)) return { ip: value.ip };
      break;
    case "send":
      if (hasOnlyKeys(value, ["peers", "topology"]) && Array.isArray(value.peers) && value.peers.length > 0 &&
        value.peers.length <= maximumPeers && Array.from(value.peers).every(isID) && new Set(value.peers).size === value.peers.length &&
        (value.topology === "p2p" || value.topology === "chain")) return { peers: [...value.peers], topology: value.topology };
      break;
    case "accept": case "reject":
      if (hasOnlyKeys(value, ["offerId"]) && isID(value.offerId)) return { offerId: value.offerId };
      break;
  }
}

export function validLanRequest(verb: CloudOSLanVerb, value: unknown): boolean {
  return parseRequest(verb, value) !== undefined;
}

function isText(value: unknown, max: number): value is string {
  return typeof value === "string" && value.length <= max;
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function isOptionalCount(value: unknown): boolean {
  return value === undefined || isCount(value);
}

function validMetrics(value: Record<string, unknown>): boolean {
  return metrics.every((key) => isOptionalCount(value[key])) &&
    (value.resumedBytes === undefined || isCount(value.resumedBytes) && value.resumedBytes <= maximumResumedBytes);
}

function validPreview(value: Record<string, unknown>): boolean {
  return isID(value.id) && isAddress(value.ip) && isCount(value.revision) && isText(value.action, 64) && isCount(value.behind) &&
    isCount(value.totalBytes) && (value.fingerprint === undefined || typeof value.fingerprint === "string" && /^[a-f0-9]{64}$/i.test(value.fingerprint));
}

function validPeer(value: unknown): value is CloudOSLanPeer {
  return hasOnlyKeys(value, ["id", "name", "ip", "revision", "action", "behind", "totalBytes", "completedBytes", "phase", "message", "fingerprint", "freeBytes", ...metrics]) &&
    validPreview(value) && isText(value.name, 256) && isCount(value.completedBytes) && isText(value.phase, 64) &&
    (value.message === undefined || isText(value.message, 4096)) && isOptionalCount(value.freeBytes) && validMetrics(value);
}

function validOffer(value: unknown): value is CloudOSLanOffer {
  return hasOnlyKeys(value, ["id", "sender", "ip", "revision", "action", "behind", "totalBytes", "fingerprint"]) &&
    validPreview(value) && isText(value.sender, 256);
}

function isList<Item>(value: unknown, validate: (item: unknown) => item is Item, limit = maximumPeers): value is Item[] {
  return Array.isArray(value) && value.length <= limit && value.every(validate);
}

function validInterface(value: unknown): value is CloudOSLanSnapshot["interfaces"][number] {
  return hasOnlyKeys(value, ["name", "ip"]) && isInterface(value.name) && isAddress(value.ip);
}

function parseReply(stdout: string): CloudOSLanReply {
  let envelope: unknown;
  try {
    envelope = JSON.parse(stdout);
  } catch {
    return invalidResponse;
  }
  if (!hasOnlyKeys(envelope, ["protocol", "command", "ok", "result", "error"]) || envelope.protocol !== 1 || envelope.command !== command) return invalidResponse;
  if (envelope.ok === false && !("result" in envelope) && hasOnlyKeys(envelope.error, ["code", "message"]) &&
    isText(envelope.error.message, 4096) && envelope.error.message.trim()) {
    const { code, message } = envelope.error;
    return { ok: false, message, ...(isText(code, 128) && code ? { errorCode: code } : {}) };
  }
  const { result } = envelope;
  if (envelope.ok !== true || "error" in envelope ||
    !hasOnlyKeys(result, ["role", "phase", "interfaces", "peers", "offers", "revision", "completedBytes", "totalBytes", "message", "fingerprint", "linuxInstance", "windowsFirstInstall", ...metrics])) return invalidResponse;
  const linuxInstance = result.linuxInstance;
  if ("windowsFirstInstall" in result && (result.windowsFirstInstall !== true || result.role !== "receiver" || linuxInstance !== undefined)) return invalidResponse;
  if (linuxInstance !== undefined && (typeof linuxInstance !== "string" || !(linuxInstance === "new" && result.role === "receiver" || /^(?!0{32}$)[a-f0-9]{32}$/.test(linuxInstance)))) return invalidResponse;
  const { role, phase, revision, completedBytes, totalBytes, message, fingerprint } = result;
  const interfaces = result.interfaces === null ? [] : result.interfaces;
  const peers = result.peers === null ? [] : result.peers;
  const offers = result.offers === null ? [] : result.offers;
  if ((role !== "off" && role !== "sender" && role !== "receiver") || !isText(phase, 64) || !isCount(revision) ||
    !isCount(completedBytes) || !isCount(totalBytes) || !isList(interfaces, validInterface, 256) || !isList(peers, validPeer) || !isList(offers, validOffer, 256) ||
    new Set(peers.map(({ id }) => id)).size !== peers.length || new Set(offers.map(({ id }) => id)).size !== offers.length ||
    (message !== undefined && !isText(message, 4096)) || (fingerprint !== undefined && !isText(fingerprint, 128)) ||
    !validMetrics(result)) return invalidResponse;
  return { ok: true, result: { role, phase, interfaces, peers, offers, revision, completedBytes, totalBytes,
    ...(linuxInstance ? { linuxInstance } : {}),
    ...(result.windowsFirstInstall === true ? { windowsFirstInstall: true as const } : {}),
    ...(message === undefined ? {} : { message }), ...(fingerprint === undefined ? {} : { fingerprint }),
    ...Object.fromEntries(metrics.filter((key) => result[key] !== undefined).map((key) => [key, result[key]])) } };
}

export async function runCloudOSLan(verb: CloudOSLanVerb, value: unknown): Promise<CloudOSLanReply> {
  const request = parseRequest(verb, value);
  if (!request) return invalidRequest;
  const input = JSON.stringify(request) + "\n";
  if (Buffer.byteLength(input) > 16 * 1024) return invalidRequest;
  return new Promise((resolve) => {
    const child = execFile("/usr/bin/sudo", ["-n", runtime, command, verb], {
      shell: false, windowsHide: true, maxBuffer: 2 * 1024 * 1024, timeout: 20_000
    }, (error, stdout) => {
      if (error && !stdout.trim()) return resolve(unavailable);
      const reply = parseReply(stdout);
      resolve(error && reply.ok ? unavailable : reply);
    });
    child.stdin?.on("error", () => undefined);
    child.stdin?.end(input);
  });
}
