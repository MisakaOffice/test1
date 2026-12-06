import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import CloudOSBootApp from "../src/cloudos/CloudOSBootApp.vue";
import { getCloudOSRuntime } from "../src/cloudos/runtime";

enableAutoUnmount(afterEach);
afterEach(() => vi.unstubAllGlobals());

type Handler = (op: string, args: Record<string, unknown>) => Promise<{ ok: boolean; data?: unknown; message?: string }>;

function app(handler?: Handler) {
  vi.stubGlobal("cloudosMaintenance", handler ? { request: handler } : undefined);
  return mount(CloudOSBootApp, { global: { stubs: { SimpleDesktop: { template: "<aside data-desktop />" } } } });
}

const status = (environment: string, capabilities: string[] = [], disks?: unknown[]) => ({ ok: true, data: { environment, capabilities, disks } });

it.each([["pool-inventory", "pool-list", "pool-add"], ["systems-list", "pool-inventory", "pool-list", "pool-add"]])("previews and imports from the home page without presenting an unverified boot option (%s)", async (...capabilities) => {
  const device="media-"+"a".repeat(64), file="LTSC.cloudos.qcow2", name="考试系统", token="b".repeat(64);
  let imported: unknown[] = [];
  const request = vi.fn<Handler>().mockImplementation(async (op) => {
    if(op==="status")return status("installed",capabilities);
    if(op==="pool-add")imported=[{instanceId:"c".repeat(32),name,osType:"windows",version:"V0"}];
    const data:Record<string,unknown>={"pool-inventory":{schemaVersion:1,systems:imported,defaultInstanceId:""},"pool-list":{schemaVersion:1,systems:imported,defaultInstanceId:""},"pool-devices":[{id:device,label:"移动硬盘"}],"pool-files":[{name:file,sizeBytes:10500}],"pool-preview":{sourceSystem:"win-ltsc",slot:"V0",bytes:16000,token},"pool-add":{instanceId:"c".repeat(32),name}};
    return {ok:true,data:data[op]};
  });
  vi.stubGlobal("cloudos", { ...getCloudOSRuntime(),
    discover: vi.fn().mockResolvedValue({ systems: [{ id: "office", name: "办公 Windows", osType: "windows", bootMode: "uefi", ready: false }], snapshots: [], targetDisks: [] }),
    desktopStatus: vi.fn().mockResolvedValue({ ok: true, systemId: "office", mode: "keep", baseline: "", snapshots: [], ready: true, canSnapshot: true }),
    desktopStart: vi.fn() });
  vi.stubGlobal("cloudosMaintenance", { request });
  const wrapper=mount(CloudOSBootApp);await flushPromises();
  expect(wrapper.find(".maintenance-instances-link").exists()).toBe(false);
  await wrapper.get('[data-action="add-system-home"]').trigger("click");await flushPromises();
  await wrapper.get('[aria-label="导入移动盘"]').setValue(device);await flushPromises();await wrapper.get('[aria-label="导入文件"]').setValue(file);await wrapper.get('[aria-label="新系统名称"]').setValue(name);
  await wrapper.get('[data-action="preview-add"]').trigger("click");await flushPromises();expect(request.mock.calls.some(([op])=>op==="pool-add")).toBe(false);
  await wrapper.get('[data-action="confirm-add"]').trigger("click");await flushPromises();expect(request).toHaveBeenCalledWith("pool-add",{device,file,name,token});
  expect(wrapper.text()).toContain("已导入");
  expect(wrapper.text()).toContain("尚未验证");
  expect(wrapper.get(`[data-system-start="pool:${"c".repeat(32)}"]`).attributes("disabled")).toBeDefined();
  expect((window as unknown as { cloudos: { desktopStart: ReturnType<typeof vi.fn> } }).cloudos.desktopStart).not.toHaveBeenCalled();
});

it("shows real sub-MiB tail space instead of rounding it to zero GiB", async () => {
  const request = vi.fn<Handler>().mockResolvedValueOnce(status("installed", ["storage-preview"]))
    .mockResolvedValue({ok:true, data:{targetDisk:"/dev/sda", currentPartitionBytes:123998306304,
      expandableBytes:1031680, volumeFreeBytes:null, applyBlockedReason:"当前版本不执行扩容。"}});
  const wrapper=app(request); await flushPromises();
  await wrapper.get(".maintenance-storage-link").trigger("click"); await flushPromises();
  expect(wrapper.text()).toContain("1007.50 KiB");
  expect(wrapper.text()).toContain("不足 1 GiB");
  expect(request.mock.calls).toEqual([["status",{}],["storage-preview",{}]]);
});

