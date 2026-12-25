import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import SimpleDesktop from "../src/app/SimpleDesktop.vue";
import { getCloudOSRuntime } from "../src/adapters/runtime";
import type { CloudOSRuntimeApi, CloudOSSystem } from "../src/contracts/types";
import { resetAdminAuthState, setAdminAuthenticatedForTest } from "../src/features/auth/useAdminAuth";

const office: CloudOSSystem = {
  id: "office",
  name: "办公 Windows 11",
  osType: "windows",
  bootMode: "uefi",
  version: "专业版 64 位",
  ready: true
};

function makeRuntime(systems = [office]) {
  return {
    ...getCloudOSRuntime(),
    uiMode: "boot-selector" as const,
    discover: vi.fn(async () => ({
      systems,
      snapshots: [],
      targetDisks: []
    })),
    desktopStatus: vi.fn(async (systemId: string) => ({
      ok: true as const, systemId, mode: "keep" as const, baseline: "", snapshots: [], ready: true, canSnapshot: true
    })),
    desktopStart: vi.fn(async (systemId: string) => ({
      ok: true as const, systemId, mode: "keep" as const, baseline: "", snapshots: [], ready: true, canSnapshot: true
    })),
    reboot: vi.fn(async () => ({ ok: true, message: "正在重启" })),
    shutdown: vi.fn(async () => ({ ok: true, message: "正在关机" }))
  };
}

async function mountSelector(runtime = makeRuntime(), extra: Record<string, unknown> = {}) {
  vi.stubGlobal("cloudos", runtime);
  vi.stubGlobal("cloudosMaintenance", {
    request: vi.fn(async (operation: string) => operation === "status"
      ? { ok: true, data: { environment: "installed", capabilities: ["default-boot-status"] } }
      : { ok: true, data: {} })
  });
  const wrapper = mount(SimpleDesktop, {
    attachTo: document.body,
    props: { runtime, canAdd: true, ...extra }
  });
  await flushPromises();
  return wrapper;
}

function dialogConfirmButton(text: string): HTMLButtonElement {
  const dialogs = Array.from(document.body.querySelectorAll<HTMLElement>('[role="dialog"]'));
  const dialog = dialogs.find(item => item.textContent?.includes(text));
  const button = dialog?.querySelector<HTMLButtonElement>('[data-selector-action="confirm-power"]');
  if (!button) throw new Error(`未找到确认按钮：${text}`);
  return button;
}

