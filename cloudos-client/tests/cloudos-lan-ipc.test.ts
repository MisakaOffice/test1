import { beforeEach, describe, expect, it, vi } from "vitest";
import { EventEmitter } from "node:events";
import { ipcMain } from "electron";
import { registerCloudOSLanIpcHandlers } from "../electron/main/cloudos-lan-ipc";
import { runCloudOSLan, validLanRequest } from "../electron/main/cloudos-lan-runtime";
import { CLOUDOS_LAN_IPC_CHANNELS } from "../electron/cloudos-ipc";

const { execFile } = vi.hoisted(() => ({ execFile: vi.fn() }));
vi.mock("node:child_process", () => ({ execFile, default: { execFile } }));
vi.mock("electron", () => ({ ipcMain: { handle: vi.fn() } }));

const snapshot = {
  role: "receiver", phase: "waiting", revision: 1, interfaces: [{ name: "eth0", ip: "192.168.1.3" }], peers: [],
  offers: [{ id: "offer-1", sender: "teacher", ip: "192.168.1.2", revision: 3, action: "delta", behind: 2, totalBytes: 100, fingerprint: "a".repeat(64) }],
  completedBytes: 0, totalBytes: 0
};
const envelope = (result: unknown) => JSON.stringify({ protocol: 1, command: "desktop-lan", ok: true, result });
const write = vi.fn();

it("validates explicit Linux targets without accepting paths or a new sender", () => {
  const enter = (linuxInstance: unknown, role = "receiver") => validLanRequest("enter", {role, interface: "eth0", linuxInstance});
  expect(enter("a".repeat(32), "sender")).toBe(true);
  expect(enter("new")).toBe(true);
  expect(enter("new", "sender")).toBe(false);
  for (const bad of [null, "", "0".repeat(32), "../linux", "a".repeat(33)]) expect(enter(bad)).toBe(false);
});

