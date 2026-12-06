import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import CloudOSBootApp from "../src/cloudos/CloudOSBootApp.vue";
import SimpleDesktop from "../src/cloudos/SimpleDesktop.vue";
import { getCloudOSRuntime } from "../src/cloudos/runtime";
import type { CloudOSRuntimeApi, CloudOSSystem } from "../src/cloudos/types";

type DesktopResult = Awaited<ReturnType<CloudOSRuntimeApi["desktopStatus"]>>;
type DesktopStatus = Extract<DesktopResult, { ok: true }>;

const office: CloudOSSystem = {
  id: "office",
  name: "办公 Windows",
  osType: "windows",
  bootMode: "uefi",
  ready: false
};
const firstSnapshot = { id: "first", name: "初始快照", createdAt: "2026-12-01T08:00:00Z" };
const secondSnapshot = { id: "second", name: "更新后的快照", createdAt: "2026-12-04T08:00:00Z" };
const journalRefusal = "C: NTFS journal is dirty, cached for Fast Startup, or unsupported; fully shut down Windows";
const flagsRefusal = "C: NTFS volume flags indicate a dirty or unsupported state";
const hibernationRefusal = "C: Windows is hibernated or the hibernation header is not verifiably inactive; fully shut down Windows";
const pendingRollbackReason = `上次回滚未完成，请在快照管理中重试「${firstSnapshot.name}」。`;
const fallbackRuntime = getCloudOSRuntime();
const captureProgress = { event: "snapshot-progress", phase: "capture", done: 512, total: 1024 } as const;

function status(systemId: string, overrides: Partial<DesktopStatus> = {}): DesktopStatus {
  return { ok: true, systemId, mode: "keep", baseline: "", snapshots: [], ready: true, canSnapshot: true, ...overrides };
}

function makeRuntime(systems = [office]) {
  return {
    ...fallbackRuntime,
    discover: vi.fn<CloudOSRuntimeApi["discover"]>().mockResolvedValue({
      systems,
      snapshots: [],
      targetDisks: [{ path: "/dev/sdb", model: "VMware Virtual Disk", serial: "disk-2", sizeBytes: 1000, systemDisk: false }]
    }),
    desktopStatus: vi.fn<CloudOSRuntimeApi["desktopStatus"]>().mockImplementation(async (systemId) => status(systemId)),
    desktopMode: vi.fn<CloudOSRuntimeApi["desktopMode"]>(),
    desktopCreate: vi.fn<CloudOSRuntimeApi["desktopCreate"]>(),
    desktopRollback: vi.fn<CloudOSRuntimeApi["desktopRollback"]>(),
    desktopStart: vi.fn<CloudOSRuntimeApi["desktopStart"]>(),
    desktopImage: vi.fn<CloudOSRuntimeApi["desktopImage"]>(),
    reboot: vi.fn<CloudOSRuntimeApi["reboot"]>(),
    shutdown: vi.fn<CloudOSRuntimeApi["shutdown"]>()
  };
}

function mountBoot(runtime: CloudOSRuntimeApi, attachTo?: HTMLElement) {
  vi.stubGlobal("cloudos", runtime);
  vi.stubGlobal("cloudosMaintenance", { request: async () => ({ ok: true, data: { environment: "installed", capabilities: [] } }) });
  return mount(CloudOSBootApp, { attachTo });
}

type PanelSection = "info" | "boot" | "snapshots" | "images";
type DesktopVm = {
  panelOpen: boolean;
  dialogSection: PanelSection;
  updateModeOpen: boolean;
  mergeOpen: boolean;
  openPanel: (card: { value: string; name: string; osType: string; imported: boolean }, section: PanelSection) => void;
};

function desktopVm(wrapper: VueWrapper): DesktopVm {
  return wrapper.findComponent(SimpleDesktop).vm as unknown as DesktopVm;
}

async function openPanel(wrapper: VueWrapper, section: PanelSection, systemId = office.id): Promise<void> {
  desktopVm(wrapper).openPanel({ value: systemId, name: "", osType: "", imported: false }, section);
  await flushPromises();
}

async function openDialog(wrapper: VueWrapper, dialog: "updateMode" | "merge"): Promise<void> {
  desktopVm(wrapper)[dialog === "updateMode" ? "updateModeOpen" : "mergeOpen"] = true;
  await flushPromises();
}

function cardStart(wrapper: VueWrapper, systemId = office.id) {
  return wrapper.get<HTMLButtonElement>(`button[data-system-start='${systemId}']`);
}

function updateModeOk(wrapper: VueWrapper) {
  return wrapper.get<HTMLButtonElement>(".ant-modal-footer .ant-btn-primary");
}

function deferred<Result>() {
  let resolve!: (result: Result) => void;
  const promise = new Promise<Result>((complete) => { resolve = complete; });
  return { promise, resolve };
}

