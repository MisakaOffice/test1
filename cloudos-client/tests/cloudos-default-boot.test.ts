import { describe, expect, it } from "vitest";
import { parseDefaultBootStatus } from "../src/features/systems/useDefaultBoot";

const instanceId = "0123456789abcdef0123456789abcdef";
const poolId = "fedcba9876543210fedcba9876543210";

describe("default boot status", () => {
  it("accepts a complete configured status", () => {
    expect(parseDefaultBootStatus({
      configured: true,
      kind: "windows",
      instanceId,
      poolId,
      slot: "v1",
      mode: "persist",
      timeoutMs: 5000,
      label: "Windows 11",
      selectorReady: true
    })).toMatchObject({ configured: true, kind: "windows", slot: "v1", mode: "persist", timeoutMs: 5000 });
  });

  it("accepts an unconfigured status with diagnostic fields", () => {
    expect(parseDefaultBootStatus({ configured: false, selectorReady: false, reason: "尚未启用选择器" }))
      .toMatchObject({ configured: false, selectorReady: false });
  });

  it.each([
    { configured: true },
    { configured: true, kind: "linux", instanceId, slot: "v0" },
    { configured: true, kind: "linux", instanceId, slot: "V0", mode: "restore" },
    { configured: true, kind: "linux", instanceId, slot: "v0", mode: "invalid" },
    { configured: true, kind: "linux", instanceId: "bad", slot: "v0", mode: "restore" },
    { configured: true, kind: "windows", instanceId, poolId: "bad", slot: "v0", mode: "persist" },
    { configured: true, kind: "linux", instanceId, slot: "v0", mode: "restore", timeoutMs: 50 }
  ])("rejects malformed configured status %#", status => {
    expect(() => parseDefaultBootStatus(status)).toThrow();
  });
});