describe("CloudOS kiosk environment gate", () => {
  it("keeps the kiosk closed pending status and shows both manual workflows after positive Live proof", async () => {
    const request = vi.fn<Handler>().mockResolvedValue(status("live", ["install-preview", "install-apply", "capture-list", "capture-export"]));
    const wrapper = app(request);
    expect(wrapper.find("[data-desktop]").exists()).toBe(false);
    expect(wrapper.find("[data-action='open-install']").exists()).toBe(false);
    await flushPromises();
    expect(wrapper.get("[data-action='open-install']").isVisible()).toBe(true);
    expect(wrapper.get("[data-action='open-capture']").isVisible()).toBe(true);
    expect(wrapper.find("[data-desktop]").exists()).toBe(false);
    expect(request.mock.calls).toEqual([["status", {}]]);
  });

  it.each([undefined, status("unknown", ["install-apply"]), { ok: true, data: { environment: "installed" } },
    { ok: false, data: { environment: "live", capabilities: ["install-apply"] } }])("never opens a workflow from unproven status %#", async (reply) => {
    const wrapper = app(reply ? vi.fn<Handler>().mockResolvedValue(reply) : undefined);
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toContain("无法确认");
    expect(wrapper.find("[data-desktop]").exists()).toBe(false);
    expect(wrapper.find("[data-action='open-install']").exists()).toBe(false);
  });

  it("opens the installed desktop only after installed proof, without any Live actions", async () => {
    const request = vi.fn<Handler>().mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(status("installed", ["install-apply"]));
    const wrapper = app(request);
    await flushPromises();
    expect(wrapper.find("[data-desktop]").exists()).toBe(false);
    await wrapper.get("[data-action='maintenance-refresh']").trigger("click");
    await flushPromises();
    expect(wrapper.find("[data-desktop]").exists()).toBe(true);
    expect(wrapper.find("[data-action='open-install']").exists()).toBe(false);
  });
});

it("requires explicit source, target and name before capture", async () => {
  const src = { id: "src1", kind: "windows", label: "LTSC", device: "/dev/sda3", disk: "/dev/sda", filesystem: "ntfs", sizeBytes: 20000000000, canExport: true };
  const dst = { ...src, id: "dst1", device: "/dev/sdb1", disk: "/dev/sdb", label: "USB" };
  const request = vi.fn<Handler>().mockResolvedValueOnce(status("live", ["capture-list", "capture-export"])).mockResolvedValueOnce({ok:true,data:{systems:[src],targets:[dst]}}).mockResolvedValueOnce({ok:true,data:{name:"lab.cloudos.qcow2",sourceId:src.id,targetId:dst.id,manifest:{}}});
  const wrapper = app(request); await flushPromises(); await wrapper.get("[data-action='open-capture']").trigger("click");await flushPromises();
  const panel=wrapper.get(".maintenance-form"), button=panel.get("button");expect(button.attributes("disabled")).toBeDefined();
  await panel.findAll("select")[0].setValue(src.id);await panel.findAll("select")[1].setValue(dst.id);await panel.get("input").setValue("lab");await button.trigger("click");await flushPromises();
  expect(request).toHaveBeenLastCalledWith("capture-export",{sourceId:src.id,targetId:dst.id,name:"lab"});expect(panel.text()).toContain("尚未在目标机验证启动");
});

const disks = [
  { id: "/dev/sda", model: "Local SSD", serial: "secret-12345678", sizeBytes: 128_000_000_000 },
  { id: "/dev/sdb", model: "Test SSD", serial: "disk-23456789", sizeBytes: 256_000_000_000 }
];
const installStatus = status("live", ["install-preview", "install-apply"], disks);
const installPlan = (disk = disks[0]) => ({
  ok: true, data: { targetDisk: disk.id, confirmation: "install-token", existingPartitions: [],
    plan: { totalBytes: disk.sizeBytes, partitions: [
      { number: 1, role: "esp", filesystem: "vfat", sizeBytes: 536_870_912 },
      { number: 2, role: "msr", filesystem: "", sizeBytes: 16_777_216 },
      { number: 3, role: "cloudos", filesystem: "ext4", sizeBytes: 12_884_901_888 },
      { number: 4, role: "wincache", filesystem: "ntfs", sizeBytes: 114_000_000_000 }
    ] } }
});

