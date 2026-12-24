import { enableAutoUnmount, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";
import RestoreModePanel from "../src/features/restore/RestoreModePanel.vue";
import RestorePointsPanel from "../src/features/restore/RestorePointsPanel.vue";
import ImageUpdatePanel from "../src/features/images/ImageUpdatePanel.vue";
import ImageMergePanel from "../src/features/images/ImageMergePanel.vue";
import InstanceStartPanel from "../src/features/boot/InstanceStartPanel.vue";

enableAutoUnmount(afterEach);

function button(wrapper: VueWrapper, action: string) {
  return wrapper.get<HTMLButtonElement>(`button[data-action="${action}"]`);
}

describe("RestoreModePanel", () => {
  it("leaves mode changes to the parent and renders its working-layer controls", async () => {
    const wrapper = mount(RestoreModePanel, {
      props: { mode: "restore", hint: "仅本次启动" },
      slots: { default: "处理工作层" }
    });
    expect(wrapper.get('[aria-label="启动模式"]').findAll("button")).toHaveLength(2);
    expect(wrapper.text()).toContain("仅本次启动");
    expect(wrapper.text()).toContain("处理工作层");
    const keep = button(wrapper, "mode-keep");
    const restore = button(wrapper, "mode-restore");
    expect(restore.attributes("aria-pressed")).toBe("true");
    await keep.trigger("click");
    expect(keep.attributes("aria-pressed")).toBe("false");
    await wrapper.setProps({ mode: "persist" });
    expect(keep.attributes("aria-pressed")).toBe("true");
    await restore.trigger("click");
    expect(wrapper.emitted("select")).toEqual([["persist"], ["restore"]]);
  });

  it("honors individual permissions and the shared lock", async () => {
    const wrapper = mount(RestoreModePanel, { props: { mode: "restore", hint: "", canKeep: false } });
    expect(button(wrapper, "mode-keep").element.disabled).toBe(true);
    expect(button(wrapper, "mode-restore").element.disabled).toBe(false);
    await wrapper.setProps({ mode: "persist", canKeep: true, canRestore: false });
    expect(button(wrapper, "mode-restore").element.disabled).toBe(true);
    await wrapper.setProps({ disabled: true, canRestore: true });
    expect(button(wrapper, "mode-keep").element.disabled).toBe(true);
    expect(button(wrapper, "mode-restore").element.disabled).toBe(true);
  });
});

describe("RestorePointsPanel", () => {
  it("shows the published revision and only requests a new default on confirmation", async () => {
    const wrapper = mount(RestorePointsPanel, {
      props: { current: "V1", hasV1: true, revision: 3, releaseId: "release-3", hint: "存在草稿" }
    });
    const points = wrapper.get('[aria-label="已发布还原点"]');
    expect(points.text()).toContain("V0 · 根还原点");
    expect(points.text()).toContain("不可变");
    expect(points.text()).toContain("V1 r3 · 最新已发布更新");
    expect(points.text()).toContain("release-3");
    expect(wrapper.text()).toContain("两槽还原点");
    expect(wrapper.text()).toContain("存在草稿");
    const confirm = button(wrapper, "image-switch-slot");
    expect(confirm.element.disabled).toBe(true);
    await points.get('[data-image-slot="V0"] input').setValue(true);
    expect(points.get('[data-image-slot="V1"]').text()).toContain("默认启动");
    expect(wrapper.emitted("select")).toBeUndefined();
    expect(confirm.text()).toContain("切换默认启动到 V0");
    await confirm.trigger("click");
    await wrapper.setProps({ current: "V0" });
    expect(confirm.element.disabled).toBe(true);
    await points.get('[data-image-slot="V1"] input').setValue(true);
    await confirm.trigger("click");
    expect(wrapper.emitted("select")).toEqual([["V0"], ["V1"]]);
  });

  it("drops stale choices and never invents an unpublished slot or revision", async () => {
    const wrapper = mount(RestorePointsPanel, { props: { current: "V0", hasV1: true } });
    expect(wrapper.text()).not.toContain("V1 r");
    await wrapper.get('[data-image-slot="V1"] input').setValue(true);
    await wrapper.setProps({ hasV1: false, revision: 3, releaseId: "stale" });
    expect(wrapper.find('[data-image-slot="V1"]').exists()).toBe(false);
    expect(wrapper.text()).not.toContain("stale");
    expect(button(wrapper, "image-switch-slot").element.disabled).toBe(true);
    await wrapper.setProps({ hasV1: true });
    expect(wrapper.get<HTMLInputElement>('[data-image-slot="V0"] input').element.checked).toBe(true);
  });

  it.each(["disabled", "busy"])("locks selection and confirmation when %s", async lock => {
    const wrapper = mount(RestorePointsPanel, { props: { current: "V0", hasV1: true } });
    await wrapper.get('[data-image-slot="V1"] input').setValue(true);
    await wrapper.setProps({ [lock]: true });
    expect(wrapper.get<HTMLInputElement>('[data-image-slot="V0"] input').element.disabled).toBe(true);
    expect(button(wrapper, "image-switch-slot").element.disabled).toBe(true);
  });
});

describe("ImageUpdatePanel", () => {
  it("distinguishes entering from resuming and allows cancellation when unavailable", async () => {
    const wrapper = mount(ImageUpdatePanel, { props: { description: "基于当前还原点创建更新草稿", disabled: true, resume: false } });
    expect(wrapper.text()).toContain("基于当前还原点创建更新草稿");
    const confirm = button(wrapper, "update-mode-confirm");
    const cancel = button(wrapper, "update-mode-cancel");
    expect(confirm.text()).toContain("进入");
    expect(confirm.element.disabled).toBe(true);
    await cancel.trigger("click");
    expect(wrapper.emitted("cancel")).toEqual([[]]);
    expect(wrapper.emitted("confirm")).toBeUndefined();
    await wrapper.setProps({ resume: true, disabled: false, description: "继续现有的更新草稿" });
    expect(confirm.text()).toContain("继续");
    await confirm.trigger("click");
    expect(wrapper.emitted("confirm")).toEqual([[]]);
    await wrapper.setProps({ busy: true });
    expect(confirm.element.disabled).toBe(true);
    expect(cancel.element.disabled).toBe(true);
  });
});

describe("ImageMergePanel", () => {
  const versions = { before: "V1 r3", after: "V1 r4", discard: "保持 V1 r3，草稿内容丢弃" };
  const props = { versions, canMerge: true, canDiscard: true, hint: "合并将发布新还原点" };

  it("shows the version comparison and keeps merge separate from discard", async () => {
    const wrapper = mount(ImageMergePanel, { props });
    for (const text of [props.hint, versions.before, versions.after, versions.discard]) expect(wrapper.text()).toContain(text);
    await button(wrapper, "merge-confirm").trigger("click");
    expect(wrapper.emitted("confirm")).toEqual([[]]);
    expect(wrapper.emitted("discard")).toBeUndefined();
  });

  it("requires a separate inline confirmation and never discards on cancel", async () => {
    const wrapper = mount(ImageMergePanel, { props });
    expect(wrapper.find('[data-action="merge-discard-confirm"]').exists()).toBe(false);
    await button(wrapper, "merge-discard").trigger("click");
    expect(wrapper.find(".ant-modal").exists()).toBe(false);
    expect(wrapper.get('[role="alert"]').text()).toContain(versions.discard);
    await button(wrapper, "merge-cancel").trigger("click");
    expect(wrapper.emitted("cancel")).toEqual([[]]);
    expect(wrapper.emitted("discard")).toBeUndefined();
    await button(wrapper, "merge-discard").trigger("click");
    await button(wrapper, "merge-discard-confirm").trigger("click");
    expect(wrapper.emitted("discard")).toEqual([[]]);
    expect(wrapper.emitted("confirm")).toBeUndefined();
  });

  it("clears pending confirmation on version change and respects unavailable actions", async () => {
    const wrapper = mount(ImageMergePanel, { props });
    await button(wrapper, "merge-discard").trigger("click");
    await wrapper.setProps({ versions: { ...versions, after: "V1 r5" } });
    expect(wrapper.find('[data-action="merge-discard-confirm"]').exists()).toBe(false);
    await wrapper.setProps({ busy: true });
    for (const action of ["merge-confirm", "merge-discard", "merge-cancel"]) expect(button(wrapper, action).element.disabled).toBe(true);
    await wrapper.setProps({ busy: false, versions: undefined, canMerge: false, canDiscard: false, hint: "没有待合并的更改" });
    expect(wrapper.text()).toContain("没有待合并的更改");
    expect(wrapper.find('[data-action="merge-discard"]').exists()).toBe(false);
    expect(button(wrapper, "merge-confirm").element.disabled).toBe(true);
  });
});

describe("InstanceStartPanel", () => {
  const props = { name: "教学系统", locked: true, message: "正在启动" };

  it("shows inline progress without asking for a second click", () => {
    const wrapper = mount(InstanceStartPanel, { props: { ...props, mode: "persist" } });
    expect(wrapper.find('button, select, [role="combobox"], input, .ant-modal').exists()).toBe(false);
    expect(wrapper.text()).toContain("不还原");
    expect(wrapper.text()).toContain(props.name);
    expect(wrapper.get('[role="status"]').text()).toContain(props.message);
  });

  it("only offers explicit recovery for an interrupted P3 instance", async () => {
    const wrapper = mount(InstanceStartPanel, { props: { ...props, mode: "draft", needsRecovery: true } });
    expect(wrapper.text()).toContain("更新草稿");
    expect(button(wrapper, "p3-recover").element.disabled).toBe(true);
    await wrapper.setProps({ locked: false });
    await button(wrapper, "p3-recover").trigger("click");
    expect(wrapper.emitted("recover")).toEqual([[]]);
    expect(wrapper.emitted("start")).toBeUndefined();
    await wrapper.setProps({ needsRecovery: false, mode: "restore" });
    expect(wrapper.find('[data-action="p3-recover"]').exists()).toBe(false);
    expect(wrapper.text()).not.toContain("更新草稿");
  });
});
