import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, expect, it, vi } from "vitest";
import CloudOSBootApp from "../src/cloudos/CloudOSBootApp.vue";
import { maintenanceInput, maintenanceMutations } from "../electron/main/cloudos-maintenance";
import { getCloudOSRuntime } from "../src/cloudos/runtime";

enableAutoUnmount(afterEach);
afterEach(() => vi.unstubAllGlobals());

const instanceId = "a".repeat(32);
const pending = { kind: "delete", instanceId };
const empty = { schemaVersion: 1, systems: [], defaultInstanceId: "" };
const office = { id: "office", name: "办公 Windows", osType: "windows", bootMode: "uefi", ready: false };

function stubRuntime() {
  vi.stubGlobal("cloudos", {
    ...getCloudOSRuntime(),
    discover: vi.fn().mockResolvedValue({ systems: [office], snapshots: [], targetDisks: [] }),
    desktopStatus: vi.fn().mockResolvedValue({ ok: true, systemId: office.id, mode: "keep", baseline: "", snapshots: [], ready: true, canSnapshot: true }),
    desktopStart: vi.fn()
  });
}

it("exposes literal recovery as an untimed mutation", () => {
  expect(maintenanceInput("pool-recover", pending)).toBe(JSON.stringify(pending));
  expect(maintenanceMutations.has("pool-recover")).toBe(true);
});

it("recovers the only pending deletion even when import is out of space", async () => {
  let finish!: (value: unknown) => void;
  let recovered = false;
  const request = vi.fn(async (op: string) => {
    if (op === "status") return { ok: true, data: { environment: "installed", capabilities: ["pool-inventory", "pool-list", "pool-recover"] } };
    if (op === "pool-inventory") return { ok: true, data: recovered ? empty : { ...empty, pendingOperation: pending } };
    if (op === "pool-recover") return new Promise((resolve) => { finish = resolve; });
    return { ok: false, message: "映像存储空间不足" };
  });
  stubRuntime();
  vi.stubGlobal("cloudosMaintenance", { request });
  const wrapper = mount(CloudOSBootApp);
  await flushPromises();
  expect(request.mock.calls.map(([op]) => op)).toEqual(["status", "pool-inventory"]);
  expect(wrapper.find(".maintenance-instances-link").exists()).toBe(false);
  expect(wrapper.text()).toContain("完成先前确认的删除");
  const recover = wrapper.get('[data-action="pool-recover"]');
  expect(recover.attributes("disabled")).toBeDefined();
  await wrapper.get('[data-action="confirm-pool-recover"]').setValue(true);
  await recover.trigger("click");
  await flushPromises();
  expect(request).toHaveBeenLastCalledWith("pool-recover", pending);
  expect(recover.attributes("disabled")).toBeDefined();
  recovered = true;
  finish({ ok: true, data: empty });
  await flushPromises();
  expect(wrapper.text()).toContain("已完成未决事务");
  expect(wrapper.find('[data-action="pool-recover"]').exists()).toBe(false);
  expect(request.mock.calls.map(([op]) => op)).toEqual(["status", "pool-inventory", "pool-recover", "pool-inventory"]);
});

it("shows the pending import on the home page without a recovery button when recovery is unavailable", async () => {
  const other = { instanceId: "b".repeat(32), name: "Other", osType: "windows", version: "1" };
  const request = vi.fn(async (op: string) => {
    if (op === "status") return { ok: true, data: { environment: "installed", capabilities: ["pool-inventory", "pool-add"] } };
    if (op === "pool-inventory") return { ok: true, data: { ...empty, systems: [other], pendingOperation: { ...pending, kind: "enroll" } } };
    return { ok: false, message: "unexpected request" };
  });
  stubRuntime();
  vi.stubGlobal("cloudosMaintenance", { request });
  const wrapper = mount(CloudOSBootApp);
  await flushPromises();
  expect(wrapper.text()).toContain("完成先前确认的导入");
  expect(wrapper.text()).toContain("Other");
  expect(wrapper.find('[data-action="pool-recover"]').exists()).toBe(false);
  expect(wrapper.find('[data-action="add-system-home"]').exists()).toBe(true);
  expect(request.mock.calls.map(([op]) => op)).toEqual(["status", "pool-inventory"]);
});
