import { flushPromises, mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import DashboardView from "../src/pages/DashboardView.vue";

const mocks = vi.hoisted(() => ({
  dashboard: vi.fn(),
  tasks: vi.fn(),
  error: vi.fn()
}));

vi.mock("../src/stores/session", () => ({
  useSessionStore: () => ({
    api: {
      dashboard: mocks.dashboard,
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
  "a-card": { props: ["title"], template: "<section><h3 v-if=\"title\">{{ title }}</h3><slot /></section>" },
  "a-statistic": { props: ["title", "value"], template: "<div>{{ title }}: {{ value }}</div>" },
  "a-table": {
    props: ["columns", "dataSource", "rowKey", "pagination", "size"],
    template: `
      <table>
        <tbody>
          <tr v-for="row in dataSource" :key="row.id">
            <td>{{ row.terminal_name }}</td>
            <td>{{ row.type }}</td>
            <td>{{ row.status }}</td>
          </tr>
        </tbody>
      </table>
    `
  },
  "a-tag": { template: "<span><slot /></span>" },
  "a-progress": { props: ["percent"], template: "<span>{{ percent }}%</span>" }
};

describe("DashboardView", () => {
  it("loads dashboard numbers and recent tasks from real APIs", async () => {
    mocks.dashboard.mockResolvedValue({
      online_terminals: 3,
      running_tasks: 2,
      failed_tasks: 1,
      image_count: 4
    });
    mocks.tasks.mockResolvedValue([
      {
        id: 1,
        task_id: 10,
        terminal_id: 1,
        terminal_name: "pc-01",
        terminal_ip: "192.168.1.21",
        type: "reboot",
        status: "running",
        progress: 60,
        stage: "rebooting",
        error_code: "",
        error_message: "",
        updated_at: "2026-06-10T00:00:00Z"
      }
    ]);

    const wrapper = mount(DashboardView, { global: { stubs } });
    await flushPromises();

    expect(wrapper.text()).toContain("在线终端: 3");
    expect(wrapper.text()).toContain("最近任务");
    expect(wrapper.text()).toContain("pc-01");
    expect(wrapper.text()).toContain("reboot");
  });

  it("shows newest task first in the recent task list", async () => {
    mocks.dashboard.mockResolvedValue({
      online_terminals: 1,
      running_tasks: 0,
      failed_tasks: 0,
      image_count: 0
    });
    mocks.tasks.mockResolvedValue([
      {
        id: 1,
        task_id: 10,
        terminal_id: 1,
        terminal_name: "old-pc",
        terminal_ip: "192.168.1.21",
        type: "reboot",
        status: "succeeded",
        progress: 100,
        stage: "rebooting",
        error_code: "",
        error_message: "",
        updated_at: "2026-06-10T00:00:00Z"
      },
      {
        id: 2,
        task_id: 11,
        terminal_id: 2,
        terminal_name: "new-pc",
        terminal_ip: "192.168.1.22",
        type: "restore_system",
        status: "running",
        progress: 60,
        stage: "materializing",
        error_code: "",
        error_message: "",
        updated_at: "2026-06-10T01:00:00Z"
      }
    ]);

    const wrapper = mount(DashboardView, { global: { stubs } });
    await flushPromises();

    expect(wrapper.text().indexOf("new-pc")).toBeLessThan(wrapper.text().indexOf("old-pc"));
  });
});
