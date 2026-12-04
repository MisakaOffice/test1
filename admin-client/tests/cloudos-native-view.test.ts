import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { CloudOSNativeLayoutResult, CloudOSNativeStatusResult } from "../src/cloudos/native-types";
import { getCloudOSRuntime } from "../src/cloudos/runtime";
import CloudOSBootView from "../src/pages/CloudOSBootView.vue";

const gib = 1024 ** 3;
const layout = {
  ok: true,
  capacity_bytes: 128_000_000_000,
  partitions: [
    { number: 1, role: "ESP", filesystem: "FAT32", size_bytes: gib / 2 },
    { number: 2, role: "MSR", filesystem: "", size_bytes: gib / 64 },
    { number: 3, role: "CLOUDOS", filesystem: "ext4", size_bytes: 12 * gib },
    { number: 4, role: "WINCACHE", filesystem: "NTFS", size_bytes: 114_000_000_000 }
  ]
} satisfies CloudOSNativeLayoutResult;
const pending = { ok: true, status: "needs-winpe", reason: "等待 WinPE 验证", ready: false, boot_next: false, data_state: "not-created", versions: ["v1", "v2"] } as const;
const ready = { ...pending, status: "ready", reason: "引导条件已核验", ready: true } as const;
const systems = [
  { id: "first", name: "First Windows", osType: "windows", bootMode: "UEFI", ready: true },
  { id: "imported", name: "Imported Windows", osType: "windows", bootMode: "UEFI", ready: false, imagePath: "/tci/systems/imported/image.qcow2" }
] as const;
const systemSelection = { systemId: "imported" };

function mockRuntime() {
  return {
    ...getCloudOSRuntime(),
    discover: vi.fn().mockResolvedValue({ systems, snapshots: [], targetDisks: [] }),
    importSystem: vi.fn(),
    importMediaImage: vi.fn(),
    materialize: vi.fn(),
    restoreSnapshot: vi.fn(),
    layerList: vi.fn(),
    nativeStatus: vi.fn().mockResolvedValue(pending),
    nativeLayout: vi.fn().mockResolvedValue(layout),
    nativePrepare: vi.fn().mockResolvedValue(pending),
    nativeStart: vi.fn().mockResolvedValue(ready),
    nativeReset: vi.fn().mockResolvedValue(pending),
    nativeDataCreate: vi.fn().mockResolvedValue({ ...pending, status: "data-created", data_state: "available", data_size_gib: 8 }),
    nativeSnapshot: vi.fn().mockResolvedValue(pending),
    nativePublish: vi.fn().mockResolvedValue(pending),
    reboot: vi.fn().mockResolvedValue({ ok: true, message: "正在重启" })
  };
}

let wrapper: VueWrapper | undefined;

function button(action: string): HTMLButtonElement {
  const element = document.body.querySelector<HTMLButtonElement>(`button[data-action='${action}']`);
  expect(element, action).not.toBeNull();
  return element!;
}

async function click(action: string): Promise<void> {
  button(action).click();
  await flushPromises();
}

async function field(label: string, value: string): Promise<void> {
  const element = document.body.querySelector<HTMLInputElement | HTMLSelectElement>(`[aria-label='${label}']`);
  expect(element, label).not.toBeNull();
  element!.value = value;
  if (element instanceof HTMLInputElement) element.dispatchEvent(new Event("input", { bubbles: true }));
  element!.dispatchEvent(new Event("change", { bubbles: true }));
  await flushPromises();
}

async function openNative(runtime = mockRuntime()): Promise<ReturnType<typeof mockRuntime>> {
  wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
  await flushPromises();
  const actions = wrapper.findAll("button[data-action='open-native-workflow']");
  expect(actions).toHaveLength(2);
  await actions[1].trigger("click");
  await flushPromises();
  return runtime;
}

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  document.body.innerHTML = "";
  vi.useRealTimers();
});

function deploymentGuide(): HTMLElement {
  const guide = document.body.querySelector<HTMLElement>("[aria-label='单盘部署指南']");
  expect(guide).not.toBeNull();
  return guide!;
}

