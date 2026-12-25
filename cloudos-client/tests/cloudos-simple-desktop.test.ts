import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import CloudOSBootApp from "../src/app/CloudOSBootApp.vue";
import SimpleDesktop from "../src/app/SimpleDesktop.vue";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import type { SystemAction } from "../src/features/systems/system-menu";
import type { CloudOSRuntimeApi, CloudOSSystem } from "../src/contracts/types";
import { clickAction, closeSystemDialog, openSystemAction, openSystemMenu } from "./system-menu-helpers";
import { resetAdminAuthState, setAdminAuthenticatedForTest } from "../src/features/auth/useAdminAuth";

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
  return { ok: true, systemId, mode: overrides.imageUpdates ? "restore" : "keep", baseline: "", snapshots: [], ready: true, canSnapshot: true, ...overrides };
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

function mountBoot(runtime: CloudOSRuntimeApi, attachTo = document.body) {
  vi.stubGlobal("cloudos", runtime);
  vi.stubGlobal("cloudosMaintenance", { request: async () => ({ ok: true, data: { environment: "installed", capabilities: [] } }) });
  return mount(CloudOSBootApp, { attachTo });
}

function openPanel(wrapper: VueWrapper, action: SystemAction, systemId = office.id) {
  return openSystemAction(wrapper, systemId, action);
}

function cardStart(wrapper: VueWrapper, systemId = office.id) {
  return wrapper.get<HTMLButtonElement>(`button[data-system-start='${systemId}']`);
}

function updateModeOk(wrapper: VueWrapper) {
  return wrapper.get<HTMLButtonElement>('[data-action="update-mode-confirm"]');
}

function deferred<Result>() {
  let resolve!: (result: Result) => void;
  const promise = new Promise<Result>((complete) => { resolve = complete; });
  return { promise, resolve };
}

