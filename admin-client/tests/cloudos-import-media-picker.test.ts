import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { CloudOSRuntimeApi } from "../src/cloudos/types";
import { getCloudOSRuntime } from "../src/cloudos/runtime";
import CloudOSBootView from "../src/pages/CloudOSBootView.vue";

const drive = { id: "usb-drive", label: "备份移动硬盘", filesystem: "exfat", sizeBytes: 128_000_000_000 };
const stick = { id: "usb-stick", label: "安装 U 盘", filesystem: "vfat", sizeBytes: 16_000_000_000 };
const emptyDiscovery = { systems: [], snapshots: [], targetDisks: [] };
const success = { ok: true, message: "系统导入成功" };

function list(...devices: (typeof drive)[]) {
  return { ok: true as const, devices };
}

function entry(path: string, kind: "directory" | "image" = "image") {
  return { name: path.split("/").at(-1)!, path, kind, sizeBytes: kind === "image" ? 2_000_000_000 : 0 };
}

function contents(entries: ReturnType<typeof entry>[], truncated = false) {
  return { ok: true as const, entries, truncated };
}

function deferred<Result>() {
  let resolve!: (value: Result) => void;
  const promise = new Promise<Result>((accept) => { resolve = accept; });
  return { promise, resolve };
}

function createRuntime() {
  return {
    ...getCloudOSRuntime(),
    discover: vi.fn<CloudOSRuntimeApi["discover"]>().mockResolvedValue(emptyDiscovery),
    materialize: vi.fn().mockResolvedValue(success),
    restoreSnapshot: vi.fn().mockResolvedValue(success),
    importSystem: vi.fn().mockResolvedValue(success),
    listImportMedia: vi.fn<CloudOSRuntimeApi["listImportMedia"]>().mockResolvedValue(list(drive, stick)),
    browseImportMedia: vi.fn<CloudOSRuntimeApi["browseImportMedia"]>().mockResolvedValue(contents([])),
    importMediaImage: vi.fn<CloudOSRuntimeApi["importMediaImage"]>().mockResolvedValue(success),
    layerList: vi.fn<CloudOSRuntimeApi["layerList"]>(),
    layerPrepare: vi.fn<CloudOSRuntimeApi["layerPrepare"]>(),
    layerPublish: vi.fn<CloudOSRuntimeApi["layerPublish"]>(),
    layerReset: vi.fn<CloudOSRuntimeApi["layerReset"]>(),
    layerBootPlan: vi.fn<CloudOSRuntimeApi["layerBootPlan"]>(),
    collectDiagnostics: vi.fn().mockResolvedValue(success),
    reboot: vi.fn().mockResolvedValue(success),
    shutdown: vi.fn().mockResolvedValue(success)
  } satisfies CloudOSRuntimeApi;
}

function actionButton(action: string): HTMLButtonElement {
  const button = document.body.querySelector<HTMLButtonElement>(`button[data-action="${action}"]`);
  expect(button).not.toBeNull();
  return button!;
}

async function clickAction(action: string): Promise<void> {
  actionButton(action).click();
  await flushPromises();
}

function deviceSelect(): HTMLSelectElement {
  const select = document.body.querySelector<HTMLSelectElement>('select[aria-label="导入卷"]');
  expect(select).not.toBeNull();
  return select!;
}

async function selectDevice(deviceId: string): Promise<void> {
  const select = deviceSelect();
  select.value = deviceId;
  select.dispatchEvent(new Event("change", { bubbles: true }));
  await flushPromises();
}

async function selectEntry(name: string): Promise<void> {
  const button = Array.from(document.body.querySelectorAll<HTMLButtonElement>('button[data-action="select-media-entry"]'))
    .find((candidate) => candidate.textContent?.includes(name));
  expect(button).toBeDefined();
  button!.click();
  await flushPromises();
}

