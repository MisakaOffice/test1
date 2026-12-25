import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import SimpleDesktop from "../src/app/SimpleDesktop.vue";
import type { MaintenanceReply } from "../src/contracts/maintenance";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import type { CloudOSRuntimeApi } from "../src/contracts/types";
import type { SystemAction } from "../src/features/systems/system-menu";
import { resetAdminAuthState, setAdminAuthenticatedForTest } from "../src/features/auth/useAdminAuth";
import { clickAction, closeSystemDialog, openSystemAction, openSystemMenu } from "./system-menu-helpers";

enableAutoUnmount(afterEach);
beforeEach(() => setAdminAuthenticatedForTest(true));
afterEach(() => { resetAdminAuthState(); vi.unstubAllGlobals(); });

function makeEmptyRuntime(): CloudOSRuntimeApi {
  const base = getCloudOSRuntime();
  return {
    ...base,
    discover: vi.fn<CloudOSRuntimeApi["discover"]>().mockResolvedValue({
      systems: [],
      snapshots: [],
      targetDisks: []
    })
  };
}

const linuxId = "b".repeat(32);
const digest = "a".repeat(64);
const bundle = "debian.cloudos.qcow2";
const draft = { baseSlot: "v1", baseRevision: 2, baseDigest: digest };

const winId = "d".repeat(32);
const winKey = `pool:${winId}`;
const winRow = { instanceId: winId, name: "Windows", osType: "windows", version: "V0", bootable: false };

async function windowsDesktop(fields: Record<string, unknown>, inspect: () => unknown = () => ({})) {
  const request = vi.fn(async (op: string, args: Record<string, unknown>) => {
    if (op === "pool-inventory") return { ok: true, data: { schemaVersion: 1, systems: [
      { ...winRow, ...fields }, { ...winRow, instanceId: linuxId, bootState: "firmware-registered" },
      { ...winRow, osType: "linux", source: "linux-p3", bootState: "assets-missing" }
    ] } };
    if (op === "pool-inspect") return { ok: true, data: await inspect() };
    if (op === "pool-win-check") return { ok: true, data: { ...args, status: "checked" } };
    if (op === "pool-win-start") return { ok: true, data: { ...args, status: "reboot-requested" } };
    throw new Error(op);
  });
  vi.stubGlobal("cloudosMaintenance", { request });
  const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: {
    runtime: makeEmptyRuntime(), listImports: true, winStart: true, canInspect: true, canDeploy: true, p3Start: true
  } });
  await flushPromises();
  expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory"]);
  return { wrapper, request, start: wrapper.get(`[data-system-start="${winKey}"]`) };
}