enableAutoUnmount(afterEach);
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("CloudOS simple desktop boot app", () => {
  it("lists the imported instance beside LTSC without sending it to the factory boot path", async () => {
    const runtime = makeRuntime([office]);
    const instanceId = "b".repeat(32);
    vi.stubGlobal("cloudos", runtime);
    let imported = true;
    const request = vi.fn(async (op: string) => {
      if (op === "status") return {ok: true, data: {environment: "installed", capabilities: ["pool-inventory", "systems-list", "pool-add"]}};
      if (op === "pool-delete") imported = false;
      return {ok: true, data: {schemaVersion: 1, defaultInstanceId: "", systems: imported
        ? [{instanceId, name: "考试系统", osType: "windows", version: "V1 r3", defaultSlot: "V0", bootable: false, canDelete: true, bootReason: "未配置", deleteReason: ""}] : []}};
    });
    vi.stubGlobal("cloudosMaintenance", {request});
    const wrapper = mount(CloudOSBootApp);
    await flushPromises();
    const selector = wrapper.get('[aria-label="选择系统"]');
    expect(selector.text()).toContain(office.name);
    expect(selector.text()).toContain("考试系统");
    await selector.setValue(`pool:${instanceId}`);
    expect(wrapper.get("#desktop-title").text()).toBe("考试系统");
    expect(wrapper.text()).toContain("V1 r3 · 包内默认：V0");
    expect(wrapper.get('[data-action="start"]').attributes("disabled")).toBeDefined();
    expect(wrapper.text()).toContain("未配置独立原生引导");
    expect(runtime.desktopStatus).toHaveBeenCalledTimes(1);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
    await selector.setValue(office.id);
    await flushPromises();
    expect(runtime.desktopStatus).toHaveBeenLastCalledWith(office.id);
    await selector.setValue(`pool:${instanceId}`);
    await flushPromises();
    expect(wrapper.find(".maintenance-instances-link").exists()).toBe(false);
    expect(wrapper.findAll("button").some(button => button.text() === "管理此系统")).toBe(false);
    expect(wrapper.find('[data-action="delete-system"]').exists()).toBe(false);
    expect(request).not.toHaveBeenCalledWith("pool-delete", expect.anything());
  });
  it("switches between startup systems from the home grid without booting them", async () => {
    const runtime = makeRuntime([office, { ...office, id: "lab", name: "实验桌面" }]);
    vi.stubGlobal("cloudos", runtime);
    vi.stubGlobal("cloudosMaintenance", {request: async (op: string) => ({ok: true, data: op === "status"
      ? {environment: "installed", capabilities: ["systems-list"]} : {schemaVersion: 1, defaultInstanceId: "", systems: []}})});
    const wrapper = mount(CloudOSBootApp);
    await flushPromises();
    expect(wrapper.find(".maintenance-instances-link").exists()).toBe(false);
    expect(wrapper.text()).toContain(office.name);
    await wrapper.get('[aria-label="选择系统"]').setValue("lab");
    await flushPromises();
    expect(wrapper.get("#desktop-title").text()).toBe("实验桌面");
    expect(runtime.desktopStatus).toHaveBeenLastCalledWith("lab");
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("renames and deletes an imported instance from the info dialog", async () => {
    const runtime = makeRuntime([office]);
    const instanceId = "b".repeat(32);
    vi.stubGlobal("cloudos", runtime);
    let name = "考试系统";
    let imported = true;
    const request = vi.fn(async (op: string, args?: Record<string, unknown>) => {
      if (op === "status") return {ok: true, data: {environment: "installed", capabilities: ["pool-inventory", "pool-rename", "pool-delete"]}};
      if (op === "pool-rename") name = String(args?.name);
      if (op === "pool-delete") imported = false;
      return {ok: true, data: {schemaVersion: 1, defaultInstanceId: "", systems: imported
        ? [{instanceId, name, osType: "windows", version: "V1 r3", bootable: false, canDelete: true, bootReason: "未配置", deleteReason: ""}] : []}};
    });
    vi.stubGlobal("cloudosMaintenance", {request});
    const wrapper = mount(CloudOSBootApp);
    await flushPromises();
    await wrapper.get('[aria-label="选择系统"]').setValue(`pool:${instanceId}`);
    await flushPromises();
    const rename = wrapper.get('[data-action="rename-system"]');
    expect(rename.attributes("disabled")).toBeDefined();
    await wrapper.get('[data-field="instance-name"]').setValue("期末考试");
    expect(rename.attributes("disabled")).toBeUndefined();
    await rename.trigger("click");
    await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-rename", {instanceId, name: "期末考试"});
    expect(wrapper.get("#desktop-title").text()).toBe("期末考试");
    expect(wrapper.text()).toContain("名称已更新为 期末考试");
    const remove = wrapper.get('[data-action="delete-system"]');
    expect(remove.attributes("disabled")).toBeDefined();
    await wrapper.get('.instance-danger input[type="checkbox"]').setValue(true);
    await remove.trigger("click");
    await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-delete", {instanceId});
    expect(wrapper.text()).toContain("已删除系统 期末考试");
    expect(wrapper.text()).not.toContain("期末考试。新导入");
    expect(wrapper.find('[data-action="delete-system"]').exists()).toBe(false);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("renames the registered main system from the info dialog without offering delete", async () => {
    const runtime = makeRuntime([office, { ...office, id: "lab", name: "实验桌面" }]);
    vi.stubGlobal("cloudos", runtime);
    const request = vi.fn(async (op: string, args?: Record<string, unknown>) => {
      if (op === "status") return {ok: true, data: {environment: "installed", capabilities: ["factory-rename"]}};
      if (op === "factory-rename") return {ok: true, data: {id: args?.systemId, name: args?.name, osType: "windows", bootMode: "UEFI", materializationMode: "factory-native"}};
      return {ok: false, message: "unexpected"};
    });
    vi.stubGlobal("cloudosMaintenance", {request});
    const wrapper = mount(CloudOSBootApp);
    await flushPromises();
    const selector = wrapper.get('[aria-label="选择系统"]');
    await selector.setValue("lab");
    await flushPromises();
    await selector.setValue(office.id);
    await flushPromises();
    const desktopWrapper = wrapper.findComponent(SimpleDesktop);
    (desktopWrapper.vm as unknown as { dialogSection: string }).dialogSection = "info";
    await flushPromises();
    expect(wrapper.find('[data-action="delete-system"]').exists()).toBe(false);
    const rename = wrapper.get('[data-action="rename-system"]');
    expect(rename.attributes("disabled")).toBeDefined();
    await wrapper.get('[data-field="instance-name"]').setValue("教学 Windows");
    await rename.trigger("click");
    await flushPromises();
    expect(request).toHaveBeenCalledWith("factory-rename", {systemId: office.id, name: "教学 Windows"});
    expect(wrapper.get("#desktop-title").text()).toContain("教学 Windows");
    expect(wrapper.get('[aria-label="系统选单"]').text()).toContain("教学 Windows");
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("describes the fixed image baseline and the update-mode entry for an image-managed system", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { version: "V0", draft: false, previous: "V1", debugNoGrant: true } }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");
    expect(wrapper.text()).toContain("还原至：V0");
    expect(wrapper.text()).toContain("进入映像更新模式");
    const keep = wrapper.get<HTMLButtonElement>("[data-action='mode-keep']");
    const restore = wrapper.get<HTMLButtonElement>("[data-action='mode-restore']");
    expect(restore.attributes("aria-pressed")).toBe("true");
    expect(keep.element.disabled).toBe(false);
    await restore.trigger("click");
    await flushPromises();
    expect(desktopVm(wrapper).mergeOpen).toBe(false);
    expect(wrapper.text()).toContain("还原：每次启动前将 C: 恢复到默认基线 V0 · 出厂母版");
    expect(wrapper.text()).not.toContain("不支持切换为「不还原」");
    await keep.trigger("click");
    await flushPromises();
    expect(wrapper.text()).toContain("进入后将基于当前基线创建更新草稿并启动 Windows");
    expect(updateModeOk(wrapper).element.disabled).toBe(false);
    (desktopVm(wrapper)).updateModeOpen = false;
    await flushPromises();
    expect(wrapper.text()).not.toContain("调试版");
    expect(wrapper.text()).not.toContain("cloudos-image-authorize");
    await openDialog(wrapper, "updateMode");
    expect(wrapper.text()).toContain("基于当前基线创建更新草稿");
    expect(updateModeOk(wrapper).element.disabled).toBe(false);
  });

  it.each(["update", "resume", "publish", "discard"] as const)("uses the scoped authorization policy and failure guidance for %s", async (operation) => {
    const runtime = makeRuntime();
    const draft = operation !== "update";
    const imageUpdates = { version: "V1", previous: "V0", draft, updateWorkflowNoGrant: true } as const;
    runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates }));
    runtime.desktopImage.mockResolvedValue({ ok: false, errorCode: "image-operation-unavailable", message: "本机检测到磁盘状态已变化" });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    if (operation === "update" || operation === "resume") {
      await openDialog(wrapper, "updateMode");
      expect(wrapper.text()).toContain(operation === "resume" ? "继续现有的更新草稿" : "基于当前基线创建更新草稿");
      await updateModeOk(wrapper).trigger("click");
    } else {
      await openDialog(wrapper, "merge");
      await wrapper.get(`[data-action='merge-${operation === "publish" ? "confirm" : "discard"}']`).trigger("click");
    }
    await flushPromises();
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, operation]]);
    const alert = wrapper.get("[role='alert']").text();
    expect(alert).toContain("本机检测到磁盘状态已变化 请重新检查映像状态");
    expect(alert).not.toContain("请确认本地授权仍有效");
  });

  it("omits the root-terminal prompt when the only available actions are grant-free", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false,
      imageUpdates: { version: "V0", draft: false, previous: "", updateWorkflowNoGrant: true } }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");
    await openDialog(wrapper, "updateMode");
    expect(wrapper.text()).toContain("基于当前基线创建更新草稿");
    expect(wrapper.text()).not.toMatch(/cloudos-image-authorize|root 终端|切换默认启动仍需授权/);
  });
  it("starts the published version in one click even with a draft and an old keep mode", async () => {
    const runtime = makeRuntime();
    const modern = status(office.id, { canSnapshot: false, imageUpdates: { version: "V0", draft: true, previous: "V1" } });
    runtime.desktopStatus.mockResolvedValue(modern);
    runtime.desktopStart.mockResolvedValue(modern);
    const wrapper = mountBoot(runtime);
    await flushPromises();

    expect(wrapper.text()).toContain("还原至：V0");
    expect(wrapper.find("[data-action='snapshots']").exists()).toBe(false);
    await wrapper.get("[data-action='start']").trigger("click");
    await flushPromises();
    expect(runtime.desktopStart.mock.calls).toEqual([[office.id]]);
    expect(runtime.desktopImage).not.toHaveBeenCalled();
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    expect(wrapper.text()).toContain("已提交启动请求");
  });

  it("offers 还原/不还原 mode buttons for an image-managed draft and routes 还原 through the merge dialog", async () => {
    const runtime = makeRuntime();
    const draft = status(office.id, { canSnapshot: false, imageUpdates: { version: "V1", draft: true, previous: "V0", debugNoGrant: true, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } });
    runtime.desktopStatus.mockResolvedValue(draft);
    runtime.desktopImage.mockResolvedValue({ ...draft, imageUpdates: { ...draft.imageUpdates!, draft: false } });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    await openPanel(wrapper, "boot");
    const keep = wrapper.get<HTMLButtonElement>("[data-action='mode-keep']");
    const restore = wrapper.get<HTMLButtonElement>("[data-action='mode-restore']");
    expect(keep.attributes("aria-pressed")).toBe("true");
    expect(restore.element.disabled).toBe(false);
    await keep.trigger("click");
    await flushPromises();
    expect(desktopVm(wrapper).updateModeOpen).toBe(false);
    expect(wrapper.text()).toContain("不还原（映像更新模式）：下次启动保留 C: 的更改");
    await restore.trigger("click");
    await flushPromises();
    expect(wrapper.text()).toContain("合并前");
    expect(wrapper.text()).toContain("V1 r3（当前默认启动）");
    await wrapper.get("[data-action='merge-discard']").trigger("click");
    await flushPromises();
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "discard"]]);
  });

  it("lets the boot dialog switch the default baseline between V0 and V1 and lists both slots under 还原基线", async () => {
    const runtime = makeRuntime();
    const published = status(office.id, { canSnapshot: false, imageUpdates: { version: "V1", draft: false, previous: "V0", debugNoGrant: true, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } });
    runtime.desktopStatus.mockResolvedValue(published);
    runtime.desktopImage.mockResolvedValue({ ...published, imageUpdates: { ...published.imageUpdates!, version: "V0", previous: "V1" } });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    await openPanel(wrapper, "boot");
    expect(wrapper.text()).toContain("默认启动基线");
    expect(wrapper.text()).toContain("V1 r3 · 最新已发布更新");
    expect(wrapper.get("[data-action='mode-restore']").attributes("aria-pressed")).toBe("true");
    const switchButton = wrapper.get<HTMLButtonElement>("[data-action='image-switch-slot']");
    expect(switchButton.element.disabled).toBe(true);
    await wrapper.get("[data-image-slot='V0'] input").setValue(true);
    expect(switchButton.element.disabled).toBe(false);
    expect(switchButton.text()).toContain("切换默认启动到 V0");
    await switchButton.trigger("click");
    await flushPromises();
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "rollback"]]);
    expect(wrapper.text()).toContain("切换默认启动已完成。默认启动：V0。");
    expect(wrapper.text()).toContain("还原至：V0");

    await openPanel(wrapper, "snapshots");
    const points = wrapper.get("[aria-label='已发布还原点']");
    expect(points.text()).toContain("V0 · 出厂母版");
    expect(points.text()).toContain("V1 r3 · 最新已发布更新");
    expect(points.text()).toContain("不可变");
    expect(wrapper.text()).toContain("两槽基线");
  });
  it("offers only applicable image actions and refreshes them after publishing", async () => {
    const runtime = makeRuntime();
    const initial = status(office.id, { canSnapshot: false, imageUpdates: { version: "V0", draft: false, previous: "" } });
    const draft: DesktopStatus = { ...initial, imageUpdates: { version: "V0", draft: true, previous: "" } };
    runtime.desktopStatus.mockResolvedValueOnce(initial).mockResolvedValueOnce(draft);
    runtime.desktopImage.mockResolvedValueOnce({ ok: false, errorCode: "grant-required", message: "授权已过期" })
      .mockResolvedValueOnce({ ...initial, imageUpdates: { version: "V1", draft: false, previous: "V0" } });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    expect(wrapper.find("input[type='password']").exists()).toBe(false);
    await openDialog(wrapper, "merge");
    expect(wrapper.text()).toContain("没有待合并的更改，请先进入映像更新模式");
    expect(wrapper.get<HTMLButtonElement>("[data-action='merge-confirm']").element.disabled).toBe(true);
    expect(wrapper.find("[data-action='merge-discard']").exists()).toBe(false);
    await wrapper.get("[data-action='merge-cancel']").trigger("click");
    await openDialog(wrapper, "updateMode");
    expect(wrapper.text()).toContain("基于当前基线创建更新草稿");
    await updateModeOk(wrapper).trigger("click");
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toMatch(/授权已过期.*重新检查/);
    expect(wrapper.get("[role='alert']").text()).toContain("请确认本地授权仍有效");
    await wrapper.get("[data-action='retry']").trigger("click");
    await flushPromises();

    await openDialog(wrapper, "updateMode");
    expect(wrapper.text()).toContain("继续现有的更新草稿");
    await wrapper.get(".ant-modal-footer .ant-btn-default").trigger("click");
    await openDialog(wrapper, "merge");
    expect(wrapper.get<HTMLButtonElement>("[data-action='merge-discard']").element.disabled).toBe(false);
    const publish = wrapper.get<HTMLButtonElement>("[data-action='merge-confirm']");
    expect(publish.element.disabled).toBe(false);
    await publish.trigger("click");
    await flushPromises();
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "update"], [office.id, "publish"]]);
    expect(wrapper.get("[role='status']").text()).toContain("默认启动：V1");
    await openPanel(wrapper, "boot");
    expect(wrapper.text()).toContain("还原至：V1");
    await openDialog(wrapper, "merge");
    expect(wrapper.get<HTMLButtonElement>("[data-action='merge-confirm']").element.disabled).toBe(true);
  });

  it("shows an immutable factory restore point without offering snapshot creation or manual rollback", async () => {
    const factory = { ...office, id: "win10-ltsc", name: "Windows 10 LTSC 2021" };
    const runtime = makeRuntime([factory]);
    const current = status(factory.id, { canSnapshot: false });
    const registered: DesktopStatus = { ...current, factoryBaseline: { id: "factory-baseline", name: "出厂基线" } };
    const restored: DesktopStatus = { ...registered, mode: "restore", baseline: "factory-baseline" };
    runtime.desktopStatus.mockResolvedValueOnce(registered);
    runtime.desktopMode.mockResolvedValueOnce(restored);
    runtime.desktopStart.mockResolvedValueOnce(restored);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot", factory.id);

    expect(wrapper.get("h1").text()).toBe(factory.name);
    expect(wrapper.get<HTMLButtonElement>("[data-action='start']").element.disabled).toBe(false);
    const restore = wrapper.get<HTMLButtonElement>("[data-action='mode-restore']");
    expect(restore.element.disabled).toBe(false);
    await restore.trigger("click");
    await flushPromises();
    expect(runtime.desktopMode).toHaveBeenCalledWith(factory.id, "restore", "factory-baseline");
    expect(restore.attributes("aria-pressed")).toBe("true");
    await openPanel(wrapper, "snapshots", factory.id);
    expect(wrapper.text()).toMatch(/出厂基线.*不可变/);
    expect(wrapper.find("[data-action='create-snapshot']").exists()).toBe(false);
    expect(wrapper.find("[data-action='rollback']").exists()).toBe(false);
    expect(wrapper.get<HTMLButtonElement>("[data-action='set-baseline']").element.disabled).toBe(true);
    await openPanel(wrapper, "boot", factory.id);
    await wrapper.get("[data-action='start']").trigger("click");
    await flushPromises();
    expect(runtime.desktopStart.mock.calls[0][0]).toBe(factory.id);
    expect(runtime.desktopCreate).not.toHaveBeenCalled();
    expect(runtime.desktopRollback).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("unlocks for a read-only recheck after a factory start fails, without falling back or rebooting", async () => {
    const runtime = makeRuntime();
    const restored = status(office.id, { mode: "restore", baseline: "factory-baseline", canSnapshot: false });
    const factory = { ...restored, factoryBaseline: { id: "factory-baseline", name: "出厂基线" } } as const;
    runtime.desktopStatus.mockResolvedValueOnce(factory).mockResolvedValueOnce({ ...factory, ready: false, reason: "已有 BootNext；请联系管理员" });
    runtime.desktopStart.mockResolvedValueOnce({ ok: false, errorCode: "factory-handoff-failed", message: "启动事务未确认，未请求重启" });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    const start = wrapper.get<HTMLButtonElement>("[data-action='start']");
    await start.trigger("click");
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toContain("未请求重启");
    expect(wrapper.text()).not.toMatch(/已提交启动请求|正在将 C: 还原到/);
    expect(start.element.disabled).toBe(true);
    await wrapper.get("[data-action='retry']").trigger("click");
    await flushPromises();

    expect(wrapper.text()).toContain("已有 BootNext");
    expect(start.element.disabled).toBe(true);
    expect(runtime.desktopStatus.mock.calls).toEqual([[office.id], [office.id]]);
    expect(runtime.desktopStart).toHaveBeenCalledTimes(1);
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("uses native desktop status for the only discovered system and starts it in one click", async () => {
    const runtime = makeRuntime();
    const started = deferred<DesktopResult>();
    runtime.desktopStart.mockReturnValue(started.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();

    expect(wrapper.findComponent(SimpleDesktop).exists()).toBe(true);
    expect(wrapper.get("h1").text()).toBe("启动桌面");
    expect(cardStart(wrapper).text()).toBe("启动");
    await openPanel(wrapper, "boot");
    expect(wrapper.get("h1").text()).toBe(office.name);
    expect(wrapper.text()).not.toMatch(/VMware Virtual Disk|目标磁盘|添加镜像|管理员登录|单盘原生桌面/);
    expect(runtime.desktopStatus.mock.calls).toEqual([[office.id]]);

    const start = wrapper.get<HTMLButtonElement>("button[data-action='start']");
    expect(start.text()).toBe("启动系统");
    expect(start.element.disabled).toBe(false);
    await start.trigger("click");
    expect(start.element.disabled).toBe(true);
    expect(wrapper.get("[role='status']").text()).toMatch(/正在.*启动/);
    expect(wrapper.get("[role='status']").text()).not.toMatch(/还原|回滚/);
    const keepProgress = runtime.desktopStart.mock.calls[0].at(1);
    if (typeof keepProgress === "function") {
      keepProgress({ event: "restore-progress", phase: "boot", done: 0, total: 1 });
      await wrapper.vm.$nextTick();
      expect(wrapper.get("[role='status']").text()).not.toMatch(/还原|回滚/);
      expect(wrapper.find("progress").exists()).toBe(false);
    }
    await start.trigger("click");
    started.resolve(status(office.id));
    await flushPromises();
    expect(runtime.desktopStart).toHaveBeenCalledTimes(1);
    expect(runtime.desktopStart.mock.calls[0][0]).toBe(office.id);
    expect(wrapper.get("[role='status']").text()).not.toMatch(/还原|回滚/);
    expect(runtime.reboot).not.toHaveBeenCalled();
    expect(wrapper.text()).not.toMatch(/启动成功|立即重启/);
  });

  it("shows restore-mode start stages and waits for the final handoff reply", async () => {
    const runtime = makeRuntime();
    const current = status(office.id, { mode: "restore", baseline: firstSnapshot.id, snapshots: [firstSnapshot] });
    const started = deferred<DesktopResult>();
    runtime.desktopStatus.mockResolvedValueOnce(current);
    runtime.desktopStart.mockReturnValueOnce(started.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    const start = wrapper.get<HTMLButtonElement>("button[data-action='start']");
    await start.trigger("click");
    expect(wrapper.get("[role='status']").text()).toMatch(/还原.*「初始快照」.*还原.*后.*Windows/);
    expect(wrapper.get("progress").attributes("value")).toBeUndefined();
    expect(start.element.disabled).toBe(true);
    await start.trigger("click");
    expect(runtime.desktopStart.mock.calls).toEqual([[office.id, expect.any(Function)]]);

    const receive = runtime.desktopStart.mock.calls[0].at(1);
    if (typeof receive !== "function") throw new Error("No restore progress callback");
    for (const [phase, copy, done, total] of [
      ["checksum", "校验快照", 512, 1024],
      ["validate", "验证快照内容", 512, 1024],
      ["apply", "核对并恢复 C: 数据", 512, 1024],
      ["flush", "同步磁盘", 0, 1],
      ["flush", "同步磁盘", 1, 1],
      ["readback", "读回校验", 512, 1024],
      ["boot", "准备交给 Windows", 0, 1],
      ["boot", "准备交给 Windows", 1, 1]
    ] as const) {
      receive({ event: "restore-progress", phase, done, total });
      await wrapper.vm.$nextTick();
      expect(wrapper.get("[role='status']").text()).toContain(copy);
      expect(wrapper.text()).not.toMatch(/已提交启动请求|Windows 已启动|已写入|回滚完成/);
      expect(wrapper.get("progress").attributes()).toMatchObject({ value: String(done), max: String(total) });
      if (total === 1) expect(wrapper.text()).not.toMatch(/字节|100%/);
      else expect(wrapper.text()).toContain(`512 / 1,024 ${phase === "apply" ? "逻辑字节" : "字节"}（50%）`);
    }

    started.resolve(current);
    await flushPromises();
    expect(wrapper.get("[role='status']").text()).toContain("已提交启动请求");
    expect(wrapper.text()).not.toMatch(/Windows 已启动|启动成功/);
    expect(start.element.disabled).toBe(true);
    expect(wrapper.find("progress").exists()).toBe(false);
    receive({ event: "restore-progress", phase: "apply", done: 10, total: 100 });
    await wrapper.vm.$nextTick();
    expect(wrapper.find("progress").exists()).toBe(false);
    expect(runtime.reboot).not.toHaveBeenCalled();
    expect(runtime.desktopRollback).not.toHaveBeenCalled();
  });

  it("waits for a system choice and keeps start disabled if native status is not ready", async () => {
    const lab = { ...office, id: "lab", name: "实验室 Windows", ready: true };
    const runtime = makeRuntime([office, lab]);
    runtime.desktopStatus.mockResolvedValueOnce(status(lab.id, { ready: false, canSnapshot: false, reason: "系统盘不可用" }));
    const wrapper = mountBoot(runtime);
    await flushPromises();

    const picker = wrapper.get<HTMLSelectElement>("select[aria-label='选择系统']");
    expect(Array.from(picker.element.options, (option) => option.text)).toEqual(["请选择系统", office.name, lab.name]);
    expect(runtime.desktopStatus).not.toHaveBeenCalled();
    await picker.setValue(lab.id);
    await flushPromises();

    expect(runtime.desktopStatus.mock.calls).toEqual([[lab.id]]);
    expect(wrapper.text()).toContain("系统盘不可用");
    expect(wrapper.get<HTMLButtonElement>("button[data-action='start']").element.disabled).toBe(true);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });

  it.each([journalRefusal, hibernationRefusal])("shows the Windows exit steps without cluttering the keep-mode home: %s", async (reason) => {
    const runtime = makeRuntime();
    const current = status(office.id, { canSnapshot: false, reason });
    runtime.desktopStatus.mockResolvedValueOnce(current);
    runtime.desktopStart.mockResolvedValueOnce(current);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");

    const start = cardStart(wrapper);
    const manager = wrapper.get("button[data-action='snapshots']");
    expect(start.element.disabled).toBe(false);
    expect(wrapper.text()).toMatch(/快照.*不影响.*启动/);
    expect(wrapper.text()).not.toContain(reason);
    expect(wrapper.text()).not.toMatch(/完全关机|联系管理员/);

    await manager.trigger("click");
    const refusal = wrapper.get("#snapshot-availability");
    expect(refusal.get("p").text()).toMatch(/创建快照.*还原基准.*回滚/);
    expect(refusal.text()).toMatch(/在 Windows.*「重启」.*完全关机.*不要.*休眠.*快速启动/);
    expect(refusal.text()).toMatch(/回到 CloudOS.*「重新检查」/);
    expect(refusal.get("details").text()).toContain(reason);
    expect(refusal.find("details[open]").exists()).toBe(false);
    expect(wrapper.get<HTMLButtonElement>("button[data-action='create-snapshot']").element.disabled).toBe(true);
    expect(start.element.disabled).toBe(false);

    await openPanel(wrapper, "boot");
    expect(wrapper.text()).not.toContain(reason);
    await wrapper.get("button[data-action='start']").trigger("click");
    await flushPromises();
    expect(runtime.desktopStart.mock.calls).toEqual([[office.id]]);
    expect(wrapper.text()).not.toContain(reason);
  });

  it.each([flagsRefusal, "C: failed read-only NTFS probe: device metadata could not be inspected"])(
    "routes a dirty/unsupported or inconclusive NTFS check to an administrator: %s", async (reason) => {
      const runtime = makeRuntime();
      runtime.desktopStatus.mockResolvedValueOnce(status(office.id, { canSnapshot: false, reason }));
      const wrapper = mountBoot(runtime);
      await flushPromises();
      await wrapper.get("button[data-action='snapshots']").trigger("click");

      const refusal = wrapper.get("#snapshot-availability");
      expect(refusal.text()).toMatch(/联系管理员.*检查.*C:/);
      expect(refusal.text()).not.toMatch(/「重启」|完全关机/);
      expect(refusal.get("details").text()).toContain(reason);
    }
  );

  it("shows the backend's Chinese reason directly and does not reclassify it", async () => {
    const runtime = makeRuntime();
    const reason = "上次 Windows 会话尚未证实已完整关机；请用 WinPE 核对脱机子盘，不覆盖旧工作盘。";
    runtime.desktopStatus.mockResolvedValueOnce(status(office.id, { canSnapshot: false, reason }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");

    const refusal = wrapper.get("#snapshot-availability");
    expect(refusal.findAll("p").map((paragraph) => paragraph.text())).toContain(reason);
    expect(refusal.find("details").exists()).toBe(false);
    expect(refusal.text()).not.toContain("「重启」");
  });

  it("rechecks a blocked keep desktop without performing any action or losing the selected snapshot", async () => {
    const runtime = makeRuntime();
    const snapshot = { ...firstSnapshot, name: "1" };
    const current = status(office.id, { canSnapshot: false, reason: journalRefusal, snapshots: [snapshot] });
    const stillBlocked = deferred<DesktopResult>();
    runtime.desktopStatus
      .mockResolvedValueOnce(current)
      .mockReturnValueOnce(stillBlocked.promise)
      .mockResolvedValueOnce(status(office.id, { snapshots: [snapshot] }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");
    const start = cardStart(wrapper);
    const restore = wrapper.get<HTMLButtonElement>("button[data-action='mode-restore']");
    expect(wrapper.find("button[data-action='retry']").exists()).toBe(true);
    expect(start.element.disabled).toBe(false);
    expect(restore.element.disabled).toBe(true);
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    const selection = wrapper.get<HTMLInputElement>(`input[value='${snapshot.id}']`);
    const baseline = wrapper.get<HTMLButtonElement>("button[data-action='set-baseline']");
    const rollback = wrapper.get<HTMLButtonElement>("button[data-action='rollback']");
    await selection.setValue(true);
    expect(baseline.element.disabled).toBe(true);
    expect(rollback.element.disabled).toBe(true);

    await wrapper.get("button[data-action='retry']").trigger("click");
    expect(start.element.disabled).toBe(true);
    expect(wrapper.find("button[data-action='retry']").exists()).toBe(false);
    stillBlocked.resolve(current);
    await flushPromises();
    expect(start.element.disabled).toBe(false);
    expect(selection.element.checked).toBe(true);
    expect(baseline.element.disabled).toBe(true);
    expect(rollback.element.disabled).toBe(true);

    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    expect(start.element.disabled).toBe(false);
    expect(selection.element.checked).toBe(true);
    expect(baseline.element.disabled).toBe(false);
    expect(rollback.element.disabled).toBe(false);
    expect(wrapper.find("#snapshot-availability").exists()).toBe(false);
    expect(wrapper.find("button[data-action='retry']").exists()).toBe(false);
    await openPanel(wrapper, "boot");
    expect(wrapper.get<HTMLButtonElement>("button[data-action='mode-restore']").element.disabled).toBe(false);
    expect(runtime.desktopStatus.mock.calls).toEqual([[office.id], [office.id], [office.id]]);
    for (const action of [runtime.desktopMode, runtime.desktopCreate, runtime.desktopRollback, runtime.desktopStart, runtime.reboot, runtime.shutdown]) {
      expect(action).not.toHaveBeenCalled();
    }
  });

  it("reports a journal refusal once if rollback loses readiness before execution", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus
      .mockResolvedValueOnce(status(office.id, { snapshots: [firstSnapshot] }))
      .mockResolvedValueOnce(status(office.id, { snapshots: [firstSnapshot], canSnapshot: false, reason: journalRefusal }));
    runtime.desktopRollback.mockResolvedValueOnce({ ok: false, errorCode: "invalid-request", message: journalRefusal });
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    await wrapper.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    const rollback = wrapper.get<HTMLButtonElement>("button[data-action='rollback']");
    const start = cardStart(wrapper);
    await rollback.trigger("click");
    await flushPromises();

    expect(wrapper.get("[role='alert']").text()).toMatch(/NTFS 日志.*「重新检查」/);
    expect(wrapper.text()).not.toContain(journalRefusal);
    expect(start.element.disabled).toBe(true);
    expect(rollback.element.disabled).toBe(true);

    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    expect(wrapper.find("[role='alert']").exists()).toBe(false);
    expect(wrapper.text().split(journalRefusal)).toHaveLength(2);
    expect(start.element.disabled).toBe(false);
    expect(rollback.element.disabled).toBe(true);
    expect(runtime.desktopRollback).toHaveBeenCalledTimes(1);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });

  it("does not repeat the stale blocked reason below a failed recheck", async () => {
    const runtime = makeRuntime();
    const reason = "C: 的 NTFS 状态无法核实，请联系管理员检查。";
    runtime.desktopStatus
      .mockResolvedValueOnce(status(office.id, { canSnapshot: false, reason }))
      .mockResolvedValueOnce({ ok: false, message: reason });
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();

    expect(wrapper.get("[role='alert']").text()).toBe(reason);
    expect(wrapper.text().split(reason)).toHaveLength(2);
    expect(cardStart(wrapper).element.disabled).toBe(true);
  });

  it("blocks restore-mode boot until the user explicitly switches to keep or the disk passes recheck", async () => {
    const runtime = makeRuntime();
    const current = status(office.id, {
      mode: "restore", baseline: firstSnapshot.id, snapshots: [firstSnapshot, secondSnapshot],
      ready: false, canSnapshot: false, reason: flagsRefusal
    });
    runtime.desktopStatus.mockResolvedValueOnce(current);
    runtime.desktopMode.mockResolvedValueOnce({ ...current, mode: "keep", ready: true });
    const wrapper = mountBoot(runtime);
    await flushPromises();
    const start = cardStart(wrapper);
    expect(start.element.disabled).toBe(true);
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    await wrapper.get(`input[value='${secondSnapshot.id}']`).setValue(true);
    expect(wrapper.get<HTMLButtonElement>("button[data-action='set-baseline']").element.disabled).toBe(true);
    expect(wrapper.get<HTMLButtonElement>("button[data-action='rollback']").element.disabled).toBe(true);

    await openPanel(wrapper, "boot");
    await wrapper.get("button[data-action='mode-keep']").trigger("click");
    await flushPromises();
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "keep"]]);
    expect(start.element.disabled).toBe(false);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
    expect(runtime.desktopRollback).not.toHaveBeenCalled();
  });

  it("uses the persisted mode and can replace the baseline while restore is already enabled", async () => {
    const runtime = makeRuntime();
    const snapshots = [firstSnapshot, secondSnapshot];
    runtime.desktopStatus.mockResolvedValueOnce(status(office.id, { mode: "restore", baseline: firstSnapshot.id, snapshots }));
    runtime.desktopMode
      .mockResolvedValueOnce(status(office.id, { mode: "restore", baseline: secondSnapshot.id, snapshots }))
      .mockResolvedValueOnce(status(office.id, { mode: "keep", baseline: secondSnapshot.id, snapshots }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");

    const restore = wrapper.get("button[data-action='mode-restore']");
    expect(restore.attributes("aria-pressed")).toBe("true");
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    expect(wrapper.text()).toContain(firstSnapshot.name);
    expect(wrapper.get(`[data-baseline='true']`).text()).toContain(firstSnapshot.name);

    await wrapper.get(`input[value='${secondSnapshot.id}']`).setValue(true);
    await wrapper.get("button[data-action='set-baseline']").trigger("click");
    await flushPromises();
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "restore", secondSnapshot.id]]);
    expect(wrapper.get(`[data-baseline='true']`).text()).toContain(secondSnapshot.name);

    await openPanel(wrapper, "boot");
    const keep = wrapper.get("button[data-action='mode-keep']");
    await keep.trigger("click");
    await flushPromises();
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "restore", secondSnapshot.id], [office.id, "keep"]]);
    expect(keep.attributes("aria-pressed")).toBe("true");
    await openPanel(wrapper, "snapshots");
    expect(wrapper.get(`[data-baseline='true']`).text()).toContain(secondSnapshot.name);
    expect(runtime.desktopStatus.mock.calls).toEqual([[office.id]]);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
    expect(runtime.desktopRollback).not.toHaveBeenCalled();
  });

  it("creates a C: snapshot and requires an explicit snapshot selection to enable restore", async () => {
    const runtime = makeRuntime();
    const created = status(office.id, { snapshots: [firstSnapshot] });
    const saved = deferred<DesktopResult>();
    runtime.desktopCreate.mockResolvedValueOnce(created);
    runtime.desktopMode.mockReturnValueOnce(saved.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");

    const restore = wrapper.get("button[data-action='mode-restore']");
    const keep = wrapper.get("button[data-action='mode-keep']");
    expect(keep.attributes("aria-pressed")).toBe("true");
    await restore.trigger("click");
    expect(wrapper.text()).toContain("暂无快照");
    const setBaseline = wrapper.get<HTMLButtonElement>("button[data-action='set-baseline']");
    expect(setBaseline.element.disabled).toBe(true);
    expect(runtime.desktopMode).not.toHaveBeenCalled();

    const create = wrapper.get<HTMLButtonElement>("button[data-action='create-snapshot']");
    expect(create.element.disabled).toBe(true);
    await wrapper.get("input[aria-label='快照名称']").setValue(` ${firstSnapshot.name} `);
    await wrapper.get("form").trigger("submit");
    await flushPromises();
    expect(runtime.desktopCreate.mock.calls).toEqual([[office.id, firstSnapshot.name, expect.any(Function)]]);
    expect(wrapper.text()).toContain(firstSnapshot.name);
    expect(setBaseline.element.disabled).toBe(true);
    expect(keep.attributes("aria-pressed")).toBe("true");

    await wrapper.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    await setBaseline.trigger("click");
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "restore", firstSnapshot.id]]);
    expect(keep.attributes("aria-pressed")).toBe("true");
    saved.resolve({ ...created, mode: "restore", baseline: firstSnapshot.id });
    await flushPromises();
    await openPanel(wrapper, "boot");
    expect(wrapper.get("button[data-action='mode-restore']").attributes("aria-pressed")).toBe("true");
    expect(runtime.desktopStatus.mock.calls).toEqual([[office.id]]);
  });

  it("shows the submitted name and real stage progress beside the form until the committed reply", async () => {
    vi.useFakeTimers();
    const lab = { ...office, id: "lab", name: "实验室 Windows" };
    const runtime = makeRuntime([office, lab]);
    const saved = deferred<DesktopResult>();
    const named = { ...secondSnapshot, name: "1" };
    runtime.desktopStatus.mockResolvedValueOnce(status(office.id, { snapshots: [firstSnapshot] }));
    runtime.desktopCreate.mockReturnValueOnce(saved.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("select").setValue(office.id);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    const pane = wrapper.get("#desktop-snapshots");
    const input = pane.get<HTMLInputElement>("input[aria-label='快照名称']");
    await pane.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    await input.setValue(named.name);
    await pane.get("form").trigger("submit");

    expect(pane.get("#snapshot-create-status").text()).toContain("正在创建 C: 快照「1」");
    expect(pane.get("progress").attributes("value")).toBeUndefined();
    expect(pane.text()).not.toMatch(/\d+%|已创建快照/);
    const busyControls = wrapper.findAll<HTMLInputElement | HTMLSelectElement | HTMLButtonElement>(
      "select, input, button[data-action]"
    );
    expect(busyControls.every(({ element }) => element.disabled)).toBe(true);
    await pane.get("form").trigger("submit");
    expect(runtime.desktopCreate).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(30_000);
    expect(pane.get("#snapshot-create-status").text()).toContain("请勿");

    const progress = runtime.desktopCreate.mock.calls[0][2]!;
    progress(captureProgress);
    await wrapper.vm.$nextTick();
    expect(pane.get("#snapshot-create-status").text()).toContain("捕获");
    expect(pane.text()).toContain("512 / 1,024 字节（50%）");
    expect(pane.get("progress").attributes()).toMatchObject({ value: "512", max: "1024" });

    progress({ ...captureProgress, phase: "verify", done: 0, total: 256 });
    await wrapper.vm.$nextTick();
    expect(pane.get("#snapshot-create-status").text()).toContain("校验");
    expect(pane.text()).toContain("0 / 256 字节（0%）");
    progress({ ...captureProgress, phase: "finalize", done: 255, total: 256 });
    await wrapper.vm.$nextTick();
    expect(pane.text()).toContain("255 / 256 字节（99.6%）");
    progress({ ...captureProgress, phase: "finalize", done: 256, total: 256 });
    await wrapper.vm.$nextTick();
    expect(pane.get("#snapshot-create-status").text()).toContain("提交");
    expect(pane.text()).toContain("256 / 256 字节（100%）");
    expect(pane.text()).not.toContain("已创建快照");
    expect(pane.find(`time[datetime='${named.createdAt}']`).exists()).toBe(false);
    expect(input.element.disabled).toBe(true);

    saved.resolve(status(office.id, { snapshots: [firstSnapshot, named] }));
    await flushPromises();
    expect(pane.get("#snapshot-create-status").text()).toContain("已创建快照「1」");
    expect(pane.get("#snapshot-create-status time").attributes("datetime")).toBe(named.createdAt);
    expect(pane.get("ul").text()).toContain(named.name);
    expect(input.element.value).toBe("");
    expect(input.element.disabled).toBe(false);
    progress(captureProgress);
    await wrapper.vm.$nextTick();
    expect(pane.find("progress").exists()).toBe(false);
  });

  it.each(["compositionend", "change"])("submits only a committed Chinese IME name after %s", async (commitEvent) => {
    const runtime = makeRuntime();
    const name = "课后备份 🪟";
    runtime.desktopCreate.mockResolvedValueOnce(status(office.id, { snapshots: [{ ...firstSnapshot, name }] }));
    const wrapper = mountBoot(runtime, document.body);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    const input = wrapper.get<HTMLInputElement>("input[aria-label='快照名称']");
    const create = wrapper.get<HTMLButtonElement>("button[data-action='create-snapshot']");
    await input.setValue("previous name");
    expect(create.element.disabled).toBe(false);

    await input.trigger("compositionstart");
    input.element.value = ` ${name} `;
    await input.trigger("input", { isComposing: true });
    await wrapper.get("form").trigger("submit");
    expect(runtime.desktopCreate).not.toHaveBeenCalled();
    expect(create.element.disabled).toBe(true);

    await input.trigger(commitEvent);
    expect(create.element.disabled).toBe(false);
    create.element.click();
    await flushPromises();
    expect(runtime.desktopCreate.mock.calls).toEqual([[office.id, name, expect.any(Function)]]);
    expect(wrapper.get("#snapshot-create-status").text()).toContain(`已创建快照「${name}」`);
  });

  it("validates snapshot names by Unicode code points before submitting", async () => {
    const runtime = makeRuntime();
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    const input = wrapper.get("input[aria-label='快照名称']");
    const create = wrapper.get<HTMLButtonElement>("button[data-action='create-snapshot']");
    await input.setValue("🪟".repeat(65));
    expect(create.element.disabled).toBe(true);
    expect(wrapper.text()).toContain("64");
    await wrapper.get("form").trigger("submit");
    expect(runtime.desktopCreate).not.toHaveBeenCalled();
    await input.setValue("🪟".repeat(64));
    expect(create.element.disabled).toBe(false);
  });

  it.each([
    ["insufficient-space", "Repository is full"],
    ["invalid-request", "快照仓库空间不足：需要保留系统余量"],
    ["invalid-request", "repository needs at least 1 GiB free after this write"],
    ["invalid-request", "write snapshot: no space left on device"]
  ])("gives disk-space recovery at the form for %s: %s", async (errorCode, message) => {
    const runtime = makeRuntime();
    const failed = deferred<DesktopResult>();
    runtime.desktopCreate.mockReturnValueOnce(failed.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    const pane = wrapper.get("#desktop-snapshots");
    const input = pane.get<HTMLInputElement>("input[aria-label='快照名称']");
    const create = pane.get<HTMLButtonElement>("button[data-action='create-snapshot']");
    await input.setValue("课后");
    await pane.get("form").trigger("submit");
    const progress = runtime.desktopCreate.mock.calls[0][2];
    progress?.({ ...captureProgress, phase: "finalize", done: 1024 });
    failed.resolve({ ok: false, errorCode, message });
    await flushPromises();

    const failure = pane.get("[role='alert']").text();
    expect(failure).toContain(message);
    expect(failure).toContain("释放快照仓库空间");
    expect(failure).toContain("重新检查");
    expect(input.element.value).toBe("课后");
    expect(pane.text()).not.toContain("已创建快照");
    expect(pane.find("progress").exists()).toBe(false);
    expect(create.element.disabled).toBe(true);
    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    expect(input.element.value).toBe("课后");
    expect(create.element.disabled).toBe(false);
  });

  it("does not invent a created snapshot from a successful status without the requested name", async () => {
    const runtime = makeRuntime();
    runtime.desktopCreate.mockResolvedValueOnce(status(office.id, { snapshots: [firstSnapshot] }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    const pane = wrapper.get("#desktop-snapshots");
    const input = pane.get<HTMLInputElement>("input[aria-label='快照名称']");
    await input.setValue("新课后快照");
    await pane.get("form").trigger("submit");
    await flushPromises();
    expect(pane.get("[role='alert']").text()).toContain("未返回所请求的快照");
    expect(input.element.value).toBe("新课后快照");
    expect(pane.text()).not.toContain("已创建快照");
  });

  it("allows rollback retry when neither start nor creation is available, with only the native confirmation", async () => {
    const runtime = makeRuntime();
    const rendererConfirm = vi.fn();
    vi.stubGlobal("confirm", rendererConfirm);
    runtime.desktopStatus.mockResolvedValueOnce(status(office.id, {
      ready: false,
      canSnapshot: false,
      reason: pendingRollbackReason,
      snapshots: [firstSnapshot, secondSnapshot]
    }));
    runtime.desktopRollback
      .mockResolvedValueOnce({ ok: false, errorCode: "cancelled", message: "已取消回滚。" })
      .mockResolvedValueOnce(status(office.id, { baseline: firstSnapshot.id, snapshots: [firstSnapshot] }));
    const wrapper = mountBoot(runtime);
    await flushPromises();

    await wrapper.get("button[data-action='snapshots']").trigger("click");
    expect(wrapper.text()).toContain(pendingRollbackReason);
    expect(wrapper.text()).toMatch(/只恢复 C:.*更改将丢失.*个人数据盘不受影响/);
    expect(wrapper.get<HTMLButtonElement>("button[data-action='create-snapshot']").element.disabled).toBe(true);
    const start = cardStart(wrapper);
    expect(start.element.disabled).toBe(true);

    await wrapper.get(`input[value='${secondSnapshot.id}']`).setValue(true);
    expect(wrapper.get<HTMLButtonElement>("button[data-action='rollback']").element.disabled).toBe(true);
    expect(wrapper.get<HTMLButtonElement>("button[data-action='set-baseline']").element.disabled).toBe(true);
    await openPanel(wrapper, "boot");
    expect(wrapper.get<HTMLButtonElement>("button[data-action='mode-keep']").element.disabled).toBe(true);
    await openPanel(wrapper, "snapshots");
    const rollback = wrapper.get<HTMLButtonElement>("button[data-action='rollback']");
    await wrapper.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    expect(rollback.element.disabled).toBe(false);
    await rollback.trigger("click");
    await flushPromises();
    expect(runtime.desktopRollback.mock.calls).toEqual([[office.id, firstSnapshot.id, expect.any(Function)]]);
    expect(rendererConfirm).not.toHaveBeenCalled();
    expect(wrapper.text()).toContain("已取消回滚。");
    expect(start.element.disabled).toBe(true);

    await rollback.trigger("click");
    await flushPromises();
    expect(runtime.desktopRollback.mock.calls).toEqual(Array.from({ length: 2 }, () => [office.id, firstSnapshot.id, expect.any(Function)]));
    expect(rendererConfirm).not.toHaveBeenCalled();
    expect(wrapper.text()).not.toContain(pendingRollbackReason);
    expect(wrapper.get("[data-baseline='true']").text()).toContain(firstSnapshot.name);
    await openPanel(wrapper, "boot");
    expect(wrapper.get("button[data-action='mode-keep']").attributes("aria-pressed")).toBe("true");
    expect(start.element.disabled).toBe(false);
    expect(runtime.desktopCreate).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("ignores an older status reply after switching systems twice", async () => {
    const lab = { ...office, id: "lab", name: "实验室 Windows" };
    const runtime = makeRuntime([office, lab]);
    const previous = deferred<DesktopResult>();
    runtime.desktopStatus
      .mockReturnValueOnce(previous.promise)
      .mockResolvedValueOnce(status(lab.id))
      .mockResolvedValueOnce(status(office.id, { ready: false, reason: "请先完成本机配置" }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    const picker = wrapper.get<HTMLSelectElement>("select[aria-label='选择系统']");
    const start = wrapper.get<HTMLButtonElement>("button[data-action='start']");

    await picker.setValue(office.id);
    await picker.setValue(lab.id);
    await flushPromises();
    expect(start.element.disabled).toBe(false);
    await picker.setValue(office.id);
    expect(start.element.disabled).toBe(true);
    await flushPromises();
    previous.resolve(status(office.id, { reason: "过期状态" }));
    await flushPromises();

    expect(wrapper.get("h1").text()).toBe(office.name);
    expect(wrapper.text()).toContain("请先完成本机配置");
    expect(wrapper.text()).not.toContain("过期状态");
    expect(start.element.disabled).toBe(true);
  });

  it("does not boot from mismatched state or a missing restore baseline", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus
      .mockResolvedValueOnce(status("other"))
      .mockResolvedValueOnce(status(office.id, { mode: "restore", baseline: "missing", snapshots: [firstSnapshot] }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    const start = wrapper.get<HTMLButtonElement>("button[data-action='start']");
    expect(start.element.disabled).toBe(true);
    expect(wrapper.get("[role='alert']").text()).toContain("无法核实");

    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toContain("缺少可用基准");
    expect(start.element.disabled).toBe(true);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });

  it("fails closed on an unrecognized mode even when the reply says ready", async () => {
    const runtime = makeRuntime();
    const invalid = { ...status(office.id, { baseline: firstSnapshot.id, snapshots: [firstSnapshot] }), mode: "unknown" };
    runtime.desktopStatus.mockResolvedValueOnce(invalid as unknown as DesktopStatus);
    const wrapper = mountBoot(runtime);
    await flushPromises();

    expect(wrapper.get<HTMLButtonElement>("button[data-action='start']").element.disabled).toBe(true);
    expect(wrapper.get("[role='alert']").text()).toContain("无法核实");
  });

  it("does not fall back after a failed restore-mode startup", async () => {
    const runtime = makeRuntime();
    const restored = status(office.id, { mode: "restore", baseline: firstSnapshot.id, snapshots: [firstSnapshot] });
    runtime.desktopStatus.mockResolvedValueOnce(restored);
    const started = deferred<DesktopResult>();
    runtime.desktopStart.mockReturnValueOnce(started.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    const start = wrapper.get<HTMLButtonElement>("button[data-action='start']");
    await start.trigger("click");
    const receive = runtime.desktopStart.mock.calls[0].at(1);
    if (typeof receive !== "function") throw new Error("No restore progress callback");
    receive({ event: "restore-progress", phase: "readback", done: 1024, total: 1024 });
    await wrapper.vm.$nextTick();
    expect(wrapper.text()).toContain("1,024 / 1,024 字节（100%）");
    started.resolve({ ok: false, errorCode: "rollback-failed", message: "启动前还原失败" });
    await flushPromises();

    expect(wrapper.get("[role='alert']").text()).toBe("启动前还原失败");
    expect(wrapper.get("button[data-action='mode-restore']").attributes("aria-pressed")).toBe("true");
    expect(wrapper.text()).not.toMatch(/已提交启动请求|启动成功|立即重启/);
    expect(wrapper.find("progress").exists()).toBe(false);
    expect(start.element.disabled).toBe(true);
    expect(runtime.desktopStart.mock.calls).toEqual([[office.id, expect.any(Function)]]);
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("shows the reason without claiming handoff when a start reply is not ready", async () => {
    const runtime = makeRuntime();
    runtime.desktopStart.mockResolvedValueOnce(status(office.id, { ready: false, reason: "本机启动条件已变化" }));
    const wrapper = mountBoot(runtime);
    await flushPromises();

    const start = wrapper.get<HTMLButtonElement>("button[data-action='start']");
    await start.trigger("click");
    await flushPromises();

    expect(wrapper.text()).toContain("本机启动条件已变化");
    expect(wrapper.text()).not.toContain("已提交启动请求");
    expect(start.element.disabled).toBe(true);

    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    expect(start.element.disabled).toBe(false);
    expect(runtime.desktopStart.mock.calls).toEqual([[office.id]]);
  });

  it("gives up waiting for a status check and offers a safe retry", async () => {
    vi.useFakeTimers();
    const runtime = makeRuntime();
    const slow = deferred<DesktopResult>();
    runtime.desktopStatus.mockReturnValueOnce(slow.promise).mockResolvedValueOnce(status(office.id, { ready: false }));
    const wrapper = mountBoot(runtime);
    await flushPromises();

    const start = wrapper.get<HTMLButtonElement>("button[data-action='start']");
    expect(wrapper.get("[role='status']").text()).toContain("正在检查系统");
    expect(start.element.disabled).toBe(true);
    await vi.advanceTimersByTimeAsync(30_000);
    expect(wrapper.get("[role='alert']").text()).toContain("超时");
    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    slow.resolve(status(office.id, { reason: "过期状态" }));
    await flushPromises();

    expect(runtime.desktopStatus.mock.calls).toEqual([[office.id], [office.id]]);
    expect(wrapper.text()).not.toMatch(/过期状态|正在检查系统/);
    expect(start.element.disabled).toBe(true);
  });

  it("keeps a slow rollback locked while the native confirmation or action is pending", async () => {
    vi.useFakeTimers();
    const runtime = makeRuntime();
    const current = status(office.id, { ready: false, canSnapshot: false, snapshots: [firstSnapshot], reason: pendingRollbackReason });
    const slow = deferred<DesktopResult>();
    runtime.desktopStatus.mockResolvedValue(current);
    runtime.desktopRollback.mockReturnValueOnce(slow.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    await wrapper.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    const rollback = wrapper.get<HTMLButtonElement>("button[data-action='rollback']");

    await rollback.trigger("click");
    await vi.advanceTimersByTimeAsync(30_000);
    expect(wrapper.get("[role='status']").text()).toContain("请勿重复操作");
    expect(rollback.element.disabled).toBe(true);
    await rollback.trigger("click");
    expect(runtime.desktopRollback.mock.calls).toEqual([[office.id, firstSnapshot.id, expect.any(Function)]]);
    slow.resolve({ ok: false, message: "磁盘仍在使用" });
    await flushPromises();

    expect(wrapper.get("[role='alert']").text()).toBe("磁盘仍在使用");
    expect(rollback.element.disabled).toBe(true);
    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    expect(rollback.element.disabled).toBe(false);
    expect(runtime.desktopRollback).toHaveBeenCalledTimes(1);
  });

  it("shows manual rollback progress beside the selected snapshot and only confirms a matching final reply", async () => {
    const runtime = makeRuntime();
    const current = status(office.id, { snapshots: [firstSnapshot] });
    runtime.desktopStatus.mockResolvedValue(current);
    const firstAttempt = deferred<DesktopResult>();
    const secondAttempt = deferred<DesktopResult>();
    runtime.desktopRollback.mockReturnValueOnce(firstAttempt.promise).mockReturnValueOnce(secondAttempt.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await wrapper.get("button[data-action='snapshots']").trigger("click");
    const pane = wrapper.get("#desktop-snapshots");
    await pane.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    const rollback = pane.get<HTMLButtonElement>("button[data-action='rollback']");
    const start = cardStart(wrapper);
    await rollback.trigger("click");
    expect(pane.get("[role='status']").text()).toMatch(/回滚.*「初始快照」.*确认/);
    expect(rollback.element.disabled).toBe(true);
    expect(start.element.disabled).toBe(true);
    const receive = runtime.desktopRollback.mock.calls[0].at(2);
    if (typeof receive !== "function") throw new Error("No restore progress callback");
    receive({ event: "restore-progress", phase: "apply", done: 1024, total: 1024 });
    await wrapper.vm.$nextTick();
    expect(pane.get("[role='status']").text()).toContain("核对并恢复 C: 数据");
    expect(pane.text()).toContain("1,024 / 1,024 逻辑字节（100%）");
    expect(pane.text()).not.toMatch(/已回滚|回滚完成|已写入/);
    firstAttempt.resolve(current);
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toMatch(/未.*确认.*回滚/);
    expect(pane.find("progress").exists()).toBe(false);
    expect(rollback.element.disabled).toBe(true);
    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();

    await rollback.trigger("click");
    receive({ event: "restore-progress", phase: "readback", done: 512, total: 1024 });
    await wrapper.vm.$nextTick();
    expect(pane.get("[role='status']").text()).not.toContain("读回校验");
    secondAttempt.resolve({ ...current, baseline: firstSnapshot.id });
    await flushPromises();
    expect(pane.get("[role='status']").text()).toMatch(/已回滚.*「初始快照」/);
    expect(start.element.disabled).toBe(false);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });
});
