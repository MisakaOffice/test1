import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, expect, it, vi } from "vitest";
import StorageCapacityPanel from "../src/features/storage/StorageCapacityPanel.vue";
import { GIB } from "../src/contracts/maintenance";

enableAutoUnmount(afterEach);
afterEach(() => vi.unstubAllGlobals());

const capacity = {
  targetDisk: "/dev/sda",
  currentPartitionBytes: 100 * GIB,
  currentVolumeBytes: 99 * GIB,
  volumeFreeBytes: 14 * GIB,
  layoutSystemReserveBytes: 88 * GIB,
  expandableBytes: 6.5 * GIB,
  applySupported: false,
};

function panel(data: unknown) {
  const request = vi.fn().mockResolvedValue({ ok: true, data });
  vi.stubGlobal("cloudosMaintenance", { request });
  return { wrapper: mount(StorageCapacityPanel), request };
}

it("distinguishes partition, filesystem and layout minimum; previews all or a bounded whole-GiB amount without writes", async () => {
  const { wrapper, request } = panel(capacity);
  await flushPromises();
  expect(wrapper.text()).toContain("NTFS 卷总容量 99.00 GiB");
  expect(wrapper.text()).toContain("卷内可用 14.00 GiB");
  expect(wrapper.text()).toContain("布局最低容量 88.00 GiB（不代表当前预留）");
  expect(wrapper.get("[data-storage-preview]").text()).toContain("100.00 GiB → 106.50 GiB");
  await wrapper.get("[aria-label='预览方式']").setValue("gib");
  const amount = wrapper.get("[aria-label='增加 GiB']");
  await amount.setValue("3");
  expect(wrapper.get("[data-storage-preview]").text()).toContain("100.00 GiB → 103.00 GiB");
  await amount.setValue("7");
  expect(wrapper.get("[role='alert']").text()).toContain("1 至 6 GiB");
  expect(wrapper.find("[data-storage-preview]").exists()).toBe(false);
  expect(wrapper.text()).toContain("尚未开放实盘写入");
  expect(request.mock.calls).toEqual([["storage-preview", {}]]);
});

it.each([[0, "没有紧接 P4 的可扩空间"], [1031680, "1007.50 KiB"]])("reports a small or empty tail without implying that volume free space requires expansion", async (expandableBytes, expected) => {
  const { wrapper } = panel({ ...capacity, expandableBytes, currentVolumeBytes: null, volumeFreeBytes: null });
  await flushPromises();
  expect(wrapper.text()).toContain(expected);
  expect(wrapper.text()).toContain("未测量");
  expect(wrapper.text()).toContain("如果卷内空间已满足导入要求，可直接添加系统");
  expect(wrapper.find("[aria-label='增加 GiB']").exists()).toBe(false);
  if (expandableBytes === 0) expect(wrapper.find("[data-storage-preview]").exists()).toBe(false);
  else expect(wrapper.get("[data-storage-preview]").text()).toContain("增加 1007.50 KiB");
});

it.each([
  { volumeFreeBytes: 101 * GIB },
  { currentVolumeBytes: 10 * GIB },
  { currentPartitionBytes: Number.MAX_SAFE_INTEGER },
  { targetDisk: " " },
])("rejects inconsistent capacity instead of rendering a projection: %o", async (changes) => {
  const { wrapper } = panel({ ...capacity, ...changes });
  await flushPromises();
  expect(wrapper.get("[role='alert']").text()).toContain("无法核对系统盘容量");
  expect(wrapper.find("[data-storage-preview]").exists()).toBe(false);
});

it("clears an old preview on failed refresh and never offers a write action", async () => {
  const { wrapper, request } = panel({ ...capacity, applySupported: true });
  await flushPromises();
  expect(wrapper.find("[data-storage-preview]").exists()).toBe(true);
  request.mockResolvedValueOnce({ ok: false, message: "容量已变化" });
  await wrapper.get("[data-action='storage-refresh']").trigger("click");
  await flushPromises();
  expect(wrapper.get("[role='alert']").text()).toBe("容量已变化");
  expect(wrapper.find("[data-storage-preview]").exists()).toBe(false);
  expect(request.mock.calls).toEqual([["storage-preview", {}], ["storage-preview", {}]]);
});
