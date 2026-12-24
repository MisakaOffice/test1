import { describe, expect, it } from "vitest";
import { maintenanceInput, maintenanceMutations, maintenanceReply, maintenanceTimeoutMs } from "../electron/main/cloudos-maintenance";

describe("maintenance bridge", () => {
  it("limits operations and accepts only bounded object inputs", () => {
    expect(maintenanceInput("status", {})).toBe("{}");
    const target = {instanceId: "a".repeat(32)};
    expect(maintenanceInput("pool-inspect", target)).toBe(JSON.stringify(target));
    expect(maintenanceMutations.has("pool-inspect")).toBe(false);
    expect(maintenanceInput("pool-p3-check", target)).toBe(JSON.stringify(target));
    expect(maintenanceInput("pool-p3-start", target)).toBe(JSON.stringify(target));
    expect(maintenanceMutations.has("pool-p3-check")).toBe(false);
    expect(maintenanceMutations.has("pool-p3-start")).toBe(true);
    expect(maintenanceInput("pool-deploy-boot", target)).toBe(JSON.stringify(target));
    expect(maintenanceMutations.has("pool-deploy-boot")).toBe(true);
    expect(maintenanceInput("pool-p3-layers", target)).toBe(JSON.stringify(target));
    expect(maintenanceMutations.has("pool-p3-layers")).toBe(false);
    expect(maintenanceInput("pool-p3-draft", { instanceId: target.instanceId, action: "begin" })).toBeDefined();
    expect(maintenanceMutations.has("pool-p3-draft")).toBe(true);
    expect(maintenanceInput("pool-win-check", target)).toBe(JSON.stringify(target));
    expect(maintenanceMutations.has("pool-win-check")).toBe(false);
    expect(maintenanceInput("pool-win-start", { instanceId: target.instanceId, mode: "restore" })).toBeDefined();
    expect(maintenanceMutations.has("pool-win-start")).toBe(true);
    expect(maintenanceInput("pool-win-mode", { ...target, mode: "persist" })).toBeDefined();
    expect(maintenanceMutations.has("pool-win-mode")).toBe(true);
    expect(maintenanceInput("pool-datadisk-list", {})).toBe("{}");
    expect(maintenanceMutations.has("pool-datadisk-list")).toBe(false);
    expect(maintenanceMutations.has("pool-datadisk-bind")).toBe(true);
    expect(maintenanceInput("sudo", {})).toBeUndefined();
    expect(maintenanceInput("install-apply", [])).toBeUndefined();
    expect(maintenanceInput("install-preview", { disk: "a".repeat(9000) })).toBeUndefined();
  });
  it("requires a successful maintenance protocol reply", () => {
    expect(maintenanceReply('{"protocol":1,"command":"maintenance","ok":true,"result":{"x":1}}', false)).toEqual({ ok: true, data: { x: 1 } });
    for (const output of ["{}", "broken", '{"protocol":1,"command":"other","ok":true,"result":{}}']) expect(maintenanceReply(output, false).ok).toBe(false);
    expect(maintenanceReply('{"protocol":1,"command":"maintenance","ok":true,"result":{}}', true).ok).toBe(false);
  });
  it("only allows version-bound Windows resolutions as untimed mutations", () => {
    const args = { instanceId: "a".repeat(32), action: "discard", slot: "V0", revision: 0, activeId: "ab".repeat(32) };
    expect(maintenanceMutations.has("pool-win-resolve")).toBe(true);
    expect(maintenanceInput("pool-win-resolve", args)).toBe(JSON.stringify(args));
    for (const change of [{ action: "cancel" }, { slot: "v0" }, { revision: -1 }, { revision: 1.5 }, { activeId: undefined }, { activeId: "A".repeat(64) }, { mode: "restore" }]) {
      expect(maintenanceInput("pool-win-resolve", { ...args, ...change })).toBeUndefined();
    }
  });
  it("gives read operations time for prewarm to yield without timing out mutations", () => {
    for (const operation of ["pool-inventory", "pool-p3-check", "pool-win-check"]) expect(maintenanceTimeoutMs(operation)).toBe(60_000);
    for (const operation of ["pool-add", "pool-p3-start", "default-boot-set"]) expect(maintenanceTimeoutMs(operation)).toBeUndefined();
  });
  it("unlocks only for a coded pre-write failure from the P3 start process", () => {
    const output = JSON.stringify({protocol:1,command:"maintenance",ok:false,error:{code:"p3-not-submitted",message:"未提交"}});
    expect(maintenanceReply(output, true, "pool-p3-start")).toHaveProperty("errorCode", "p3-not-submitted");
    for (const reply of [maintenanceReply(output, false, "pool-p3-start"), maintenanceReply(output, true, "pool-p3-check"), maintenanceReply(output.replace('"code":"p3-not-submitted"','"code":"invalid-request"'), true, "pool-p3-start")]) expect(reply).not.toHaveProperty("errorCode");
  });
});
