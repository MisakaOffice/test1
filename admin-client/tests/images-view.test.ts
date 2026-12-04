import { flushPromises, mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import ImagesView from "../src/pages/ImagesView.vue";

const mocks = vi.hoisted(() => ({
  images: vi.fn(),
  imageVersions: vi.fn(),
  createImage: vi.fn(),
  publishImage: vi.fn(),
  success: vi.fn(),
  error: vi.fn(),
  info: vi.fn()
}));

vi.mock("../src/stores/session", () => ({
  useSessionStore: () => ({
    api: {
      images: mocks.images,
      imageVersions: mocks.imageVersions,
      createImage: mocks.createImage,
      publishImage: mocks.publishImage
    }
  })
}));

vi.mock("ant-design-vue", () => ({
  message: {
    success: mocks.success,
    error: mocks.error,
    info: mocks.info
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
          <tr v-for="row in dataSource" :key="row.id">
            <td v-for="column in columns" :key="column.key">
              <slot name="bodyCell" :column="column" :record="row" />
              <span v-if="column.dataIndex">{{ row[column.dataIndex] }}</span>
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
    template: "<section v-if=\"open\" class=\"image-modal\"><slot /><button class=\"confirm-create\" @click=\"$emit('ok')\">确认</button></section>"
  },
  "a-form": { template: "<form><slot /></form>" },
  "a-form-item": { template: "<label><slot /></label>" },
  "a-input": {
    props: ["value"],
    emits: ["update:value"],
    template: "<input :value=\"value\" @input=\"$emit('update:value', $event.target.value)\" />"
  },
  "a-select": {
    props: ["value", "options"],
    emits: ["update:value"],
    template: "<select :value=\"value\" @change=\"$emit('update:value', $event.target.value)\"><option v-for=\"option in options\" :key=\"option.value\" :value=\"option.value\">{{ option.label }}</option></select>"
  }
};

describe("ImagesView", () => {
  it("loads the local repository and opens image details", async () => {
    mocks.images.mockResolvedValue([
      { id: 1, name: "Windows 11", os_type: "windows11", description: "Office", created_at: "2026-11-22" }
    ]);
    mocks.imageVersions.mockResolvedValue([
      {
        id: 11,
        image_id: 1,
        version: "v1",
        format: "qcow2",
        file_path: "images/windows11.qcow2",
        virtual_size: 100,
        actual_size: 40,
        sha256: "abc123",
        boot_modes: "UEFI",
        partition_table: "GPT",
        status: "published",
        created_at: "2026-11-22"
      }
    ]);

    const wrapper = mount(ImagesView, { global: { stubs } });
    await flushPromises();

    expect(wrapper.text()).toContain("本地镜像仓库");
    expect(wrapper.text()).toContain("Windows 11");
    expect(wrapper.text()).toContain("QCOW2");

    await wrapper.get("button[data-action='view-details']").trigger("click");
    expect(wrapper.text()).toContain("镜像详情");
    expect(wrapper.text()).toContain("images/windows11.qcow2");
    expect(wrapper.text()).toContain("abc123");
  });

  it("shows unsupported feedback instead of claiming export, delete, or default succeeded", async () => {
    mocks.images.mockResolvedValue([
      { id: 1, name: "Windows 11", os_type: "windows11", description: "Office", created_at: "2026-11-22" }
    ]);
    mocks.imageVersions.mockResolvedValue([]);

    const wrapper = mount(ImagesView, { global: { stubs } });
    await flushPromises();
    await wrapper.get("button[data-action='view-details']").trigger("click");

    await wrapper.get("button[data-action='export-image']").trigger("click");
    await wrapper.get("button[data-action='delete-image']").trigger("click");
    await wrapper.get("button[data-action='set-default-image']").trigger("click");

    expect(mocks.info).toHaveBeenCalledTimes(3);
    expect(mocks.success).not.toHaveBeenCalledWith(expect.stringContaining("导出"));
    expect(mocks.success).not.toHaveBeenCalledWith(expect.stringContaining("删除"));
    expect(mocks.success).not.toHaveBeenCalledWith(expect.stringContaining("默认"));
  });
});
