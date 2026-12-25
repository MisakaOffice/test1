import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Select } from "ant-design-vue";
import LanTransferPanel from "../src/features/lan/LanTransferPanel.vue";
import SimpleDesktop from "../src/app/SimpleDesktop.vue";
import { fixtureDiscovery } from "../src/preview/discovery";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import type { CloudOSLanRuntimeApi, CloudOSLanSnapshot } from "../src/contracts/lan-types";
import { openSystemAction } from "./system-menu-helpers";
import { resetAdminAuthState, setAdminAuthenticatedForTest } from "../src/features/auth/useAdminAuth";

const idle: CloudOSLanSnapshot = { role: "off", phase: "idle", revision: 0, completedBytes: 0, totalBytes: 0,
  interfaces: [{ name: "eth0", ip: "192.168.1.2" }], peers: [], offers: [] };
const peers: CloudOSLanSnapshot["peers"] = [
  { id: "desk-a", name: "Desk A", ip: "192.168.1.3", revision: 1, action: "delta", behind: 2, totalBytes: 100, completedBytes: 0, phase: "ready" },
  { id: "desk-b", name: "Desk B", ip: "192.168.1.4", revision: 2, action: "delta", behind: 1, totalBytes: 70, completedBytes: 0, phase: "ready" }
];
const offer = { id: "offer-a", sender: "Teacher", ip: "192.168.1.2", revision: 3, action: "full", behind: 0, totalBytes: 100, fingerprint: "b".repeat(64) };
const sender: CloudOSLanSnapshot = { ...idle, role: "sender", phase: "ready", revision: 3 };
const receiver: CloudOSLanSnapshot = { ...idle, role: "receiver", phase: "waiting", offers: [offer] };
const reply = (result: CloudOSLanSnapshot) => ({ ok: true as const, result });
const app = (desktopLan: CloudOSLanRuntimeApi["desktopLan"]) => mount(LanTransferPanel, { props: { runtime: { desktopLan } } });