describe("CloudOS Live install", () => {
  it("does not preview or write until the operator chooses an exact target and explicitly confirms its layout", async () => {
    const request = vi.fn<Handler>().mockResolvedValueOnce(installStatus).mockResolvedValueOnce(installPlan()).mockResolvedValueOnce({
      ok: true, data: { layout: "installed", identity: { diskGuid: "disk-guid", espPartuuid: "esp", cloudPartuuid: "cloud", cachePartuuid: "cache" },
        cloudLoader: "loader", bootRegistration: "unconfigured" }
    });
    const wrapper = app(request);
    await flushPromises();
    await wrapper.get("[data-action='open-install']").trigger("click");
    const target = wrapper.get<HTMLSelectElement>("[aria-label='目标硬盘']");
    expect(target.element.value).toBe("");
    expect(wrapper.get("[data-action='install-preview']").attributes("disabled")).toBeDefined();
    expect(request.mock.calls).toEqual([["status", {}]]);
    await target.setValue(disks[0].id);
    expect(wrapper.text()).toContain("5678");
    expect(wrapper.text()).not.toContain(disks[0].serial);
    await wrapper.get("[data-action='install-preview']").trigger("click");
    await flushPromises();
    expect(request.mock.calls[1]).toEqual(["install-preview", { disk: "/dev/sda" }]);
    expect(wrapper.text()).toContain("WINCACHE");
    expect(wrapper.get("[data-action='install-apply']").attributes("disabled")).toBeDefined();
    await wrapper.get("[aria-label='确认清空所选硬盘']").setValue(true);
    await wrapper.get("[data-action='install-apply']").trigger("click");
    await flushPromises();
    expect(request.mock.calls[2]).toEqual(["install-apply", { disk: "/dev/sda", confirmation: "install-token" }]);
    expect(wrapper.text()).toContain("已写入");
    expect(wrapper.text()).toContain("未验证硬盘首次启动");
    expect(wrapper.text()).toContain("未登记");
  });

  it("invalidates a confirmed preview on target changes and rejects a mismatched preview or missing receipt", async () => {
    const request = vi.fn<Handler>().mockResolvedValueOnce(installStatus).mockResolvedValueOnce(installPlan())
      .mockResolvedValueOnce(installPlan()).mockResolvedValueOnce(installPlan(disks[1])).mockResolvedValueOnce({ ok: true });
    const wrapper = app(request);
    await flushPromises();
    await wrapper.get("[data-action='open-install']").trigger("click");
    const target = wrapper.get("[aria-label='目标硬盘']");
    await target.setValue(disks[0].id);
    await wrapper.get("[data-action='install-preview']").trigger("click");
    await flushPromises();
    await wrapper.get("[aria-label='确认清空所选硬盘']").setValue(true);
    await target.setValue(disks[1].id);
    expect(wrapper.find("[data-action='install-apply']").exists()).toBe(false);
    await wrapper.get("[data-action='install-preview']").trigger("click");
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toContain("无法核实");
    expect(request.mock.calls.some(([op]) => op === "install-apply")).toBe(false);
    await wrapper.get("[data-action='install-preview']").trigger("click");
    await flushPromises();
    expect(wrapper.get("[data-action='install-apply']").attributes("disabled")).toBeDefined();
    await wrapper.get("[aria-label='确认清空所选硬盘']").setValue(true);
    await wrapper.get("[data-action='install-apply']").trigger("click");
    await flushPromises();
    expect(wrapper.get("[role='alert']").text()).toContain("未确认");
    expect(wrapper.find("[data-install-receipt]").exists()).toBe(false);
  });
});

it("shows the helper’s existing partition device and does not offer a write in preview-only mode", async () => {
  const plan = installPlan();
  const request = vi.fn<Handler>().mockResolvedValueOnce(status("live", ["install-preview"], disks)).mockResolvedValueOnce({
    ok: true, data: { ...plan.data, existingPartitions: [{ device: "/dev/sda2", filesystem: "ntfs", sizeBytes: 100_000_000_000 }] }
  });
  const wrapper = app(request);
  await flushPromises();
  await wrapper.get("[data-action='open-install']").trigger("click");
  await wrapper.get("[aria-label='目标硬盘']").setValue(disks[0].id);
  await wrapper.get("[data-action='install-preview']").trigger("click");
  await flushPromises();
  expect(wrapper.text()).toContain("/dev/sda2");
  expect(wrapper.find("[data-action='install-apply']").exists()).toBe(false);
});
