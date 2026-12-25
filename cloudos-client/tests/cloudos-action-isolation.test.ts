import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import SimpleDesktop from "../src/app/SimpleDesktop.vue";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import { clickAction, closeSystemDialog, openSystemAction, openSystemMenu } from "./system-menu-helpers";
import { resetAdminAuthState, setAdminAuthenticatedForTest } from "../src/features/auth/useAdminAuth";

enableAutoUnmount(afterEach);
beforeEach(() => setAdminAuthenticatedForTest(true));
afterEach(() => { resetAdminAuthState(); vi.unstubAllGlobals(); });

const instanceId = "a".repeat(32);
const linux = `linux-p3:${instanceId}`;
const windows = `pool:${instanceId}`;
const activeId = "a1".repeat(32);
async function setup(defaultMode?: string, resolveState?: Record<string, unknown>) {
  const common = { instanceId, name: "教学系统", version: "V0" };
  const systems = [{ ...common, osType: "linux", source: "linux-p3" }, { ...common, osType: "windows", defaultMode, ...resolveState }];
  let resolveLayers!: (result: unknown) => void;
  const layers = new Promise(resolve => { resolveLayers = resolve; });
  const request = vi.fn(async (op: string) => {
    if (op === "pool-inventory") return { ok: true, data: { schemaVersion: 1, systems } };
    if (op === "pool-p3-layers") return layers;
    throw new Error(op);
  });
  vi.stubGlobal("cloudosMaintenance", { request });
  const runtime = { ...getCloudOSRuntime(), discover: async () => ({ systems: [], snapshots: [], targetDisks: [] }) };
  const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: {
    runtime, listImports: true, p3Manage: true, p3Start: true, winStart: true, canDatadisk: true,
    capabilities: ["pool-p3-layers", "pool-p3-mode", "pool-datadisk-list", "pool-win-mode", ...(resolveState ? ["pool-win-resolve"] : [])]
  } });
  await flushPromises();
  return { wrapper, request, resolveLayers, systems };
}

it("saves Windows mode without starting and preserves unmerged changes on rejection", async () => {
  const { wrapper, request, systems } = await setup();
  await openSystemAction(wrapper, windows, "boot");
  expect(wrapper.find('[data-action="win-mode-continue"]').exists()).toBe(false);
  expect(wrapper.text()).toContain("未合并");
  expect(wrapper.get('[data-action="mode-restore"]').attributes("aria-pressed")).toBe("true");
  request.mockResolvedValueOnce({ ok: true, data: { instanceId, defaultMode: "persist" } });
  request.mockResolvedValueOnce({ ok: true, data: { schemaVersion: 1, systems: [{ ...systems[1], defaultMode: "persist" }] } });
  await clickAction(wrapper, "mode-keep");
  expect(request).toHaveBeenCalledWith("pool-win-mode", { instanceId, mode: "persist" });
  expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-mode", "pool-inventory"]);
  await openSystemAction(wrapper, windows, "boot");
  request.mockResolvedValueOnce({ ok: false, message: "工作层非空" });
  await clickAction(wrapper, "mode-restore");
  expect(request).toHaveBeenLastCalledWith("pool-win-mode", { instanceId, mode: "restore" });
  expect(wrapper.text()).toContain("工作层非空");
  expect(wrapper.get('[data-action="mode-keep"]').attributes("aria-pressed")).toBe("true");
});

it.each([
  { defaultSlot: "V0", v1Revision: undefined, next: 1 },
  { defaultSlot: "V1", v1Revision: 3, next: 4 }
])("merges $defaultSlot without starting and verifies the published version", async ({ defaultSlot, v1Revision, next }) => {
  const { wrapper, request, systems } = await setup("persist", { defaultSlot, v1Revision, activeId });
  await openSystemAction(wrapper, windows, "boot");
  await clickAction(wrapper, "mode-restore");
  expect(request).toHaveBeenCalledTimes(1);
  expect(wrapper.text()).toContain(defaultSlot === "V0" ? "V0" : "V1 r3");
  expect(wrapper.text()).toContain(`V1 r${next}`);
  const receipt = { instanceId, defaultMode: "restore", defaultSlot: "V1", v1Revision: next };
  request.mockResolvedValueOnce({ ok: true, data: receipt });
  request.mockResolvedValueOnce({ ok: true, data: { schemaVersion: 1, systems: [systems[0], { ...systems[1], ...receipt, activeId: undefined }] } });
  await clickAction(wrapper, "win-persist-save");
  expect(request).toHaveBeenCalledWith("pool-win-resolve", { instanceId, action: "save", slot: defaultSlot, revision: v1Revision ?? 0, activeId });
  expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-resolve", "pool-inventory"]);
  expect(wrapper.get('[data-action="mode-restore"]').attributes("aria-pressed")).toBe("true");
  expect(wrapper.text()).toContain(`V1 r${next}`);
  expect(wrapper.find('[data-action="win-persist-save"]').exists()).toBe(false);
});

