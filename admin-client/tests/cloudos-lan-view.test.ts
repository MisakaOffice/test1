import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import LanTransferPanel from "../src/cloudos/LanTransferPanel.vue";
import SimpleDesktop from "../src/cloudos/SimpleDesktop.vue";
import { getCloudOSRuntime } from "../src/cloudos/runtime";
import type { CloudOSLanRuntimeApi, CloudOSLanSnapshot } from "../src/cloudos/lan-types";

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
afterEach(() => vi.useRealTimers());

describe("CloudOS LAN transfer panel", () => {
  it("requires manual role and NIC selection, then sends to selected receivers in chain order", async () => {
    const desktopLan = vi.fn<CloudOSLanRuntimeApi["desktopLan"]>().mockResolvedValueOnce(reply(idle)).mockResolvedValueOnce(reply(sender)).mockResolvedValueOnce(reply({ ...sender, peers }))
      .mockResolvedValueOnce(reply({ ...sender, peers, phase: "sending" }));
    const wrapper = app(desktopLan);
    await flushPromises();
    expect(wrapper.get("[data-action='lan-enter']").attributes("disabled")).toBeDefined();
    expect(desktopLan.mock.calls).toEqual([["status", {}]]);
    await wrapper.get("[aria-label='同传角色']").setValue("sender");
    await wrapper.get("[aria-label='同传网卡']").setValue("eth0");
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
    await wrapper.get("[aria-label='同传拓扑']").setValue("chain");
    expect(wrapper.text()).toContain("发送端 → Desk B → Desk A");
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
    await wrapper.get("[data-action='lan-cancel']").trigger("click");
    await flushPromises();
    expect(wrapper.get("[data-action='lan-discard']").isVisible()).toBe(true);
    await wrapper.get("[data-action='lan-accept']").trigger("click");
    await flushPromises();
    expect(wrapper.text()).toContain("已转发 1 KiB");
    expect(wrapper.text()).toContain("重试 2 次");
    expect(wrapper.text()).toContain("512 B/s");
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

  it("shows the latest V1 revision even when V0 is selected for boot", async () => {
    const runtime = { ...getCloudOSRuntime(), desktopStatus: async (systemId: string) => ({ ok: true as const, systemId,
      mode: "keep" as const, baseline: "", snapshots: [], ready: true, canSnapshot: false,
      imageUpdates: { version: "V0" as const, previous: "V1" as const, draft: true, publishedRevision: 3, publishedReleaseId: "a".repeat(64) } }) };
    const wrapper = mount(SimpleDesktop, { props: { runtime } });
    await flushPromises();
    (wrapper.vm as unknown as { dialogSection: string; panelOpen: boolean }).dialogSection = "boot";
    (wrapper.vm as unknown as { dialogSection: string; panelOpen: boolean }).panelOpen = true;
    await flushPromises();
    expect(wrapper.text()).toContain("还原至：V0");
    (wrapper.vm as unknown as { mergeOpen: boolean }).mergeOpen = true;
    await flushPromises();
    expect(wrapper.get(".merge-versions").text()).toContain("V1 r3");
    expect(wrapper.get(".merge-versions").text()).toContain("V1 r4（新的还原基线）");
  });
});