describe("CloudOS removable media import", () => {
  let wrapper: VueWrapper | undefined;

  afterEach(() => {
    wrapper?.unmount();
    wrapper = undefined;
    document.body.innerHTML = "";
  });

  async function openPicker(runtime: ReturnType<typeof createRuntime>): Promise<void> {
    wrapper = mount(CloudOSBootView, { props: { runtime }, attachTo: document.body });
    await flushPromises();
    await clickAction("import-system");
    expect(document.body.textContent).toContain("管理员登录");
    expect(runtime.listImportMedia).not.toHaveBeenCalled();
    const password = document.body.querySelector<HTMLInputElement>('input[type="password"]')!;
    password.value = "admin";
    password.dispatchEvent(new Event("input", { bubbles: true }));
    const login = Array.from(document.body.querySelectorAll("button"))
      .find((button) => button.textContent?.replace(/\s/g, "") === "登录")!;
    login.click();
    await flushPromises();
    expect(document.body.textContent).toContain("本地文件");
    expect(actionButton("open-import-media").textContent).toContain("U 盘 / 移动硬盘");
    await clickAction("open-import-media");
  }

  it("browses a volume and explicitly imports a chosen image before refreshing the systems", async () => {
    const runtime = createRuntime();
    const pendingImport = deferred<typeof success>();
    runtime.browseImportMedia.mockImplementation(async (_device, path) => {
      if (path === "") return contents([entry("备份", "directory")]);
      if (path === "备份") return contents([entry("备份/旧版", "directory"), entry("备份/office.qcow2")], true);
      return contents([entry("备份/旧版/office.qcow")]);
    });
    runtime.importMediaImage.mockReturnValueOnce(pendingImport.promise);
    await openPicker(runtime);
    expect(runtime.browseImportMedia).not.toHaveBeenCalled();
    expect(actionButton("confirm-media-import").disabled).toBe(true);

    await selectDevice(drive.id);
    expect(runtime.browseImportMedia).toHaveBeenLastCalledWith(drive.id, "");
    expect(document.body.textContent).toContain("exfat");
    expect(document.body.textContent).toContain("128 GB");
    await selectEntry("备份");
    expect(document.body.textContent).toContain("列表已截断");
    await selectEntry("旧版");
    expect(runtime.browseImportMedia).toHaveBeenLastCalledWith(drive.id, "备份/旧版");
    await selectEntry("office.qcow");
    await clickAction("media-parent-directory");
    expect(runtime.browseImportMedia).toHaveBeenLastCalledWith(drive.id, "备份");
    expect(actionButton("confirm-media-import").disabled).toBe(true);
    await selectEntry("office.qcow2");
    expect(runtime.importMediaImage).not.toHaveBeenCalled();
    expect(runtime.importSystem).not.toHaveBeenCalled();

    const confirm = actionButton("confirm-media-import");
    confirm.click();
    confirm.click();
    await flushPromises();
    expect(runtime.importMediaImage).toHaveBeenCalledTimes(1);
    expect(runtime.importMediaImage).toHaveBeenCalledWith(drive.id, "备份/office.qcow2");
    expect(deviceSelect().disabled).toBe(true);
    expect(actionButton("refresh-import-media").disabled).toBe(true);
    expect(actionButton("cancel-media-import").disabled).toBe(true);
    expect(document.body.textContent).toContain("正在导入镜像");

    runtime.discover.mockResolvedValueOnce({ ...emptyDiscovery, systems: [
      { id: "office", name: "新导入的系统", osType: "windows", bootMode: "uefi", ready: true }
    ] });
    pendingImport.resolve(success);
    await flushPromises();
    expect(runtime.discover).toHaveBeenCalledTimes(2);
    expect(wrapper?.text()).toContain("新导入的系统");
    expect(wrapper?.text()).toContain("系统导入成功");
    expect(document.body.querySelector('button[data-action="confirm-media-import"]')).toBeNull();
  });

  it("retries a failed scan and finds devices after they are plugged in", async () => {
    const runtime = createRuntime();
    const pendingList = deferred<ReturnType<typeof list>>();
    runtime.listImportMedia.mockRejectedValueOnce(new Error("设备扫描失败"))
      .mockResolvedValueOnce(list()).mockReturnValueOnce(pendingList.promise);
    await openPicker(runtime);
    expect(document.body.textContent).toContain("设备扫描失败");
    await clickAction("retry-import-media");
    expect(document.body.textContent).toContain("未发现 U 盘或移动硬盘");
    await clickAction("refresh-import-media");
    expect(document.body.textContent).toContain("正在扫描设备");
    pendingList.resolve(list(drive));
    await flushPromises();
    expect(deviceSelect().textContent).toContain(drive.label);
  });

  it("retries reading the same directory after a browse error and shows an empty result", async () => {
    const runtime = createRuntime();
    runtime.browseImportMedia.mockResolvedValueOnce(contents([entry("空目录", "directory")]))
      .mockResolvedValueOnce({ ok: false, message: "暂时无法读取目录" });
    await openPicker(runtime);
    await selectDevice(drive.id);
    await selectEntry("空目录");
    expect(document.body.textContent).toContain("暂时无法读取目录");
    expect(actionButton("confirm-media-import").disabled).toBe(true);
    await clickAction("retry-import-media");
    expect(runtime.browseImportMedia).toHaveBeenNthCalledWith(3, drive.id, "空目录");
    expect(document.body.textContent).toContain("当前目录没有可导入的镜像");
  });

  it("requires a fresh selection and confirmation after a failed import", async () => {
    const runtime = createRuntime();
    runtime.browseImportMedia.mockResolvedValue(contents([entry("office.qcow2")]));
    runtime.importMediaImage.mockResolvedValueOnce({ ok: false, message: "镜像导入失败" });
    await openPicker(runtime);
    await selectDevice(drive.id);
    await selectEntry("office.qcow2");
    await clickAction("confirm-media-import");
    expect(document.body.textContent).toContain("镜像导入失败");
    expect(runtime.discover).toHaveBeenCalledTimes(1);
    await clickAction("retry-import-media");
    expect(actionButton("confirm-media-import").disabled).toBe(true);
    expect(runtime.importMediaImage).toHaveBeenCalledTimes(1);
    await selectEntry("office.qcow2");
    await clickAction("confirm-media-import");
    expect(runtime.importMediaImage).toHaveBeenCalledTimes(2);
  });

  it("cannot submit an old path and ignores a late directory response after navigation", async () => {
    const runtime = createRuntime();
    const previousDirectory = deferred<ReturnType<typeof contents>>();
    runtime.browseImportMedia.mockImplementation(async (_device, path) => {
      if (path === "") return contents([entry("旧目录", "directory"), entry("新目录", "directory"), entry("根镜像.qcow2")]);
      if (path === "旧目录") return previousDirectory.promise;
      return contents([entry("新目录/新镜像.qcow2")]);
    });
    await openPicker(runtime);
    await selectDevice(drive.id);
    await selectEntry("根镜像.qcow2");
    await selectEntry("旧目录");
    expect(document.body.textContent).toContain("正在读取目录");
    expect(actionButton("confirm-media-import").disabled).toBe(true);
    await clickAction("confirm-media-import");
    await clickAction("media-parent-directory");
    await selectEntry("新目录");
    await selectEntry("新镜像.qcow2");
    previousDirectory.resolve(contents([entry("旧目录/过期镜像.qcow2")]));
    await flushPromises();
    expect(document.body.textContent).not.toContain("过期镜像.qcow2");
    expect(runtime.importMediaImage).not.toHaveBeenCalled();
    await clickAction("confirm-media-import");
    expect(runtime.importMediaImage).toHaveBeenCalledTimes(1);
    expect(runtime.importMediaImage).toHaveBeenCalledWith(drive.id, "新目录/新镜像.qcow2");
  });

  it("ignores the previous volume and clears the selection when a refresh detects removal", async () => {
    const runtime = createRuntime();
    const previousVolume = deferred<ReturnType<typeof contents>>();
    runtime.browseImportMedia.mockReturnValueOnce(previousVolume.promise)
      .mockResolvedValueOnce(contents([entry("新卷镜像.qcow2")]));
    runtime.listImportMedia.mockResolvedValueOnce(list(drive, stick)).mockResolvedValueOnce(list(drive));
    await openPicker(runtime);
    await selectDevice(drive.id);
    await selectDevice(stick.id);
    previousVolume.resolve(contents([entry("旧卷镜像.qcow2")]));
    await flushPromises();
    expect(document.body.textContent).not.toContain("旧卷镜像.qcow2");
    await selectEntry("新卷镜像.qcow2");
    await clickAction("refresh-import-media");
    expect(document.body.textContent).toContain("设备已断开");
    expect(deviceSelect().value).toBe("");
    expect(actionButton("confirm-media-import").disabled).toBe(true);
    await clickAction("confirm-media-import");
    expect(runtime.importMediaImage).not.toHaveBeenCalled();
  });

  it("refreshes the device list to recover when a volume is unplugged during browsing", async () => {
    const runtime = createRuntime();
    runtime.browseImportMedia.mockResolvedValueOnce({ ok: false, errorCode: "import-media-device-unavailable", message: "无法访问所选卷" });
    runtime.listImportMedia.mockResolvedValueOnce(list(drive)).mockResolvedValueOnce(list(stick));
    await openPicker(runtime);
    await selectDevice(drive.id);
    expect(document.body.textContent).toContain("设备已断开");
    expect(deviceSelect().value).toBe("");
    await clickAction("retry-import-media");
    expect(deviceSelect().textContent).toContain(stick.label);
    expect(runtime.browseImportMedia).toHaveBeenCalledTimes(1);
  });

  it("ignores a device scan from a closed picker after opening another picker", async () => {
    const runtime = createRuntime();
    const previousList = deferred<ReturnType<typeof list>>();
    runtime.listImportMedia.mockReturnValueOnce(previousList.promise).mockResolvedValueOnce(list(stick));
    await openPicker(runtime);
    await clickAction("cancel-media-import");
    expect(document.body.querySelector('button[data-action="confirm-media-import"]')).toBeNull();
    await clickAction("import-system");
    await clickAction("open-import-media");
    previousList.resolve(list(drive));
    await flushPromises();
    expect(deviceSelect().textContent).toContain(stick.label);
    expect(deviceSelect().textContent).not.toContain(drive.label);
  });
});
