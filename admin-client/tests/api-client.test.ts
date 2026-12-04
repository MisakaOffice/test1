import { beforeEach, describe, expect, it, vi } from "vitest";

const axiosMocks = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  create: vi.fn()
}));

vi.mock("axios", () => ({
  default: {
    create: axiosMocks.create
  }
}));

import { TciApiClient, normalizeBaseURL } from "../src/api/client";

beforeEach(() => {
  axiosMocks.get.mockReset();
  axiosMocks.post.mockReset();
  axiosMocks.put.mockReset();
  axiosMocks.create.mockReset();
  axiosMocks.create.mockReturnValue({
    defaults: { headers: { common: {} } },
    get: axiosMocks.get,
    post: axiosMocks.post,
    put: axiosMocks.put
  });
});

describe("normalizeBaseURL", () => {
  it("uses local server when input is empty", () => {
    expect(normalizeBaseURL("")).toBe("http://127.0.0.1:8080");
  });

  it("adds http protocol when the host has no protocol", () => {
    expect(normalizeBaseURL("192.168.1.10:8080")).toBe("http://192.168.1.10:8080");
  });

  it("removes trailing slashes", () => {
    expect(normalizeBaseURL("http://192.168.1.10:8080///")).toBe("http://192.168.1.10:8080");
  });
});

describe("TciApiClient", () => {
  it("sends multiple selected terminals through the batch command API", async () => {
    axiosMocks.post.mockResolvedValue({ data: { task_id: 12, target_count: 2 } });
    const client = new TciApiClient("http://127.0.0.1:8080");

    const response = await client.sendTerminalCommands([1, 2], "reboot", { reason: "demo" });

    expect(axiosMocks.post).toHaveBeenCalledWith("/api/terminals/commands", {
      terminal_ids: [1, 2],
      type: "reboot",
      payload: { reason: "demo" }
    });
    expect(response).toEqual({ task_id: 12, target_count: 2 });
  });

  it("supports snapshot listing, creation, publishing, archiving, and restore requests", async () => {
    axiosMocks.get
      .mockResolvedValueOnce({ data: [{ id: 1, name: "base" }] })
      .mockResolvedValueOnce({ data: { id: 1, name: "base" } });
    axiosMocks.post
      .mockResolvedValueOnce({ data: { id: 2, name: "child" } })
      .mockResolvedValueOnce({ data: { id: 2, status: "published" } })
      .mockResolvedValueOnce({ data: { id: 2, task_id: 99 } })
      .mockResolvedValueOnce({ data: { id: 1, status: "archived" } });
    const client = new TciApiClient("http://127.0.0.1:8080");

    await expect(client.snapshots()).resolves.toEqual([{ id: 1, name: "base" }]);
    await expect(client.createSnapshot({ name: "child", parent_snapshot_id: 1 })).resolves.toEqual({
      id: 2,
      name: "child"
    });
    await expect(client.getSnapshot(1)).resolves.toEqual({ id: 1, name: "base" });
    await expect(client.publishSnapshot(2)).resolves.toEqual({ id: 2, status: "published" });
    await expect(
      client.restoreSnapshot(2, {
        terminal_ids: [7],
        target_disk: "/dev/nvme1n1",
        destructive_acknowledged: true
      })
    ).resolves.toEqual({ id: 2, task_id: 99 });
    await expect(client.archiveSnapshot(1)).resolves.toEqual({ id: 1, status: "archived" });

    expect(axiosMocks.get).toHaveBeenNthCalledWith(1, "/api/snapshots");
    expect(axiosMocks.post).toHaveBeenNthCalledWith(1, "/api/snapshots", {
      name: "child",
      parent_snapshot_id: 1
    });
    expect(axiosMocks.get).toHaveBeenNthCalledWith(2, "/api/snapshots/1");
    expect(axiosMocks.post).toHaveBeenNthCalledWith(2, "/api/snapshots/2/publish");
    expect(axiosMocks.post).toHaveBeenNthCalledWith(3, "/api/snapshots/2/restore", {
      terminal_ids: [7],
      target_disk: "/dev/nvme1n1",
      destructive_acknowledged: true,
      materialization_mode: "disk"
    });
    expect(axiosMocks.post).toHaveBeenNthCalledWith(4, "/api/snapshots/1/archive");
  });
});
