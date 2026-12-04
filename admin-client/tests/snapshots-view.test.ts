import { flushPromises, mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import SnapshotsView from "../src/pages/SnapshotsView.vue";

const mocks = vi.hoisted(() => ({
  snapshots: vi.fn(),
  terminals: vi.fn(),
  createSnapshot: vi.fn(),
  publishSnapshot: vi.fn(),
  archiveSnapshot: vi.fn(),
  restoreSnapshot: vi.fn(),
  success: vi.fn(),
  error: vi.fn()
}));

vi.mock("../src/stores/session", () => ({
  useSessionStore: () => ({
    api: {
      snapshots: mocks.snapshots,
      terminals: mocks.terminals,
      createSnapshot: mocks.createSnapshot,
      publishSnapshot: mocks.publishSnapshot,
      archiveSnapshot: mocks.archiveSnapshot,
      restoreSnapshot: mocks.restoreSnapshot
    }
  })
}));

vi.mock("ant-design-vue", () => ({
  message: {
    success: mocks.success,
    error: mocks.error
  }
}));

const stubs = {
  "a-button": {
    props: ["disabled", "loading"],
    emits: ["click"],
    template: "<button :disabled=\"disabled\" @click=\"$emit('click', $event)\"><slot /></button>"
  },
  "a-table": {
    props: ["columns", "dataSource", "loading", "rowKey"],
    template: `
      <table>
        <tbody>
          <tr v-for="row in dataSource" :key="row.id" class="snapshot-row">
            <td v-for="column in columns" :key="column.key">
              <slot name="bodyCell" :column="column" :record="row" />
            </td>
          </tr>
        </tbody>
      </table>
    `
  },
  "a-tag": { template: "<span><slot /></span>" },
  "a-modal": {
    props: ["open"],
    emits: ["update:open", "ok"],
    template: "<section v-if=\"open\" class=\"restore-modal\"><slot /><button class=\"confirm-restore\" @click=\"$emit('ok')\">确认恢复</button></section>"
  },
  "a-select": {
    props: ["value", "options"],
    emits: ["update:value"],
    template: "<select :value=\"value\" @change=\"$emit('update:value', Number($event.target.value))\"><option v-for=\"option in options\" :key=\"option.value\" :value=\"option.value\">{{ option.label }}</option></select>"
  },
  "a-input": { template: "<input />" },
  "a-checkbox": {
    props: ["checked"],
    emits: ["update:checked"],
    template: "<label><input type=\"checkbox\" :checked=\"checked\" @change=\"$emit('update:checked', $event.target.checked)\" /><slot /></label>"
  },
  "a-form": { template: "<form><slot /></form>" },
  "a-form-item": { template: "<label><slot /></label>" }
};

describe("SnapshotsView", () => {
  it("renders a root-to-child chain and status actions", async () => {
    mocks.snapshots.mockResolvedValue([
      {
        id: 2,
        name: "child",
        parent_snapshot_id: 1,
        status: "published",
        sha256: "child-sha",
        virtual_size: 20,
        actual_size: 8,
        created_at: "2026-11-19T02:00:00Z"
      },
      {
        id: 1,
        name: "base",
        parent_snapshot_id: null,
        status: "draft",
        sha256: "base-sha",
        virtual_size: 20,
        actual_size: 10,
        created_at: "2026-11-19T01:00:00Z"
      }
    ]);
    mocks.terminals.mockResolvedValue([{ id: 7, name: "pc-07", disk_size: 50 }]);

    const wrapper = mount(SnapshotsView, { global: { stubs } });
    await flushPromises();

    expect(wrapper.text()).toContain("base");
    expect(wrapper.text()).toContain("child");
    expect(wrapper.text()).toContain("published");
    expect(wrapper.text().indexOf("base")).toBeLessThan(wrapper.text().indexOf("child"));
    expect(wrapper.text()).toContain("root");
    expect(wrapper.text()).toContain("child-sha");
  });

  it("requires a terminal and destructive confirmation before restoring", async () => {
    mocks.snapshots.mockResolvedValue([
      { id: 1, name: "base", parent_snapshot_id: null, status: "published" }
    ]);
    mocks.terminals.mockResolvedValue([{ id: 7, name: "pc-07", disk_size: 50 }]);

    const wrapper = mount(SnapshotsView, { global: { stubs } });
    await flushPromises();
    const restoreButton = wrapper.findAll("button").find((button) => button.text() === "恢复");
    expect(restoreButton).toBeTruthy();
    await restoreButton!.trigger("click");

    expect(wrapper.text()).toContain("pc-07");
    expect(wrapper.text()).toContain("破坏性");
    expect(wrapper.text()).toContain("目标磁盘");
    expect(mocks.restoreSnapshot).not.toHaveBeenCalled();

    await wrapper.find(".confirm-restore").trigger("click");
    expect(mocks.restoreSnapshot).not.toHaveBeenCalled();

    await wrapper.find("input[type=checkbox]").setValue(true);
    await wrapper.find(".confirm-restore").trigger("click");
    await flushPromises();

    expect(mocks.restoreSnapshot).toHaveBeenCalledWith(1, {
      terminal_ids: [7],
      target_disk: "",
      destructive_acknowledged: true
    });
  });
});
