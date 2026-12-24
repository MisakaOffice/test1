import { enableAutoUnmount, flushPromises, mount } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import pkg from "../package.json";
import CloudOSBootApp from "../src/app/CloudOSBootApp.vue";
import AboutDialog from "../src/features/about/AboutDialog.vue";
import { isDeveloperURL } from "../src/contracts/about";

enableAutoUnmount(afterEach);
afterEach(() => {
  document.body.replaceChildren();
  delete window.cloudos;
  delete window.cloudosMaintenance;
  vi.unstubAllGlobals();
});

describe("OpenTCI About pages", () => {
  it("allows only the two developer profile URLs", () => {
    expect(isDeveloperURL("https://github.com/JiuXIa2025")).toBe(true);
    expect(isDeveloperURL("https://github.com/MatrixClass")).toBe(true);
    expect(isDeveloperURL("https://github.com/Other")).toBe(false);
    expect(isDeveloperURL("https://github.com/JiuXIa2025/repos")).toBe(false);
    expect(isDeveloperURL(1)).toBe(false);
    expect(isDeveloperURL(undefined)).toBe(false);
  });

  it("renders CloudOS version, placeholder update button, and developer links", async () => {
    const openDeveloper = vi.fn(async () => ({ ok: true }));
    const request = vi.fn(async () => ({ ok: true, data: { environment: "installed", capabilities: [] } }));
    vi.stubGlobal("cloudosMaintenance", { request, openDeveloper });

    const wrapper = mount(CloudOSBootApp, { attachTo: document.body });
    await flushPromises();
    const entry = wrapper.find(".about-entry-link");
    expect(entry.exists()).toBe(true);
    await entry.trigger("click");
    await flushPromises();

    const panel = wrapper.find('[data-testid="about-panel"]');
    expect(panel.exists()).toBe(true);
    expect(wrapper.find('[data-testid="cloudos-version"]').text()).toBe(`v${pkg.version}`);

    const updateButton = wrapper.find('[data-action="cloudos-check-update"]');
    expect(updateButton.exists()).toBe(true);
    expect(updateButton.text()).toContain("检查更新");
    const callsBefore = request.mock.calls.length;
    await updateButton.trigger("click");
    await flushPromises();
    expect(openDeveloper).not.toHaveBeenCalled();
    expect(request.mock.calls.length).toBe(callsBefore); // 检查更新按钮不触发任何维护请求

    const jiu = wrapper.find('[data-developer="JiuXIa2025"]');
    const team = wrapper.find('[data-developer="MatrixClassTeam"]');
    expect(jiu.text()).toBe("JiuXIa2025");
    expect(team.text()).toBe("MatrixClassTeam");
    expect(panel.text()).toContain("JiuXIa2025 and MatrixClassTeam");

    await jiu.trigger("click");
    await team.trigger("click");
    expect(openDeveloper).toHaveBeenNthCalledWith(1, "https://github.com/JiuXIa2025");
    expect(openDeveloper).toHaveBeenNthCalledWith(2, "https://github.com/MatrixClass");
    wrapper.unmount();
  });

  it("falls back to window.open outside Electron when clicking developer links", async () => {
    vi.stubGlobal("cloudosMaintenance", undefined);
    const openSpy = vi.fn(() => null);
    vi.stubGlobal("open", openSpy);
    const wrapper = mount(AboutDialog, { props: { open: true }, attachTo: document.body });

    await wrapper.get('[data-developer="JiuXIa2025"]').trigger("click");
    await flushPromises();
    expect(openSpy).toHaveBeenCalledWith("https://github.com/JiuXIa2025", "_blank", "noopener,noreferrer");
  });
});