it("blocks a V0 fork, cancels locally and requires fresh discard confirmation", async () => {
  const state = { defaultSlot: "V0", v1Revision: 3, activeId };
  const { wrapper, request, systems } = await setup("persist", state);
  await openSystemAction(wrapper, windows, "boot");
  await clickAction(wrapper, "mode-restore");
  expect(wrapper.get('[data-action="win-persist-save"]').attributes("disabled")).toBeDefined();
  expect(wrapper.text()).toContain("V1 r3");
  await clickAction(wrapper, "win-persist-discard");
  expect(wrapper.text()).toContain("无法撤销");
  await clickAction(wrapper, "win-persist-cancel");
  expect(wrapper.get('[data-action="mode-keep"]').attributes("aria-pressed")).toBe("true");
  await clickAction(wrapper, "mode-restore");
  await clickAction(wrapper, "win-persist-discard");
  await openSystemAction(wrapper, windows, "boot");
  expect(wrapper.find('[data-action="win-persist-discard-confirm"]').exists()).toBe(false);
  await clickAction(wrapper, "mode-restore");
  await clickAction(wrapper, "win-persist-discard");
  expect(request).toHaveBeenCalledTimes(1);
  const receipt = { instanceId, defaultMode: "restore", defaultSlot: "V0", v1Revision: 3 };
  request.mockResolvedValueOnce({ ok: true, data: receipt });
  request.mockResolvedValueOnce({ ok: true, data: { schemaVersion: 1, systems: [{ ...systems[1], ...receipt, activeId: undefined }] } });
  await clickAction(wrapper, "win-persist-discard-confirm");
  expect(request).toHaveBeenCalledWith("pool-win-resolve", { instanceId, action: "discard", slot: "V0", revision: 3, activeId });
  expect(wrapper.text()).toContain("已放弃");
});

it.each([undefined, "a".repeat(63), "F".repeat(64)])("refuses an invalid activeId %s without falling back", async invalid => {
  const { wrapper, request } = await setup("persist", { defaultSlot: "V0", activeId: invalid, artifacts: [{ role: "active", fileId: activeId }] });
  await openSystemAction(wrapper, windows, "boot");
  await clickAction(wrapper, "mode-restore");
  expect(wrapper.text()).toContain("无法核实");
  expect(wrapper.find('[data-action="win-persist-discard"]').exists()).toBe(false);
  expect(request).toHaveBeenCalledTimes(1);
});

it("rejects mismatched resolve receipts and a stale Windows inventory", async () => {
  const { wrapper, request } = await setup("persist", { defaultSlot: "V1", v1Revision: 3, activeId });
  await openSystemAction(wrapper, windows, "boot");
  const receipt = { instanceId, defaultMode: "restore", defaultSlot: "V1", v1Revision: 4 };
  for (const change of [{ instanceId: "other" }, { defaultMode: "persist" }, { defaultSlot: "V0" }, { v1Revision: 3 }]) {
    await clickAction(wrapper, "mode-restore");
    request.mockResolvedValueOnce({ ok: true, data: { ...receipt, ...change } });
    await clickAction(wrapper, "win-persist-save");
    expect(wrapper.text()).toContain("回执");
  }
  await clickAction(wrapper, "mode-restore");
  request.mockResolvedValueOnce({ ok: true, data: receipt });
  await clickAction(wrapper, "win-persist-save");
  expect(wrapper.text()).toContain("无法核实");
  expect(wrapper.text()).not.toContain("已合并");
});

it("uses win-mode to enter persist, then rejects a restore readback with a stale revision", async () => {
  const { wrapper, request, systems } = await setup("restore", { defaultSlot: "V1", v1Revision: 3 });
  await openSystemAction(wrapper, windows, "boot");
  request.mockResolvedValueOnce({ ok: true, data: { instanceId, defaultMode: "persist" } });
  request.mockResolvedValueOnce({ ok: true, data: { schemaVersion: 1, systems: [{ ...systems[1], defaultMode: "persist", activeId }] } });
  await clickAction(wrapper, "mode-keep");
  expect(request).toHaveBeenCalledWith("pool-win-mode", { instanceId, mode: "persist" });
  await clickAction(wrapper, "mode-restore");
  request.mockResolvedValueOnce({ ok: true, data: { instanceId, defaultMode: "restore", defaultSlot: "V1", v1Revision: 4 } });
  await clickAction(wrapper, "win-persist-save");
  expect(wrapper.text()).toContain("无法核实");
  expect(wrapper.text()).not.toContain("已合并");
});

