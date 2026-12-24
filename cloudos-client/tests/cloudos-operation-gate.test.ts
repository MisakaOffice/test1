import { effectScope, ref } from "vue";
import { afterEach, expect, it, vi } from "vitest";
import { useOperationGate } from "../src/shared/useOperationGate";

function setup() {
  const scope = effectScope();
  const external = ref(false);
  const gate = scope.run(() => useOperationGate({ blocked: () => external.value }))!;
  return { gate, external, scope };
}

afterEach(() => { vi.useRealTimers(); });

it("ignores stale status without unlocking the next operation", async () => {
  const { gate, scope } = setup();
  let finish!: () => void;
  const apply = vi.fn();
  const stale = gate.run("status", () => new Promise<void>(resolve => { finish = resolve; }), apply);
  expect(gate.locked.value).toBe(false);
  gate.cancelStatus();
  let complete!: () => void;
  const next = gate.run("start", () => new Promise<void>(resolve => { complete = resolve; }), apply);
  finish();
  await stale;
  expect(apply).not.toHaveBeenCalled();
  expect(gate.pending.value).toBe("start");
  expect(gate.locked.value).toBe(true);
  complete();
  await next;
  expect(apply).toHaveBeenCalledOnce();
  scope.stop();
});

it("expires reads but keeps slow writes locked until a receipt arrives", async () => {
  vi.useFakeTimers();
  const { gate, scope } = setup();
  const apply = vi.fn();
  let finish!: () => void;
  const invoke = () => new Promise<void>(resolve => { finish = resolve; });
  const read = gate.run("discover", invoke, apply);
  vi.advanceTimersByTime(30_000);
  finish();
  await read;
  expect(gate.needsCheck.value).toBe(true);
  expect(apply).not.toHaveBeenCalled();
  const write = gate.run("image", invoke, apply);
  vi.advanceTimersByTime(30_000);
  gate.cancelStatus();
  expect(gate.slowOperation.value).toBe(true);
  expect(gate.locked.value).toBe(true);
  finish();
  await write;
  expect(apply).toHaveBeenCalledOnce();
  expect(gate.locked.value).toBe(false);
  scope.stop();
});

it("keeps independent lock reasons and invalidates pending callbacks on disposal", async () => {
  const { gate, external, scope } = setup();
  external.value = true;
  gate.instanceBusy.value = "deploy";
  external.value = false;
  expect(gate.locked.value).toBe(true);
  gate.instanceBusy.value = undefined;
  const apply = vi.fn();
  const read = gate.run("status", async () => "late", apply);
  scope.stop();
  await read;
  expect(apply).not.toHaveBeenCalled();
});
