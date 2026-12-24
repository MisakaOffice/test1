import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import PortableImagePanel from "../src/features/portable/PortableImagePanel.vue";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import type { CloudOSRuntimeApi } from "../src/contracts/types";

const system = { id: "school-win", name: "课堂 Windows", osType: "windows", bootMode: "uefi", ready: true } as const;
const drive = { id: `media-${"a".repeat(64)}`, label: "移动硬盘", filesystem: "ntfs", sizeBytes: 64 * 2 ** 30 };
const stick = { id: `media-${"b".repeat(64)}`, label: "课堂 U 盘", filesystem: "vfat", sizeBytes: 16 * 2 ** 30 };
const singleFile = { name: "Windows.cloudos.qcow2", sizeBytes: 1024 };
const splitFile = { name: "Factory.cloudos.index", sizeBytes: 512 };
const jobId = "c".repeat(32);
const token = "d".repeat(64);
const status = { ok: true, systemId: system.id, mode: "restore", baseline: "factory-baseline", ready: true, canSnapshot: false,
  snapshots: [], imageUpdates: { version: "V1", previous: "V0", draft: false, debugNoGrant: true } } as const;
const preview = { ok: true, systemId: system.id, slots: ["V0"], defaultSlot: "V0", sizeBytes: 2 ** 30, canInstall: true, token } as const;
const progress = { ok: true, jobId, state: "running", phase: "extract", completedBytes: 512, totalBytes: 1024 } as const;

function deferred<Result>() {
  let resolve!: (result: Result) => void;
  const promise = new Promise<Result>((complete) => { resolve = complete; });
  return { promise, resolve };
}

function fakeRuntime(draft = false, debug = true) {
  return {
    ...getCloudOSRuntime(),
    discover: vi.fn<CloudOSRuntimeApi["discover"]>().mockResolvedValue({ systems: [system], snapshots: [], targetDisks: [] }),
    desktopStatus: vi.fn<CloudOSRuntimeApi["desktopStatus"]>().mockResolvedValue({ ...status, snapshots: [],
      imageUpdates: { version: "V1", previous: "V0", draft, ...(debug ? { debugNoGrant: true } : {}) } }),
    desktopStart: vi.fn<CloudOSRuntimeApi["desktopStart"]>(),
    desktopPortableDevices: vi.fn<CloudOSRuntimeApi["desktopPortableDevices"]>().mockResolvedValue({ ok: true, devices: [drive, stick] }),
    desktopPortableList: vi.fn<CloudOSRuntimeApi["desktopPortableList"]>().mockResolvedValue({ ok: true, files: [singleFile, splitFile] }),
    desktopPortablePreview: vi.fn<CloudOSRuntimeApi["desktopPortablePreview"]>().mockResolvedValue({ ...preview, slots: ["V0"] }),
    desktopPortableImport: vi.fn<CloudOSRuntimeApi["desktopPortableImport"]>().mockResolvedValue({ ok: true, jobId }),
    desktopPortableExport: vi.fn<CloudOSRuntimeApi["desktopPortableExport"]>().mockResolvedValue({ ok: true, jobId }),
    desktopPortableStatus: vi.fn<CloudOSRuntimeApi["desktopPortableStatus"]>().mockResolvedValue(progress),
    desktopPortableCancel: vi.fn<CloudOSRuntimeApi["desktopPortableCancel"]>().mockResolvedValue({ ...progress, message: "等待安全写入结束" })
  };
}

function action(name: string): string {
  return `[data-action='${name}']`;
}

async function openTransfer(mode: "import" | "export", runtime = fakeRuntime()) {
  const current = await runtime.desktopStatus(system.id);
  if (!current.ok || !current.imageUpdates) throw new Error("fixture status must carry image updates");
  expect(runtime.desktopPortableDevices).not.toHaveBeenCalled();
  const wrapper = mount(PortableImagePanel, { props: { action: mode, runtime, systemId: system.id, systemName: system.name, updates: current.imageUpdates } });
  await flushPromises();
  expect(runtime.desktopPortableDevices).toHaveBeenLastCalledWith(system.id);
  return { runtime, wrapper, panel: wrapper.get("#desktop-portable-image") };
}

