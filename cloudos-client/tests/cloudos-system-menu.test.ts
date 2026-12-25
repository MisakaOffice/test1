import { enableAutoUnmount, mount } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import SystemCard from "../src/features/systems/SystemCard.vue";
import { actionLabels, systemMenu, type SystemAction, type SystemCardModel } from "../src/features/systems/system-menu";

enableAutoUnmount(afterEach);
afterEach(() => vi.useRealTimers());

describe("systemMenu", () => {
  it.each<[string, SystemAction[]]>([
    ["主系统", ["info", "boot", "snapshots", "images", "export", "import", "storage", "rename", "merge", "update-mode"]],
    ["Linux P3", ["info", "boot", "snapshots", "datadisk", "images", "export", "incremental", "rename", "delete", "merge", "update-mode"]],
    ["导入 Windows", ["info", "boot", "snapshots", "datadisk", "deploy", "rename", "delete"]],
    ["其他登记系统", ["info", "rename"]]
  ])("orders only the supplied actions for %s", (_, keys) => {
    const available = Object.fromEntries([...keys].reverse().map(key => [key, true]));
    expect(systemMenu(available).map(item => item.key)).toEqual(keys);
  });

  it("hides missing and false capabilities and disables every string reason", () => {
    expect(systemMenu({})).toEqual([]);
    expect(systemMenu({ info: false, boot: undefined })).toEqual([]);
    const items = systemMenu({ info: true, delete: "请先解除保护", merge: "" });
    expect(items).toMatchObject([
      { key: "info", label: "查看信息", disabled: false },
      { key: "delete", label: "删除系统", disabled: true, reason: "请先解除保护" },
      { key: "merge", disabled: true }
    ]);
  });

  it("keeps snapshot and draft labels local to each call", () => {
    const capabilities = { snapshots: true, "update-mode": true };
    const labels = { snapshots: "快照管理", "update-mode": "继续映像更新模式" };
    expect(systemMenu(capabilities, labels).map(item => item.label)).toEqual(["快照管理", "继续映像更新模式"]);
    expect(systemMenu(capabilities).map(item => item.label)).toEqual(["还原点", "进入映像更新模式"]);
    expect(actionLabels.images).toBe("网络同传");
    expect(actionLabels.incremental).toBe("从移动盘增量更新");
  });
});

const linux: SystemCardModel = {
  value: "linux-p3:shared", name: "办公", osType: "Linux", version: "V1 r3", imported: true, source: "linux-p3"
};

function mountCard(card = linux, items = systemMenu({ info: true }), selected = false) {
  return mount(SystemCard, {
    attachTo: document.body,
    props: { card, items, locked: false, canStart: true, loading: false, selected }
  });
}

function menuItem(key: SystemAction) {
  return document.querySelector<HTMLElement>(`[data-system-menu-item="${key}"]`);
}

