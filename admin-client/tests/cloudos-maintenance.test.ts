import { describe, expect, it } from "vitest";
import { maintenanceInput, maintenanceReply } from "../electron/main/cloudos-maintenance";

describe("maintenance bridge", () => {
  it("limits operations and accepts only bounded object inputs", () => {
    expect(maintenanceInput("status", {})).toBe("{}");
    expect(maintenanceInput("sudo", {})).toBeUndefined();
    expect(maintenanceInput("install-apply", [])).toBeUndefined();
    expect(maintenanceInput("install-preview", { disk: "a".repeat(9000) })).toBeUndefined();
  });
  it("requires a successful maintenance protocol reply", () => {
    expect(maintenanceReply('{"protocol":1,"command":"maintenance","ok":true,"result":{"x":1}}', false)).toEqual({ ok: true, data: { x: 1 } });
    for (const output of ["{}", "broken", '{"protocol":1,"command":"other","ok":true,"result":{}}']) expect(maintenanceReply(output, false).ok).toBe(false);
    expect(maintenanceReply('{"protocol":1,"command":"maintenance","ok":true,"result":{}}', true).ok).toBe(false);
  });
});