describe("CloudOS single-disk deployment guide", () => {
  it("opens on an empty homepage and calls only layout for 128 and 256 GB", async () => {
    const runtime = mockRuntime();
    runtime.discover.mockResolvedValue({ systems: [], snapshots: [], targetDisks: [] });
    runtime.nativeLayout.mockResolvedValueOnce(layout).mockResolvedValueOnce({ ...layout, capacity_bytes: 256_000_000_000 });
    wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await flushPromises();
    expect(wrapper.text()).toContain("暂无本地镜像");
    expect(wrapper.find("[data-action='open-native-workflow']").exists()).toBe(false);
    expect(runtime.nativeLayout).not.toHaveBeenCalled();
    expect(button("open-native-deployment-guide").textContent).toContain("单盘部署指南/容量预览");
    await click("open-native-deployment-guide");

    const guide = deploymentGuide();
    const capacities = guide.querySelector<HTMLSelectElement>("[aria-label='布局参考容量']");
    expect(Array.from(capacities?.options ?? [], (option) => option.value)).toEqual(["128", "256"]);
    expect(guide.querySelector("caption")?.textContent).toContain("128 GB");
    expect(guide.textContent).toContain("WINCACHE");
    expect(guide.querySelector("[aria-label='原生桌面角色']")).toBeNull();
    expect(document.body.querySelector("input[type='password']")).toBeNull();
    await field("布局参考容量", "256");
    expect(guide.querySelector("caption")?.textContent).toContain("256 GB");
    expect(runtime.nativeLayout.mock.calls).toEqual([[128], [256]]);
    for (const operation of [runtime.nativeStatus, runtime.nativePrepare, runtime.nativeStart, runtime.nativeReset,
      runtime.nativeDataCreate, runtime.nativeSnapshot, runtime.nativePublish, runtime.importSystem, runtime.importMediaImage,
      runtime.layerList, runtime.materialize, runtime.restoreSnapshot, runtime.reboot]) {
      expect(operation).not.toHaveBeenCalled();
    }
    await click("close-native-deployment-guide");
    expect(document.body.querySelector("[aria-label='单盘部署指南']")).toBeNull();
  });

  it("explains actionable maintenance steps without claiming the ordinary login grants identity", async () => {
    const runtime = mockRuntime();
    wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await flushPromises();
    await click("open-native-deployment-guide");
    const text = deploymentGuide().textContent;
    for (const message of ["首次安装", "受信任的运维介质", "从 U 盘导入", "添加镜像", "U 盘 / 移动硬盘", "首次准备",
      "已有的受信任维护会话", "刷新状态（只读）", "不授予本机身份或维护权限", "没有 D: 也能启动已就绪的 C:",
      "请联系终端运维"]) {
      expect(text).toContain(message);
    }
    await click("close-native-deployment-guide");
    await click("import-system");
    expect(document.body.querySelector(".login-modal-copy")?.textContent).toContain("不授予本机身份或维护权限");
    expect(runtime.importSystem).not.toHaveBeenCalled();
    expect(runtime.importMediaImage).not.toHaveBeenCalled();
  });

  it("can open before discovery settles and can retry an unavailable or rejected layout", async () => {
    const runtime = mockRuntime();
    runtime.discover.mockReturnValue(new Promise(() => {}));
    runtime.nativeLayout
      .mockResolvedValueOnce({ ok: false, errorCode: "unsupported-runtime", message: "运行时不可用" })
      .mockRejectedValueOnce(new Error("布局暂不可读"))
      .mockResolvedValueOnce(layout);
    wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    expect(button("open-native-deployment-guide").disabled).toBe(false);
    await click("open-native-deployment-guide");
    const preview = deploymentGuide().querySelector("[aria-label='单盘布局预览']")!;
    expect(preview.querySelector("[role='alert']")?.textContent).toContain("运行时不可用");
    expect(preview.querySelector("[role='status']")).toBeNull();
    await click("native-layout");
    expect(preview.querySelector("[role='alert']")?.textContent).toContain("布局暂不可读");
    expect(preview.querySelector("[role='status']")).toBeNull();
    await click("native-layout");
    expect(preview.querySelector("caption")?.textContent).toContain("128 GB");
    expect(preview.querySelector("[role='alert']")).toBeNull();
    expect(runtime.nativeLayout.mock.calls).toEqual([[128], [128], [128]]);
    expect(runtime.nativeStatus).not.toHaveBeenCalled();
  });

  it("times out an unanswered request and ignores its late result after retry", async () => {
    vi.useFakeTimers();
    const runtime = mockRuntime();
    let resolveLate!: (value: CloudOSNativeLayoutResult) => void;
    runtime.nativeLayout.mockReturnValueOnce(new Promise<CloudOSNativeLayoutResult>((resolve) => { resolveLate = resolve; }));
    wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await click("open-native-deployment-guide");
    const preview = deploymentGuide().querySelector("[aria-label='单盘布局预览']")!;
    expect(preview.querySelector("[role='status']")?.textContent).toContain("正在读取");
    expect(button("close-native-deployment-guide").disabled).toBe(false);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(preview.querySelector("[role='status']")).toBeNull();
    expect(preview.querySelector("[role='alert']")?.textContent).toContain("超时");
    await click("native-layout");
    resolveLate({ ...layout, capacity_bytes: 256_000_000_000 });
    await flushPromises();
    expect(preview.querySelector("caption")?.textContent).toContain("128 GB");
    expect(runtime.nativeLayout.mock.calls).toEqual([[128], [128]]);
  });
});