it("discovers pending recovery after a failed discard without replaying the write", async () => {
  const { wrapper, request, systems } = await setup("persist", { defaultSlot: "V0", activeId });
  await openSystemAction(wrapper, windows, "boot");
  await clickAction(wrapper, "mode-restore");
  await clickAction(wrapper, "win-persist-discard");
  request.mockResolvedValueOnce({ ok: false, message: "写入中断" });
  request.mockResolvedValueOnce({ ok: true, data: { schemaVersion: 1, systems: [systems[0]], pendingOperation: { instanceId, kind: "win-discard" } } });
  await clickAction(wrapper, "win-persist-discard-confirm");
  expect(wrapper.text()).toContain("写入中断");
  expect(wrapper.get(".pending-recovery").text()).toContain("放弃并还原");
  expect(wrapper.get('[data-action="mode-restore"]').attributes("disabled")).toBeDefined();
  expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-resolve", "pool-inventory"]);
});

it("rejects mismatched Windows mode receipts and stale inventory", async () => {
  const { wrapper, request } = await setup();
  await openSystemAction(wrapper, windows, "boot");
  for (const data of [{ instanceId: "other", defaultMode: "persist" }, { instanceId, defaultMode: "restore" }]) {
    request.mockResolvedValueOnce({ ok: true, data });
    await clickAction(wrapper, "mode-keep");
    expect(wrapper.text()).toContain("回执");
  }
  request.mockResolvedValueOnce({ ok: true, data: { instanceId, defaultMode: "persist" } });
  await clickAction(wrapper, "mode-keep");
  expect(wrapper.text()).toContain("无法核实");
});

it.each([["restore", "persist", "persist"], ["persist", "restore", "restore"], ["persist", undefined, "persist"]])(
  "uses Windows inventory %s and reconciled check %s for home start", async (inventory, defaultMode, mode) => {
    const { wrapper, request } = await setup(inventory);
    request.mockResolvedValueOnce({ ok: true, data: { instanceId, status: "checked", defaultMode } });
    await wrapper.get(`[data-system-start="${windows}"]`).trigger("click");
    await flushPromises();
    expect(request).toHaveBeenLastCalledWith("pool-win-start", { instanceId, mode });
  });

it("keeps info read-only and excludes unrelated capabilities", async () => {
  const { wrapper, request } = await setup();
  const menu = await openSystemMenu(wrapper, linux);
  expect(menu.querySelector('[data-system-menu-item="boot"]')).not.toBeNull();
  expect(menu.querySelector('[data-system-menu-item="update-mode"]')).toBeNull();
  menu.querySelector<HTMLElement>('[data-system-menu-item="info"]')!.click();
  await flushPromises();
  expect(wrapper.get('[role="dialog"]').find("input,select,textarea,[data-action]:not([data-action=close-system-dialog])").exists()).toBe(false);
  expect(request.mock.calls.every(([op]) => ["pool-inventory", "pool-p3-layers"].includes(op))).toBe(true);
});

it("locks the instance while Windows checks the previous boot return", async () => {
  const { wrapper, request } = await setup();
  let resolveCheck!: (result: unknown) => void;
  request.mockImplementationOnce(() => new Promise(resolve => { resolveCheck = resolve; }));
  request.mockResolvedValueOnce({ ok: true, data: { instanceId, mode: "restore", status: "reboot-requested" } });
  await wrapper.get(`[data-system-start="${windows}"]`).trigger("click");
  expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
  expect(wrapper.get(`[data-system-start="${linux}"]`).attributes("disabled")).toBeDefined();
  resolveCheck({ ok: true, data: { instanceId, status: "checked" } });
  await flushPromises();
  expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-check", "pool-win-start"]);
  expect(wrapper.text()).toContain("已请求重启");
});

it("drops late Linux responses after switching to a same-name Windows instance with the same ID", async () => {
  const { wrapper, request, resolveLayers } = await setup();
  await openSystemAction(wrapper, linux, "info");
  await closeSystemDialog(wrapper);
  await wrapper.get(`[data-system-start="${windows}"]`).trigger("click");
  resolveLayers({ ok: true, data: { instanceId, defaultMode: "persist", defaultSlot: "v1", hasV1: true, currentRevision: 91, nextRevision: 92, hasPersistentLayer: false, conflictWithV1: false } });
  await flushPromises();
  expect(request.mock.calls.at(-1)?.[0]).toBe("pool-win-check");
  expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
  expect(wrapper.text()).not.toContain("r91");
});
