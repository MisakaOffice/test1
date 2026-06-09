import { describe, expect, it } from "vitest";
import { normalizeBaseURL } from "../src/api/client";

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
