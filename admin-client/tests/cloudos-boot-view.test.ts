import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { CloudOSLayerRequest, CloudOSRuntimeApi } from "../src/cloudos/types";
import CloudOSBootView from "../src/pages/CloudOSBootView.vue";
import { getCloudOSRuntime } from "../src/cloudos/runtime";

const runtime = {
  ...getCloudOSRuntime(),
  discover: vi.fn().mockResolvedValue({
    systems: [
      {
        id: "win10-office",
        name: "Windows 10 Office",
        osType: "windows10",
        bootMode: "UEFI",
        materializationMode: "disk",
        status: "ready",
        currentSnapshotId: "snap-001"
      }
    ],
    snapshots: [
      {
        id: "snap-001",
        name: "Office baseline",
        parentId: "",
        status: "published",
        createdAt: "2026-11-21T00:00:00Z"
      }
    ],
    targetDisks: [{ path: "/dev/sdb", model: "VMware Virtual Disk", serial: "disk-2", sizeBytes: 100000000000, systemDisk: false }]
  }),
  materialize: vi.fn().mockResolvedValue({ ok: true, message: "materialized" }),
  restoreSnapshot: vi.fn().mockResolvedValue({ ok: true, message: "restored" }),
  importSystem: vi.fn().mockResolvedValue({ ok: true, message: "导入成功" }),
  listImportMedia: vi.fn().mockResolvedValue({ ok: true, devices: [] }),
  browseImportMedia: vi.fn().mockResolvedValue({ ok: true, entries: [], truncated: false }),
  importMediaImage: vi.fn().mockResolvedValue({ ok: true, message: "导入成功" }),
  layerList: vi.fn<CloudOSRuntimeApi["layerList"]>(),
  layerPrepare: vi.fn<CloudOSRuntimeApi["layerPrepare"]>(),
  layerPublish: vi.fn<CloudOSRuntimeApi["layerPublish"]>(),
  layerReset: vi.fn<CloudOSRuntimeApi["layerReset"]>(),
  layerBootPlan: vi.fn<CloudOSRuntimeApi["layerBootPlan"]>(),
  collectDiagnostics: vi.fn().mockResolvedValue({ ok: true, message: "saved", details: { path: "/tci/logs/a.tar.gz" } }),
  reboot: vi.fn().mockResolvedValue({ ok: true, message: "rebooting" }),
  shutdown: vi.fn().mockResolvedValue({ ok: true, message: "shutting down" })
};

function clickModalLogin(): void {
  const button = Array.from(document.body.querySelectorAll("button"))
    .find((candidate) => candidate.textContent?.replace(/\s/g, "") === "登录");
  expect(button).toBeTruthy();
  (button as HTMLButtonElement).click();
}