describe("CloudOS single-disk native desktop", () => {
  it("reads status and a 128 GB layout for the clicked imported system without a target disk", async () => {
    const runtime = await openNative();
    expect(runtime.nativeStatus).toHaveBeenCalledWith(systemSelection);
    expect(runtime.nativeLayout).toHaveBeenCalledWith(128);
    expect(document.body.textContent).toContain("单盘原生桌面");
    expect(document.body.textContent).toContain("128 GB");
    expect(document.body.textContent).toContain("WINCACHE");
    expect(document.body.textContent).toContain("NTFS");
    expect(document.body.textContent).toContain("等待 WinPE 验证");
    expect(document.querySelector("datalist option[value='v1']")).not.toBeNull();
    expect(button("native-start").disabled).toBe(true);
    expect(button("native-prepare").disabled).toBe(false);
    expect(button("materialize").textContent).toContain("D15 整盘物化");
    expect(runtime.nativePrepare).not.toHaveBeenCalled();
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();

    await field("布局参考容量", "256");
    expect(runtime.nativeLayout).toHaveBeenLastCalledWith(256);
    expect(runtime.nativeStatus).toHaveBeenCalledTimes(1);
    expect(runtime.layerList).not.toHaveBeenCalled();
  });

  it("prepares the chosen version and role without treating pending verification as launch readiness", async () => {
    const runtime = await openNative();
    await field("原生镜像版本", "v1");
    await field("原生桌面角色", "user");
    const selection = { ...systemSelection, version: "v1", role: "user" };
    expect(runtime.nativeStatus).toHaveBeenLastCalledWith(selection);
    await click("native-prepare");

    expect(runtime.nativePrepare).toHaveBeenCalledWith(selection);
    expect(document.body.textContent).toContain("未启动");
    expect(button("native-start").disabled).toBe(true);
    expect(runtime.nativeStart).not.toHaveBeenCalled();
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();
    expect(runtime.materialize).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("points an unregistered terminal to maintenance without treating an admin role as local authorization", async () => {
    const runtime = mockRuntime();
    runtime.nativeStatus.mockResolvedValue({ ...pending, status: "unconfigured", data_state: "unavailable", reason: "尚未登记单盘终端" });
    runtime.nativePrepare.mockResolvedValue({ ok: false, errorCode: "native-admin-required", message: "此操作仅在受信任的终端管理员维护会话中可用。" });
    await openNative(runtime);
    expect(document.body.textContent).toContain("请联系终端运维");
    expect(document.body.textContent).toContain("不授予本机身份或维护权限");
    expect(document.body.textContent).toContain("受信任的运维介质");
    expect(button("native-start").disabled).toBe(true);
    await field("原生桌面角色", "admin");
    await click("native-prepare");
    expect(document.body.textContent).toContain("此操作仅在受信任的终端管理员维护会话中可用。");
    expect(document.body.textContent).not.toContain("正在处理原生桌面请求");
    expect(runtime.nativeStart).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("accepts a known version without a catalog and keeps launch disabled until that selection is checked", async () => {
    const runtime = mockRuntime();
    const { versions: _versions, ...uncatalogued } = ready;
    runtime.nativeStatus.mockResolvedValueOnce(uncatalogued).mockResolvedValueOnce({ ...uncatalogued, ready: false });
    await openNative(runtime);
    const version = document.querySelector<HTMLInputElement>("[aria-label='原生镜像版本']")!;
    version.value = "known-snapshot";
    version.dispatchEvent(new Event("input", { bubbles: true }));
    await flushPromises();
    expect(button("native-start").disabled).toBe(true);
    await click("native-status");
    expect(runtime.nativeStatus).toHaveBeenLastCalledWith({ ...systemSelection, version: "known-snapshot" });
    expect(button("native-start").disabled).toBe(true);
    expect(runtime.layerList).not.toHaveBeenCalled();
  });

  it("lets the runtime prepare the published default instead of pinning an older active cache", async () => {
    const runtime = mockRuntime();
    runtime.nativeStatus.mockResolvedValue({ ...ready, version: "v1", role: "guest" });
    runtime.nativePrepare.mockResolvedValue({ ...pending, version: "v2", role: "guest" });
    await openNative(runtime);
    await click("native-prepare");
    expect(runtime.nativePrepare).toHaveBeenCalledWith(systemSelection);
    expect(document.body.textContent).toContain("版本：v2");
    expect(button("native-start").disabled).toBe(true);
  });

  it("starts without a data disk and only offers reboot after a successful BootNext response", async () => {
    const runtime = mockRuntime();
    runtime.nativeStatus.mockResolvedValue({ ...ready, boot_next: true });
    runtime.nativeStart.mockResolvedValueOnce(ready).mockResolvedValueOnce({ ...ready, boot_next: true });
    await openNative(runtime);
    expect(document.body.textContent).toContain("未创建");
    expect(document.querySelector("[data-action='native-reboot']")).toBeNull();
    expect(button("native-start").disabled).toBe(false);

    await click("native-start");
    expect(runtime.nativeStart).toHaveBeenCalledWith(systemSelection);
    expect(document.querySelector("[data-action='native-reboot']")).toBeNull();
    await click("native-start");
    expect(runtime.reboot).not.toHaveBeenCalled();
    expect(button("native-prepare").disabled).toBe(true);
    expect(button("native-status").disabled).toBe(true);
    await click("native-reboot");
    expect(runtime.reboot).toHaveBeenCalledOnce();
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();
    expect(runtime.nativeReset).not.toHaveBeenCalled();
    expect(runtime.materialize).not.toHaveBeenCalled();
  });

  it("shows launch failures without falling back to legacy operations or rebooting", async () => {
    const runtime = mockRuntime();
    runtime.nativeStatus.mockResolvedValue(ready);
    runtime.nativeStart.mockResolvedValue({ ok: false, errorCode: "bcd-invalid", message: "BCD 核验失败", boot_next: true });
    await openNative(runtime);
    await click("native-start");

    expect(document.body.textContent).toContain("BCD 核验失败");
    expect(document.querySelector("[data-action='native-reboot']")).toBeNull();
    expect(runtime.materialize).not.toHaveBeenCalled();
    expect(runtime.restoreSnapshot).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("requests a system-only reset without a password, legacy restore or reboot", async () => {
    const runtime = mockRuntime();
    runtime.nativeStatus.mockResolvedValue({ ...ready, version: "v2", role: "guest" });
    runtime.nativeReset.mockResolvedValue({ ok: false, errorCode: "cancelled", message: "已取消还原系统" });
    await openNative(runtime);
    await click("native-reset");

    expect(runtime.nativeReset.mock.calls).toEqual([[{ ...systemSelection, version: "v2", role: "guest" }]]);
    expect(document.body.textContent).toContain("已取消还原系统");
    expect(runtime.restoreSnapshot).not.toHaveBeenCalled();
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("explains the launch candidate, restore policies and optional personal NTFS volume", async () => {
    const runtime = await openNative();
    const candidate = document.querySelector("section[aria-label='启动候选']");
    const data = document.querySelector("section[aria-label='我的数据盘']");
    expect(candidate).not.toBeNull();
    expect(data).not.toBeNull();
    expect(candidate?.textContent).toContain("保留系统改动（默认）");
    expect(candidate?.textContent).toContain("按需手动还原");
    expect(candidate?.textContent).toContain("访客启动前自动还原");
    expect(candidate?.textContent).toContain("仅由终端配置");
    expect(data?.textContent).toContain("NTFS");
    expect(data?.textContent).toContain("D: 空闲");
    expect(data?.textContent).toContain("个人文件");
    expect(data?.textContent).toContain("不会新建物理分区");
    expect(runtime.nativeReset).not.toHaveBeenCalled();
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();
  });

  it("offers 8 GiB as a manual choice and rejects invalid sizes before invoking IPC", async () => {
    const runtime = await openNative();
    expect(document.body.textContent).toContain("我的数据盘");
    expect(document.body.textContent).toContain("未创建");
    expect(document.querySelector("[data-action='native-data-create']")).toBeNull();
    await field("原生桌面角色", "admin");
    expect(document.querySelector("[data-action='native-data-create']")).toBeNull();
    await field("原生桌面角色", "user");
    const size = document.body.querySelector<HTMLInputElement>("[aria-label='数据盘容量（GiB）']");
    expect(size?.value).toBe("8");
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();

    for (const invalidSize of ["", "0", "8.5", "1025"]) {
      await field("数据盘容量（GiB）", invalidSize);
      expect(button("native-data-create").disabled).toBe(true);
      await click("native-data-create");
    }
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();

    await field("数据盘容量（GiB）", "8");
    await click("native-data-create");
    expect(runtime.nativeDataCreate.mock.calls).toEqual([[8]]);
    expect(document.body.textContent).toContain("可用");
    expect(document.body.textContent).toContain("8 GiB");
    expect(document.querySelector("[data-action='native-data-create']")).toBeNull();
    expect(runtime.nativeStart).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it.each(["unavailable", "error"])("does not offer creation or block C: launch when data is %s", async (dataState) => {
    const runtime = mockRuntime();
    runtime.nativeStatus.mockResolvedValue({ ...ready, data_state: dataState });
    await openNative(runtime);
    await field("原生桌面角色", "user");

    expect(document.querySelector("[data-action='native-data-create']")).toBeNull();
    expect(button("native-start").disabled).toBe(false);
    expect(runtime.nativeDataCreate).not.toHaveBeenCalled();
    if (dataState === "unavailable") expect(document.body.textContent).toContain("当前终端未绑定个人盘");
  });

  it("submits named native exports only from the selected administrator source and reports missing WinPE handoff", async () => {
    const runtime = mockRuntime();
    runtime.nativeSnapshot.mockResolvedValue({ ok: false, errorCode: "export-required", message: "缺少匹配的可信 WinPE 交接" });
    runtime.nativePublish.mockResolvedValue({ ...ready, status: "version-published", version: "v3", role: "admin", boot_next: true, versions: ["v1", "v2", "v3", "before-update"] });
    await openNative(runtime);
    expect(document.querySelector("[data-action='native-snapshot']")).toBeNull();
    await field("原生桌面角色", "admin");
    await field("原生镜像版本", "v1");
    await field("新快照或版本标识", "../invalid");
    expect(button("native-snapshot").disabled).toBe(true);
    await field("新快照或版本标识", "before-update");
    await click("native-snapshot");
    expect(runtime.nativeSnapshot.mock.calls).toEqual([[{ ...systemSelection, version: "v1", role: "admin", name: "before-update" }]]);
    expect(document.body.textContent).toContain("缺少匹配的可信 WinPE 交接");

    await field("新快照或版本标识", "v3");
    await click("native-publish");
    expect(runtime.nativePublish.mock.calls).toEqual([[{ ...systemSelection, version: "v1", role: "admin", name: "v3" }]]);
    expect(document.body.textContent).toContain("已发布新版本：v3（未启动）");
    expect(document.querySelector("datalist option[value='v3']")).not.toBeNull();
    expect(document.querySelector("datalist option[value='before-update']")).not.toBeNull();
    expect(runtime.layerList).not.toHaveBeenCalled();
    expect(runtime.restoreSnapshot).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
    expect(document.querySelector("[data-action='native-reboot']")).toBeNull();
  });

  it.each([
    { action: "native-snapshot", method: "nativeSnapshot", saved: "snapshot-saved", freshVersions: ["v1"] },
    { action: "native-publish", method: "nativePublish", saved: "version-published", freshVersions: undefined }
  ] as const)("discards the $action catalog and rechecks the default candidate after reset", async ({ action, method, saved, freshVersions }) => {
    const runtime = await openNative();
    const previous = { ...ready, version: "v2", role: "admin" as const, versions: ["v2", "old-status-suggestion"] };
    runtime.nativeStatus.mockResolvedValue(previous);
    runtime[method].mockResolvedValue({ ...previous, status: saved, versions: ["v2", "old-export-suggestion"] });
    await field("原生桌面角色", "admin");
    await field("新快照或版本标识", "old-export-suggestion");
    await click(action);
    expect(document.querySelector("datalist option[value='old-export-suggestion']")).not.toBeNull();

    await click("native-status");
    expect(document.querySelector("datalist option[value='old-export-suggestion']")).toBeNull();
    expect(document.querySelector("datalist option[value='old-status-suggestion']")).not.toBeNull();
    const readsBeforeReset = runtime.nativeStatus.mock.calls.length;
    let finishStatus: (result: CloudOSNativeStatusResult) => void = () => { throw new Error("Status was not requested"); };
    runtime.nativeStatus.mockImplementationOnce(() => new Promise<CloudOSNativeStatusResult>((resolve) => { finishStatus = resolve; }));
    const { versions: _versions, ...reset } = previous;
    runtime.nativeReset.mockResolvedValueOnce(reset);
    await click("native-reset");

    expect(runtime.nativeReset).toHaveBeenCalledWith({ ...systemSelection, version: "v2", role: "admin" });
    expect(runtime.nativeStatus).toHaveBeenCalledTimes(readsBeforeReset + 1);
    expect(runtime.nativeStatus).toHaveBeenLastCalledWith({ ...systemSelection, role: "admin" });
    expect(document.querySelector("datalist option[value='old-status-suggestion']")).toBeNull();
    expect(button("native-start").disabled).toBe(true);

    const current = { ...reset, version: "v1", versions: freshVersions && [...freshVersions] };
    finishStatus(current);
    await flushPromises();
    expect(document.body.textContent).toContain("版本：v1");
    expect(document.querySelector("[aria-label='原生镜像版本']")).toHaveProperty("value", "");
    expect(Array.from(document.querySelectorAll<HTMLOptionElement>("datalist option"), (option) => option.value)).toEqual(freshVersions ?? []);
    await field("新快照或版本标识", "after-reset");
    await click(action);
    expect(runtime[method]).toHaveBeenLastCalledWith({ ...systemSelection, version: "v1", role: "admin", name: "after-reset" });
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("keeps an explicit version but does not reuse old readiness if the post-reset status request fails", async () => {
    const runtime = mockRuntime();
    runtime.nativeStatus.mockResolvedValue({ ...ready, version: "v2", role: "admin" });
    await openNative(runtime);
    await field("原生桌面角色", "admin");
    await field("原生镜像版本", "v2");
    await field("新快照或版本标识", "after-reset");
    runtime.nativeReset.mockResolvedValueOnce({ ...ready, version: "v2", role: "admin", boot_next: true });
    runtime.nativeStatus.mockRejectedValueOnce(new Error("状态读取失败"));
    await click("native-reset");

    expect(runtime.nativeStatus).toHaveBeenLastCalledWith({ ...systemSelection, version: "v2", role: "admin" });
    expect(document.querySelector("[aria-label='原生镜像版本']")).toHaveProperty("value", "v2");
    expect(document.body.textContent).toContain("还原请求已处理（未启动），但未能刷新启动候选。");
    expect(document.body.textContent).toContain("状态读取失败");
    expect(document.querySelector("datalist option")).toBeNull();
    expect(button("native-start").disabled).toBe(true);
    expect(button("native-snapshot").disabled).toBe(true);
    expect(button("native-publish").disabled).toBe(true);
    expect(document.querySelector("[data-action='native-reboot']")).toBeNull();
  });
});
