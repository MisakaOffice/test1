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
});