describe("CloudOSBootView", () => {
  afterEach(() => {
    document.body.innerHTML = "";
    vi.clearAllMocks();
  });

  it("renders systems and target disk details", async () => {
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("Windows 10 Office"));
    expect(wrapper.text()).toContain("VMware Virtual Disk");
    expect(wrapper.text()).toContain("Office baseline");
  });

  it("offers the native workflow instead of simulated boot and restore settings", async () => {
    const wrapper = mount(CloudOSBootView, { props: { runtime } });
    await vi.waitFor(() => expect(wrapper.get("button[data-action='open-native-workflow']").text()).toBe("单盘原生桌面"));
    const controls = wrapper.findAll("button").map((button) => button.text().replace(/\s/g, ""));
    for (const label of ["设为默认", "设置还原", "切回系统", "切回云桌面"]) {
      expect(controls.some((text) => text.includes(label))).toBe(false);
    }
    wrapper.unmount();
  });

  it("shows discovery errors and lets the operator retry", async () => {
    runtime.discover.mockResolvedValueOnce({ ok: false, message: "设备扫描失败" });
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("设备扫描失败"));
    await wrapper.get("button[data-action='refresh']").trigger("click");
    await vi.waitFor(() => expect(wrapper.text()).toContain("Windows 10 Office"));
    wrapper.unmount();
  });

  it("opens the clicked image, not the previously selected image", async () => {
    const discovered = await runtime.discover();
    runtime.discover.mockResolvedValueOnce({ ...discovered, systems: [
      ...discovered.systems,
      { ...discovered.systems[0], id: "win-lab", name: "Windows Lab" }
    ] });
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("Windows Lab"));
    await wrapper.findAll("button[data-action='materialize']")[1].trigger("click");
    expect(document.body.textContent).toContain("系统：Windows Lab");
    expect(runtime.materialize).not.toHaveBeenCalled();
    wrapper.unmount();
  });

  it("requires administrator mode before opening the import flow", async () => {
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("添加镜像"));
    await wrapper.get("button[data-action='import-system']").trigger("click");
    expect(document.body.textContent).toContain("管理员登录");
    const password = document.body.querySelector("input[type='password']") as HTMLInputElement;
    password.value = "admin";
    password.dispatchEvent(new Event("input", { bubbles: true }));
    await wrapper.vm.$nextTick();
    clickModalLogin();
    await wrapper.vm.$nextTick();
    expect(document.body.textContent).toContain("导入本地 QCOW2 镜像");
  });

  it("requires destructive confirmation before materializing", async () => {
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("Windows 10 Office"));
    await wrapper.get("button[data-action='materialize']").trigger("click");
    expect(document.body.textContent).toContain("确认覆盖目标磁盘");
    expect(runtime.materialize).not.toHaveBeenCalled();
    const checkbox = document.body.querySelector("input[type='checkbox']") as HTMLInputElement;
    checkbox.click();
    await wrapper.vm.$nextTick();
    (document.body.querySelector("button[data-action='confirm-materialize']") as HTMLButtonElement).click();
    await wrapper.vm.$nextTick();
    expect(runtime.materialize).toHaveBeenCalledWith(expect.objectContaining({
      targetDisk: "/dev/sdb",
      destructiveAcknowledged: true
    }));
    expect(runtime.materialize).toHaveBeenNthCalledWith(1, expect.objectContaining({ dryRun: true, allowDestructive: false }));
    expect(runtime.materialize).toHaveBeenNthCalledWith(2, expect.objectContaining({ dryRun: false, allowDestructive: true }));
  });

  it("shows a failed preflight in the confirmation dialog without writing", async () => {
    runtime.materialize.mockRejectedValueOnce(new Error("目标磁盘正在使用"));
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("Windows 10 Office"));
    await wrapper.get("button[data-action='materialize']").trigger("click");
    (document.body.querySelector("input[type='checkbox']") as HTMLInputElement).click();
    await wrapper.vm.$nextTick();
    (document.body.querySelector("button[data-action='confirm-materialize']") as HTMLButtonElement).click();
    await vi.waitFor(() => expect(document.querySelector(".ant-modal-body")?.textContent).toContain("目标磁盘正在使用"));
    expect(runtime.materialize).toHaveBeenCalledTimes(1);
    expect(runtime.reboot).not.toHaveBeenCalled();
    wrapper.unmount();
  });

  it("restores a selected snapshot after confirmation", async () => {
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("Office baseline"));
    await wrapper.get("button[data-action='restore-snapshot']").trigger("click");
    (document.body.querySelector("input[type='checkbox']") as HTMLInputElement).click();
    await wrapper.vm.$nextTick();
    (document.body.querySelector("button[data-action='confirm-restore']") as HTMLButtonElement).click();
    await wrapper.vm.$nextTick();
    expect(runtime.restoreSnapshot).toHaveBeenCalledWith(expect.objectContaining({
      snapshotId: "snap-001",
      targetDisk: "/dev/sdb",
      destructiveAcknowledged: true
    }));
  });

  it("only offers legacy reboot after the backend actually schedules BootNext", async () => {
    runtime.materialize
      .mockResolvedValueOnce({ ok: true, boot_entry: { boot_next: false } })
      .mockResolvedValueOnce({ ok: true, boot_entry: { boot_next: true } });
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await flushPromises();
    await wrapper.get("button[data-action='materialize']").trigger("click");
    (document.body.querySelector("input[type='checkbox']") as HTMLInputElement).click();
    await wrapper.vm.$nextTick();
    (document.body.querySelector("button[data-action='confirm-materialize']") as HTMLButtonElement).click();
    await flushPromises();

    expect(runtime.reboot).not.toHaveBeenCalled();
    await wrapper.get("button[data-action='legacy-reboot']").trigger("click");
    expect(runtime.reboot).toHaveBeenCalledOnce();
    wrapper.unmount();
  });

  it("does not report import success when the native picker is cancelled", async () => {
    runtime.importSystem.mockResolvedValueOnce({ ok: false, errorCode: "cancelled", message: "已取消导入" });
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("Windows 10 Office"));
    const state = wrapper.vm as unknown as { adminLoggedIn: boolean; addImageOpen: boolean };
    state.adminLoggedIn = true;
    state.addImageOpen = true;
    await wrapper.vm.$nextTick();
    (Array.from(document.body.querySelectorAll("button")).find((button) => button.textContent?.includes("选择并导入")) as HTMLButtonElement).click();
    await wrapper.vm.$nextTick();
    expect(runtime.importSystem).toHaveBeenCalledWith("");
    expect(runtime.listImportMedia).not.toHaveBeenCalled();
    expect(document.body.textContent).not.toContain("系统导入成功");
  });

  it("allows an administrator to leave administrator mode", async () => {
    const wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await vi.waitFor(() => expect(wrapper.text()).toContain("Windows 10 Office"));
    const state = wrapper.vm as unknown as { adminLoggedIn: boolean };
    state.adminLoggedIn = true;
    await wrapper.vm.$nextTick();
    (Array.from(document.body.querySelectorAll("button")).find((button) => button.textContent?.includes("退出管理员")) as HTMLButtonElement).click();
    await wrapper.vm.$nextTick();
    expect(document.body.textContent).toContain("访客模式");
  });
});

