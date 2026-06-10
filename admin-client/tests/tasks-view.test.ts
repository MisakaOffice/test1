import { flushPromises, mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import TasksView from "../src/pages/TasksView.vue";

const mocks = vi.hoisted(() => ({
  tasks: vi.fn(),
  error: vi.fn()
}));

vi.mock("../src/stores/session", () => ({
  useSessionStore: () => ({
    api: {
      tasks: mocks.tasks
    }
  })
}));

vi.mock("ant-design-vue", () => ({
  message: {
    error: mocks.error
  }
}));

const stubs = {
  "a-button": {
    props: ["loading"],
    emits: ["click"],
    template: "<button @click=\"$emit('click', $event)\"><slot /></button>"
  },
  "a-select": {
    props: ["value", "options"],
    emits: ["update:value"],
    template: "<select :value=\"value\" @change=\"$emit('update:value', $event.target.value)\"><option value=\"\">全部状态</option><option value=\"running\">running</option><option value=\"failed\">failed</option></select>"
  },
  "a-table": {
    props: ["columns", "dataSource", "loading", "rowKey"],
    template: `
      <table>
        <thead>
          <tr>
            <th v-for="column in columns" :key="column.key">{{ column.title }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in dataSource" :key="row.id">
            <td>{{ row.task_id }}</td>
            <td>{{ row.terminal_name }}</td>
            <td>{{ row.terminal_ip }}</td>
            <td>{{ row.status }}</td>
            <td>{{ row.progress }}%</td>
            <td>{{ row.error_message }}</td>
          </tr>
        </tbody>
      </table>
    `
  },
  "a-progress": { props: ["percent"], template: "<span>{{ percent }}%</span>" },
  "a-tag": { template: "<span><slot /></span>" },
  "a-drawer": { template: "<aside><slot /></aside>" },
  "a-descriptions": { template: "<dl><slot /></dl>" },
  "a-descriptions-item": { template: "<dd><slot /></dd>" }
};

describe("TasksView", () => {
  it("renders terminal identity, progress, and failure reason", async () => {
    mocks.tasks.mockResolvedValue([
      {
        id: 1,
        task_id: 10,
        terminal_id: 1,
        terminal_name: "pc-01",
        terminal_ip: "192.168.1.21",
        type: "restore_system",
        status: "running",
        progress: 65,
        stage: "materializing",
        error_code: "",
        error_message: "",
        updated_at: "2026-06-10T00:00:00Z"
      },
      {
        id: 2,
        task_id: 11,
        terminal_id: 2,
        terminal_name: "pc-02",
        terminal_ip: "192.168.1.22",
        type: "reboot",
        status: "failed",
        progress: 30,
        stage: "rebooting",
        error_code: "SIM_FAIL",
        error_message: "模拟失败",
        updated_at: "2026-06-10T00:00:00Z"
      }
    ]);

    const wrapper = mount(TasksView, { global: { stubs } });
    await flushPromises();

    expect(wrapper.text()).toContain("pc-01");
    expect(wrapper.text()).toContain("终端名称");
    expect(wrapper.text()).toContain("终端IP");
    expect(wrapper.text()).toContain("192.168.1.21");
    expect(wrapper.text()).toContain("65%");
    expect(wrapper.text()).toContain("模拟失败");
  });
});
