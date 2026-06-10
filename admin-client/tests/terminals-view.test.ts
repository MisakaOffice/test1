import { flushPromises, mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import TerminalsView from "../src/pages/TerminalsView.vue";

const mocks = vi.hoisted(() => ({
  terminals: vi.fn(),
  sendTerminalCommand: vi.fn(),
  sendTerminalCommands: vi.fn(),
  success: vi.fn(),
  error: vi.fn(),
  confirm: vi.fn()
}));

vi.mock("../src/stores/session", () => ({
  useSessionStore: () => ({
    api: {
      terminals: mocks.terminals,
      sendTerminalCommand: mocks.sendTerminalCommand,
      sendTerminalCommands: mocks.sendTerminalCommands
    }
  })
}));

vi.mock("ant-design-vue", () => ({
  message: {
    success: mocks.success,
    error: mocks.error
  },
  Modal: {
    confirm: mocks.confirm
  }
}));

const stubs = {
  "a-button": {
    props: ["disabled", "loading"],
    emits: ["click"],
    template: "<button :disabled=\"disabled\" @click=\"$emit('click', $event)\"><slot /></button>"
  },
  "a-table": {
    props: ["rowSelection", "columns", "dataSource", "loading", "rowKey", "size"],
    template: `
      <div>
        <button class="select-demo" @click="rowSelection.onChange([1, 2])">选择演示终端</button>
        <div v-for="row in dataSource" :key="row.id">{{ row.name }}</div>
      </div>
    `
  },
  "a-tag": { template: "<span><slot /></span>" },
  "a-drawer": { template: "<aside><slot /></aside>" },
  "a-descriptions": { template: "<dl><slot /></dl>" },
  "a-descriptions-item": { template: "<dd><slot /></dd>" }
};

describe("TerminalsView", () => {
  it("uses the batch command API for selected terminals", async () => {
    mocks.terminals.mockResolvedValue([
      { id: 1, name: "pc-01", ip: "192.168.1.21", mac: "00:11:22:33:44:01", boot_mode: "UEFI", agent_mode: "guest", status: "online_guest", cpu: "CPU" },
      { id: 2, name: "pc-02", ip: "192.168.1.22", mac: "00:11:22:33:44:02", boot_mode: "UEFI", agent_mode: "guest", status: "online_guest", cpu: "CPU" }
    ]);
    mocks.sendTerminalCommands.mockResolvedValue({ task_id: 12, target_count: 2 });
    mocks.confirm.mockImplementation(({ onOk }: { onOk: () => void | Promise<void> }) => onOk());

    const wrapper = mount(TerminalsView, { global: { stubs } });
    await flushPromises();

    await wrapper.find(".select-demo").trigger("click");
    const rebootButton = wrapper.findAll("button").find((button) => button.text() === "重启");
    expect(rebootButton).toBeTruthy();
    await rebootButton!.trigger("click");
    await flushPromises();

    expect(mocks.sendTerminalCommands).toHaveBeenCalledWith([1, 2], "reboot", {});
    expect(mocks.sendTerminalCommand).not.toHaveBeenCalled();
  });
});