describe("Windows instance boot readiness", () => {
  it.each([
    ["assets-missing", "缺少"], ["backing-invalid", "映像"], ["boot-assets-invalid", "引导文件"],
    ["firmware-unavailable", "固件"], ["deployment-needed", "编辑菜单"]
  ])("blocks only the %s Windows instance", async (bootState, hint) => {
    const { wrapper, request, start } = await windowsDesktop({ bootState });
    expect(start.attributes("disabled")).toBeDefined();
    expect(wrapper.get(`[data-system-card="${winKey}"]`).text()).toContain(hint);
    expect(wrapper.get(`[data-system-start="pool:${linuxId}"]`).attributes("disabled")).toBeUndefined();
    expect(wrapper.get(`[data-system-start="linux-p3:${winId}"]`).attributes("disabled")).toBeUndefined();
    await start.trigger("click");
    expect(request).toHaveBeenCalledTimes(1);
  });

  it("inspects only the clicked Windows instance and blocks both start paths", async () => {
    const { wrapper, request, start } = await windowsDesktop({ bootReason: "image backing was not checked" },
      () => ({ ...winRow, bootState: "deployment-needed" }));
    await start.trigger("click");
    await flushPromises();
    expect(request.mock.calls.slice(1)).toEqual([["pool-inspect", { instanceId: winId }]]);
    expect(start.attributes("disabled")).toBeDefined();
    const menu = await openSystemMenu(wrapper, winKey);
    expect(menu.querySelector('[data-system-menu-item="deploy"]')).not.toBeNull();
    expect(menu.querySelector('[data-system-menu-item="boot"]')?.getAttribute("aria-disabled")).toBe("true");
  });

  it("keeps the inspected failure when the edit menu is closed", async () => {
    const { wrapper, start } = await windowsDesktop({}, () => ({ ...winRow, bootState: "firmware-unavailable", bootReason: "UEFI 不可用", canDelete: false, deleteReason: "" }));
    await openSystemAction(wrapper, winKey, "info");
    await closeSystemDialog(wrapper);
    expect(start.attributes("disabled")).toBeDefined();
    expect(wrapper.get(`[data-system-card="${winKey}"]`).text()).toContain("固件");
  });

  it.each(["firmware-registered", "handoff-unverified", undefined])("allows %s even with bootable false", async bootState => {
    const { request, start } = await windowsDesktop({}, () => ({ ...winRow, bootState }));
    await start.trigger("click");
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-inspect", "pool-win-check", "pool-win-start"]);
  });

  it.each(["firmware-registered", "handoff-unverified", "busy", undefined])("uses win-check directly for reserved inventory state %s", async bootState => {
    const { request, start } = await windowsDesktop({ bootState, bootDeploymentReserved: true });
    await start.trigger("click");
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-check", "pool-win-start"]);
  });

  it("rejects inspection for a different instance without blocking a retry", async () => {
    const { request, start, wrapper } = await windowsDesktop({}, () => ({ ...winRow, instanceId: linuxId, bootState: "firmware-registered" }));
    await start.trigger("click");
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-inspect"]);
    expect(start.attributes("disabled")).toBeUndefined();
    expect(wrapper.text()).toContain("无法核实");
  });

  it("lets win-check reconcile a pending boot before judging changed backing", async () => {
    const { request, start } = await windowsDesktop({ activity: "pending-boot", busy: true, bootState: "backing-invalid" });
    await start.trigger("click");
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-check", "pool-win-start"]);
  });

  it("settles a pending Windows return in the background and makes start wait for it", async () => {
    let pending = true;
    let finish!: () => void;
    const request = vi.fn(async (op: string, args: Record<string, unknown>) => {
      if (op === "pool-inventory") return { ok: true, data: { schemaVersion: 1, systems: [
        { ...winRow, bootDeploymentReserved: true, ...(pending ? { activity: "pending-boot", busy: true } : {}) }
      ] } };
      if (op === "pool-win-return") {
        await new Promise<void>(resolve => { finish = resolve; });
        pending = false;
        return { ok: true, data: { reconciled: true } };
      }
      if (op === "pool-win-check") return { ok: true, data: { ...args, status: "checked" } };
      if (op === "pool-win-start") return { ok: true, data: { ...args, status: "reboot-requested" } };
      throw new Error(op);
    });
    vi.stubGlobal("cloudosMaintenance", { request });
    const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: {
      runtime: makeEmptyRuntime(), listImports: true, winStart: true, canInspect: true, canDeploy: true,
      capabilities: ["pool-inventory", "pool-win-check", "pool-win-start", "pool-win-return"]
    } });
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-return"]);
    await wrapper.get(`[data-system-start="${winKey}"]`).trigger("click");
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-return"]);
    finish();
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-win-return", "pool-inventory", "pool-win-check", "pool-win-start"]);
  });

  it("does not submit a one-time start when inspection finds missing assets", async () => {
    const { wrapper, request } = await windowsDesktop({}, () => ({ ...winRow, bootState: "assets-missing" }));
    await wrapper.setProps({ canDeploy: false });
    await openSystemAction(wrapper, winKey, "boot");
    await clickAction(wrapper, "win-mode-continue");
    expect(wrapper.get('[role="dialog"]').text()).toContain("缺少");
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-inspect"]);
  });

  it("unlocks after a slow inspection without starting on its late response", async () => {
    let finish!: (value: unknown) => void;
    const { start, request } = await windowsDesktop({}, () => new Promise(resolve => { finish = resolve; }));
    vi.useFakeTimers();
    try {
      await start.trigger("click");
      expect(start.attributes("disabled")).toBeDefined();
      await vi.advanceTimersByTimeAsync(5000);
      expect(start.attributes("disabled")).toBeUndefined();
      finish({ ...winRow, bootState: "firmware-registered" });
      await flushPromises();
      expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-inspect"]);
    } finally { vi.useRealTimers(); }
  });
});

