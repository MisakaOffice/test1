import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import CloudOSBootApp from "../src/app/CloudOSBootApp.vue";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import { resetAdminAuthState, setAdminAuthenticatedForTest } from "../src/features/auth/useAdminAuth";

enableAutoUnmount(afterEach);
beforeEach(() => setAdminAuthenticatedForTest(true));
afterEach(() => { resetAdminAuthState(); vi.unstubAllGlobals(); });

type Handler = (op: string, args: Record<string, unknown>) => Promise<{ ok: boolean; data?: unknown; message?: string }>;

function app(handler?: Handler) {
  vi.stubGlobal("cloudosMaintenance", handler ? { request: handler } : undefined);
  return mount(CloudOSBootApp, { global: { stubs: { SimpleDesktop: { template: "<aside data-desktop />" } } } });
}

const status = (environment: string, capabilities: string[] = [], disks?: unknown[]) => ({ ok: true, data: { environment, capabilities, disks } });

it.each([false, true, undefined])("previews and imports the first instance from home (Windows storageOnly: %s, undefined for Linux)", async (storageOnly) => {
  const linux = storageOnly === undefined;
  const capabilities=["pool-inventory", "pool-list", "pool-add", ...(linux ? [] : ["systems-list", "pool-inspect", "pool-deploy-boot", "pool-win-check", "pool-win-start"])];
  const device="media-"+"a".repeat(64), file=linux ? "ubuntu-linuxbundle.cloudos.qcow2" : "LTSC.cloudos.qcow2", name="考试系统", token="b".repeat(64);
  let imported: unknown[] = [];
  const request = vi.fn<Handler>().mockImplementation(async (op) => {
    if(op==="status")return status("installed",capabilities);
    if(op==="pool-add")imported=[{instanceId:"c".repeat(32),name,osType:linux ? "linux" : "windows",version:"V0",...(linux ? {source:"linux-p3"} : {})}];
    const data:Record<string,unknown>={"pool-inventory":{schemaVersion:1,systems:imported,defaultInstanceId:""},"pool-list":{schemaVersion:1,systems:imported,defaultInstanceId:""},"pool-devices":[{id:device,label:"移动硬盘"}],"pool-files":[{name:file,sizeBytes:10500}],"pool-preview":{sourceSystem:linux ? "ubuntu" : "win-ltsc",slot:"V0",bytes:16000,token,storageOnly},"pool-add":{instanceId:"c".repeat(32),name,storageOnly}};
    return {ok:true,data:data[op]};
  });
  vi.stubGlobal("cloudos", { ...getCloudOSRuntime(),
    discover: vi.fn().mockResolvedValue({ systems: linux ? [] : [{ id: "office", name: "办公 Windows", osType: "windows", bootMode: "uefi", ready: false }], snapshots: [], targetDisks: [] }),
    desktopStatus: vi.fn().mockResolvedValue({ ok: true, systemId: "office", mode: "keep", baseline: "", snapshots: [], ready: true, canSnapshot: true }),
    desktopStart: vi.fn() });
  vi.stubGlobal("cloudosMaintenance", { request });
  const wrapper=mount(CloudOSBootApp);await flushPromises();
  expect(wrapper.find(".maintenance-instances-link").exists()).toBe(false);
  if(linux) expect(wrapper.find('[data-system-card]').exists()).toBe(false);
  await wrapper.get('[data-action="add-system-home"]').trigger("click");await flushPromises();
  expect(wrapper.get('[data-role="network"] input').attributes("disabled")).toBeDefined();
  expect(request.mock.calls.some(([op]) => op === "pool-devices")).toBe(false);
  await wrapper.get('[data-role="media"] input').setValue(true);
  await wrapper.get('[data-action="add-source-next"]').trigger("click");await flushPromises();
  expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1);
  await wrapper.get('[aria-label="导入移动盘"]').setValue(device);await flushPromises();await wrapper.get('[aria-label="导入文件"]').setValue(file);await wrapper.get('[aria-label="新系统名称"]').setValue(name);
  await wrapper.get('[data-action="preview-add"]').trigger("click");await flushPromises();expect(request.mock.calls.some(([op])=>op==="pool-add")).toBe(false);
  expect(wrapper.get('[data-action="confirm-add"]').text()).toContain(storageOnly ? "仅保存映像" : "独立系统");
  if (storageOnly) expect(wrapper.get(".add-system .ant-alert-warning").text()).toContain("无法启动");
  await wrapper.get('[data-action="confirm-add"]').trigger("click");await flushPromises();expect(request).toHaveBeenCalledWith("pool-add",{device,file,name,token});
  expect(wrapper.text()).toContain("已导入");
  if (storageOnly) {
    expect(wrapper.get(".ant-alert-warning").text()).toContain("仅保存映像");
    expect(wrapper.text()).toContain("无法启动");
  } else expect(wrapper.text()).toContain("尚未验证");
  if (storageOnly === false) {
    expect(wrapper.get(".ant-alert-success").text()).toMatch(/首次.*编辑菜单.*部署独立引导/);
  } else expect(wrapper.text()).not.toContain("部署独立引导");
  expect(request.mock.calls.some(([op]) => op === "pool-inspect" || op.startsWith("pool-win-"))).toBe(false);
  expect(wrapper.get(`[data-system-start="${linux ? "linux-p3" : "pool"}:${"c".repeat(32)}"]`).attributes("disabled")).toBeDefined();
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
  it.each([12, 24, 48])("budgets Linux from the verified %i GiB P3, not WINCACHE or the disk tail", async (p3GiB) => {
    const plan = installPlan(disks[1]);
    plan.data.plan.partitions[2].sizeBytes = p3GiB * 1024 ** 3;
    const request = vi.fn<Handler>().mockResolvedValueOnce(installStatus).mockResolvedValueOnce(plan);
    const wrapper = app(request);
    await flushPromises();
    await wrapper.get("[data-action='open-install']").trigger("click");
    await wrapper.get("[aria-label='目标硬盘']").setValue(disks[1].id);
    await wrapper.get("[data-field='cloud-gib']").setValue(p3GiB);
    expect(wrapper.find("[data-linux-budget]").exists()).toBe(false);
    await wrapper.get("[data-action='install-preview']").trigger("click");
    await flushPromises();
    const budget = wrapper.get("[data-linux-budget]").text();
    expect(budget).toContain(`P3 共 ${p3GiB} GiB`);
    expect(budget).toContain(`理论上限 ${p3GiB - 12} GiB`);
    expect(budget).toContain("根系统实际占用");
    expect(budget).toContain("12 GiB 安全余量");
    expect(budget).toContain("P4 共享空间和盘尾预留空间均不计入");
    await wrapper.get("[data-field='cloud-gib']").setValue(p3GiB + 1);
    expect(wrapper.find("[data-linux-budget]").exists()).toBe(false);
  });
  it("rejects a stale P3 size and requests a fresh layout for Linux storage", async () => {
    const request = vi.fn<Handler>().mockResolvedValueOnce(installStatus).mockResolvedValueOnce(installPlan());
    const wrapper = app(request);
    await flushPromises();
    await wrapper.get("[data-action='open-install']").trigger("click");
    await wrapper.get("[aria-label='目标硬盘']").setValue(disks[0].id);
    await wrapper.get("[data-field='cloud-gib']").setValue(24);
    await wrapper.get("[data-action='install-preview']").trigger("click");
    await flushPromises();
    expect(request.mock.calls[1]).toEqual(["install-preview", {disk: disks[0].id, cloudGiB: 24}]);
    expect(wrapper.get("[role='alert']").text()).toContain("无法核实");
    expect(request.mock.calls.some(([op]) => op === "install-apply")).toBe(false);
  });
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

it("replaces the empty system list with a disk repair handoff when WINCACHE is read-only", async () => {
  const request = vi.fn<Handler>().mockImplementation(async (op) => op === "status" ? status("installed", ["storage-preview", "pool-cache-repair"]) :
    { ok: true, data: { instanceId: "a".repeat(32), firmwareEntry: "Boot0009", status: "reboot-requested" } });
  const wrapper = app(request);
  await flushPromises();
  expect(wrapper.find("[data-desktop]").exists()).toBe(false);
  expect(wrapper.text()).toContain("Windows 上次未正常关机");
  await wrapper.get("[data-action='cache-repair']").trigger("click");
  await flushPromises();
  expect(request).toHaveBeenCalledWith("pool-cache-repair", {});
  expect(wrapper.text()).toContain("正在重启进入 Windows 修复磁盘");
  expect(wrapper.find("[data-action='cache-repair']").exists()).toBe(false);
});
