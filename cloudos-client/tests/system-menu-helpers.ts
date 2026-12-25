import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { expect, vi } from "vitest";
import type { SystemAction } from "../src/features/systems/system-menu";
import { resetAdminAuthState } from "../src/features/auth/useAdminAuth";

export { resetAdminAuthState };

export async function completeAdminLoginIfPrompted(wrapper?: VueWrapper): Promise<void> {
  const scope: Document | HTMLElement = document.body;
  const passwordInput = scope.querySelector<HTMLInputElement>("input[data-admin-password]");
  if (!passwordInput) return;
  if (!window.cloudosMaintenance) (window as { cloudosMaintenance?: unknown }).cloudosMaintenance = {};
  const bridge = window.cloudosMaintenance as unknown as Record<string, unknown>;
  if (typeof bridge.loginAdmin !== "function") {
    bridge.loginAdmin = async (value: string) => value === "OpenTCI@123"
      ? { ok: true, authenticated: true }
      : { ok: false, authenticated: false, message: "管理员密码错误，请重新输入。" };
  }
  if (wrapper) {
    await wrapper.get("input[data-admin-password]").setValue("OpenTCI@123");
    await wrapper.get("[data-admin-submit]").trigger("click");
  } else {
    passwordInput.value = "OpenTCI@123";
    passwordInput.dispatchEvent(new Event("input", { bubbles: true }));
    const submit = scope.querySelector<HTMLButtonElement>("[data-admin-submit]")!;
    submit.click();
  }
  await flushPromises();
  await flushPromises();
}

export async function clickAction(wrapper: VueWrapper, action: string) {
  await wrapper.get(`[data-action="${action}"]`).trigger("click");
  await flushPromises();
}

export async function closeSystemDialog(wrapper: VueWrapper) {
  const close = wrapper.get('[role="dialog"]').get('[data-action="close-system-dialog"], [data-action="merge-cancel"], [data-action="update-mode-cancel"], [data-action="restore-switch-cancel"]');
  await close.trigger("click");
  await flushPromises();
  expect(wrapper.find('[role="dialog"]').exists()).toBe(false);
}

export async function openSystemMenu(wrapper: VueWrapper, key: string) {
  if (wrapper.find('[role="dialog"]').exists()) await closeSystemDialog(wrapper);
  const trigger = wrapper.get(`[data-system-menu="${key}"]`);
  if (trigger.attributes("aria-expanded") !== "true") await trigger.trigger("click");
  await flushPromises();
  return vi.waitFor(() => {
    const id = trigger.attributes("aria-controls");
    expect(trigger.attributes("aria-expanded")).toBe("true");
    const menu = document.body.querySelector<HTMLElement>(`[role="menu"][id="${id}"]`);
    expect(menu, `打开 ${key} 的编辑菜单`).not.toBeNull();
    return menu!;
  }, { interval: 10 });
}

export async function openSystemAction(wrapper: VueWrapper, key: string, action: SystemAction) {
  const menu = await openSystemMenu(wrapper, key);
  const item = menu.querySelector<HTMLElement>(`[data-system-menu-item="${action}"]`);
  expect(item, `${key} 菜单缺少 ${action}：${menu.textContent}`).not.toBeNull();
  expect(item!.getAttribute("aria-disabled")).not.toBe("true");
  item!.click();
  await flushPromises();
  await completeAdminLoginIfPrompted(wrapper);
  await flushPromises();
}