enableAutoUnmount(afterEach);
afterEach(() => {
  resetAdminAuthState();
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

describe("system selector reference layout", () => {
  it("renders brand header, prompt, count and bottom action bar", async () => {
    const wrapper = await mountSelector();
    expect(wrapper.get(".selector-brand").text()).toContain("云桌面系统");
    expect(wrapper.get(".selector-hint").text()).toContain("按 Enter 键或点击启动按钮进入");
    expect(wrapper.get("h1").text()).toBe("启动桌面");
    expect(wrapper.get(".selector-count").text()).toContain("共 1 个镜像");
    for (const key of ["start", "reboot", "settings", "shutdown"]) {
      expect(wrapper.find(`[data-selector-action="${key}"]`).exists()).toBe(true);
    }
    expect(wrapper.find('[data-action="add-system-home"]').exists()).toBe(true);
  });

  it("highlights a clicked card without starting it and boots the highlighted card from the dock", async () => {
    const runtime = makeRuntime([office, { ...office, id: "lab", name: "实验 Ubuntu", osType: "linux", version: "24.04" }]);
    const wrapper = await mountSelector(runtime, { p3Start: false });
    const labCard = wrapper.get('[data-system-card="lab"]');
    await labCard.trigger("click");
    expect(labCard.classes()).toContain("is-selected");
    expect(runtime.desktopStart).not.toHaveBeenCalled();

    const startButton = wrapper.get<HTMLButtonElement>('[data-selector-action="start"]');
    expect(startButton.element.disabled).toBe(true);
    await wrapper.get('[data-system-card="office"]').trigger("click");
    await flushPromises();
    expect(startButton.element.disabled).toBe(false);
    await startButton.trigger("click");
    await flushPromises();
    expect(runtime.desktopStart).toHaveBeenCalledWith("office");
  });

  it("starts the selected system on Enter unless a dialog or menu is open", async () => {
    const runtime = makeRuntime();
    const wrapper = await mountSelector(runtime);
    await wrapper.get('[data-system-card="office"]').trigger("click");
    await flushPromises();

    await wrapper.get("[data-system-menu]").trigger("click");
    await flushPromises();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    await flushPromises();
    expect(runtime.desktopStart).not.toHaveBeenCalled();
    await wrapper.get("[data-system-menu]").trigger("keydown", { key: "Escape" });
    await flushPromises();

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    await flushPromises();
    expect(runtime.desktopStart).toHaveBeenCalledTimes(1);
  });

  it("confirms reboot and shutdown, reports runtime refusals and handles exceptions", async () => {
    setAdminAuthenticatedForTest(true);
    const runtime = makeRuntime();
  runtime.reboot.mockResolvedValueOnce({ ok: false, errorCode: "boot-next-not-armed", message: "没有有效的一次性启动确认" } as Awaited<ReturnType<CloudOSRuntimeApi["reboot"]>>);
    const wrapper = await mountSelector(runtime);

    await wrapper.get('[data-selector-action="reboot"]').trigger("click");
    expect(runtime.reboot).not.toHaveBeenCalled();
    dialogConfirmButton("确认重启").click();
    await flushPromises();
    expect(runtime.reboot).toHaveBeenCalledTimes(1);
    expect(wrapper.get(".selector-power-error").text()).toContain("没有有效的一次性启动确认");

    await wrapper.get('[data-selector-action="shutdown"]').trigger("click");
    expect(runtime.shutdown).not.toHaveBeenCalled();
    dialogConfirmButton("确认关机").click();
    await flushPromises();
    expect(runtime.shutdown).toHaveBeenCalledTimes(1);
    expect(wrapper.find(".selector-power-error").exists()).toBe(false);

    runtime.shutdown.mockRejectedValueOnce(new Error("维护服务无响应"));
    await wrapper.get('[data-selector-action="shutdown"]').trigger("click");
    dialogConfirmButton("确认关机").click();
    await flushPromises();
    expect(wrapper.get(".selector-power-error").text()).toContain("维护服务无响应");
  });

  it("routes 镜像信息, 更多操作, 设置 and 更多镜像 through existing flows", async () => {
    setAdminAuthenticatedForTest(true);
    const wrapper = await mountSelector(makeRuntime());
    await wrapper.get('[data-system-card="office"]').trigger("click");
    await flushPromises();

    await wrapper.get('[data-selector-action="info"]').trigger("click");
    await flushPromises();
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true);
    expect(wrapper.text()).toContain("办公 Windows 11");

    const moreTrigger = wrapper.get('[data-selector-more]');
    await moreTrigger.trigger("click");
    await vi.waitFor(() => expect(document.body.querySelector('[data-selector-more-menu] [role="menuitem"], [data-selector-more-menu] .ant-dropdown-menu-item')).toBeTruthy());
    expect(document.body.textContent).toContain("切换还原");
  });

  it("requires admin login for settings and management actions while leaving start public", async () => {
    const loginAdmin = vi.fn(async (password: string) => {
      if (password !== "OpenTCI@123") return { ok: false, authenticated: false, message: "管理员密码错误，请重新输入。" };
      return { ok: true, authenticated: true };
    });
    const request = vi.fn(async (op: string) => {
      if (op === "status") return { ok: true, data: { environment: "installed", capabilities: ["default-boot-status"] } };
      if (op === "default-boot-status") return { ok: true, data: { configured: false } };
      return { ok: true, data: {} };
    });
    const runtime = makeRuntime();
    vi.stubGlobal("cloudos", runtime);
    vi.stubGlobal("cloudosMaintenance", { request, loginAdmin });
    const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: { runtime, canAdd: true } });
    await flushPromises();

    await wrapper.get('[data-selector-action="settings"]').trigger("click");
    expect(wrapper.get(".admin-login-dialog").text()).toContain("管理员登录");
    expect(document.querySelector(".default-boot-dialog")).toBeNull();

    await wrapper.get("input[data-admin-password]").setValue("bad-password");
    await wrapper.get("[data-admin-submit]").trigger("click");
    await flushPromises();
    expect(wrapper.get(".admin-login-error").text()).toContain("密码错误");
    expect(document.querySelector(".default-boot-dialog")).toBeNull();

    await wrapper.get("input[data-admin-password]").setValue("OpenTCI@123");
    await wrapper.get("[data-admin-submit]").trigger("click");
    await flushPromises();
    expect(loginAdmin).toHaveBeenLastCalledWith("OpenTCI@123");
    expect(document.querySelector(".default-boot-dialog")).not.toBeNull();

    const closeBtn = document.querySelector<HTMLButtonElement>(".default-boot-dialog .ant-modal-close");
    closeBtn?.click();
    await flushPromises();
    await wrapper.get('[data-system-start="office"]').trigger("click");
    await flushPromises();
    expect(loginAdmin).toHaveBeenCalledTimes(2);
  });

  it("requires admin login before reboot confirmation and runtime reboot", async () => {
    resetAdminAuthState();
    const loginAdmin = vi.fn(async () => ({ ok: true, authenticated: true }));
    const runtime = makeRuntime();
    vi.stubGlobal("cloudos", runtime);
    vi.stubGlobal("cloudosMaintenance", { request: vi.fn(async () => ({ ok: true, data: {} })), loginAdmin });
    const wrapper = mount(SimpleDesktop, { attachTo: document.body, props: { runtime } });
    await flushPromises();

    await wrapper.get('[data-selector-action="reboot"]').trigger("click");
    expect(wrapper.find('[data-selector-action="confirm-power"]').exists()).toBe(false);
    await wrapper.get("input[data-admin-password]").setValue("OpenTCI@123");
    await wrapper.get("[data-admin-submit]").trigger("click");
    await flushPromises();

    dialogConfirmButton("确认重启").click();
    await flushPromises();
    expect(runtime.reboot).toHaveBeenCalledOnce();
  });
});