enableAutoUnmount(afterEach);
beforeEach(() => setAdminAuthenticatedForTest(true));
afterEach(() => {
  resetAdminAuthState();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("CloudOS simple desktop boot app", () => {
  it.each([true, false])("rechecks failed imports even when Windows status also failed: %s", async (failWindows) => {
    const runtime = makeRuntime();
    if (failWindows) runtime.desktopStatus.mockResolvedValueOnce({ ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED", message: "运行时失败" });
    const ubuntu = { instanceId: "a".repeat(32), source: "linux-p3", name: "Ubuntu", osType: "linux", version: "V1 r3" };
    const request = vi.fn().mockResolvedValueOnce({ ok: false, message: "维护程序不可用" })
      .mockResolvedValue({ ok: true, data: { schemaVersion: 1, systems: [ubuntu] } });
    vi.stubGlobal("cloudosMaintenance", { request });
    const wrapper = mount(SimpleDesktop, { props: { runtime, listImports: true, p3Start: true } });
    await flushPromises();
    expect(wrapper.text()).toContain("维护程序不可用");
    if (failWindows) expect(wrapper.text()).not.toContain("此系统暂不支持启动");
    await wrapper.get('[data-action="retry"]').trigger("click");
    await flushPromises();
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory", "pool-inventory"]);
    expect(runtime.desktopStatus).toHaveBeenCalledTimes(failWindows ? 2 : 1);
    expect(cardStart(wrapper).attributes("disabled")).toBeUndefined();
    expect(cardStart(wrapper, `linux-p3:${ubuntu.instanceId}`).attributes("disabled")).toBeUndefined();
    expect(wrapper.text()).not.toContain("维护程序不可用");
    expect(wrapper.find('[data-action="retry"]').exists()).toBe(false);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });

  it("locks the selected P3 card during automatic checks and rejects mismatched receipts", async () => {
    const runtime = makeRuntime(), first = "a".repeat(32), second = "b".repeat(32);
    const linux = [first, second].map((instanceId, i) => ({instanceId, source:"linux-p3", osType:"linux", name:`Linux ${i + 1}`, version:"V0"}));
    const legacy = {instanceId:first, osType:"linux", name:"旧实例", version:"V0"};
    const late = deferred<{ok:boolean; data:unknown}>();
    let mismatch = true;
    const request = vi.fn(async (op: string, args: Record<string, unknown>) => {
      if (op === "status") return {ok:true,data:{environment:"installed",capabilities:["pool-inventory","pool-inspect","pool-p3-check","pool-p3-start"]}};
      if (op === "pool-inventory") return {ok:true,data:{schemaVersion:1,systems:[...linux, legacy]}};
      if (op === "pool-p3-check" && args.instanceId === first) return late.promise;
      if (op === "pool-p3-check") return {ok:true,data:{...args,instanceId:mismatch ? first : second,status:"checked"}};
      if (op === "pool-p3-start") return {ok:true,data:{...args,status:"reboot-requested"}};
      throw new Error(op);
    });
    vi.stubGlobal("cloudos",runtime); vi.stubGlobal("cloudosMaintenance",{request});
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body }); await flushPromises();
    const card = (key: string) => wrapper.get(`[data-system-start="${key}"]`);
    expect(card(`pool:${first}`).attributes("disabled")).toBeDefined();
    expect(card(`linux-p3:${first}`).attributes("disabled")).toBeUndefined();
    await card(`linux-p3:${first}`).trigger("click"); await flushPromises();
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
    expect(card(`linux-p3:${second}`).attributes("disabled")).toBeDefined();
    expect(request.mock.calls.map(([op]) => op)).not.toContain("pool-inspect");
    expect(request).toHaveBeenCalledWith("pool-p3-check", {source:"linux-p3",instanceId:first});
    late.resolve({ok:true,data:{source:"linux-p3",instanceId:second,status:"checked"}}); await flushPromises();
    expect(wrapper.text()).toContain("启动检查回执");
    await card(`linux-p3:${second}`).trigger("click"); await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-p3-check", {source:"linux-p3",instanceId:second});
    expect(request.mock.calls.map(([op]) => op)).not.toContain("pool-p3-start");
    mismatch = false;
    await card(`linux-p3:${second}`).trigger("click"); await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-p3-start", {source:"linux-p3",instanceId:second,mode:"restore"});
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("automatically checks each P3 attempt but never repeats an uncertain arm", async () => {
    const id = "d".repeat(32), runtime = makeRuntime();
    const row = {instanceId:id,name:"Debian",source:"linux-p3",osType:"linux",version:"V0"};
    const layers = { instanceId: id, defaultSlot: "v0", defaultMode: "restore", hasV1: false, currentRevision: 0, nextRevision: 1, hasPersistentLayer: false, conflictWithV1: false };
    let attempts = 0;
    const request = vi.fn(async (op: string, args: Record<string, unknown>) => {
      if (op === "status") return {ok:true,data:{environment:"installed",capabilities:["pool-inventory","pool-inspect","pool-p3-check","pool-p3-start","pool-p3-layers","pool-p3-mode"]}};
      if (op === "pool-inventory") return {ok:true,data:{schemaVersion:1,systems:[row]}};
      if (op === "pool-p3-layers") return { ok: true, data: { ...layers } };
      if (op === "pool-p3-mode") {
        layers.defaultMode = String(args.mode);
        return { ok: true, data: { instanceId: id } };
      }
      if (op === "pool-inspect") return {ok:true,data:{...row,bootable:false,bootReason:"仅清单",canDelete:false,deleteReason:""}};
      if (op === "pool-p3-check") return {ok:true,data:{...args,status:"checked"}};
      if (op === "pool-p3-start") return ++attempts === 1 ? {ok:false,errorCode:"p3-not-submitted",message:"资源复核失败"} : {ok:false,message:"重启请求未确认"};
      throw new Error(op);
    });
    vi.stubGlobal("cloudos",runtime); vi.stubGlobal("cloudosMaintenance",{request});
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body }); await flushPromises();
    const key = `linux-p3:${id}`;
    await openPanel(wrapper, "boot", key);
    await clickAction(wrapper, "mode-keep");
    expect(request).toHaveBeenCalledWith("pool-p3-mode", { instanceId: id, mode: "persist" });
    await closeSystemDialog(wrapper);
    await cardStart(wrapper, key).trigger("click"); await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-p3-start",{source:"linux-p3",instanceId:id,mode:"persist"});
    expect(wrapper.text()).toContain("资源复核失败");
    expect(cardStart(wrapper, key).attributes("disabled")).toBeUndefined();
    await cardStart(wrapper, key).trigger("click"); await flushPromises();
    expect(request.mock.calls.filter(([op]) => op === "pool-p3-check")).toHaveLength(2);
    expect(cardStart(wrapper, key).attributes("disabled")).toBeDefined();
    expect(wrapper.text()).toContain("不要重复提交");
    await cardStart(wrapper, key).trigger("click");
    expect(attempts).toBe(2);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("addresses equal P3 and P4 IDs independently and never offers P3 mutations", async () => {
    const id = "c".repeat(32), runtime = makeRuntime();
    const p4 = {instanceId: id, osType: "windows", name: "P4 Windows", version: "V0"};
    const p3 = {...p4, osType: "linux", name: "P3 Debian", source: "linux-p3", version: "V0 r1"};
    const request = vi.fn(async (op: string, args: Record<string, unknown>) => {
      if (op === "status") return {ok: true, data: {environment: "installed", capabilities: ["pool-inventory", "pool-inspect", "pool-rename", "pool-delete", "pool-deploy-boot"]}};
      if (op === "pool-inventory") return {ok: true, data: {schemaVersion: 1, systems: [p4, p3]}};
      if (op === "pool-inspect") return {ok: true, data: {...(args.source ? p3 : p4), bootable: false, bootReason: args.source ? "P3 登记清单" : "P4 清单", canDelete: false, deleteReason: ""}};
      throw new Error(op);
    });
    vi.stubGlobal("cloudos", runtime); vi.stubGlobal("cloudosMaintenance", {request});
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body }); await flushPromises();
    await openPanel(wrapper, "info", `pool:${id}`);
    expect(request).toHaveBeenCalledWith("pool-inspect", { instanceId: id });
    expect(wrapper.get('[role="dialog"]').text()).toContain("P4 清单");
    const windowsMenu = await openSystemMenu(wrapper, `pool:${id}`);
    expect(windowsMenu.querySelector('[data-system-menu-item="delete"]')?.getAttribute("aria-disabled")).toBe("true");
    await wrapper.get(`[data-system-menu="pool:${id}"]`).trigger("click");
    const menu = await openSystemMenu(wrapper, `linux-p3:${id}`);
    for (const action of ["deploy", "rename", "delete"]) expect(menu.querySelector(`[data-system-menu-item="${action}"]`)).toBeNull();
    await openPanel(wrapper, "info", `linux-p3:${id}`);
    expect(request).toHaveBeenCalledWith("pool-inspect", {instanceId: id, source: "linux-p3"});
    expect(wrapper.text()).toContain("P3 登记清单");
    expect(wrapper.find('[data-action="deploy-instance-boot"]').exists()).toBe(false);
    expect(wrapper.find('[data-action="rename-system"]').exists()).toBe(false);
    expect(cardStart(wrapper, `linux-p3:${id}`).element.disabled).toBe(true);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("shows all three Linux inspection boundaries without offering boot or deployment", async () => {
    const id = "c".repeat(32), runtime = makeRuntime();
    const row = {instanceId: id, name: "导入 Linux", osType: "linux", version: "V0"};
    const report = {layout: "请登记 ext4 实例池。", assets: "未核验 root.ext4 摘要。", return: "未检查安装版九宫格的返回证据。"};
    const request = vi.fn(async (op: string) => {
      if (op === "status") return {ok: true, data: {environment: "installed", capabilities: ["pool-inventory", "pool-inspect", "pool-deploy-boot"]}};
      if (op === "pool-inventory") return {ok: true, data: {schemaVersion: 1, systems: [row]}};
      if (op === "pool-inspect") return {ok: true, data: {...row, bootable: false, bootState: "busy", bootReason: "实例正在使用", canDelete: false, deleteReason: "", linuxInspection: report}};
      throw new Error(op);
    });
    vi.stubGlobal("cloudos", runtime); vi.stubGlobal("cloudosMaintenance", {request});
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body }); await flushPromises();
    await openPanel(wrapper, "info", `pool:${id}`);
    expect(request).toHaveBeenCalledWith("pool-inspect", {instanceId: id});
    for (const reason of Object.values(report)) expect(wrapper.text()).toContain(reason);
    expect(wrapper.text()).toContain("实例正在使用");
    expect(cardStart(wrapper, `pool:${id}`).element.disabled).toBe(true);
    expect(wrapper.find('[data-action="deploy-instance-boot"]').exists()).toBe(false);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("deploys only the confirmed instance boot entry without requesting startup", async () => {
    const id = "b".repeat(32), runtime = makeRuntime();
    const row = {instanceId:id, name:"实验 Windows", osType:"windows", version:"V0"};
    let deployed = false;
    const request = vi.fn(async (op: string) => {
      if(op === "status") return {ok:true, data:{environment:"installed",capabilities:["pool-inventory","pool-inspect","pool-deploy-boot","pool-win-check","pool-win-start"]}};
      if(op === "pool-inventory") return {ok:true, data:{schemaVersion:1,systems:[row]}};
      if(op === "pool-inspect") return {ok:true, data:{...row,bootable:false,bootState:deployed ? "firmware-registered" : "deployment-needed",bootReason:"已检查",canDelete:!deployed,deleteReason:""}};
      if(op === "pool-deploy-boot") { deployed = true;return {ok:true,data:{schemaVersion:1,instanceId:id,status:"registered",firmwareEntry:"Boot000C"}}; }
      throw new Error(op);
    });
    vi.stubGlobal("cloudos",runtime);vi.stubGlobal("cloudosMaintenance",{request});
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body }); await flushPromises();
    await openPanel(wrapper, "deploy", `pool:${id}`);
    expect(cardStart(wrapper, `pool:${id}`).element.disabled).toBe(true);
    expect(wrapper.find('[data-action="win-start"], [data-action="delete-system"]').exists()).toBe(false);
    expect(wrapper.get('[data-action="deploy-instance-boot"]').attributes("disabled")).toBeDefined();
    await wrapper.get('input[data-field="confirm-deploy"]').setValue(true);
    await wrapper.get('[data-action="deploy-instance-boot"]').trigger("click");await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-deploy-boot", {instanceId:id});expect(wrapper.text()).toContain("Boot000C");
    expect(wrapper.find('[data-action="deploy-instance-boot"]').exists()).toBe(false);expect(runtime.desktopStart).not.toHaveBeenCalled();
    expect(cardStart(wrapper, `pool:${id}`).element.disabled).toBe(false);
  });
  it("inspects only the selected instance and ignores late checks for a sibling", async () => {
    const firstId = "a".repeat(32), secondId = "b".repeat(32);
    const systems = [firstId, secondId].map(instanceId => ({ instanceId, name: "同名系统", version: "V0", osType: "linux" }));
    const late = deferred<{ ok: boolean; data: unknown }>();
    const request = vi.fn(async (op: string, args: Record<string, unknown>) => {
      if (op === "status") return {ok: true, data: {environment: "installed", capabilities: ["pool-inventory", "pool-inspect", "pool-delete"]}};
      if (op === "pool-inventory") return {ok: true, data: {schemaVersion: 1, systems}};
      if (op === "pool-inspect" && args.instanceId === firstId) return late.promise;
      if (op === "pool-inspect" && args.instanceId === secondId) return {ok: true, data: {...systems[1], bootable: false, canDelete: false, bootState: "backing-invalid", bootReason: "此实例的映像文件缺失。", deleteReason: "文件缺失"}};
      throw new Error(op);
    });
    vi.stubGlobal("cloudos", makeRuntime());
    vi.stubGlobal("cloudosMaintenance", {request});
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body }); await flushPromises();
    expect(request.mock.calls.filter(([op]) => op === "pool-inspect")).toHaveLength(0);
    await openPanel(wrapper, "info", `pool:${firstId}`);
    expect(request).toHaveBeenCalledWith("pool-inspect", { instanceId: firstId });
    await openPanel(wrapper, "info", `pool:${secondId}`);
    expect(request).toHaveBeenCalledWith("pool-inspect", {instanceId: secondId});
    late.resolve({ok: true, data: {...systems[0], bootable: false, canDelete: true, bootReason: "其他实例的结果", bootState: "busy", deleteReason: ""}}); await flushPromises();
    expect(wrapper.text()).toContain("此实例的映像文件缺失。");
    expect(wrapper.text()).not.toContain("其他实例的结果");
    expect(wrapper.find('[data-action="delete-system"]').exists()).toBe(false);
    await openPanel(wrapper, "delete", `pool:${secondId}`);
    expect(wrapper.get('[role="dialog"]').text()).toContain("文件缺失");
    expect(wrapper.get('.instance-danger input[type="checkbox"]').attributes("disabled")).toBeDefined();
  });
  it("replaces the empty state with the first imported card and keeps the success notice", async () => {
    const ubuntu = { instanceId: "a".repeat(32), source: "linux-p3", name: "Ubuntu", osType: "linux", version: "V0" };
    let inventory: (typeof ubuntu)[] = [];
    vi.stubGlobal("cloudosMaintenance", { request: async () => ({ ok: true, data: { schemaVersion: 1, systems: inventory } }) });
    const wrapper = mount(SimpleDesktop, {
      props: { runtime: makeRuntime([]), listImports: true, canAdd: true },
      global: { stubs: { AddSystemPanel: true } }
    });
    await flushPromises();
    expect(wrapper.findAll("[data-system-card]")).toHaveLength(0);
    expect(wrapper.text()).toContain("未找到本地系统");
    await wrapper.get('[data-action="add-system-home"]').trigger("click");
    await wrapper.get('[data-role="media"] input').setValue(true);
    await wrapper.get('[data-action="add-source-next"]').trigger("click");
    inventory = [ubuntu];
    wrapper.getComponent({ name: "AddSystemPanel" }).vm.$emit("added", ubuntu.name);
    await flushPromises();
    expect(wrapper.findAll("[data-system-card]")).toHaveLength(1);
    expect(wrapper.get("[data-system-card]").text()).toContain(ubuntu.name);
    expect(wrapper.text()).toContain("已导入 Ubuntu");
    expect(wrapper.text()).not.toContain("未找到本地系统");
  });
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
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body });
    await flushPromises();
    const key = `pool:${instanceId}`;
    expect(wrapper.get(`[data-system-card="${office.id}"]`).text()).toContain(office.name);
    expect(wrapper.get(`[data-system-card="${key}"]`).text()).toContain("考试系统");
    await openPanel(wrapper, "info", key);
    const info = wrapper.get('[data-section="system-info"]').text();
    for (const value of ["考试系统", "V1 r3", "V0"]) expect(info).toContain(value);
    expect(cardStart(wrapper, key).element.disabled).toBe(true);
    expect(wrapper.text()).toMatch(/未配置|不支持此 Windows 实例启动/);
    expect(runtime.desktopStatus).toHaveBeenCalledTimes(1);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
    await openPanel(wrapper, "info");
    expect(runtime.desktopStatus).toHaveBeenLastCalledWith(office.id);
    await openPanel(wrapper, "info", key);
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
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body });
    await flushPromises();
    expect(wrapper.find(".maintenance-instances-link").exists()).toBe(false);
    expect(wrapper.text()).toContain(office.name);
    await openPanel(wrapper, "info", "lab");
    expect(wrapper.get('[role="dialog"]').text()).toContain("实验桌面");
    expect(runtime.desktopStatus).toHaveBeenLastCalledWith("lab");
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  it("renames and deletes an imported instance in separate dialogs", async () => {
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
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body });
    await flushPromises();
    const key = `pool:${instanceId}`;
    await openPanel(wrapper, "rename", key);
    expect(wrapper.find('[data-action="delete-system"]').exists()).toBe(false);
    const rename = wrapper.get('[data-action="rename-system"]');
    expect(rename.attributes("disabled")).toBeDefined();
    await wrapper.get('[data-field="instance-name"]').setValue("期末考试");
    expect(rename.attributes("disabled")).toBeUndefined();
    await rename.trigger("click");
    await flushPromises();
    expect(request).toHaveBeenCalledWith("pool-rename", {instanceId, name: "期末考试"});
    expect(wrapper.get(`[data-system-card="${key}"]`).text()).toContain("期末考试");
    expect(wrapper.text()).toContain("名称已更新为 期末考试");
    await openPanel(wrapper, "delete", key);
    expect(wrapper.get('[role="dialog"]').text()).toContain("期末考试");
    expect(wrapper.find('[data-field="instance-name"]').exists()).toBe(false);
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
  it("renames the registered main system from its edit menu without offering delete", async () => {
    const runtime = makeRuntime([office, { ...office, id: "lab", name: "实验桌面" }]);
    vi.stubGlobal("cloudos", runtime);
    const request = vi.fn(async (op: string, args?: Record<string, unknown>) => {
      if (op === "status") return {ok: true, data: {environment: "installed", capabilities: ["factory-rename"]}};
      if (op === "factory-rename") return {ok: true, data: {id: args?.systemId, name: args?.name, osType: "windows", bootMode: "UEFI", materializationMode: "factory-native"}};
      return {ok: false, message: "unexpected"};
    });
    vi.stubGlobal("cloudosMaintenance", {request});
    const wrapper = mount(CloudOSBootApp, { attachTo: document.body });
    await flushPromises();
    await openPanel(wrapper, "info", "lab");
    const menu = await openSystemMenu(wrapper, office.id);
    expect(menu.querySelector('[data-system-menu-item="delete"]')).toBeNull();
    await openPanel(wrapper, "rename");
    expect(wrapper.find('[data-action="delete-system"]').exists()).toBe(false);
    const rename = wrapper.get('[data-action="rename-system"]');
    expect(rename.attributes("disabled")).toBeDefined();
    await wrapper.get('[data-field="instance-name"]').setValue("教学 Windows");
    await rename.trigger("click");
    await flushPromises();
    expect(request).toHaveBeenCalledWith("factory-rename", {systemId: office.id, name: "教学 Windows"});
    expect(wrapper.get(`[data-system-card="${office.id}"]`).text()).toContain("教学 Windows");
    expect(wrapper.get('[aria-label="系统选单"]').text()).toContain("教学 Windows");
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });
  describe("storage usage", () => {
    const GIB = 1024 ** 3;
    const storage = { cacheTotalBytes: 480 * GIB, cacheFreeBytes: 212 * GIB, baseBytes: 38 * GIB, activeBytes: 9 * GIB, publishedBytes: 46 * GIB, reclaimableBytes: 12 * GIB, orphanBytes: 3.5 * GIB,
      baseDynamic: false, baseVirtualBytes: 38 * GIB, baseCompactEstimateBytes: 21 * GIB };
    const twoSlot = { version: "V1" as const, draft: false, previous: "V0" as const, debugNoGrant: true as const, publishedRevision: 3, publishedReleaseId: "a".repeat(64) };
    const confirmOk = () => document.body.querySelector<HTMLButtonElement>(".ant-modal-confirm-btns .ant-btn-primary");
    const recheck = async (wrapper: VueWrapper) => {
      (wrapper.findComponent(SimpleDesktop).vm as unknown as { checkDesktop: () => void }).checkDesktop();
      await flushPromises();
    };

    afterEach(() => { document.body.innerHTML = ""; });

    it("keeps 查看信息 read-only and offers reclaimable WINCACHE space under storage", async () => {
      const runtime = makeRuntime();
      runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage } }));
      const wrapper = mountBoot(runtime, document.body);
      await flushPromises();
      await openPanel(wrapper, "info");
      expect(wrapper.find("[data-section='storage'], [data-action='image-reclaim'], [data-action='image-compact-base']").exists()).toBe(false);
      await openPanel(wrapper, "storage");
      const section = wrapper.get("[data-section='storage']");
      expect(section.text()).toContain("存储空间");
      for (const [label, value] of [["WINCACHE 总容量", "480.0 GiB"], ["WINCACHE 可用", "212.0 GiB"], ["母盘 V0", "38.0 GiB"], ["当前子盘", "9.0 GiB"], ["已发布 V1", "46.0 GiB"], ["可清理", "15.5 GiB"]]) {
        expect(section.text()).toContain(label);
        expect(section.text()).toContain(value);
      }
      const reclaim = wrapper.get<HTMLButtonElement>("[data-action='image-reclaim']");
      expect(reclaim.text()).toContain("清理空间（可释放 15.5 GiB）");
      expect(reclaim.element.disabled).toBe(false);
      expect(wrapper.findAll("[data-action='image-reclaim']")).toHaveLength(1);
    });

    it("disables cleanup when nothing is reclaimable or a draft exists and hides it without storage data", async () => {
      const runtime = makeRuntime();
      runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage: { ...storage, reclaimableBytes: 0, orphanBytes: 0 } } }));
      const wrapper = mountBoot(runtime, document.body);
      await flushPromises();
      await openPanel(wrapper, "storage");
      expect(wrapper.get<HTMLButtonElement>("[data-action='image-reclaim']").element.disabled).toBe(true);
      expect(wrapper.get("[data-section='storage']").text()).toContain("0.0 GiB");

      runtime.desktopStatus.mockResolvedValue(status(office.id, { mode: "keep", canSnapshot: false, imageUpdates: { ...twoSlot, draft: true, storage } }));
      await recheck(wrapper);
      const reclaim = wrapper.get<HTMLButtonElement>("[data-action='image-reclaim']");
      expect(reclaim.element.disabled).toBe(true);
      expect(wrapper.get("[data-section='storage']").text()).toContain("有更新草稿时不能清理空间");
      await reclaim.trigger("click");
      expect(confirmOk()).toBeNull();
      expect(runtime.desktopImage).not.toHaveBeenCalled();

      runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: twoSlot }));
      await recheck(wrapper);
      expect(wrapper.find("[data-section='storage']").exists()).toBe(false);
    });

    it("confirms, runs reclaim, reports the released size and refreshes status", async () => {
      const runtime = makeRuntime();
      const before = status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage } });
      const after = status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage: { ...storage, cacheFreeBytes: storage.cacheFreeBytes + 15.5 * GIB, reclaimableBytes: 0, orphanBytes: 0 } } });
      runtime.desktopStatus.mockResolvedValueOnce(before).mockResolvedValue(after);
      runtime.desktopImage.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, reclaimed: { files: ["retired-2.vhdx", "recovery-1.vhdx"], bytes: 15.5 * GIB, skipped: [] } } }));
      const wrapper = mountBoot(runtime, document.body);
      await flushPromises();
      await openPanel(wrapper, "storage");
      await wrapper.get("[data-action='image-reclaim']").trigger("click");
      await flushPromises();
      expect(runtime.desktopImage).not.toHaveBeenCalled();
      const ok = confirmOk();
      expect(ok).not.toBeNull();
      expect(document.body.textContent).toContain("可释放约 15.5 GiB");
      ok!.click();
      await flushPromises();
      expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "reclaim"]]);
      expect(document.body.querySelector(".ant-message")?.textContent).toContain("已释放 15.5 GiB");
      expect(runtime.desktopStatus).toHaveBeenCalledTimes(2);
      expect(wrapper.get<HTMLButtonElement>("[data-action='image-reclaim']").element.disabled).toBe(true);
      expect(wrapper.get("[data-section='storage']").text()).toContain("227.5 GiB");
    });

    it("offers 压缩母盘 for a fixed base with the estimated saving and hides it once the base is dynamic", async () => {
      const runtime = makeRuntime();
      runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage } }));
      const wrapper = mountBoot(runtime, document.body);
      await flushPromises();
      await openPanel(wrapper, "storage");
      const section = wrapper.get("[data-section='storage']");
      expect(section.text()).toContain("固定");
      expect(section.text()).toContain("虚拟容量 38.0 GiB");
      const compact = wrapper.get<HTMLButtonElement>("[data-action='image-compact-base']");
      expect(compact.text()).toContain("压缩母盘（约可节省 21.0 GiB）");
      expect(compact.element.disabled).toBe(false);

      const { baseCompactEstimateBytes: _estimate, ...unknownEstimate } = storage;
      runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage: unknownEstimate } }));
      await recheck(wrapper);
      expect(wrapper.get("[data-action='image-compact-base']").text()).toContain("需要评估");

      runtime.desktopStatus.mockResolvedValue(status(office.id, { mode: "keep", canSnapshot: false, imageUpdates: { ...twoSlot, draft: true, storage } }));
      await recheck(wrapper);
      expect(wrapper.get<HTMLButtonElement>("[data-action='image-compact-base']").element.disabled).toBe(true);
      expect(wrapper.get("[data-section='storage']").text()).toContain("有更新草稿时不能压缩母盘");

      runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage: { ...unknownEstimate, baseDynamic: true, baseBytes: 17 * GIB } } }));
      await recheck(wrapper);
      expect(wrapper.find("[data-action='image-compact-base']").exists()).toBe(false);
      expect(wrapper.get("[data-section='base-dynamic']").text()).toContain("母盘已是动态格式");
      expect(wrapper.get("[data-section='storage']").text()).toContain("动态（稀疏）");
    });

    it("confirms, runs compact-base, reports the saving and refreshes status", async () => {
      const runtime = makeRuntime();
      const before = status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage } });
      const { baseCompactEstimateBytes: _estimate, ...rest } = storage;
      const after = status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, storage: { ...rest, baseDynamic: true, baseBytes: 17 * GIB, cacheFreeBytes: storage.cacheFreeBytes + 21 * GIB } } });
      runtime.desktopStatus.mockResolvedValueOnce(before).mockResolvedValue(after);
      runtime.desktopImage.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { ...twoSlot, compactedBytes: 21 * GIB } }));
      const wrapper = mountBoot(runtime, document.body);
      await flushPromises();
      await openPanel(wrapper, "storage");
      await wrapper.get("[data-action='image-compact-base']").trigger("click");
      await flushPromises();
      expect(runtime.desktopImage).not.toHaveBeenCalled();
      const ok = confirmOk();
      expect(ok).not.toBeNull();
      expect(document.body.textContent).toContain("预计可节省 21.0 GiB");
      expect(document.body.textContent).toContain("临时空间");
      ok!.click();
      await flushPromises();
      expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "compact-base"]]);
      expect(runtime.desktopStatus).toHaveBeenCalledTimes(2);
      expect(wrapper.find("[data-action='image-compact-base']").exists()).toBe(false);
      expect(wrapper.get("[data-section='storage']").text()).toContain("233.0 GiB");
    });
  });

  it("describes the fixed image baseline and the update-mode entry for an image-managed system", async () => {
    const runtime = makeRuntime();
    const restoreStatus = status(office.id, { canSnapshot: false, imageUpdates: { version: "V0", draft: false, previous: "V1", debugNoGrant: true } });
    runtime.desktopStatus.mockResolvedValue(restoreStatus);
    runtime.desktopMode.mockResolvedValue({ ...restoreStatus, mode: "keep" });
    const wrapper = mountBoot(runtime);
    await flushPromises();
    const menu = await openSystemMenu(wrapper, office.id);
    expect(menu.querySelector('[data-system-menu-item="update-mode"]')?.textContent).toContain("进入映像更新模式");
    await openPanel(wrapper, "boot");
    expect(wrapper.get('[role="dialog"]').text()).toContain("默认还原点 V0");
    const keep = wrapper.get<HTMLButtonElement>("[data-action='mode-keep']");
    const restore = wrapper.get<HTMLButtonElement>("[data-action='mode-restore']");
    expect(restore.attributes("aria-pressed")).toBe("true");
    expect(keep.element.disabled).toBe(false);
    await restore.trigger("click");
    await flushPromises();
    expect(wrapper.find('[data-action="merge-confirm"]').exists()).toBe(false);
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    expect(wrapper.text()).toContain("还原：每次启动前将 C: 恢复到默认还原点 V0 · 根还原点");
    expect(wrapper.text()).not.toContain("不支持切换为「不还原」");
    expect(wrapper.text()).not.toContain("映像更新模式）");
    await keep.trigger("click");
    await flushPromises();
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "keep"]]);
    expect(runtime.desktopImage).not.toHaveBeenCalled();
    expect(wrapper.find('[data-action="update-mode-confirm"]').exists()).toBe(false);
    expect(wrapper.get("[data-action='mode-keep']").attributes("aria-pressed")).toBe("true");
    expect(wrapper.text()).toContain("不还原：每次启动都保留 C: 的所有更改，重启后依旧不还原");
    expect(wrapper.text()).not.toContain("调试版");
    expect(wrapper.text()).not.toContain("cloudos-image-authorize");
    const disabledUpdate = (await openSystemMenu(wrapper, office.id)).querySelector('[data-system-menu-item="update-mode"]');
    expect(disabledUpdate?.getAttribute("aria-disabled")).toBe("true");
    expect(disabledUpdate?.textContent).toContain("切回还原模式");
    await openPanel(wrapper, "snapshots");
    expect(wrapper.get<HTMLInputElement>("[data-image-slot='V1'] input").element.disabled).toBe(true);
    expect(wrapper.text()).toContain("切回还原");
    await openPanel(wrapper, "boot");
    runtime.desktopMode.mockResolvedValue(restoreStatus);
    await wrapper.get("[data-action='mode-restore']").trigger("click");
    await flushPromises();
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "keep"], [office.id, "restore", "factory-baseline"]]);
    expect(wrapper.get("[data-action='mode-restore']").attributes("aria-pressed")).toBe("true");
    await openPanel(wrapper, "update-mode");
    expect(wrapper.text()).toContain("基于当前还原点创建更新草稿");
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
      await openPanel(wrapper, "update-mode");
      expect(wrapper.text()).toContain(operation === "resume" ? "继续现有的更新草稿" : "基于当前还原点创建更新草稿");
      await updateModeOk(wrapper).trigger("click");
    } else {
      await openPanel(wrapper, "merge");
      if (operation === "discard") {
        await clickAction(wrapper, "merge-discard");
        expect(runtime.desktopImage).not.toHaveBeenCalled();
        await clickAction(wrapper, "merge-discard-confirm");
      } else {
        await clickAction(wrapper, "merge-confirm");
      }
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
    await openPanel(wrapper, "update-mode");
    expect(wrapper.text()).toContain("基于当前还原点创建更新草稿");
    expect(wrapper.text()).not.toMatch(/cloudos-image-authorize|root 终端|切换默认启动仍需授权/);
  });
  it.each(["import", "export"] as const)("opens the main system's %s panel without starting a transfer", async action => {
    const runtime = {
      ...makeRuntime(),
      desktopPortableDevices: vi.fn<CloudOSRuntimeApi["desktopPortableDevices"]>().mockResolvedValue({ ok: true, devices: [] }),
      desktopPortableImport: vi.fn<CloudOSRuntimeApi["desktopPortableImport"]>(),
      desktopPortableExport: vi.fn<CloudOSRuntimeApi["desktopPortableExport"]>()
    };
    runtime.desktopStatus.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { version: "V0", draft: false, previous: "" } }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    expect(runtime.desktopPortableDevices).not.toHaveBeenCalled();
    await openPanel(wrapper, action);
    expect(runtime.desktopPortableDevices.mock.calls).toEqual([[office.id]]);
    expect(wrapper.get("#portable-title").text()).toBe(action === "import" ? "导入系统映像" : "导出系统映像");
    expect(wrapper.get("#desktop-portable-image").text()).toContain("未发现可用的移动盘");
    expect(wrapper.find('[data-action="p3-update-preview"], [data-action="lan-enter"]').exists()).toBe(false);
    await clickAction(wrapper, "close-portable-transfer");
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
    expect(runtime.desktopPortableImport).not.toHaveBeenCalled();
    expect(runtime.desktopPortableExport).not.toHaveBeenCalled();
  });

  it("starts the published version in one click even with a draft and an old keep mode", async () => {
    const runtime = makeRuntime();
    const modern = status(office.id, { canSnapshot: false, imageUpdates: { version: "V0", draft: true, previous: "V1" } });
    runtime.desktopStatus.mockResolvedValue(modern);
    runtime.desktopStart.mockResolvedValue(modern);
    const wrapper = mountBoot(runtime);
    await flushPromises();

    await openPanel(wrapper, "info");
    expect(wrapper.get('[data-section="system-info"]').text()).toContain("还原点V0");
    expect(wrapper.find("[data-action='create-snapshot'], [data-action='rollback']").exists()).toBe(false);
    await closeSystemDialog(wrapper);
    await cardStart(wrapper).trigger("click");
    await flushPromises();
    expect(runtime.desktopStart.mock.calls).toEqual([[office.id]]);
    expect(runtime.desktopImage).not.toHaveBeenCalled();
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    expect(wrapper.text()).toContain("已提交启动请求");
  });

  const persistent = { version: "V1", draft: false, persistent: true, previous: "V0", debugNoGrant: true, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } as const;

  it("preserves an ambiguous keep draft until explicitly handled after switching policy", async () => {
    const runtime = makeRuntime();
    const draft = status(office.id, { mode: "keep", canSnapshot: false, imageUpdates: { version: "V1", draft: true, previous: "V0", debugNoGrant: true, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } });
    runtime.desktopStatus.mockResolvedValue(draft);
    runtime.desktopMode.mockResolvedValue({ ...draft, mode: "restore", baseline: "factory-baseline" });
    const wrapper = mountBoot(runtime);
    await flushPromises();
    expect(cardStart(wrapper).element.disabled).toBe(true);
    const menu = await openSystemMenu(wrapper, office.id);
    expect(menu.querySelector('[data-system-menu-item="merge"]')).toBeNull();
    expect(menu.textContent).not.toContain("继续映像更新模式");
    await openPanel(wrapper, "boot");
    expect(wrapper.text()).toMatch(/草稿.*先切回还原/);
    await clickAction(wrapper, "mode-restore");
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "restore", "factory-baseline"]]);
    expect(runtime.desktopImage).not.toHaveBeenCalled();
    expect(wrapper.find('[data-action="restore-switch-discard"]').exists()).toBe(false);
    expect(wrapper.get<HTMLButtonElement>('[data-action="mode-keep"]').element.disabled).toBe(true);
    await openPanel(wrapper, "merge");
    await clickAction(wrapper, "merge-discard");
    await clickAction(wrapper, "merge-discard-confirm");
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "discard"]]);
  });

  it("requires confirmation before discarding persistent changes and never writes on cancel", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus.mockResolvedValue(status(office.id, { mode: "keep", canSnapshot: false, imageUpdates: persistent }));
    runtime.desktopImage.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { version: "V1", previous: "V0", draft: false, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } }));
    const wrapper = mountBoot(runtime);
    await flushPromises();

    const menu = await openSystemMenu(wrapper, office.id);
    expect(menu.querySelector('[data-system-menu-item="merge"]')).toBeNull();
    expect(menu.querySelector('[data-system-menu-item="update-mode"]')?.getAttribute("aria-disabled")).toBe("true");
    await openPanel(wrapper, "snapshots");
    expect(wrapper.get<HTMLInputElement>("[data-image-slot='V0'] input").element.disabled).toBe(true);
    await openPanel(wrapper, "boot");
    const keep = wrapper.get<HTMLButtonElement>("[data-action='mode-keep']");
    const restore = wrapper.get<HTMLButtonElement>("[data-action='mode-restore']");
    expect(keep.attributes("aria-pressed")).toBe("true");
    expect(restore.element.disabled).toBe(false);
    expect(wrapper.get('[role="dialog"]').text()).toContain("不还原：每次启动都保留 C: 的所有更改");
    await keep.trigger("click");
    await flushPromises();
    expect(wrapper.find('[data-action="update-mode-confirm"]').exists()).toBe(false);
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    expect(wrapper.text()).toContain("不还原：每次启动都保留 C: 的所有更改，重启后依旧不还原");
    expect(wrapper.text()).not.toContain("映像更新模式）");
    await restore.trigger("click");
    await flushPromises();
    expect(wrapper.find('[data-action="merge-confirm"]').exists()).toBe(false);
    expect(wrapper.text()).toContain("切换为还原模式");
    expect(wrapper.text()).toContain("V1 r4（新的还原点）");
    expect(wrapper.text()).toContain("V1 r3（保持不变");
    expect(wrapper.text()).not.toContain("草稿");
    await clickAction(wrapper, "restore-switch-discard");
    await clickAction(wrapper, "restore-switch-cancel");
    expect(runtime.desktopImage).not.toHaveBeenCalled();
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    await openPanel(wrapper, "boot");
    await clickAction(wrapper, "mode-restore");
    await clickAction(wrapper, "restore-switch-discard");
    expect(runtime.desktopImage).not.toHaveBeenCalled();
    await clickAction(wrapper, "restore-switch-discard-confirm");
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "persist-discard"]]);
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    await openPanel(wrapper, "boot");
    expect(wrapper.get("[data-action='mode-restore']").attributes("aria-pressed")).toBe("true");
    expect(wrapper.text()).toContain("已放弃更改并切回还原模式");
    expect(wrapper.get('[role="dialog"]').text()).toContain("默认还原点 V1");
  });

  it("saves keep-mode changes into the image when switching back to 还原", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus.mockResolvedValue(status(office.id, { mode: "keep", canSnapshot: false, imageUpdates: persistent }));
    runtime.desktopImage.mockResolvedValue(status(office.id, { canSnapshot: false, imageUpdates: { version: "V1", previous: "V0", draft: false, publishedRevision: 4, publishedReleaseId: "b".repeat(64) } }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");
    await wrapper.get("[data-action='mode-restore']").trigger("click");
    await flushPromises();
    await wrapper.get("[data-action='restore-switch-publish']").trigger("click");
    await flushPromises();
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "persist-publish"]]);
    expect(runtime.desktopMode).not.toHaveBeenCalled();
    expect(wrapper.text()).toContain("已合并更改并切回还原模式");
    await openPanel(wrapper, "boot");
    expect(wrapper.get("[data-action='mode-restore']").attributes("aria-pressed")).toBe("true");
  });

  it("prevents saving the main V0 branch over V1 and identifies V0 as the discard target", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus.mockResolvedValue(status(office.id, { mode: "keep", canSnapshot: false, imageUpdates: { ...persistent, version: "V0", previous: "V1" } }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");
    await clickAction(wrapper, "mode-restore");
    expect(wrapper.get<HTMLButtonElement>('[data-action="restore-switch-publish"]').element.disabled).toBe(true);
    expect(wrapper.text()).toMatch(/V0.*已有.*V1/);
    expect(wrapper.text()).toContain("V0（保持不变");
    expect(wrapper.text()).not.toMatch(/草稿|V1 r4/);
    await clickAction(wrapper, "restore-switch-cancel");
    expect(runtime.desktopImage).not.toHaveBeenCalled();
    expect(runtime.desktopMode).not.toHaveBeenCalled();
  });

  it("does not report success or retry a mode write for an unresolved persistent receipt", async () => {
    const runtime = makeRuntime();
    const working = status(office.id, { mode: "keep", canSnapshot: false, imageUpdates: persistent });
    runtime.desktopStatus.mockResolvedValue(working);
    runtime.desktopImage.mockResolvedValue(working);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot");
    await clickAction(wrapper, "mode-restore");
    await clickAction(wrapper, "restore-switch-publish");
    expect(wrapper.text()).not.toContain("已合并更改");
    expect(wrapper.get('[role="alert"]').text()).toContain("重新检查");
    expect(runtime.desktopMode).not.toHaveBeenCalled();
  });

  it("lets 还原点 switch the default baseline between V0 and V1 while the boot dialog stays a plain 还原/不还原 toggle", async () => {
    const runtime = makeRuntime();
    const published = status(office.id, { canSnapshot: false, imageUpdates: { version: "V1", draft: false, previous: "V0", debugNoGrant: true, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } });
    runtime.desktopStatus.mockResolvedValue(published);
    runtime.desktopImage.mockResolvedValue({ ...published, imageUpdates: { ...published.imageUpdates!, version: "V0", previous: "V1" } });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    await openPanel(wrapper, "boot");
    expect(wrapper.get("[data-action='mode-restore']").attributes("aria-pressed")).toBe("true");
    expect(wrapper.find("[data-action='image-switch-slot']").exists()).toBe(false);
    expect(wrapper.text()).toContain("还原：每次启动前将 C: 恢复到默认还原点 V1 r3 · 最新已发布更新");

    await openPanel(wrapper, "snapshots");
    const points = wrapper.get("[aria-label='已发布还原点']");
    expect(points.text()).toContain("V0 · 根还原点");
    expect(points.text()).toContain("V1 r3 · 最新已发布更新");
    expect(points.text()).toContain("不可变");
    expect(wrapper.text()).toContain("两槽还原点");
    const switchButton = wrapper.get<HTMLButtonElement>("[data-action='image-switch-slot']");
    expect(switchButton.element.disabled).toBe(true);
    await wrapper.get("[data-image-slot='V0'] input").setValue(true);
    expect(switchButton.element.disabled).toBe(false);
    expect(switchButton.text()).toContain("切换默认启动到 V0");
    await switchButton.trigger("click");
    await flushPromises();
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "rollback"]]);
    expect(wrapper.text()).toContain("切换默认启动已完成。默认启动：V0。");
    await openPanel(wrapper, "boot");
    expect(wrapper.get('[role="dialog"]').text()).toContain("默认还原点 V0");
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
    const initialMenu = await openSystemMenu(wrapper, office.id);
    expect(initialMenu.querySelector('[data-system-menu-item="merge"]')).toBeNull();
    await openPanel(wrapper, "update-mode");
    expect(wrapper.text()).toContain("基于当前还原点创建更新草稿");
    await updateModeOk(wrapper).trigger("click");
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toMatch(/授权已过期.*重新检查/);
    expect(wrapper.get("[role='alert']").text()).toContain("请确认本地授权仍有效");
    await wrapper.get("[data-action='retry']").trigger("click");
    await flushPromises();

    await openPanel(wrapper, "update-mode");
    expect(wrapper.text()).toContain("继续现有的更新草稿");
    await clickAction(wrapper, "update-mode-cancel");
    await openPanel(wrapper, "merge");
    await clickAction(wrapper, "merge-cancel");
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "update"]]);
    await openPanel(wrapper, "merge");
    expect(wrapper.get<HTMLButtonElement>("[data-action='merge-discard']").element.disabled).toBe(false);
    const publish = wrapper.get<HTMLButtonElement>("[data-action='merge-confirm']");
    expect(publish.element.disabled).toBe(false);
    await publish.trigger("click");
    await flushPromises();
    expect(runtime.desktopImage.mock.calls).toEqual([[office.id, "update"], [office.id, "publish"]]);
    expect(wrapper.get("[role='status']").text()).toContain("默认启动：V1");
    await openPanel(wrapper, "boot");
    expect(wrapper.get('[role="dialog"]').text()).toContain("默认还原点 V1");
    const publishedMenu = await openSystemMenu(wrapper, office.id);
    expect(publishedMenu.querySelector('[data-system-menu-item="merge"]')).toBeNull();
  });

  it("shows an immutable factory restore point without offering snapshot creation or manual rollback", async () => {
    const factory = { ...office, id: "win10-ltsc", name: "Windows 10 LTSC 2021" };
    const runtime = makeRuntime([factory]);
    const current = status(factory.id, { canSnapshot: false });
    const registered: DesktopStatus = { ...current, factoryBaseline: { id: "factory-baseline", name: "根还原点" } };
    const restored: DesktopStatus = { ...registered, mode: "restore", baseline: "factory-baseline" };
    runtime.desktopStatus.mockResolvedValueOnce(registered);
    runtime.desktopMode.mockResolvedValueOnce(restored);
    runtime.desktopStart.mockResolvedValueOnce(restored);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "boot", factory.id);

    expect(wrapper.get('[role="dialog"]').text()).toContain(factory.name);
    expect(cardStart(wrapper, factory.id).element.disabled).toBe(false);
    const restore = wrapper.get<HTMLButtonElement>("[data-action='mode-restore']");
    expect(restore.element.disabled).toBe(false);
    await restore.trigger("click");
    await flushPromises();
    expect(runtime.desktopMode).toHaveBeenCalledWith(factory.id, "restore", "factory-baseline");
    expect(restore.attributes("aria-pressed")).toBe("true");
    await openPanel(wrapper, "snapshots", factory.id);
    expect(wrapper.text()).toMatch(/根还原点.*不可变/);
    expect(wrapper.find("[data-action='create-snapshot']").exists()).toBe(false);
    expect(wrapper.find("[data-action='rollback']").exists()).toBe(false);
    expect(wrapper.get<HTMLButtonElement>("[data-action='set-baseline']").element.disabled).toBe(true);
    await closeSystemDialog(wrapper);
    await cardStart(wrapper, factory.id).trigger("click");
    await flushPromises();
    expect(runtime.desktopStart.mock.calls[0][0]).toBe(factory.id);
    expect(runtime.desktopCreate).not.toHaveBeenCalled();
    expect(runtime.desktopRollback).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  const journal20Reason = "出厂桌面 helper baseline-start 未完成：exit status 1：cloudos-factory-native: factory-native requires offline maintenance: WINCACHE $LogFile: first restart page: unsupported NTFS journal 2.0 (2.0 can retain Windows cached metadata)";
  const twoSlot = { version: "V1", draft: false, previous: "V0", debugNoGrant: true, publishedRevision: 1, publishedReleaseId: "d".repeat(64) } as const;

  it("keeps start enabled for a recoverable WINCACHE journal and shows the scheduled repair notice", async () => {
    const runtime = makeRuntime();
    const broken = status(office.id, { mode: "restore", baseline: "factory-baseline", canSnapshot: false, ready: false, reason: journal20Reason,
      factoryBaseline: { id: "factory-baseline", name: "映像还原点" }, imageUpdates: twoSlot });
    runtime.desktopStatus.mockResolvedValue(broken);
    runtime.desktopStart.mockResolvedValue({ ...broken, repair: { phase: "scheduled" } });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    expect(wrapper.text()).toContain("Windows 上次未正常关机");
    expect(wrapper.text()).not.toContain("unsupported NTFS journal");
    const start = cardStart(wrapper);
    expect(start.element.disabled).toBe(false);
    await start.trigger("click");
    await flushPromises();
    expect(runtime.desktopStart.mock.calls).toEqual([[office.id]]);
    expect(wrapper.get("[data-repair='scheduled']").text()).toContain("正在自动修复");
    expect(wrapper.text()).not.toContain("已提交启动请求");
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("starts automatically exactly once after a completed repair handshake and reports a failed one", async () => {
    const runtime = makeRuntime();
    const healthy = status(office.id, { mode: "restore", baseline: "factory-baseline", canSnapshot: false,
      factoryBaseline: { id: "factory-baseline", name: "映像还原点" }, imageUpdates: twoSlot });
    runtime.desktopStatus.mockResolvedValueOnce({ ...healthy, repair: { phase: "completed" } }).mockResolvedValue(healthy);
    runtime.desktopStart.mockResolvedValue(healthy);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await flushPromises();

    expect(runtime.desktopStart.mock.calls).toEqual([[office.id]]);
    expect(wrapper.text()).toContain("已提交启动请求");

    const failedRuntime = makeRuntime();
    failedRuntime.desktopStatus.mockResolvedValue({ ...healthy, ready: false, reason: journal20Reason, repair: { phase: "failed", message: "自动修复未能完成" } });
    const failed = mountBoot(failedRuntime);
    await flushPromises();
    expect(failed.get("[data-repair='failed']").text()).toContain("自动修复未能完成");
    expect(failedRuntime.desktopStart).not.toHaveBeenCalled();
  });

  it("unlocks for a read-only recheck after a factory start fails, without falling back or rebooting", async () => {
    const runtime = makeRuntime();
    const restored = status(office.id, { mode: "restore", baseline: "factory-baseline", canSnapshot: false });
    const factory = { ...restored, factoryBaseline: { id: "factory-baseline", name: "根还原点" } } as const;
    runtime.desktopStatus.mockResolvedValueOnce(factory).mockResolvedValueOnce({ ...factory, ready: false, reason: "已有 BootNext；请联系管理员" });
    runtime.desktopStart.mockResolvedValueOnce({ ok: false, errorCode: "factory-handoff-failed", message: "启动事务未确认，未请求重启" });
    const wrapper = mountBoot(runtime);
    await flushPromises();

    const start = cardStart(wrapper);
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
    expect(wrapper.get(`[data-system-card="${office.id}"]`).text()).toContain(office.name);
    expect(wrapper.text()).not.toMatch(/VMware Virtual Disk|目标磁盘|添加镜像|管理员登录|单盘原生桌面/);
    expect(runtime.desktopStatus.mock.calls).toEqual([[office.id]]);

    const start = cardStart(wrapper);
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
    const start = cardStart(wrapper);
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
    runtime.desktopStatus.mockResolvedValue(status(lab.id, { ready: false, canSnapshot: false, reason: "系统盘不可用" }));
    const wrapper = mountBoot(runtime);
    await flushPromises();

    expect(wrapper.findAll("[data-system-card]").map(card => card.attributes("data-system-card"))).toEqual([office.id, lab.id]);
    expect(runtime.desktopStatus).not.toHaveBeenCalled();
    await openPanel(wrapper, "info", lab.id);

    expect(runtime.desktopStatus).toHaveBeenCalledWith(lab.id);
    expect(runtime.desktopStatus).not.toHaveBeenCalledWith(office.id);
    expect(wrapper.text()).toContain("系统盘不可用");
    expect(cardStart(wrapper, lab.id).element.disabled).toBe(true);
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
    expect(start.element.disabled).toBe(false);
    expect(wrapper.text()).toMatch(/快照.*不影响.*启动/);
    expect(wrapper.text()).not.toContain(reason);
    expect(wrapper.text()).not.toMatch(/完全关机|联系管理员/);

    await openPanel(wrapper, "snapshots");
    const refusal = wrapper.get("#snapshot-availability");
    expect(refusal.get("p").text()).toMatch(/创建快照.*还原基准.*回滚/);
    expect(refusal.text()).toMatch(/在 Windows.*「重启」.*完全关机.*不要.*休眠.*快速启动/);
    expect(refusal.text()).toMatch(/回到 CloudOS.*「重新检查」/);
    expect(refusal.get("details").text()).toContain(reason);
    expect(refusal.find("details[open]").exists()).toBe(false);
    expect(wrapper.get<HTMLButtonElement>("button[data-action='create-snapshot']").element.disabled).toBe(true);
    expect(start.element.disabled).toBe(false);

    await closeSystemDialog(wrapper);
    expect(wrapper.text()).not.toContain(reason);
    await cardStart(wrapper).trigger("click");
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
      await openPanel(wrapper, "snapshots");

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
    await openPanel(wrapper, "snapshots");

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
    await openPanel(wrapper, "snapshots");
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
    await openPanel(wrapper, "snapshots");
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
    await openPanel(wrapper, "snapshots");
    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();

    const dialog = wrapper.get('[role="dialog"]');
    expect(dialog.get('[role="alert"]').text()).toBe(reason);
    expect(dialog.text().split(reason)).toHaveLength(2);
    expect(dialog.find("#snapshot-availability").exists()).toBe(false);
    await closeSystemDialog(wrapper);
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
    await openPanel(wrapper, "snapshots");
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
    await openPanel(wrapper, "snapshots");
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
    await flushPromises();
    expect(runtime.desktopMode).not.toHaveBeenCalled();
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
    expect(runtime.desktopMode).not.toHaveBeenCalled();

    await wrapper.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    await setBaseline.trigger("click");
    expect(runtime.desktopMode.mock.calls).toEqual([[office.id, "restore", firstSnapshot.id]]);
    expect(setBaseline.element.disabled).toBe(true);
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
    runtime.desktopStatus.mockResolvedValue(status(office.id, { snapshots: [firstSnapshot] }));
    runtime.desktopCreate.mockReturnValueOnce(saved.promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "snapshots");
    const pane = wrapper.get("#desktop-snapshots");
    const input = pane.get<HTMLInputElement>("input[aria-label='快照名称']");
    await pane.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    await input.setValue(named.name);
    await pane.get("form").trigger("submit");

    expect(pane.get("#snapshot-create-status").text()).toContain("正在创建 C: 快照「1」");
    expect(pane.get("progress").attributes("value")).toBeUndefined();
    expect(pane.text()).not.toMatch(/\d+%|已创建快照/);
    const busyControls = wrapper.findAll<HTMLInputElement | HTMLSelectElement | HTMLButtonElement>(
      "select, input, button[data-action], button[data-system-menu], button[data-system-start]"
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
    await openPanel(wrapper, "snapshots");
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
    await openPanel(wrapper, "snapshots");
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
    await openPanel(wrapper, "snapshots");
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
    await openPanel(wrapper, "snapshots");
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

    await openPanel(wrapper, "snapshots");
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
    let revisiting = false;
    runtime.desktopStatus.mockImplementation(async id => {
      if (id === lab.id) return status(lab.id);
      return revisiting ? status(office.id, { ready: false, reason: "请先完成本机配置" }) : previous.promise;
    });
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await openPanel(wrapper, "info");
    expect(cardStart(wrapper).element.disabled).toBe(true);
    await openPanel(wrapper, "info", lab.id);
    expect(cardStart(wrapper, lab.id).element.disabled).toBe(false);
    revisiting = true;
    await openPanel(wrapper, "info");
    expect(runtime.desktopStatus).toHaveBeenLastCalledWith(office.id);
    expect(cardStart(wrapper).element.disabled).toBe(true);
    previous.resolve(status(office.id, { reason: "过期状态" }));
    await flushPromises();

    expect(wrapper.get('[role="dialog"]').text()).toContain(office.name);
    expect(wrapper.text()).toContain("请先完成本机配置");
    expect(wrapper.text()).not.toContain("过期状态");
    expect(cardStart(wrapper).element.disabled).toBe(true);
  });

  it("does not boot from mismatched state or a missing restore baseline", async () => {
    const runtime = makeRuntime();
    runtime.desktopStatus
      .mockResolvedValueOnce(status("other"))
      .mockResolvedValueOnce(status(office.id, { mode: "restore", baseline: "missing", snapshots: [firstSnapshot] }));
    const wrapper = mountBoot(runtime);
    await flushPromises();
    const start = cardStart(wrapper);
    expect(start.element.disabled).toBe(true);
    expect(wrapper.get("[role='alert']").text()).toContain("无法核实");

    await wrapper.get("button[data-action='retry']").trigger("click");
    await flushPromises();
    await openPanel(wrapper, "boot");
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

    expect(cardStart(wrapper).element.disabled).toBe(true);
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
    const start = cardStart(wrapper);
    await start.trigger("click");
    const receive = runtime.desktopStart.mock.calls[0].at(1);
    if (typeof receive !== "function") throw new Error("No restore progress callback");
    receive({ event: "restore-progress", phase: "readback", done: 1024, total: 1024 });
    await wrapper.vm.$nextTick();
    expect(wrapper.text()).toContain("1,024 / 1,024 字节（100%）");
    started.resolve({ ok: false, errorCode: "rollback-failed", message: "启动前还原失败" });
    await flushPromises();

    expect(wrapper.get("[role='alert']").text()).toBe("启动前还原失败");
    await openPanel(wrapper, "boot");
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

    const start = cardStart(wrapper);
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

  it("does not start a timed-out card when a later manual status retry succeeds", async () => {
    vi.useFakeTimers();
    const runtime = makeRuntime([office, { ...office, id: "lab" }]);
    runtime.desktopStatus.mockReturnValueOnce(deferred<DesktopResult>().promise);
    const wrapper = mountBoot(runtime);
    await flushPromises();
    await cardStart(wrapper).trigger("click");
    await vi.advanceTimersByTimeAsync(30001);
    await clickAction(wrapper, "retry");
    expect(runtime.desktopStatus).toHaveBeenCalledTimes(2);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });

  it("gives up waiting for a status check and offers a safe retry", async () => {
    vi.useFakeTimers();
    const runtime = makeRuntime();
    const slow = deferred<DesktopResult>();
    runtime.desktopStatus.mockReturnValueOnce(slow.promise).mockResolvedValueOnce(status(office.id, { ready: false }));
    const wrapper = mountBoot(runtime);
    await flushPromises();

    const start = cardStart(wrapper);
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
    await openPanel(wrapper, "snapshots");
    await wrapper.get(`input[value='${firstSnapshot.id}']`).setValue(true);
    const rollback = wrapper.get<HTMLButtonElement>("button[data-action='rollback']");

    await rollback.trigger("click");
    await vi.advanceTimersByTimeAsync(30_000);
    expect(wrapper.get("[role='status']").text()).toContain("请勿重复操作");
    const close = wrapper.get<HTMLButtonElement>('[data-action="close-system-dialog"]');
    expect(close.element.disabled).toBe(true);
    await close.trigger("click");
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true);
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
    await openPanel(wrapper, "snapshots");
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