enableAutoUnmount(afterEach);
afterEach(() => vi.useRealTimers());

describe("CloudOS portable system images", () => {
  it.each(["import", "export"] as const)("does not waive portable %s authorization for the update workflow", async (actionName) => {
    const runtime = fakeRuntime(false, false);
    runtime.desktopStatus.mockResolvedValue({ ...status, snapshots: [],
      imageUpdates: { version: "V1", previous: "V0", draft: false, updateWorkflowNoGrant: true } });
    const { panel } = await openTransfer(actionName, runtime);
    expect(panel.text()).toContain(`cloudos-image-authorize ${system.id} ${actionName}`);
  });

  it("distinguishes the persistent working layer from drafts when exporting", async () => {
    const runtime = fakeRuntime();
    runtime.desktopStatus.mockResolvedValue({ ...status, mode: "keep", snapshots: [], imageUpdates: { ...status.imageUpdates, persistent: true } });
    const { panel } = await openTransfer("export", runtime);
    expect(panel.text()).toContain("不还原期间的更改不随映像导出");
    expect(panel.text()).not.toContain("草稿");
  });

  it("exports published slots and the ordinary default, excluding drafts, and waits for real completion", async () => {
    vi.useFakeTimers();
    const runtime = fakeRuntime(true);
    runtime.desktopPortableStatus.mockResolvedValueOnce({ ...progress, phase: "encode", completedBytes: 1024 });
    const { panel, wrapper } = await openTransfer("export", runtime);
    expect(panel.text()).toMatch(/V0.*V1.*默认启动.*V1/s);
    expect(panel.text()).toMatch(/有未发布.*不.*导出/);
    expect(panel.text()).not.toContain("cloudos-image-authorize");
    expect(panel.text()).toContain("本机确认");
    expect(panel.get<HTMLButtonElement>(action("confirm-portable-transfer")).element.disabled).toBe(true);
    await panel.get("#portable-device").setValue(drive.id);
    expect(panel.text()).toMatch(/移动硬盘.*ntfs.*64 GiB/i);
    await panel.get(action("confirm-portable-transfer")).trigger("click");
    await flushPromises();
    expect(runtime.desktopPortableExport.mock.calls).toEqual([[system.id, drive.id]]);
    expect(panel.get("progress").attributes("value")).toBe("1024");
    expect(panel.text()).toMatch(/压缩.*1,024.*字节/s);
    expect(panel.text()).not.toContain("导出完成");
    expect(panel.get<HTMLButtonElement>(action("close-portable-transfer")).element.disabled).toBe(true);
    runtime.desktopPortableStatus.mockResolvedValueOnce({ ...progress, state: "done", phase: "complete" });
    await vi.advanceTimersByTimeAsync(1_000);
    expect(panel.text()).toContain("导出完成");
    expect(panel.text()).toContain("安全拔出");
    expect(wrapper.emitted("close")).toBeUndefined();
    await panel.get(action("close-portable-transfer")).trigger("click");
    expect(wrapper.emitted("close")).toEqual([[false]]);
  });

  it("previews a FAT32 index, warns when V1 will be removed, and installs only after confirmation", async () => {
    vi.useFakeTimers();
    const { runtime, panel, wrapper } = await openTransfer("import", fakeRuntime(false, false));
    expect(panel.text()).toContain(`cloudos-image-authorize ${system.id} import`);
    await panel.get("#portable-device").setValue(stick.id);
    await flushPromises();
    expect(runtime.desktopPortableList.mock.calls).toEqual([[system.id, stick.id]]);
    expect(panel.text()).toContain("FAT32");
    expect(panel.get("#portable-file").text()).toContain(singleFile.name);
    await panel.get("#portable-file").setValue(splitFile.name);
    expect(panel.get<HTMLButtonElement>(action("confirm-portable-transfer")).element.disabled).toBe(true);
    await panel.get(action("preview-portable-image")).trigger("click");
    await flushPromises();
    expect(runtime.desktopPortablePreview.mock.calls).toEqual([[system.id, stick.id, splitFile.name]]);
    expect(panel.text()).toMatch(/包内系统.*school-win.*V0.*默认.*V0.*1 GiB.*安装到.*课堂 Windows/s);
    expect(panel.text()).toMatch(/移除.*V1/);
    expect(runtime.desktopPortableImport).not.toHaveBeenCalled();
    await panel.get(action("confirm-portable-transfer")).trigger("click");
    await flushPromises();
    expect(runtime.desktopPortableImport.mock.calls).toEqual([[system.id, stick.id, splitFile.name, token]]);
    expect(panel.text()).toContain("512 / 1,024 字节");

    runtime.desktopPortableStatus.mockResolvedValueOnce({ ...progress, state: "done", phase: "complete" });
    await vi.advanceTimersByTimeAsync(1_000);
    expect(panel.text()).toContain("导入完成");
    await panel.get(action("close-portable-transfer")).trigger("click");
    await flushPromises();
    expect(wrapper.emitted("close")).toEqual([[true]]);
    expect(runtime.desktopStart).not.toHaveBeenCalled();
  });

  it("shows backend refusal reasons and ignores stale previews when the selected file changes", async () => {
    const { runtime, panel } = await openTransfer("import");
    const stale = deferred<Awaited<ReturnType<CloudOSRuntimeApi["desktopPortablePreview"]>>>();
    runtime.desktopPortablePreview.mockReturnValueOnce(stale.promise).mockResolvedValueOnce({ ...preview, slots: ["V0"],
      canInstall: false, reason: "目标有未发布草稿，不能安装" });
    await panel.get("#portable-device").setValue(stick.id);
    await flushPromises();
    await panel.get("#portable-file").setValue(splitFile.name);
    await panel.get(action("preview-portable-image")).trigger("click");
    await panel.get("#portable-file").setValue(singleFile.name);
    await panel.get(action("preview-portable-image")).trigger("click");
    await flushPromises();
    stale.resolve({ ...preview, slots: ["V0"] });
    await flushPromises();
    expect(panel.get("[role='alert']").text()).toContain("目标有未发布草稿，不能安装");
    expect(panel.get<HTMLButtonElement>(action("confirm-portable-transfer")).element.disabled).toBe(true);
    expect(runtime.desktopPortableImport).not.toHaveBeenCalled();
  });

  it("reports polling and cancellation failures without dropping the job or faking a cancellation", async () => {
    vi.useFakeTimers();
    const runtime = fakeRuntime();
    runtime.desktopPortableStatus.mockResolvedValueOnce({ ok: false, errorCode: "ipc-error", message: "暂时无法查询后端" });
    runtime.desktopPortableCancel.mockResolvedValueOnce({ ok: false, message: "无法写入取消标记" });
    const { panel } = await openTransfer("export", runtime);
    await panel.get("#portable-device").setValue(drive.id);
    await panel.get(action("confirm-portable-transfer")).trigger("click");
    await flushPromises();
    expect(panel.text()).toContain("暂时无法查询后端");
    expect(panel.get<HTMLButtonElement>(action("close-portable-transfer")).element.disabled).toBe(true);
    await panel.get(action("cancel-portable-job")).trigger("click");
    await flushPromises();
    expect(panel.text()).toContain("无法写入取消标记");
    expect(panel.get<HTMLButtonElement>(action("cancel-portable-job")).element.disabled).toBe(false);
    await panel.get(action("cancel-portable-job")).trigger("click");
    await flushPromises();
    expect(runtime.desktopPortableCancel).toHaveBeenLastCalledWith(system.id, jobId);
    expect(panel.text()).toMatch(/已请求取消.*等待安全写入结束/s);
    expect(panel.text()).not.toContain("导出已取消");
    runtime.desktopPortableStatus.mockResolvedValueOnce({ ...progress, state: "cancelled", message: "context canceled" });
    await vi.advanceTimersByTimeAsync(2_500);
    expect(panel.text()).toContain("导出已取消");
    expect(panel.text()).not.toContain("导出完成");
    expect(panel.get<HTMLButtonElement>(action("close-portable-transfer")).element.disabled).toBe(false);
  });

  it("allows the full preview window and reports success if cancellation arrives after commit", async () => {
    vi.useFakeTimers();
    const runtime = fakeRuntime();
    const delayed = deferred<Awaited<ReturnType<CloudOSRuntimeApi["desktopPortablePreview"]>>>();
    runtime.desktopPortablePreview.mockReturnValueOnce(delayed.promise);
    runtime.desktopPortableCancel.mockResolvedValueOnce({ ...progress, state: "done", phase: "complete" });
    const { panel } = await openTransfer("import", runtime);
    await panel.get("#portable-device").setValue(stick.id);
    await flushPromises();
    await panel.get("#portable-file").setValue(splitFile.name);
    await panel.get(action("preview-portable-image")).trigger("click");
    await vi.advanceTimersByTimeAsync(74_000);
    expect(panel.text()).toContain("正在预览映像");
    expect(panel.find("[role='alert']").exists()).toBe(false);
    delayed.resolve({ ...preview, slots: ["V0"] });
    await flushPromises();
    await panel.get(action("confirm-portable-transfer")).trigger("click");
    await flushPromises();
    await panel.get(action("cancel-portable-job")).trigger("click");
    await flushPromises();
    expect(panel.text()).toContain("导入完成");
    expect(panel.text()).not.toMatch(/已请求取消|导入已取消/);
    await vi.advanceTimersByTimeAsync(5_000);
    expect(runtime.desktopPortableStatus).toHaveBeenCalledTimes(1);
  });

  it("displays real launch and worker failures, and rescans after a device disappears", async () => {
    vi.useFakeTimers();
    const runtime = fakeRuntime(false, false);
    runtime.desktopPortableExport.mockResolvedValueOnce({ ok: false, message: "本机授权已过期" });
    runtime.desktopPortableStatus.mockResolvedValueOnce({ ...progress, state: "failed", message: "移动盘已断开：input/output error" });
    const { panel } = await openTransfer("export", runtime);
    await panel.get("#portable-device").setValue(drive.id);
    await panel.get(action("confirm-portable-transfer")).trigger("click");
    await flushPromises();
    expect(panel.get("[role='alert']").text()).toContain("本机授权已过期");
    expect(runtime.desktopPortableStatus).not.toHaveBeenCalled();
    await panel.get(action("confirm-portable-transfer")).trigger("click");
    await flushPromises();
    expect(panel.get("[role='alert']").text()).toContain("移动盘已断开：input/output error");
    expect(panel.text()).not.toMatch(/导出完成|安全拔出/);
    await panel.get(action("close-portable-transfer")).trigger("click");
    runtime.desktopPortableDevices.mockResolvedValueOnce({ ok: true, devices: [] });
    runtime.desktopPortableDevices.mockClear();
    const reopened = await openTransfer("export", runtime);
    expect(reopened.panel.text()).toContain("未发现可用的移动盘");
  });

  it("stops polling after unmount without sending a cancellation", async () => {
    vi.useFakeTimers();
    const { runtime, panel, wrapper } = await openTransfer("export");
    await panel.get("#portable-device").setValue(drive.id);
    await panel.get(action("confirm-portable-transfer")).trigger("click");
    await flushPromises();
    expect(runtime.desktopPortableStatus).toHaveBeenCalledTimes(1);
    wrapper.unmount();
    await vi.advanceTimersByTimeAsync(10_000);
    expect(runtime.desktopPortableStatus).toHaveBeenCalledTimes(1);
    expect(runtime.desktopPortableCancel).not.toHaveBeenCalled();
  });
});