async function openLinux(overrides: Record<string, unknown> = {}, devices = [{ id: "usb0", label: "USB" }], instanceIds = [linuxId]) {
  const layers = {
    instanceId: linuxId, defaultSlot: "v1", defaultMode: "restore", hasV1: true, currentRevision: 2,
    nextRevision: 3, hasPersistentLayer: false, conflictWithV1: false, draft: undefined as typeof draft | undefined, ...overrides
  };
  const preview = { manifestSha256: digest, sourceSystem: "debian-lab", revision: 5, bytes: 2 ** 30, slot: "V1" };
  const request = vi.fn(async (op: string, args: Record<string, unknown>): Promise<MaintenanceReply> => {
    switch (op) {
      case "pool-inventory":
        return { ok: true, data: { schemaVersion: 1, systems: instanceIds.map(instanceId => ({
          instanceId, name: "Debian", source: "linux-p3", osType: "linux", version: layers.hasV1 ? `V1 r${layers.currentRevision}` : "V0",
          defaultSlot: layers.defaultSlot.toUpperCase(), v1Revision: layers.currentRevision
        })) } };
      case "pool-p3-layers": return { ok: true, data: { ...layers, instanceId: args.instanceId } };
      case "pool-p3-draft":
        layers.draft = args.action === "begin" ? draft : undefined;
        return { ok: true, data: { instanceId: linuxId } };
      case "pool-p3-mode":
        layers.defaultMode = String(args.mode);
        if (args.action) layers.hasPersistentLayer = false;
        return { ok: true, data: { instanceId: linuxId } };
      case "pool-p3-check": return { ok: true, data: { ...args, status: "checked" } };
      case "pool-p3-start": return { ok: true, data: { ...args, status: "reboot-requested" } };
      case "pool-devices": return { ok: true, data: devices };
      case "pool-files": return { ok: true, data: [bundle, "other.cloudos.index"].map(name => ({ name, sizeBytes: 1234 })) };
      case "pool-p3-export": return { ok: true, data: { instanceId: linuxId, file: args.file, manifestSha256: digest } };
      case "pool-p3-update-preview": return { ok: true, data: { ...preview } };
      case "pool-p3-update":
        layers.currentRevision = preview.revision;
        return { ok: true, data: { instanceId: linuxId } };
      default: throw new Error(`Unexpected ${op}`);
    }
  });
  vi.stubGlobal("cloudosMaintenance", { request });
  const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: { runtime: makeEmptyRuntime(), listImports: true, p3Manage: true, p3Start: true } });
  await flushPromises();
  const click = (action: string) => clickAction(wrapper, action);
  const open = (action: SystemAction) => openSystemAction(wrapper, `linux-p3:${linuxId}`, action);
  const start = async () => {
    await wrapper.get(`[data-system-start="linux-p3:${linuxId}"]`).trigger("click");
    await flushPromises();
  };
  return { wrapper, request, click, open, start, preview, layers };
}

