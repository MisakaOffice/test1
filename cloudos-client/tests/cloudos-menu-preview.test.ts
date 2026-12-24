import { mount } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import CloudOSBootApp from "../src/app/CloudOSBootApp.vue";
import { createPreview, previewRuntime } from "../src/preview/preview-fixture";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import { clickAction, openSystemAction, openSystemMenu } from "./system-menu-helpers";

const search = "?cloudos=preview&menu=multi";
const ubuntu = { instanceId: "1".repeat(32) };
const debian = { instanceId: "2".repeat(32) };
const windows = { instanceId: "b".repeat(32) };
const linux = { ...ubuntu, source: "linux-p3" };

async function finish<Result>(promise: Promise<Result>) {
  await vi.advanceTimersByTimeAsync(1000);
  return promise;
}

function demo(query = search) {
  const { runtime, request } = createPreview(getCloudOSRuntime(), query);
  const call = (op: Parameters<typeof request>[0], args: Record<string, unknown> = {}) => finish(request(op, args));
  return { runtime, request, call };
}

describe("CloudOS browser menu preview", () => {
  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); });

  it("keeps the original repair and snapshot demos unless menu=multi is selected", async () => {
    const { runtime, call } = demo("?cloudos=preview");
    expect(await finish(runtime.discover())).toMatchObject({ systems: [
      { id: "office" }, { id: "lab" }, { id: "repair", ready: false }, { id: "repair-done" }
    ] });
    expect(await call("pool-inventory")).toMatchObject({ data: { systems: [{ ...windows, name: "考试系统" }] } });
    expect((await call("pool-p3-layers", ubuntu)).ok).toBe(false);
  });

  it.each(["?cloudos=preview", search])("receives a new system only after confirmation and installation in %s", async query => {
    const { runtime, call } = demo(query);
    expect(await call("status")).toMatchObject({ data: { capabilities: expect.arrayContaining(["pool-p3-layers"]) } });
    const inventory = async () => ((await call("pool-inventory")).data as { systems: unknown[] }).systems;
    const before = await inventory();
    const lan = runtime.desktopLan;
    const enter = { role: "receiver" as const, interface: "preview0", linuxInstance: "new" };
    expect((await lan("enter", { ...enter, role: "sender" })).ok).toBe(false);
    expect((await lan("enter", { ...enter, interface: "missing" })).ok).toBe(false);
    const invite = async () => {
      const status = await lan("status", {});
      if (!status.ok) throw new Error(status.message);
      expect(status.result.offers[0]).toMatchObject({ action: "full", fingerprint: expect.stringMatching(/^[a-f0-9]{64}$/) });
      return { offerId: status.result.offers[0].id };
    };
    expect(await lan("enter", enter)).toMatchObject({ result: { role: "receiver", phase: "ready", offers: [] } });
    const rejected = await invite();
    expect(await lan("reject", rejected)).toMatchObject({ result: { offers: [] } });
    expect(await lan("status", {})).toMatchObject({ result: { offers: [] } });
    await lan("leave", {});
    await lan("enter", enter);
    const offer = await invite();
    expect((await lan("accept", rejected)).ok).toBe(false);
    expect(await lan("accept", offer)).toMatchObject({ result: { phase: "receiving", offers: [] } });
    expect((await lan("accept", offer)).ok).toBe(false);
    expect(await lan("status", {})).toMatchObject({ result: { phase: "receiving", completedBytes: 2 ** 29 } });
    expect(await lan("cancel", {})).toMatchObject({ result: { phase: "cancelled" } });
    expect(await lan("accept", await invite())).toMatchObject({ result: { resumedBytes: 2 ** 29 } });
    expect(await lan("status", {})).toMatchObject({ result: { phase: "verifying" } });
    expect(await lan("status", {})).toMatchObject({ result: { phase: "installing" } });
    expect(await inventory()).toEqual(before);
    expect(await lan("status", {})).toMatchObject({ result: { phase: "done", revision: 2 } });
    await lan("status", {});
    await lan("leave", {});
    expect(await inventory()).toEqual([...before, expect.objectContaining({ source: "linux-p3", version: "V1 r2", name: "Fedora 42" })]);
    expect(await demo(query).call("pool-inventory")).toMatchObject({ data: { systems: before } });
  });

  it("only enrolls Windows once on a blank preview", async () => {
    const { runtime, call } = demo("?cloudos=preview&menu=blank");
    const enter = { role: "receiver" as const, interface: "preview0", windowsFirstInstall: true as const };
    expect(await call("status")).toMatchObject({ data: { capabilities: expect.arrayContaining(["lan-windows-first-install"]) } });
    expect(await runtime.desktopLan("enter", enter)).toMatchObject({ result: { windowsFirstInstall: true, revision: 0 } });
    const invited = await runtime.desktopLan("status", {});
    if (!invited.ok) throw new Error(invited.message);
    await runtime.desktopLan("accept", { offerId: invited.result.offers[0].id });
    for (const phase of ["receiving", "verifying", "installing", "done"]) {
      expect(await runtime.desktopLan("status", {})).toMatchObject({ result: { phase } });
    }
    await runtime.desktopLan("leave", {});
    expect(await finish(runtime.discover())).toMatchObject({ systems: [{ osType: "windows", ready: true, version: "V1 r3" }] });
    expect((await runtime.desktopLan("enter", enter)).ok).toBe(false);
    expect((await demo().runtime.desktopLan("enter", enter)).ok).toBe(false);
  });

  it("renders four editable cards through the installed preview bridge", async () => {
    const { runtime, request } = demo();
    vi.stubGlobal("cloudos", runtime);
    vi.stubGlobal("cloudosMaintenance", { request });
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body });
    try {
      await vi.advanceTimersByTimeAsync(1500);
      const keys = ["lab", `linux-p3:${ubuntu.instanceId}`, `linux-p3:${debian.instanceId}`, `pool:${windows.instanceId}`];
      expect(wrapper.findAll("[data-system-menu]").map(button => button.attributes("data-system-menu"))).toEqual(keys);
      for (const key of keys) expect(wrapper.find(`[data-system-start="${key}"]`).exists()).toBe(true);
      expect(wrapper.text()).toContain("Ubuntu");
      expect(wrapper.text()).toContain("Debian");
      const key = `linux-p3:${debian.instanceId}`;
      const menu = await openSystemMenu(wrapper, key);
      await vi.advanceTimersByTimeAsync(500);
      expect(menu.textContent).toContain("继续映像更新模式");
      expect(menu.querySelector('[data-system-menu-item="export"]')?.getAttribute("aria-disabled")).toBe("true");
      await openSystemAction(wrapper, key, "merge");
      await vi.advanceTimersByTimeAsync(500);
      expect(wrapper.text()).toContain("V1 r2");
      await clickAction(wrapper, "merge-confirm");
      await vi.advanceTimersByTimeAsync(1000);
      const refreshed = await openSystemMenu(wrapper, key);
      await vi.advanceTimersByTimeAsync(500);
      expect(refreshed.querySelector('[data-system-menu-item="merge"]')).toBeNull();
      expect(refreshed.textContent).toContain("进入映像更新模式");
    } finally { wrapper.unmount(); }
  });

  it.each(["persist-publish", "persist-discard"] as const)("creates the main persistent layer only at boot and resolves it with %s", async operation => {
    const { runtime } = demo();
    const policy = await finish(runtime.desktopMode("lab", "keep"));
    expect(policy).toMatchObject({ ok: true, mode: "keep", imageUpdates: { draft: false } });
    expect(policy).not.toHaveProperty("imageUpdates.persistent");
    for (const action of ["update", "resume", "rollback", "publish", "discard", "persist-publish", "persist-discard"] as const) {
      expect(await finish(runtime.desktopImage("lab", action))).toMatchObject({ ok: false });
    }
    const started = await finish(runtime.desktopStart("lab"));
    expect(started).toMatchObject({ ok: true, mode: "keep", imageUpdates: { persistent: true, draft: false } });
    expect(await finish(runtime.desktopStart("lab"))).toEqual(started);
    expect(await finish(runtime.desktopMode("lab", "restore", "factory-baseline"))).toMatchObject({ ok: false });
    for (const action of ["update", "resume", "rollback", "publish", "discard"] as const) {
      expect(await finish(runtime.desktopImage("lab", action))).toMatchObject({ ok: false });
    }
    const result = await finish(runtime.desktopImage("lab", operation));
    expect(result).toMatchObject({ ok: true, mode: "restore", imageUpdates: { draft: false, publishedRevision: operation === "persist-publish" ? 4 : 3 } });
    expect(result).not.toHaveProperty("imageUpdates.persistent");
    expect(await finish(runtime.desktopStatus("lab"))).not.toHaveProperty("imageUpdates.persistent");
  });

  it("cannot replace an existing V1 with a persistent V0 branch", async () => {
    const { runtime } = demo();
    await finish(runtime.desktopImage("lab", "rollback"));
    await finish(runtime.desktopMode("lab", "keep"));
    const started = await finish(runtime.desktopStart("lab"));
    expect(await finish(runtime.desktopImage("lab", "persist-publish"))).toMatchObject({ ok: false });
    expect(await finish(runtime.desktopStart("lab"))).toEqual(started);
    expect(await finish(runtime.desktopImage("lab", "persist-discard"))).toMatchObject({ mode: "restore", imageUpdates: { version: "V0", previous: "V1", publishedRevision: 3 } });
  });

  it("returns a new release ID for each persistent publish", async () => {
    const { runtime } = demo();
    const releases = new Set<string>();
    for (const revision of [4, 5]) {
      await finish(runtime.desktopMode("lab", "keep"));
      await finish(runtime.desktopStart("lab"));
      const reply = await finish(runtime.desktopImage("lab", "persist-publish"));
      expect(reply).toMatchObject({ ok: true, imageUpdates: { publishedRevision: revision } });
      if (reply.ok && reply.imageUpdates?.publishedReleaseId) releases.add(reply.imageUpdates.publishedReleaseId);
    }
    expect(releases.size).toBe(2);
  });

  it("preserves an old keep draft until explicitly discarded, then permits the first V1", async () => {
    const runtime = previewRuntime(getCloudOSRuntime(), undefined, { lab: {
      systemId: "lab", mode: "keep", ready: true, baseline: "factory-baseline", canSnapshot: false, snapshots: [],
      factoryBaseline: { id: "factory-baseline", name: "V0" }, imageUpdates: { version: "V0", previous: "", draft: true }
    } });
    expect(await finish(runtime.desktopStart("lab"))).toMatchObject({ ok: false });
    expect(await finish(runtime.desktopImage("lab", "discard"))).toMatchObject({ ok: false });
    expect(await finish(runtime.desktopMode("lab", "restore", "factory-baseline"))).toMatchObject({ mode: "restore", imageUpdates: { draft: true } });
    expect(await finish(runtime.desktopMode("lab", "keep"))).toMatchObject({ ok: false });
    await finish(runtime.desktopImage("lab", "discard"));
    await finish(runtime.desktopMode("lab", "keep"));
    await finish(runtime.desktopStart("lab"));
    expect(await finish(runtime.desktopImage("lab", "persist-publish"))).toMatchObject({ mode: "restore", imageUpdates: { version: "V1", previous: "V0", draft: false, publishedRevision: 1 } });
  });

  it("keeps main-system changes in this preview only", async () => {
    const { runtime, call } = demo();
    expect(await finish(runtime.desktopStatus("lab"))).toMatchObject({ ok: true, imageUpdates: { version: "V1", draft: false, publishedRevision: 3 } });
    await call("factory-rename", { systemId: "lab", name: "教学机" });
    expect(await finish(runtime.discover())).toMatchObject({ systems: [{ name: "教学机" }] });
    await finish(runtime.desktopImage("lab", "update"));
    expect(await finish(runtime.desktopImage("lab", "persist-discard"))).toMatchObject({ ok: false });
    expect(await finish(runtime.desktopImage("lab", "persist-publish"))).toMatchObject({ ok: false });
    expect(await finish(runtime.desktopStatus("lab"))).toMatchObject({ imageUpdates: { draft: true } });
    await finish(runtime.desktopImage("lab", "publish"));
    expect(await finish(runtime.discover())).toMatchObject({ systems: [{ name: "教学机", version: "V1 r4" }] });
    expect(await finish(runtime.desktopImage(ubuntu.instanceId, "update"))).toMatchObject({ ok: false });
    const fresh = demo().runtime;
    expect(await finish(fresh.desktopStatus("lab"))).toMatchObject({ imageUpdates: { draft: false, publishedRevision: 3 } });
    expect(await finish(fresh.discover())).toMatchObject({ systems: [{ name: expect.stringContaining("Windows") }] });
    expect((await runtime.reboot()).ok).toBe(false);
  });

  it.each(["save", "discard"])("requires an explicit %s for persistent changes and refreshes the selected slot", async action => {
    const { call } = demo();
    const original = await call("pool-p3-layers", ubuntu);
    const restore = { ...ubuntu, mode: "restore" };
    expect((await call("pool-p3-mode", restore)).ok).toBe(false);
    await call("pool-p3-mode", { ...restore, action: "cancel" });
    expect(await call("pool-p3-layers", ubuntu)).toEqual(original);
    expect(await call("pool-p3-mode", { ...restore, action })).toMatchObject({ ok: true, data: ubuntu });
    expect(original.data).toMatchObject({ defaultMode: "persist", persistentSlot: "v1", hasPersistentLayer: true, currentRevision: 3 });
    const revision = action === "save" ? 4 : 3;
    expect(await call("pool-p3-layers", ubuntu)).toMatchObject({ data: { defaultMode: "restore", hasPersistentLayer: false, currentRevision: revision, nextRevision: revision + 1 } });
    await call("pool-p3-slot", { ...ubuntu, slot: "v0" });
    expect(await call("pool-p3-layers", ubuntu)).toMatchObject({ data: { defaultSlot: "v0", hasV1: true } });
    expect(await call("pool-inventory")).toMatchObject({ data: { systems: expect.arrayContaining([expect.objectContaining({ ...ubuntu, defaultSlot: "V0" })]) } });
  });

  it("separates draft, ordinary boot and published revisions on the V0-only instance", async () => {
    const { call } = demo();
    const target = { ...debian, source: "linux-p3" };
    expect(await call("pool-inspect", target)).toMatchObject({ data: { ...target, bootable: false, linuxInspection: { layout: expect.any(String) } } });
    expect(await call("pool-p3-layers", debian)).toMatchObject({ data: { defaultSlot: "v0", hasV1: false, draft: { baseSlot: "v0" } } });
    expect((await call("pool-p3-slot", { ...debian, slot: "v1" })).ok).toBe(false);
    expect(await call("pool-p3-check", target)).toMatchObject({ data: { ...target, status: "checked" } });
    expect(await call("pool-p3-start", { ...target, mode: "draft" })).toMatchObject({ data: { ...target, mode: "draft", status: "reboot-requested" } });
    await call("pool-p3-draft", { ...debian, action: "discard" });
    await call("pool-p3-mode", { ...debian, mode: "persist" });
    const layers = await call("pool-p3-layers", debian);
    expect(layers.data).toMatchObject({ defaultMode: "persist", hasV1: false });
    expect(layers.data).not.toHaveProperty("draft");
    await call("pool-p3-draft", { ...debian, action: "begin" });
    await call("pool-p3-draft", { ...debian, action: "publish" });
    expect(await call("pool-p3-layers", debian)).toMatchObject({ data: { hasV1: true, defaultSlot: "v1", currentRevision: 2 } });
    expect(await call("pool-p3-layers", ubuntu)).toMatchObject({ data: { currentRevision: 3 } });
  });

  it("persists imported Windows mode independently of start and blocks resetting changes", async () => {
    const { call } = demo();
    expect(await call("status")).toMatchObject({ data: { capabilities: expect.arrayContaining(["pool-win-mode"]) } });
    expect((await call("pool-win-mode", { ...windows, mode: "persist" })).ok).toBe(false);
    await call("pool-deploy-boot", windows);
    const persist = { ...windows, mode: "persist" };
    const restore = { ...windows, mode: "restore" };
    expect(await call("pool-win-mode", persist)).toMatchObject({ data: { ...windows, defaultMode: "persist" } });
    expect(await call("pool-win-mode", restore)).toMatchObject({ data: { ...windows, defaultMode: "restore" } });
    await call("pool-win-mode", persist);
    expect(await call("pool-inventory")).toMatchObject({ data: { systems: expect.arrayContaining([expect.objectContaining({ ...windows, defaultMode: "persist" })]) } });
    expect(await call("pool-win-check", windows)).toMatchObject({ data: { defaultMode: "persist" } });
    expect((await call("pool-win-start", restore)).ok).toBe(false);
    expect((await call("pool-win-slot", { ...windows, slot: "V1" })).ok).toBe(false);
    await call("pool-win-start", persist);
    expect((await call("pool-win-mode", restore)).ok).toBe(false);
    expect(await call("pool-inspect", windows)).toMatchObject({ data: { defaultMode: "persist" } });
  });

  it("binds preview resolutions to the current Windows working layer and revision", async () => {
    const { call } = demo();
    expect(await call("status")).toMatchObject({ data: { capabilities: expect.arrayContaining(["pool-win-resolve"]) } });
    const current = async () => {
      const inventory = (await call("pool-inventory")).data as { systems: { instanceId: string; activeId?: string }[] };
      return inventory.systems.find(row => row.instanceId === windows.instanceId)!;
    };
    await call("pool-deploy-boot", windows);
    const persist = { ...windows, mode: "persist" };
    await call("pool-win-mode", persist);
    await call("pool-win-start", persist);
    const activeId = (await current()).activeId;
    expect(activeId).toMatch(/^[a-f0-9]{64}$/);
    const discard = { ...windows, action: "discard", slot: "V0", revision: 3, activeId };
    for (const change of [{ action: "save" }, { activeId: undefined }, { slot: "V1" }, { revision: 2 }]) {
      expect((await call("pool-win-resolve", { ...discard, ...change })).ok).toBe(false);
    }
    expect(await call("pool-win-resolve", discard)).toEqual({ ok: true, data: { ...windows, defaultMode: "restore", defaultSlot: "V0", v1Revision: 3 } });
    expect((await current()).activeId).toBeUndefined();
    await call("pool-win-mode", persist);
    expect((await current()).activeId).not.toBe(activeId);
    expect((await call("pool-win-resolve", discard)).ok).toBe(false);
    await call("pool-win-mode", { ...windows, mode: "restore" });
    await call("pool-win-slot", { ...windows, slot: "V1" });
    await call("pool-win-mode", persist);
    const save = { ...discard, action: "save", slot: "V1", activeId: (await current()).activeId };
    const result = { ...windows, defaultMode: "restore", defaultSlot: "V1", v1Revision: 4 };
    expect(await call("pool-win-resolve", save)).toEqual({ ok: true, data: result });
    expect(await current()).toMatchObject(result);
  });

  it("deploys imported Windows separately from slot selection and one-shot start", async () => {
    const { call } = demo();
    expect(await call("pool-inspect", windows)).toMatchObject({ data: { bootState: "deployment-needed", canDelete: true } });
    expect((await call("pool-win-check", windows)).ok).toBe(false);
    expect(await call("pool-deploy-boot", windows)).toMatchObject({ data: { ...windows, schemaVersion: 1, status: "registered", firmwareEntry: expect.stringMatching(/^Boot[0-9A-F]{4}$/) } });
    expect(await call("pool-inspect", windows)).toMatchObject({ data: { canDelete: false, bootable: false } });
    expect((await call("pool-delete", windows)).ok).toBe(false);
    expect((await call("pool-win-slot", { ...ubuntu, slot: "V1" })).ok).toBe(false);
    expect(await call("pool-win-slot", { ...windows, slot: "V1" })).toMatchObject({ data: { ...windows, slot: "V1" } });
    expect(await call("pool-win-check", windows)).toMatchObject({ data: { ...windows, status: "checked" } });
    expect(await call("pool-win-start", { ...windows, mode: "restore" })).toMatchObject({ data: { ...windows, status: "reboot-requested" } });
    expect(await call("pool-inspect", windows)).toMatchObject({ data: { defaultSlot: "V1" } });
  });

  it("retains compatible personal disks across rename, unbind and deletion", async () => {
    const { call } = demo();
    const disk = { name: "资料", osType: "linux", capacityMiB: 1024 };
    const { data } = await call("pool-datadisk-create", disk);
    expect(data).toMatchObject({ name: disk.name, format: "ext4", capacityBytes: 1024 ** 3 });
    const { diskId } = data as { diskId: string };
    const binding = { ...linux, diskId, osType: "linux" };
    expect((await call("pool-datadisk-bind", { ...windows, diskId, osType: "windows" })).ok).toBe(false);
    await call("pool-datadisk-bind", binding);
    await call("pool-p3-rename", { ...ubuntu, name: "教学 Linux" });
    expect(await call("pool-inspect", linux)).toMatchObject({ data: { name: "教学 Linux", dataDiskId: diskId } });
    await call("pool-datadisk-unbind", binding);
    expect((await call("pool-inspect", linux)).data).not.toHaveProperty("dataDiskId");
    await call("pool-datadisk-bind", binding);
    await call("pool-p3-delete", ubuntu);
    expect((await call("pool-p3-layers", ubuntu)).ok).toBe(false);
    expect((await call("pool-datadisk-list")).data).toContainEqual({ diskId, name: disk.name, osType: "linux", format: "ext4", capacityBytes: 1024 ** 3 });
  });

  it("checks the simulated USB manifest before applying an incremental update", async () => {
    const { call } = demo();
    const [device] = (await call("pool-devices")).data as { id: string }[];
    const [file] = (await call("pool-files", { device: device.id })).data as { name: string }[];
    const args = { ...ubuntu, device: device.id, file: file.name };
    expect(await call("pool-p3-export", { ...args, file: "test.cloudos.qcow2" })).toMatchObject({ data: { ...ubuntu, file: "test.cloudos.qcow2", manifestSha256: expect.stringMatching(/^[a-f0-9]{64}$/) } });
    const preview = (await call("pool-p3-update-preview", args)).data as { manifestSha256: string; revision: number };
    expect(preview).toMatchObject({ slot: "V1", sourceSystem: expect.any(String), manifestSha256: expect.stringMatching(/^[a-f0-9]{64}$/) });
    expect((await call("pool-p3-update", { ...args, manifestSha256: "wrong" })).ok).toBe(false);
    const update = { ...args, manifestSha256: preview.manifestSha256 };
    expect(await call("pool-p3-update", update)).toMatchObject({ ok: true, data: ubuntu });
    expect((await call("pool-p3-update", update)).ok).toBe(false);
    expect(await call("pool-p3-layers", ubuntu)).toMatchObject({ data: { currentRevision: preview.revision, defaultMode: "persist", hasPersistentLayer: true } });
  });

  it("uses the selected Linux revision for simulated LAN and only the primary Windows for portable jobs", async () => {
    const { runtime } = demo();
    const status = await runtime.desktopLan("status", {});
    if (!status.ok) throw new Error(status.message);
    const enter = { role: "sender" as const, interface: status.result.interfaces[0].name, linuxInstance: debian.instanceId };
    expect(await runtime.desktopLan("enter", enter)).toMatchObject({ result: { role: "sender", linuxInstance: debian.instanceId, revision: 1 } });
    expect(await runtime.desktopLan("leave", {})).toMatchObject({ result: { role: "off" } });
    const media = await runtime.desktopPortableDevices("lab");
    if (!media.ok) throw new Error(media.message);
    const device = media.devices[0].id;
    expect((await runtime.desktopPortableExport(ubuntu.instanceId, device)).ok).toBe(false);
    const job = await runtime.desktopPortableExport("lab", device);
    if (!job.ok) throw new Error(job.message);
    expect(await runtime.desktopPortableStatus("lab", job.jobId)).toMatchObject({ ok: true, state: "done" });
  });

  it("keeps Windows media storage-only on a blank pool", async () => {
    const { call } = demo("?cloudos=preview&menu=blank");
    const [device] = (await call("pool-devices")).data as { id: string }[];
    const files = (await call("pool-files", { device: device.id })).data as { name: string }[];
    const args = { device: device.id, file: files.find(file => file.name.startsWith("windows"))?.name, name: "备份" };
    const preview = await call("pool-preview", args);
    expect(preview.data).toMatchObject({ storageOnly: true });
    const added = await call("pool-add", { ...args, token: (preview.data as { token: string }).token });
    expect(added.data).toMatchObject({ storageOnly: true });
    expect(await call("pool-inventory")).toMatchObject({ data: { systems: [{ osType: "windows", bootState: "assets-missing", bootable: false }] } });
    expect((await call("pool-deploy-boot", { instanceId: (added.data as { instanceId: string }).instanceId })).ok).toBe(false);
  });

  it("adds a separate system only for the previewed name and file", async () => {
    const { call } = demo();
    const [device] = (await call("pool-devices")).data as { id: string }[];
    const [file] = (await call("pool-files", { device: device.id })).data as { name: string }[];
    const args = { device: device.id, file: file.name, name: "新系统" };
    const { token } = (await call("pool-preview", args)).data as { token: string };
    expect((await call("pool-add", { ...args, name: "其他系统", token })).ok).toBe(false);
    const added = await call("pool-add", { ...args, token });
    expect(added.data).toMatchObject({ name: args.name, instanceId: expect.stringMatching(/^[a-f0-9]{32}$/) });
    expect(await call("pool-inventory")).toMatchObject({ data: { systems: expect.arrayContaining([expect.objectContaining({ name: args.name, source: "linux-p3" })]) } });
  });
});