function respond(stdout: string, error: Error | null = null) {
  execFile.mockImplementationOnce((_exe, _args, _options, callback) => {
    queueMicrotask(() => callback(error, stdout));
    return { stdin: Object.assign(new EventEmitter(), { end: write }) };
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  execFile.mockReset();
});

describe("CloudOS LAN privileged IPC", () => {
  it("keeps Windows first install separate from native updates and Linux sessions", async () => {
    const enter = { role: "receiver", interface: "eth0", windowsFirstInstall: true };
    for (const invalid of [{ role: "sender" }, { linuxInstance: "new" }, { windowsFirstInstall: false }, { windowsFirstInstall: null }]) {
      expect(validLanRequest("enter", { ...enter, ...invalid })).toBe(false);
    }
    const view = { ...snapshot, windowsFirstInstall: true };
    respond(envelope(view));
    expect(await runCloudOSLan("enter", enter)).toEqual({ ok: true, result: view });
    expect(write).toHaveBeenCalledWith(JSON.stringify(enter) + "\n");
    respond(envelope({ ...view, linuxInstance: "new" }));
    expect(await runCloudOSLan("status", {})).toMatchObject({ ok: false });
  });

  it("uses a fixed noninteractive invocation and writes exactly one JSON object", async () => {
    respond(envelope(snapshot));
    await expect(runCloudOSLan("enter", { role: "receiver", interface: "eth0" })).resolves.toEqual({ ok: true, result: snapshot });
    expect(execFile.mock.calls[0].slice(0, 2)).toEqual(["/usr/bin/sudo", ["-n", "/usr/local/libexec/cloudos-runtime", "desktop-lan", "enter"]]);
    expect(write).toHaveBeenCalledTimes(1);
    expect(write).toHaveBeenCalledWith(JSON.stringify({ role: "receiver", interface: "eth0" }) + "\n");
  });

  it("reports a structured failure on nonzero exit and rejects malformed success", async () => {
    respond(JSON.stringify({ protocol: 1, command: "desktop-lan", ok: false, error: { code: "busy", message: "Busy" } }), new Error("exit 1"));
    respond(envelope({ ...snapshot, completedBytes: -1 }));
    await expect(runCloudOSLan("status", {})).resolves.toEqual({ ok: false, errorCode: "busy", message: "Busy" });
    await expect(runCloudOSLan("status", {})).resolves.toMatchObject({ ok: false, errorCode: "invalid-runtime-response" });
  });

  it("validates exact payload keys and does not run for an untrusted renderer", async () => {
    const { invoke, trusted } = register();
    await expect(invoke("lookup", { ip: "192.168.1.2", extra: true })).resolves.toMatchObject({ errorCode: "invalid-request" });
    await expect(invoke("enter", { role: "sender", interface: "--bad" })).resolves.toMatchObject({ errorCode: "invalid-request" });
    await expect(invoke("send", { peers: ["duplicate", "duplicate"], topology: "p2p" })).resolves.toMatchObject({ errorCode: "invalid-request" });
    await expect(invoke("status", {}, "extra")).resolves.toMatchObject({ errorCode: "invalid-request" });
    await expect(invoke("status", new Map())).resolves.toMatchObject({ errorCode: "invalid-request" });
    trusted.mockReturnValue(false);
    await expect(invoke("status", {})).resolves.toMatchObject({ errorCode: "untrusted-renderer" });
    expect(execFile).not.toHaveBeenCalled();
  });

  it("shows the local offer impact and never accepts after denial or navigation", async () => {
    const { invoke, confirm, generation } = register();
    respond(envelope(snapshot));
    confirm.mockResolvedValueOnce({ ok: false, errorCode: "cancelled", message: "Cancelled" });
    await expect(invoke("accept", { offerId: "offer-1" })).resolves.toMatchObject({ errorCode: "cancelled" });
    expect(confirm.mock.calls[0][2]).toContain("V1 r3");
    expect(confirm.mock.calls[0][2]).toContain("192.168.1.2");
    expect(confirm.mock.calls[0][2]).toContain(snapshot.offers[0].fingerprint);
    respond(envelope(snapshot));
    confirm.mockImplementationOnce(async () => { generation.mockReturnValue(2); return undefined; });
    await expect(invoke("accept", { offerId: "offer-1" })).resolves.toMatchObject({ errorCode: "untrusted-renderer" });
    expect(execFile.mock.calls.map((call) => call[1][3])).toEqual(["status", "status"]);
  });

  it("does not accept an offer that changed while the native dialog was open", async () => {
    const { invoke } = register();
    respond(envelope(snapshot));
    respond(envelope({ ...snapshot, offers: [{ ...snapshot.offers[0], revision: 4 }] }));
    await expect(invoke("accept", { offerId: "offer-1" })).resolves.toMatchObject({ errorCode: "lan-preview-required" });
    expect(execFile.mock.calls.map((call) => call[1][3])).toEqual(["status", "status"]);
  });

  it("binds confirmation to the receiver destination even when the offer is unchanged", async () => {
    const { invoke, confirm } = register();
    const incoming = { ...snapshot, revision: 0, offers: [{ ...snapshot.offers[0], action: "full" }] };
    respond(envelope({ ...incoming, windowsFirstInstall: true }));
    respond(envelope({ ...incoming, linuxInstance: "new" }));
    await expect(invoke("accept", { offerId: "offer-1" })).resolves.toMatchObject({ errorCode: "lan-preview-required" });
    expect(confirm.mock.calls[0][2]).toContain("Windows 首装");
    expect(execFile.mock.calls.map(call => call[1][3])).toEqual(["status", "status"]);
  });

  it("requires a source fingerprint before accepting an offer", async () => {
    const { invoke, confirm } = register();
    respond(envelope({ ...snapshot, offers: [{ ...snapshot.offers[0], fingerprint: undefined }] }));
    await expect(invoke("accept", { offerId: "offer-1" })).resolves.toMatchObject({ errorCode: "lan-preview-required" });
    expect(confirm).not.toHaveBeenCalled();
  });

  it("confirms legacy registration before invoking the fixed reference verb", async () => {
    const { invoke, confirm } = register();
    const legacy = { ...snapshot, role: "sender", revision: 0, offers: [] };
    respond(envelope(legacy));
    respond(envelope(legacy));
    respond(envelope({ ...legacy, phase: "registering" }));
    await expect(invoke("reference", {})).resolves.toMatchObject({ ok: true, result: { phase: "registering" } });
    expect(confirm.mock.calls[0][2]).toContain("V1 r1");
    expect(execFile.mock.calls[2][1]).toEqual(["-n", "/usr/local/libexec/cloudos-runtime", "desktop-lan", "reference"]);
    expect(write).toHaveBeenLastCalledWith("{}\n");
  });

  it("requires two native confirmations to discard a cancelled receiver's staging data", async () => {
    const { invoke, confirm } = register();
    const cancelled = { ...snapshot, phase: "cancelled" };
    respond(envelope(cancelled));
    confirm.mockResolvedValueOnce(undefined).mockResolvedValueOnce({ ok: false, errorCode: "cancelled", message: "Cancelled" });
    await expect(invoke("discard", {})).resolves.toMatchObject({ errorCode: "cancelled" });
    expect(confirm).toHaveBeenCalledTimes(2);
    expect(execFile.mock.calls.map((call) => call[1][3])).toEqual(["status"]);
    respond(envelope(cancelled));
    respond(envelope(cancelled));
    respond(envelope({ ...snapshot, phase: "ready" }));
    await expect(invoke("discard", {})).resolves.toMatchObject({ ok: true });
    expect(execFile.mock.calls[3][1]).toEqual(["-n", "/usr/local/libexec/cloudos-runtime", "desktop-lan", "discard"]);
  });

  it("preserves optional transfer counters and peer capacity", async () => {
    const progress = { forwardedBytes: 1024, retryCount: 2, bytesPerSecond: 512, resumedBytes: 2048 };
    const peer = { ...snapshot.offers[0], name: "desk", phase: "receiving", completedBytes: 40, freeBytes: 4096, ...progress };
    const { sender: _sender, ...validPeer } = peer;
    const state = { ...snapshot, ...progress, peers: [validPeer] };
    respond(envelope(state));
    await expect(runCloudOSLan("status", {})).resolves.toEqual({ ok: true, result: state });
    for (const resumedBytes of [-1, 0.5, 256 * 1024 ** 3 + 1]) {
      respond(envelope({ ...state, resumedBytes }));
      respond(envelope({ ...state, peers: [{ ...validPeer, resumedBytes }] }));
      await expect(runCloudOSLan("status", {})).resolves.toMatchObject({ errorCode: "invalid-runtime-response" });
      await expect(runCloudOSLan("status", {})).resolves.toMatchObject({ errorCode: "invalid-runtime-response" });
    }
  });

  it("does not let an older off status clear the active mode after a successful enter", async () => {
    const { invoke, checkActive } = register();
    let reply!: (error: null, stdout: string) => void;
    execFile.mockImplementationOnce((_exe, _args, _options, callback) => {
      reply = callback;
      return { stdin: Object.assign(new EventEmitter(), { end: write }) };
    });
    const status = invoke("status", {});
    respond(envelope(snapshot));
    await invoke("enter", { role: "receiver", interface: "eth0" });
    reply(null, envelope({ ...snapshot, role: "off" }));
    await status;
    expect(checkActive()).toMatchObject({ errorCode: "lan-active" });
  });
});

function register() {
  const trusted = vi.fn(() => true);
  const generation = vi.fn(() => 1);
  const confirm = vi.fn(async (_event: unknown, _title: string, _detail: string): Promise<{ ok: false; errorCode: string; message: string } | undefined> => undefined);
  const checkActive = registerCloudOSLanIpcHandlers({ isTrustedRenderer: trusted, documentGeneration: generation, confirm,
    untrusted: () => ({ ok: false, errorCode: "untrusted-renderer", message: "Untrusted" }),
    withoutPendingBoot: async (operation) => operation()
  }, "linux");
  const event = { sender: {}, senderFrame: {} } as Electron.IpcMainInvokeEvent;
  const invoke = (verb: keyof typeof CLOUDOS_LAN_IPC_CHANNELS, ...args: unknown[]) => {
    const handler = vi.mocked(ipcMain.handle).mock.calls.find(([name]) => name === CLOUDOS_LAN_IPC_CHANNELS[verb])![1];
    return handler(event, ...args);
  };
  return { invoke, generation, trusted, confirm, checkActive };
}