describe("SystemCard", () => {
  it("keeps the full name and version available when the card truncates them", () => {
    const name = "Ubuntu 24.04 教学机房多媒体软件与开发工具完整环境";
    const version = "V1 r12345678901234567890";
    const wrapper = mountCard({ ...linux, name, version });
    expect(wrapper.get(".system-name").attributes("title")).toBe(name);
    expect(wrapper.get(".system-tags .ant-tag:last-child[title]").attributes("title")).toBe(version);
  });

  it.each([
    ["Ubuntu 24.04", "V1 r3", "Ubuntu"],
    ["教学机_deBIan12", "V0", "Debian"],
    ["深度操作系统", "V1 r2", "Deepin"],
    ["图形工作站", "Arch Linux", "Arch Linux"],
    ["办公", "V0", "Linux"],
    ["Research", "V1", "Linux"]
  ])("shows a local Linux icon for %s", (name, version, expected) => {
    const wrapper = mountCard({ ...linux, name, version });
    const icon = wrapper.get('.system-icon svg[role="img"]');
    expect(icon.attributes("aria-label")).toBe(expected);
    expect(icon.get("path").attributes("d")).toMatch(/^M/);
    expect(wrapper.get(".system-tags").text()).toBe(`Linux${version}`);
  });

  it("updates the icon after renaming without overriding Windows by name", async () => {
    const wrapper = mountCard({ ...linux, name: "Ubuntu" });
    const ubuntuPath = wrapper.get(".system-icon path").attributes("d");
    await wrapper.setProps({ card: { ...linux, name: "Debian" } });
    expect(wrapper.get(".system-icon path").attributes("d")).not.toBe(ubuntuPath);
    await wrapper.setProps({ card: { value: "win", name: "Debian", osType: "windows", imported: false } });
    expect(wrapper.find(".system-icon .anticon-windows").exists()).toBe(true);
  });

  it("keeps the card passive and emits only start from the start button", async () => {
    const wrapper = mountCard();
    await wrapper.get('[data-system-card="linux-p3:shared"]').trigger("click");
    expect(wrapper.get(".system-name").text()).toBe("办公");
    expect(wrapper.get(".system-tags").text()).toBe("LinuxV1 r3");
    expect(wrapper.text()).not.toContain("已导入");
    expect(wrapper.emitted("start")).toBeUndefined();
    const start = wrapper.get('[data-system-start="linux-p3:shared"]');
    expect(start.text()).toBe("启动系统");
    await start.trigger("click");
    expect(wrapper.emitted("start")).toEqual([[]]);
    expect(wrapper.emitted("menuOpen")).toBeUndefined();
    expect(wrapper.emitted("action")).toBeUndefined();
  });

  it("emits select when the card body is clicked without starting or opening its menu", async () => {
    const wrapper = mountCard(linux, systemMenu({ info: true }), true);
    expect(wrapper.get("[data-system-card]").classes()).toContain("is-selected");
    expect(wrapper.find(".system-selected-check").exists()).toBe(true);
    await wrapper.get(".system-name").trigger("click");
    expect(wrapper.emitted("select")).toEqual([[]]);
    expect(wrapper.emitted("start")).toBeUndefined();
    expect(wrapper.emitted("menuOpen")).toBeUndefined();
    await wrapper.get("[data-system-menu]").trigger("click");
    expect(wrapper.emitted("select")).toEqual([[]]);
  });

  it("shows a disabled start reason and can receive capabilities after opening an empty menu", async () => {
    const wrapper = mountCard(linux, []);
    await wrapper.setProps({ canStart: false, startReason: "请先部署独立引导" });
    const start = wrapper.get<HTMLButtonElement>("[data-system-start]");
    expect(start.element.disabled).toBe(true);
    expect(start.text()).toBe("启动系统");
    expect(wrapper.text()).toContain("请先部署独立引导");
    start.element.click();
    expect(wrapper.emitted("start")).toBeUndefined();
    await wrapper.get("[data-system-menu]").trigger("click");
    expect(wrapper.emitted("menuOpen")).toEqual([[]]);
    await vi.waitFor(() => expect(document.querySelector('[role="menu"] [aria-disabled="true"]')?.textContent).toContain("暂无可用操作"));
    await wrapper.setProps({ items: systemMenu({ datadisk: true }) });
    await vi.waitFor(() => expect(menuItem("datadisk")?.textContent).toContain("个人数据盘"));
    menuItem("datadisk")!.click();
    expect(wrapper.emitted("action")).toEqual([["datadisk"]]);
    expect(wrapper.emitted("menuOpen")).toHaveLength(1);
  });

  it("updates the real dropdown in place and routes clicks to the right same-name card", async () => {
    const windows = mountCard({ value: "pool:shared", name: linux.name, osType: "windows", imported: true });
    const wrapper = mountCard();
    const edit = wrapper.get<HTMLButtonElement>('[data-system-menu="linux-p3:shared"]');
    await edit.trigger("click");
    await vi.waitFor(() => expect(menuItem("info")).toBeTruthy());
    await wrapper.setProps({ items: systemMenu({ info: true, images: true, delete: "请先解除保护", "update-mode": true }) });
    const menu = menuItem("info")!.closest('[role="menu"]')!;
    expect(menu.querySelectorAll('[role="separator"]')).toHaveLength(3);
    expect(menu.querySelectorAll("[data-system-menu-item] svg")).toHaveLength(4);
    expect(menuItem("delete")?.textContent).toContain("请先解除保护");
    expect(menuItem("delete")?.getAttribute("aria-disabled")).toBe("true");
    menuItem("delete")!.click();
    expect(wrapper.emitted("action")).toBeUndefined();
    menuItem("images")!.click();
    expect(wrapper.emitted("action")).toEqual([["images"]]);
    expect(document.activeElement).toBe(edit.element);
    expect(windows.emitted("action")).toBeUndefined();
    expect(windows.emitted("menuOpen")).toBeUndefined();
  });

  it("waits for the dropdown to be displayed before focusing the first enabled item", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const wrapper = mountCard(linux, systemMenu({ info: "读取中", boot: true }));
    await wrapper.get("[data-system-menu]").trigger("click");
    await new Promise(requestAnimationFrame);
    const boot = menuItem("boot")!;
    expect(boot.closest<HTMLElement>(".ant-dropdown")?.style.display).toBe("none");
    expect(document.activeElement === boot).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    await new Promise(requestAnimationFrame);
    expect(document.activeElement).toBe(boot);
  });

  it("skips disabled actions with the keyboard and returns focus on Escape", async () => {
    const wrapper = mountCard(linux, systemMenu({ info: true, boot: "正在检查", rename: true }));
    const edit = wrapper.get<HTMLButtonElement>("[data-system-menu]");
    await edit.trigger("click");
    await vi.waitFor(() => expect(document.activeElement).toBe(menuItem("info")));
    menuItem("info")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    expect(document.activeElement).toBe(menuItem("rename"));
    menuItem("rename")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    expect(document.activeElement).toBe(edit.element);
    await vi.waitFor(() => expect(edit.attributes("aria-expanded")).toBe("false"));
    expect(wrapper.emitted("action")).toBeUndefined();
  });

  it("blocks repeated starts while loading and closes an open menu when locked", async () => {
    const wrapper = mountCard();
    const edit = wrapper.get<HTMLButtonElement>("[data-system-menu]");
    const start = wrapper.get<HTMLButtonElement>("[data-system-start]");
    await wrapper.setProps({ loading: true });
    start.element.click();
    expect(wrapper.emitted("start")).toBeUndefined();
    await wrapper.setProps({ loading: false });
    await edit.trigger("click");
    await vi.waitFor(() => expect(menuItem("info")).toBeTruthy());
    await wrapper.setProps({ locked: true, canStart: false });
    expect(wrapper.text()).not.toContain("此系统暂不支持启动");
    expect(edit.element.disabled).toBe(true);
    expect(start.element.disabled).toBe(true);
    expect(edit.attributes("aria-expanded")).toBe("false");
    edit.element.click();
    expect(wrapper.emitted("menuOpen")).toHaveLength(1);
    expect(wrapper.emitted("action")).toBeUndefined();
  });
});