describe("CloudOS kiosk QCOW2 layers", () => {
  let wrapper: VueWrapper | undefined;
  const selection = { systemId: "win10-office", role: "guest" } as const;

  function layerResult(request: CloudOSLayerRequest, version = request.version || "v2") {
    return {
      ok: true as const, system_id: request.systemId, role: request.role, version,
      versions: ["v1", "v2"], image: `${version}-${request.role}.qcow2`
    };
  }

  function layerButton(action: string): HTMLButtonElement {
    const button = document.body.querySelector<HTMLButtonElement>(`button[data-action='${action}']`);
    expect(button).not.toBeNull();
    return button!;
  }

  async function clickLayer(action: string): Promise<void> {
    layerButton(action).click();
    await flushPromises();
  }

  async function setLayerField(label: string, value: string): Promise<void> {
    const field = document.body.querySelector<HTMLInputElement | HTMLSelectElement>(`[aria-label='${label}']`);
    expect(field).not.toBeNull();
    field!.value = value;
    field!.dispatchEvent(new Event(field instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
    await flushPromises();
  }

  async function openLayers(): Promise<void> {
    wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await flushPromises();
    await clickLayer("open-layer-workflow");
  }

  beforeEach(() => {
    runtime.layerList.mockReset().mockImplementation(async (request) => layerResult(request));
    runtime.layerPrepare.mockReset().mockImplementation(async (request) => layerResult(request));
    runtime.layerPublish.mockReset();
    runtime.layerReset.mockReset();
    runtime.layerBootPlan.mockReset();
  });

  afterEach(() => {
    wrapper?.unmount();
    wrapper = undefined;
    document.body.innerHTML = "";
    vi.clearAllMocks();
  });

  it("prepares the clicked existing image without a registered layer or a physical target", async () => {
    const discovered = await runtime.discover();
    runtime.discover.mockResolvedValueOnce({ ...discovered, targetDisks: [], systems: [
      ...discovered.systems,
      { ...discovered.systems[0], id: "win-lab", name: "Windows Lab", imagePath: "/tci/systems/win-lab/image.qcow2" }
    ] });
    runtime.layerList.mockResolvedValueOnce({
      ok: true, system_id: "win-lab", role: "guest", versions: [], version: "", image: ""
    });
    wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await flushPromises();
    expect(layerButton("materialize").textContent).toContain("D15");
    await wrapper.findAll("button[data-action='open-layer-workflow']")[1].trigger("click");
    await flushPromises();

    const lab = { ...selection, systemId: "win-lab" };
    expect(runtime.layerList).toHaveBeenCalledWith(lab);
    expect(document.body.textContent).toContain("未初始化");
    expect(runtime.layerPrepare).not.toHaveBeenCalled();

    runtime.layerPrepare.mockResolvedValueOnce({ ok: false, errorCode: "chain-invalid", message: "基础镜像链无效" });
    await clickLayer("layer-prepare");
    expect(document.body.textContent).toContain("基础镜像链无效");
    expect(document.body.textContent).not.toContain("已准备 L2 差分层");

    await clickLayer("layer-prepare");
    expect(runtime.layerPrepare).toHaveBeenLastCalledWith(lab);
    expect(document.body.textContent).toContain("v2-guest.qcow2");
    expect(document.body.textContent).toContain("已准备 L2 差分层（未启动）");
    expect(runtime.layerBootPlan).not.toHaveBeenCalled();
    expect(runtime.materialize).not.toHaveBeenCalled();
    expect(runtime.restoreSnapshot).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("changes version and role locally and shows firmware and takeover checks without starting", async () => {
    runtime.layerBootPlan
      .mockResolvedValueOnce({ ok: true, status: "needs-handoff", ready: false, reason: "未检测到 Windows 启动级存储驱动" })
      .mockResolvedValueOnce({ ok: true, status: "ready", ready: true, reason: "入口及接管条件已核验" });
    await openLayers();
    expect(document.body.textContent).toContain("当前版本（v2）");
    await setLayerField("镜像版本", "v1");
    await setLayerField("分层角色", "user");
    const history = { ...selection, version: "v1", role: "user" };
    expect(runtime.layerList).toHaveBeenLastCalledWith(history);
    expect(document.body.textContent).toContain("v1-user.qcow2");
    expect(runtime.layerBootPlan).not.toHaveBeenCalled();

    await clickLayer("layer-boot-plan");
    expect(runtime.layerBootPlan).toHaveBeenCalledWith(history);
    expect(document.body.textContent).toContain("needs-handoff");
    expect(document.body.textContent).toContain("未检测到 Windows 启动级存储驱动");
    expect(document.body.textContent).toContain("UEFI 固件交接");
    expect(document.body.textContent).toContain("退出 UEFI Boot Services 后接管");
    expect(document.body.textContent).toContain("尚不满足启动条件");
    await setLayerField("分层角色", "guest");
    expect(document.body.textContent).not.toContain("needs-handoff");
    await clickLayer("layer-boot-plan");
    expect(document.body.textContent).toContain("预检通过（未启动）");
    expect(runtime.layerPrepare).not.toHaveBeenCalled();
    expect(runtime.materialize).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("requests fresh administrator authorization to publish and selects the returned new version", async () => {
    const adminSelection = { ...selection, role: "admin", version: "v2" } as const;
    const published = { ...layerResult(adminSelection, "v3"), versions: ["v1", "v2", "v3"] };
    runtime.layerPublish.mockResolvedValueOnce(published);
    runtime.layerList.mockImplementation(async (request) => request.role === "admin" && !request.version && runtime.layerPublish.mock.calls.length
      ? { ...published, image: "" } : layerResult(request));
    await openLayers();
    expect(layerButton("layer-publish").disabled).toBe(true);
    await setLayerField("分层角色", "admin");
    await clickLayer("layer-publish");
    expect(document.body.textContent).toContain("发布新版本");
    await setLayerField("新版本标识", "v3");
    expect(layerButton("submit-layer-write").disabled).toBe(true);
    expect(runtime.layerPublish).not.toHaveBeenCalled();
    await setLayerField("分层管理员密码", "secret");
    expect(runtime.layerPublish).not.toHaveBeenCalled();
    await clickLayer("submit-layer-write");

    expect(runtime.layerPublish.mock.calls).toEqual([[{ ...adminSelection, newVersion: "v3" }, "secret"]]);
    expect(runtime.layerList).toHaveBeenLastCalledWith({ ...selection, role: "admin" });
    expect(document.body.textContent).toContain("当前版本（v3）");
    expect(document.body.querySelector<HTMLSelectElement>("select[aria-label='镜像版本']")?.value).toBe("v3");
    expect(document.body.textContent).toContain("已发布新版本 v3（未启动）");
    expect(runtime.reboot).not.toHaveBeenCalled();
  });

  it("passes the selected version and role for reset, without reporting a cancellation as success", async () => {
    runtime.layerReset.mockResolvedValueOnce({ ok: false, errorCode: "cancelled", message: "已取消重置角色差分层。" });
    await openLayers();
    await setLayerField("镜像版本", "v1");
    await setLayerField("分层角色", "user");
    await clickLayer("layer-reset");
    expect(document.body.textContent).toContain("所选角色差分层的修改将被丢弃");
    await setLayerField("分层管理员密码", "secret");
    expect(runtime.layerReset).not.toHaveBeenCalled();
    await clickLayer("submit-layer-write");

    expect(runtime.layerReset.mock.calls).toEqual([[{ ...selection, version: "v1", role: "user" }, "secret"]]);
    expect(document.body.textContent).toContain("已取消重置角色差分层");
    expect(document.body.textContent).not.toContain("已重置角色差分层");
    expect(runtime.restoreSnapshot).not.toHaveBeenCalled();
    expect(runtime.reboot).not.toHaveBeenCalled();
  });
});