describe("CloudOS MultiOS two-slot, personal data disk, and Windows instance handoff UI", () => {
  it.each(["restore", "persist"])("starts Linux in %s mode with one card click and no confirmation", async defaultMode => {
    const { wrapper, request, start } = await openLinux({ defaultMode });
    await start();
    expect(wrapper.find('[role="dialog"], [data-action="p3-check"], [data-action="p3-start"]').exists()).toBe(false);
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-p3-layers", "pool-p3-check", "pool-p3-start"]);
    expect(request).toHaveBeenLastCalledWith("pool-p3-start", { source: "linux-p3", instanceId: linuxId, mode: defaultMode });
    expect(wrapper.text()).toContain("已请求重启");
    await start();
    expect(request.mock.calls.filter(([op]) => op === "pool-p3-start")).toHaveLength(1);
  });

  it("stops waiting for a stalled Linux preflight before ten seconds and ignores a late success", async () => {
    const { wrapper, request, layers } = await openLinux();
    request.mockResolvedValueOnce({ ok: true, data: layers });
    let resolveCheck!: (reply: MaintenanceReply) => void;
    request.mockReturnValueOnce(new Promise<MaintenanceReply>(resolve => { resolveCheck = resolve; }));
    vi.useFakeTimers();
    try {
      const startButton = wrapper.get(`[data-system-start="linux-p3:${linuxId}"]`);
      await startButton.trigger("click");
      await vi.advanceTimersByTimeAsync(9900);
      expect(wrapper.text()).toContain("启动检查超时");
      expect(startButton.attributes("disabled")).toBeUndefined();
      resolveCheck({ ok: true, data: { source: "linux-p3", instanceId: linuxId, status: "checked" } });
      await vi.advanceTimersByTimeAsync(1);
      expect(wrapper.text()).toContain("启动检查超时");
      expect(request.mock.calls.some(([operation]) => operation === "pool-p3-start")).toBe(false);
    } finally { vi.useRealTimers(); }
  });

  it("requires explicit recovery and a new check after an interrupted Linux update", async () => {
    const { wrapper, request, click, start, layers } = await openLinux();
    request.mockResolvedValueOnce({ ok: true, data: layers });
    request.mockResolvedValueOnce({ ok: true, data: { instanceId: linuxId, source: "linux-p3", status: "recovery-required" } });
    await start();
    expect(wrapper.text()).toContain("上次更新中断");
    expect(request.mock.calls.some(([op]) => op === "pool-recover")).toBe(false);
    request.mockResolvedValueOnce({ ok: true, data: { instanceId: linuxId, status: "recovered" } });
    await click("p3-recover");
    expect(request).toHaveBeenCalledWith("pool-recover", { instanceId: linuxId, kind: "linux-v1" });
    expect(request.mock.calls.some(([op]) => op === "pool-p3-start")).toBe(false);
    await start();
    expect(request.mock.calls.filter(([op]) => op === "pool-p3-check")).toHaveLength(2);
    expect(request.mock.calls.filter(([op]) => op === "pool-p3-start")).toHaveLength(1);
  });

  it.each(["save", "discard"])("loads persist, cancels without mutation, then resolves the layer via %s", async action => {
    const { wrapper, request, open, click, start } = await openLinux({ defaultMode: "persist", hasPersistentLayer: true, persistentSlot: "v1" });
    await open("boot");
    expect(wrapper.get('[data-action="mode-keep"]').attributes("aria-pressed")).toBe("true");
    await click("mode-restore");
    expect(wrapper.find('[data-action="p3-start"], [data-action="p3-check"]').exists()).toBe(false);
    await click("p3-persist-cancel");
    expect(wrapper.get('[data-action="mode-keep"]').attributes("aria-pressed")).toBe("true");
    expect(request.mock.calls.some(([op]) => op === "pool-p3-mode")).toBe(false);
    await click("mode-restore");
    await click(`p3-persist-${action}`);
    expect(request).toHaveBeenCalledWith("pool-p3-mode", { instanceId: linuxId, mode: "restore", action });
    expect(wrapper.get('[data-action="mode-restore"]').attributes("aria-pressed")).toBe("true");
    expect(wrapper.find('[data-action="p3-persist-save"]').exists()).toBe(false);
    await closeSystemDialog(wrapper);
    await start();
    expect(request).toHaveBeenLastCalledWith("pool-p3-start", { instanceId: linuxId, source: "linux-p3", mode: "restore" });
  });

  it("persists both ordinary modes without a working layer and never auto-selects an existing draft", async () => {
    const { wrapper, request, open, click, start } = await openLinux({ draft });
    await open("boot");
    expect(wrapper.findAll('[data-action^="mode-"]')).toHaveLength(2);
    await click("mode-keep");
    expect(request).toHaveBeenCalledWith("pool-p3-mode", { instanceId: linuxId, mode: "persist" });
    expect(wrapper.get('[data-action="mode-keep"]').attributes("aria-pressed")).toBe("true");
    await click("mode-restore");
    expect(request).toHaveBeenCalledWith("pool-p3-mode", { instanceId: linuxId, mode: "restore" });
    await closeSystemDialog(wrapper);
    await start();
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
    expect(request).toHaveBeenCalledWith("pool-p3-start", { instanceId: linuxId, source: "linux-p3", mode: "restore" });
    expect(request.mock.calls.some(([op]) => op === "pool-p3-draft")).toBe(false);
  });

  it("blocks an armed draft from hijacking a normal persist boot and allows explicit draft only", async () => {
    const { wrapper, request, open, click, start } = await openLinux({ defaultMode: "persist", draftArmed: true, draft });
    await start();
    expect(wrapper.text()).toContain("草稿启动标记");
    expect(request.mock.calls.some(([op]) => op === "pool-p3-start")).toBe(false);
    await open("update-mode");
    await click("update-mode-confirm");
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
    expect(request.mock.calls.some(([op]) => op === "pool-p3-draft")).toBe(false);
    expect(request).toHaveBeenCalledWith("pool-p3-start", { instanceId: linuxId, source: "linux-p3", mode: "draft" });
    expect(request.mock.calls.some(([op]) => op === "pool-p3-mode")).toBe(false);
  });

  it("rechecks the draft marker after a failed draft submission before allowing ordinary persist", async () => {
    const { wrapper, request, open, click, layers, start } = await openLinux({ defaultMode: "persist", draft });
    await open("update-mode");
    request.mockResolvedValueOnce({ ok: true, data: { ...layers } });
    request.mockResolvedValueOnce({ ok: true, data: { source: "linux-p3", instanceId: linuxId, status: "checked", slot: "v1" } });
    request.mockResolvedValueOnce({ ok: false, errorCode: "p3-not-submitted", message: "启动未提交" });
    await click("update-mode-confirm");
    expect(wrapper.text()).toContain("启动未提交");
    Object.assign(layers, { draftArmed: true });
    await start();
    expect(request.mock.calls.at(-1)?.[0]).toBe("pool-p3-layers");
    expect(request.mock.calls.filter(([op]) => op === "pool-p3-start")).toHaveLength(1);
    expect(wrapper.text()).toContain("草稿启动标记");
  });

  it("rejects unknown layer state and allows retry without starting with a guessed mode", async () => {
    const { wrapper, request, start, layers } = await openLinux({ defaultMode: "draft" });
    await start();
    expect(wrapper.text()).toContain("无法核实 Linux 启动模式");
    expect(request.mock.calls.some(([op]) => op === "pool-p3-start")).toBe(false);
    layers.defaultMode = "restore";
    await start();
    expect(request).toHaveBeenLastCalledWith("pool-p3-start", { instanceId: linuxId, source: "linux-p3", mode: "restore" });
  });

  it("confirms published Linux export and displays the returned manifest digest", async () => {
    const { wrapper, request, click, open } = await openLinux();
    await open("export");
    expect(request.mock.calls.map(([op]) => op)).toContain("pool-devices");
    await wrapper.get('[aria-label="Linux 移动盘"]').setValue("usb0");
    await wrapper.get('[aria-label="Linux 导出文件名"]').setValue(bundle);
    expect(request.mock.calls.some(([op]) => op === "pool-p3-export")).toBe(false);
    expect(wrapper.text()).toContain("V0 + V1");
    await click("p3-export-confirm");
    expect(request).toHaveBeenCalledWith("pool-p3-export", { instanceId: linuxId, device: "usb0", file: bundle });
    expect(wrapper.text()).toContain(digest);
  });

  it("binds the update digest to the previewed device, file and instance, then refreshes revisions", async () => {
    const { wrapper, request, click, preview, open } = await openLinux({}, [{ id: "usb0", label: "USB" }, { id: "usb1", label: "USB 2" }]);
    await open("incremental");
    expect(request.mock.calls.map(([op]) => op)).toContain("pool-devices");
    await wrapper.get('[aria-label="Linux 移动盘"]').setValue("usb0");
    await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-files", { device: "usb0" });
    const file = wrapper.get('[aria-label="Linux 更新文件"]');
    await file.setValue(bundle);
    const args = { instanceId: linuxId, device: "usb0", file: bundle };
    await click("p3-update-preview");
    expect(request).toHaveBeenCalledWith("pool-p3-update-preview", args);
    for (const text of [digest, "debian-lab", "r5", "1.0 GiB"]) expect(wrapper.text()).toContain(text);
    await file.setValue("other.cloudos.index");
    expect(wrapper.find('[data-action="p3-update-confirm"]').exists()).toBe(false);
    preview.manifestSha256 = "invalid";
    await click("p3-update-preview");
    expect(wrapper.find('[data-action="p3-update-confirm"]').exists()).toBe(false);
    expect(request.mock.calls.some(([op]) => op === "pool-p3-update")).toBe(false);
    preview.manifestSha256 = digest;
    await file.setValue(bundle);
    await click("p3-update-preview");
    expect(wrapper.find('[data-action="p3-update-confirm"]').exists()).toBe(true);
    await wrapper.get('[aria-label="Linux 移动盘"]').setValue("usb1");
    await flushPromises();
    expect(wrapper.find('[data-action="p3-update-confirm"]').exists()).toBe(false);
    await wrapper.get('[aria-label="Linux 移动盘"]').setValue("usb0");
    await flushPromises();
    await wrapper.get('[aria-label="Linux 更新文件"]').setValue(bundle);
    await click("p3-update-preview");
    await click("p3-update-confirm");
    expect(request).toHaveBeenCalledWith("pool-p3-update", { ...args, manifestSha256: digest });
    expect(wrapper.get(`[data-system-card="linux-p3:${linuxId}"]`).text()).toContain("r5");
    expect(wrapper.find('[data-action="p3-update-confirm"]').exists()).toBe(false);
  });

  it("invalidates the preview when the same bundle is selected for a sibling with the same name", async () => {
    const sibling = "c".repeat(32);
    const { wrapper, request, click } = await openLinux({}, undefined, [linuxId, sibling]);
    for (const instanceId of [linuxId, sibling]) {
      await openSystemAction(wrapper, `linux-p3:${instanceId}`, "incremental");
      await wrapper.get('[aria-label="Linux 移动盘"]').setValue("usb0");
      await flushPromises();
      await wrapper.get('[aria-label="Linux 更新文件"]').setValue(bundle);
      expect(wrapper.find('[data-action="p3-update-confirm"]').exists()).toBe(false);
      await click("p3-update-preview");
      expect(request).toHaveBeenLastCalledWith("pool-p3-update-preview", { instanceId, device: "usb0", file: bundle });
      expect(wrapper.find('[data-action="p3-update-confirm"]').exists()).toBe(true);
    }
    expect(request.mock.calls.some(([op]) => op === "pool-p3-update")).toBe(false);
  });

  it("does not offer a fabricated V1 on a root-only Linux instance", async () => {
    const { wrapper, request, open } = await openLinux({ defaultSlot: "v0", hasV1: false, currentRevision: 0, nextRevision: 1 });
    await open("snapshots");
    expect(wrapper.get('[role="dialog"]').text()).toContain("V0");
    expect(wrapper.find('[data-image-slot="V1"] input:enabled').exists()).toBe(false);
    expect(wrapper.get('[role="dialog"]').text()).not.toMatch(/V1 r\d/);
    expect(request.mock.calls.some(([op]) => op === "pool-p3-slot")).toBe(false);
  });

  it.each(["export", "incremental"] as const)("cannot submit %s without a mobile device", async action => {
    const { wrapper, request, open } = await openLinux({}, []);
    await open(action);
    expect(request.mock.calls.map(([op]) => op)).toContain("pool-devices");
    expect(wrapper.get('[role="dialog"]').text()).toContain("未检测到移动盘");
    expect(wrapper.get('[role="dialog"]').find('[data-action="p3-export-confirm"]:enabled, [data-action="p3-update-preview"]:enabled, [data-action="p3-update-confirm"]:enabled').exists()).toBe(false);
    expect(request.mock.calls.some(([op]) => op === "pool-p3-export" || op === "pool-p3-update")).toBe(false);
  });

  it("checks the latest published draft base even when ordinary boot defaults to V0", async () => {
    const { wrapper, request, open, click } = await openLinux({ defaultSlot: "v0" });
    await open("update-mode");
    expect(wrapper.get('[role="dialog"]').text()).toContain("V1 r2");
    await click("update-mode-confirm");
    expect(request).toHaveBeenCalledWith("pool-p3-check", { instanceId: linuxId, source: "linux-p3", slot: "v1" });
    expect(request).toHaveBeenLastCalledWith("pool-p3-start", { instanceId: linuxId, source: "linux-p3", mode: "draft" });
  });

  it("creates and checks one draft after explicit update consent without another dialog", async () => {
    const { wrapper, request, open, click } = await openLinux();
    await open("update-mode");
    expect(request.mock.calls.some(([op]) => op === "pool-p3-draft")).toBe(false);
    await click("update-mode-confirm");
    expect(request.mock.calls.filter(([op]) => op === "pool-p3-draft")).toEqual([["pool-p3-draft", { instanceId: linuxId, action: "begin" }]]);
    expect(request.mock.calls.slice(-3).map(([op]) => op)).toEqual(["pool-p3-layers", "pool-p3-check", "pool-p3-start"]);
    expect(request).toHaveBeenCalledWith("pool-p3-start", { instanceId: linuxId, source: "linux-p3", mode: "draft" });
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
    expect(request.mock.calls.filter(([op]) => op === "pool-p3-start")).toHaveLength(1);
    expect(request.mock.calls.some(([op]) => op === "pool-p3-mode")).toBe(false);
  });

  it.each(["publish", "discard"])("cancels without writing and requires explicit draft %s", async action => {
    const { wrapper, request, open, click } = await openLinux({ draft });
    const writes = () => request.mock.calls.filter(([op]) => op === "pool-p3-draft");
    await open("merge");
    expect(wrapper.find('[data-action="close-system-dialog"]').exists()).toBe(false);
    expect(wrapper.get("h1").text()).toBe("启动桌面");
    await click("merge-cancel");
    expect(writes()).toEqual([]);
    await open("merge");
    if (action === "discard") {
      await click("merge-discard");
      expect(writes()).toEqual([]);
      await click("merge-discard-confirm");
    } else {
      await click("merge-confirm");
    }
    expect(writes()).toEqual([["pool-p3-draft", { instanceId: linuxId, action }]]);
  });

  it("guards a persist lineage conflict without blocking discard", async () => {
    const { wrapper, open, click, request } = await openLinux({ defaultMode: "persist", hasPersistentLayer: true, persistentSlot: "v0",
      conflictWithV1: true, conflictReason: "工作层来自 V0，禁止覆盖已前进的 V1" });
    await open("boot");
    await click("mode-restore");
    expect(wrapper.get<HTMLButtonElement>('[data-action="p3-persist-save"]').element.disabled).toBe(true);
    expect(wrapper.get<HTMLButtonElement>('[data-action="p3-persist-discard"]').element.disabled).toBe(false);
    expect(request.mock.calls.some(([op]) => op === "pool-p3-mode")).toBe(false);
  });

  it("isolates Linux P3 info, V0/V1 slots and compatible personal data disks", async () => {
    const linuxId = "1".repeat(32);
    const lnxDiskId = "2".repeat(32);
    const winDiskId = "3".repeat(32);
    let defaultSlot: "v0" | "v1" = "v1";
    const calls: Array<{ op: string; args: Record<string, unknown> }> = [];

    vi.stubGlobal("cloudosMaintenance", {
      request: vi.fn(async (op: string, args: Record<string, unknown>) => {
        calls.push({ op, args });
        if (op === "pool-inventory") {
          return {
            ok: true,
            data: {
              schemaVersion: 1,
              systems: [
                {
                  instanceId: linuxId,
                  name: "Ubuntu 24.04",
                  osType: "linux",
                  version: `${defaultSlot.toUpperCase()} r2`,
                  defaultSlot: defaultSlot.toUpperCase(),
                  source: "linux-p3"
                }
              ]
            }
          };
        }
        if (op === "pool-inspect") {
          return {
            ok: true,
            data: {
              instanceId: linuxId,
              source: "linux-p3",
              bootable: false,
              bootReason: "请先检查启动",
              canDelete: false,
              deleteReason: "P3 清单只读。"
            }
          };
        }
        if (op === "pool-p3-layers") {
          return {
            ok: true,
            data: {
              instanceId: linuxId,
              defaultSlot,
              defaultMode: "restore",
              hasV1: true,
              currentRevision: 2,
              nextRevision: 3,
              hasPersistentLayer: false,
              conflictWithV1: false
            }
          };
        }
        if (op === "pool-p3-slot") {
          defaultSlot = args.slot as "v0" | "v1";
          return { ok: true, data: { instanceId: linuxId } };
        }
        if (op === "pool-datadisk-list") {
          return {
            ok: true,
            data: [
              { diskId: lnxDiskId, name: "Linux 个人盘", osType: "linux", format: "ext4", capacityBytes: 64 * 1048576 },
              { diskId: winDiskId, name: "Windows 个人盘", osType: "windows", format: "vhdx", capacityBytes: 128 * 1048576 }
            ]
          };
        }
        if (op === "pool-datadisk-bind") {
          return { ok: true, data: { diskId: lnxDiskId, boundInstanceId: linuxId } };
        }
        return { ok: true, data: {} };
      })
    });

    const wrapper = mount(SimpleDesktop, {
      attachTo: document.body,
      props: {
        runtime: makeEmptyRuntime(),
        listImports: true,
        canInspect: true,
        p3Start: true,
        p3Manage: true,
        canDatadisk: true
      }
    });
    await flushPromises();

    const key = `linux-p3:${linuxId}`;
    await openSystemAction(wrapper, key, "info");
    const info = wrapper.get('[role="dialog"]');
    expect(info.text()).toContain("Ubuntu 24.04");
    expect(info.find('input, select, [data-action]:not([data-action="close-system-dialog"])').exists()).toBe(false);
    expect(calls.some(({ op }) => op === "pool-devices" || op === "pool-datadisk-list")).toBe(false);
    await openSystemAction(wrapper, key, "snapshots");
    await wrapper.get('[data-image-slot="V0"] input').setValue(true);
    expect(calls.some(({ op }) => op === "pool-p3-slot")).toBe(false);
    await clickAction(wrapper, "image-switch-slot");
    expect(calls).toContainEqual({ op: "pool-p3-slot", args: { instanceId: linuxId, slot: "v0" } });
    await openSystemAction(wrapper, key, "datadisk");
    expect(wrapper.text()).toContain("Linux 个人盘");
    expect(wrapper.text()).not.toContain("Windows 个人盘");
    await wrapper.find('[data-action="datadisk-bind"]').trigger("click");
    await flushPromises();
    expect(calls).toContainEqual({ op: "pool-datadisk-bind", args: { diskId: lnxDiskId, instanceId: linuxId, osType: "linux", source: "linux-p3" } });
  });

  it.each(["restore", "persist"])("automatically checks and starts a one-time Windows %s boot via BootNext", async mode => {
    const winId = "f".repeat(32);
    let defaultSlot = "V0";
    const calls: Array<{ op: string; args: Record<string, unknown> }> = [];
    vi.stubGlobal("cloudosMaintenance", {
      request: vi.fn(async (op: string, args: Record<string, unknown>) => {
        calls.push({ op, args });
        if (op === "pool-inventory") {
          return {
            ok: true,
            data: {
              schemaVersion: 1,
              systems: [{ instanceId: winId, name: "Windows 10 实例 B", osType: "windows", version: "V1 r2", v1Revision: 2, defaultSlot }]
            }
          };
        }
        if (op === "pool-win-slot") {
          defaultSlot = String(args.slot);
          return { ok: true, data: { instanceId: winId, slot: defaultSlot } };
        }
        if (op === "pool-win-check") {
          return { ok: true, data: { instanceId: winId, status: "checked" } };
        }
        if (op === "pool-win-start") {
          return { ok: true, data: { instanceId: winId, mode, status: "reboot-requested" } };
        }
        return { ok: true, data: {} };
      })
    });

    const wrapper = mount(SimpleDesktop, {
      attachTo: document.body,
      props: {
        runtime: makeEmptyRuntime(),
        listImports: true,
        winStart: true
      }
    });
    await flushPromises();

    const key = `pool:${winId}`;
    for (const slot of ["V1", "V0"]) {
      await openSystemAction(wrapper, key, "snapshots");
      await wrapper.get(`[data-image-slot="${slot}"] input`).setValue(true);
      await clickAction(wrapper, "image-switch-slot");
      expect(calls).toContainEqual({ op: "pool-win-slot", args: { instanceId: winId, slot } });
      expect(wrapper.get('[data-action="image-switch-slot"]').attributes("disabled")).toBeDefined();
      await closeSystemDialog(wrapper);
    }
    if (mode === "persist") {
      await openSystemAction(wrapper, key, "boot");
      expect(wrapper.get('[role="dialog"]').text()).toContain("仅本次启动");
      expect(wrapper.get('[data-action="mode-restore"]').attributes("aria-pressed")).toBe("true");
      await clickAction(wrapper, "mode-keep");
      expect(wrapper.find('[data-action="win-check"]').exists()).toBe(false);
      await clickAction(wrapper, "win-mode-continue");
    } else {
      await wrapper.get(`[data-system-start="${key}"]`).trigger("click");
      await flushPromises();
    }
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
    expect(calls.slice(-2).map(({ op }) => op)).toEqual(["pool-win-check", "pool-win-start"]);
    expect(calls.filter(({ op }) => op === "pool-win-start")).toEqual([{ op: "pool-win-start", args: { instanceId: winId, mode } }]);
  });
});