enableAutoUnmount(afterEach);
beforeEach(() => setAdminAuthenticatedForTest(true));
afterEach(() => {
  resetAdminAuthState();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("CloudOS LAN transfer panel", () => {
  it("keeps Windows inspection cancellable and enables discovery only after verification", async () => {
    vi.useFakeTimers();
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>()
      .mockResolvedValueOnce(reply({ ...sender, revision: 0, phase: "inspecting" }))
      .mockResolvedValueOnce(reply(sender));
    const wrapper = app(desktopLan);
    await flushPromises();
    expect(wrapper.text()).toContain("正在核验本机映像");
    expect(wrapper.text()).not.toContain("无已登记 V1 修订");
    expect(wrapper.find('[data-action="lan-reference"]').exists()).toBe(false);
    expect(wrapper.get('[data-action="lan-leave"]').attributes("disabled")).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1500);
    expect(wrapper.text()).toContain("V1 r3");
    expect(wrapper.get('[data-action="lan-discover"]').attributes("disabled")).toBeUndefined();
  });

  it("does not offer transfer or registration after failed Windows inspection", async () => {
    const wrapper = app(async () => reply({ ...sender, revision: 0, phase: "inspection-failed", message: "version-3.vhdx digest mismatch" }));
    await flushPromises();
    expect(wrapper.text()).toContain("映像核验失败");
    expect(wrapper.text()).toContain("version-3.vhdx digest mismatch");
    expect(wrapper.find('[data-action="lan-discover"], [data-action="lan-reference"]').exists()).toBe(false);
    expect(wrapper.get('[data-action="lan-leave"]').attributes("disabled")).toBeUndefined();
  });

  it.each([[undefined, "new"], ["new", "a".repeat(32)], ["b".repeat(32), undefined]])("refuses to control a LAN session for another target (%s, %s)", async (linuxInstance, other) => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply({ ...receiver, linuxInstance: other }));
    const wrapper = mount(LanTransferPanel, { props: { runtime: { desktopLan }, linuxInstance } });
    await flushPromises();
    expect(wrapper.text()).toContain("其他系统");
    expect(wrapper.find('[data-action="lan-accept"], [data-action="lan-leave"], [data-action="lan-enter"]').exists()).toBe(false);
    await wrapper.get('[data-action="lan-back"]').trigger("click");
    expect(desktopLan.mock.calls).toEqual([["status", {}]]);
  });

  it("chooses an add source without loading devices or entering a transfer until confirmed", async () => {
    const request = vi.fn(async () => ({ ok: true, data: [] }));
    vi.stubGlobal("cloudosMaintenance", { request });
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply(idle));
    const wrapper = mount(SimpleDesktop, { props: { runtime: { ...getCloudOSRuntime(), desktopLan, discover: async () => fixtureDiscovery }, canAdd: true, p3Manage: true } });
    await flushPromises();
    const add = wrapper.get('[data-action="add-system-home"]');
    expect(add.attributes("aria-label")).toBe("添加系统");
    expect(wrapper.find('[data-action="linux-lan-new"]').exists()).toBe(false);
    await add.trigger("click");
    const dialog = wrapper.get('[role="dialog"]');
    expect(dialog.text()).toContain("通过网络同传接收");
    expect(dialog.text()).toContain("通过移动盘导入");
    expect(dialog.findAll('.icon-choice svg')).toHaveLength(2);
    expect(dialog.get('[data-action="add-source-next"]').attributes("disabled")).toBeDefined();
    await dialog.get('[data-role="media"] input').setValue(true);
    await dialog.get('[data-role="network"] input').setValue(true);
    await dialog.get('[data-action="add-source-cancel"]').trigger("click");
    await flushPromises();
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
    expect(desktopLan).not.toHaveBeenCalled();
    expect(request).not.toHaveBeenCalled();
    await add.trigger("click");
    expect(wrapper.get('[data-action="add-source-next"]').attributes("disabled")).toBeDefined();
    await wrapper.get('[data-role="network"] input').setValue(true);
    await wrapper.get('[data-action="add-source-next"]').trigger("click");
    await flushPromises();
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1);
    expect(wrapper.find('[data-role="sender"]').exists()).toBe(false);
    expect(wrapper.get('[data-action="lan-enter"]').attributes("disabled")).toBeDefined();
    expect(desktopLan.mock.calls).toEqual([["status", {}]]);
    expect(request).not.toHaveBeenCalled();
  });

  it.each([false, true])("offers a dedicated Windows first-install receiver when provisioned (Linux pool: %s)", async p3Manage => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply(idle));
    const runtime = { ...getCloudOSRuntime(), desktopLan, discover: async () => ({ systems: [], targetDisks: [], snapshots: [] }) };
    const wrapper = mount(SimpleDesktop, { props: { runtime, p3Manage, capabilities: ["lan-windows-first-install"] } });
    await flushPromises();
    await wrapper.get('[data-action="add-system-home"]').trigger("click");
    await wrapper.get('[data-role="network"] input').setValue(true);
    await wrapper.get('[data-action="add-source-next"]').trigger("click");
    await flushPromises();
    expect(wrapper.find('[data-role="sender"]').exists()).toBe(false);
    if (p3Manage) await wrapper.get('input[value="windows"]').setValue(true);
    expect(wrapper.text()).toContain("Windows 首装");
    wrapper.getComponent(Select).vm.$emit("update:value", "eth0");
    await flushPromises();
    await wrapper.get('[data-action="lan-enter"]').trigger("click");
    expect(desktopLan).toHaveBeenCalledWith("enter", { role: "receiver", interface: "eth0", windowsFirstInstall: true });
  });

  it("opens one receiver on an empty desktop and allows leaving during initial inspection", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockImplementation(async verb => reply(verb === "enter"
      ? { ...idle, role: "receiver", phase: "inspecting", linuxInstance: "new", message: "正在核验" } : idle));
    const runtime = { ...getCloudOSRuntime(), desktopLan, discover: async () => ({ systems: [], snapshots: [], targetDisks: [] }) };
    const wrapper = mount(SimpleDesktop, { props: { runtime, p3Manage: true } });
    await flushPromises();
    await wrapper.get('[data-action="add-system-home"]').trigger("click");
    expect(wrapper.get('[data-role="media"] input').attributes("disabled")).toBeDefined();
    await wrapper.get('[data-role="network"] input').setValue(true);
    await wrapper.get('[data-action="add-source-next"]').trigger("click");
    await flushPromises();
    expect(wrapper.findAllComponents(LanTransferPanel)).toHaveLength(1);
    expect(wrapper.find('[data-role="sender"]').exists()).toBe(false);
    expect(wrapper.text()).toContain("不覆盖已有系统");
    expect(wrapper.find('[aria-label="同传角色"]').exists()).toBe(false);
    wrapper.getComponent(Select).vm.$emit("update:value", "eth0");
    await flushPromises();
    await wrapper.get('[data-action="lan-enter"]').trigger("click");
    await flushPromises();
    expect(desktopLan).toHaveBeenCalledWith("enter", { role: "receiver", interface: "eth0", linuxInstance: "new" });
    expect(wrapper.find('[data-action="lan-cancel"]').exists()).toBe(false);
    expect(wrapper.text()).not.toContain("无已登记 V1 修订");
    await wrapper.get('[data-action="lan-leave"]').trigger("click");
    await flushPromises();
    expect(wrapper.findComponent(LanTransferPanel).exists()).toBe(false);
  });

  it("binds Linux sessions to the chosen instance and only receives into a new instance", async () => {
    for (const linuxInstance of ["a".repeat(32), "new"]) {
      const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply(idle));
      const wrapper = mount(LanTransferPanel, { props: { runtime: { desktopLan }, linuxInstance } });
      await flushPromises();
      const role = linuxInstance === "new" ? "receiver" : "sender";
      if (linuxInstance === "new") expect(wrapper.find('[data-role="sender"]').exists()).toBe(false);
      else await wrapper.get(`[data-role="${role}"] input`).setValue(true);
      wrapper.getComponent(Select).vm.$emit("update:value", "eth0");
      await flushPromises();
      await wrapper.get("[data-action='lan-enter']").trigger("click");
      expect(desktopLan).toHaveBeenCalledWith("enter", { role, interface: "eth0", linuxInstance });
    }
  });

  it("opens one LAN panel for the selected Linux card, not a sibling or the empty-machine receiver", async () => {
    const systems = ["a", "b"].map(prefix => ({ instanceId: prefix.repeat(32), source: "linux-p3", osType: "linux", name: "Debian", version: "V0" }));
    const linuxInstance = systems[1].instanceId;
    const request = vi.fn(async (op: string) => {
      if (op === "pool-inventory") return { ok: true, data: { schemaVersion: 1, systems } };
      throw new Error(op);
    });
    vi.stubGlobal("cloudosMaintenance", { request });
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply(idle));
    const runtime = { ...getCloudOSRuntime(), desktopLan, discover: async () => fixtureDiscovery };
    const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: { runtime, listImports: true, p3Manage: true, capabilities: ["pool-inventory", "pool-p3-layers"] } });
    await flushPromises();
    await openSystemAction(wrapper, `linux-p3:${linuxInstance}`, "images");
    expect(wrapper.findAllComponents(LanTransferPanel)).toHaveLength(1);
    expect(wrapper.find('[data-action="p3-check"], [data-action="rename-system"]').exists()).toBe(false);
    expect(wrapper.get('[role="dialog"]').text()).not.toContain(linuxInstance);
    expect(wrapper.get('[role="dialog"]').text()).toContain("不包含个人数据盘");
    await wrapper.get('[data-role="sender"] input').setValue(true);
    wrapper.getComponent(Select).vm.$emit("update:value", "eth0");
    await flushPromises();
    await wrapper.get('[data-action="lan-enter"]').trigger("click");
    expect(desktopLan).toHaveBeenCalledWith("enter", { role: "sender", interface: "eth0", linuxInstance });
    expect(request.mock.calls.map(([op]) => op)).toEqual(["pool-inventory"]);
  });

  it("explains how to reconnect when no network interface is available", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValueOnce(reply({ ...idle, interfaces: [] })).mockResolvedValueOnce(reply(idle));
    const wrapper = app(desktopLan);
    await flushPromises();
    await wrapper.get('[data-role="receiver"] input').setValue(true);
    expect(wrapper.text()).toContain("检查网线");
    expect(wrapper.get('[data-action="lan-enter"]').attributes("disabled")).toBeDefined();
    await wrapper.get('[data-action="lan-refresh-interfaces"]').trigger("click");
    await flushPromises();
    expect(desktopLan.mock.calls).toEqual([["status", {}], ["interfaces", {}]]);
    expect(wrapper.text()).not.toContain("检查网线");
    expect(wrapper.get('[data-action="lan-enter"]').attributes("disabled")).toBeDefined();
  });

  it("requires manual role and NIC selection, then sends to selected receivers in chain order", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValueOnce(reply(idle)).mockResolvedValueOnce(reply(sender)).mockResolvedValueOnce(reply({ ...sender, peers }))
      .mockResolvedValueOnce(reply({ ...sender, peers, phase: "sending" }));
    const wrapper = app(desktopLan);
    await flushPromises();
    expect(wrapper.get("[data-action='lan-enter']").attributes("disabled")).toBeDefined();
    expect(desktopLan.mock.calls).toEqual([["status", {}]]);
    expect(wrapper.findAll("[data-role]")).toHaveLength(2);
    await wrapper.get('[data-role="sender"] input').setValue(true);
    expect(wrapper.get('[data-action="lan-enter"]').attributes("disabled")).toBeDefined();
    wrapper.getComponent(Select).vm.$emit("update:value", "eth0");
    await flushPromises();
    await wrapper.get("[data-action='lan-enter']").trigger("click");
    await flushPromises();
    await wrapper.get("[data-action='lan-discover']").trigger("click");
    await flushPromises();
    expect(wrapper.text()).toContain("V1 r1 → V1 r3");
    expect(wrapper.text()).not.toContain("一次性授权");
    expect(wrapper.text()).toContain("落后 2 个修订");
    expect(desktopLan).toHaveBeenCalledWith("enter", { role: "sender", interface: "eth0" });
    const checks = wrapper.findAll("input[type='checkbox']");
    await checks[1].setValue(true);
    await checks[0].setValue(true);
    expect(wrapper.get(".lan-footer").text()).toContain("已选 2 台");
    await wrapper.get('[data-topology="chain"] input').setValue(true);
    expect(wrapper.text()).toContain("发送端 → Desk B → Desk A");
    await wrapper.get('[aria-label="上移 Desk A"]').trigger("click");
    expect(wrapper.text()).toContain("发送端 → Desk A → Desk B");
    await wrapper.get('[aria-label="下移 Desk A"]').trigger("click");
    await wrapper.get("[data-action='lan-send']").trigger("click");
    await flushPromises();
    expect(desktopLan).toHaveBeenLastCalledWith("send", { peers: ["desk-b", "desk-a"], topology: "chain" });
  });

  it("reattaches to receiving, waits for an installation receipt at 100%, and supports pause, resume, and leave", async () => {
    vi.useFakeTimers();
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValueOnce(reply(receiver))
      .mockResolvedValueOnce(reply({ ...receiver, phase: "installing", completedBytes: 100, totalBytes: 100 }))
      .mockResolvedValueOnce(reply({ ...receiver, phase: "cancelled" }))
      .mockResolvedValueOnce(reply({ ...receiver, phase: "receiving", completedBytes: 80, totalBytes: 100, forwardedBytes: 1024, retryCount: 2, bytesPerSecond: 512, resumedBytes: 2048 }))
      .mockResolvedValueOnce(reply({ ...receiver, phase: "done", revision: 3, offers: [], completedBytes: 100, totalBytes: 100, resumedBytes: 2048 }))
      .mockResolvedValueOnce(reply(idle));
    const wrapper = app(desktopLan);
    await flushPromises();
    expect(wrapper.text()).toContain("Teacher");
    expect(wrapper.text()).toContain("全量首装");
    expect(desktopLan.mock.calls).toEqual([["status", {}]]);
    await wrapper.get("[data-action='lan-accept']").trigger("click");
    await flushPromises();
    expect(wrapper.text()).not.toContain("可拔网线启动");
    expect(wrapper.get('[aria-label="同传总体进度"]').attributes('aria-valuenow')).toBe("100");
    expect(wrapper.text()).toContain("正在安装");
    await wrapper.get("[data-action='lan-cancel']").trigger("click");
    await flushPromises();
    expect(wrapper.get("[data-action='lan-discard']").isVisible()).toBe(true);
    await wrapper.get("[data-action='lan-accept']").trigger("click");
    await flushPromises();
    expect(wrapper.text()).toContain("已转发 1 KiB");
    expect(wrapper.text()).toContain("重试 2 次");
    expect(wrapper.text()).toContain("512 B/s");
    expect(wrapper.get('[aria-label="同传总体进度"]').attributes('aria-valuenow')).toBe("80");
    expect(wrapper.text()).toContain("续传已校验 2 KiB（未重复下载）");
    await vi.advanceTimersByTimeAsync(1500);
    expect(wrapper.text()).toContain("已安装 V1 r3，可拔网线启动");
    expect(wrapper.text()).toContain("续传已校验 2 KiB（未重复下载）");
    await wrapper.get("[data-action='lan-leave']").trigger("click");
    await flushPromises();
    expect(desktopLan.mock.calls).toEqual([["status", {}], ["accept", { offerId: offer.id }], ["cancel", {}],
      ["accept", { offerId: offer.id }], ["status", {}], ["leave", {}]]);
    expect(wrapper.emitted("close")).toEqual([[true]]);
  });

  it("counts only peers with a committed receipt and permits adoption without advertising an unknown estimate as zero", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply({ ...sender, phase: "done", peers: [
      { ...peers[0], revision: 3, phase: "done", completedBytes: 100, resumedBytes: 1024 },
      { ...peers[1], phase: "verifying", completedBytes: 70 },
      { ...peers[0], id: "adopt", phase: "ready", action: "adopt", totalBytes: 0 },
      { ...peers[1], id: "unknown-size", totalBytes: 0, freeBytes: 1024 }
    ] }));
    const wrapper = app(desktopLan);
    await flushPromises();
    expect(wrapper.text()).toContain("已收到回执 1 台");
    expect(wrapper.findAll(".lan-device")[0].text()).not.toContain("预计传输");
    expect(wrapper.findAll(".lan-device")[0].text()).toContain("已安装");
    expect(wrapper.findAll(".lan-device")[0].text()).toContain("续传已校验 1 KiB（未重复下载）");
    expect(wrapper.findAll(".lan-device")[1].text()).not.toContain("续传已校验");
    expect(wrapper.text()).toContain("认领相同发布");
    expect(wrapper.text()).toContain("传输量待核算");
    expect(wrapper.text()).toContain("可用空间 1 KiB");
    expect(wrapper.findAll("input[type='checkbox']")[2].attributes("disabled")).toBeUndefined();
  });

  it("opens from image management on a blank machine without a system identifier", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply(idle));
    const runtime = { ...getCloudOSRuntime(), desktopLan, discover: async () => ({ systems: [], snapshots: [], targetDisks: [] }) };
    const wrapper = mount(SimpleDesktop, { props: { runtime } });
    await flushPromises();
    await wrapper.get("[data-action='image-settings']").trigger("click");
    await wrapper.get("[data-action='image-lan']").trigger("click");
    await flushPromises();
    expect(wrapper.text()).toContain("局域网同传");
    expect(desktopLan).toHaveBeenCalledWith("status", {});
  });

  it("finds an already active kiosk mode without entering a role automatically", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply(receiver));
    const runtime = { ...getCloudOSRuntime(), uiMode: "boot-selector" as const, desktopLan,
      discover: async () => ({ systems: [], snapshots: [], targetDisks: [] }) };
    const wrapper = mount(SimpleDesktop, { props: { runtime } });
    await flushPromises();
    expect(wrapper.text()).toContain("Teacher");
    expect(desktopLan.mock.calls).toEqual([["status", {}]]);
    expect(wrapper.get("[data-action='start']").attributes("disabled")).toBeDefined();
  });

  it("blocks accepting a replacement for the main Windows system while keep is active", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValue(reply(receiver));
    const runtime = { ...getCloudOSRuntime(), desktopLan, discover: async () => fixtureDiscovery, desktopStatus: async (systemId: string) => ({ ok: true as const, systemId,
      mode: "keep" as const, baseline: "factory-baseline", snapshots: [], ready: true, canSnapshot: false,
      imageUpdates: { version: "V1" as const, previous: "V0" as const, draft: false, persistent: true as const } }) };
    const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: { runtime } });
    await flushPromises();
    await openSystemAction(wrapper, "fixture-windows", "images");
    expect(wrapper.get<HTMLButtonElement>('[data-action="lan-accept"]').element.disabled).toBe(true);
    expect(wrapper.text()).toContain("切回还原");
  });

  it("shows the latest V1 revision even when V0 is selected for boot", async () => {
    const runtime = { ...getCloudOSRuntime(), discover: async () => fixtureDiscovery, desktopStatus: async (systemId: string) => ({ ok: true as const, systemId,
      mode: "restore" as const, baseline: "factory-baseline", snapshots: [], ready: true, canSnapshot: false,
      imageUpdates: { version: "V0" as const, previous: "V1" as const, draft: true, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } }) };
    const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: { runtime } });
    await flushPromises();
    await openSystemAction(wrapper, "fixture-windows", "boot");
    expect(wrapper.get('[role="dialog"]').text()).toContain("默认还原点 V0");
    await openSystemAction(wrapper, "fixture-windows", "merge");
    expect(wrapper.get(".merge-versions").text()).toContain("V1 r3");
    expect(wrapper.get(".merge-versions").text()).toContain("V1 r4（新的还原点）");
  });
});
