import { flushPromises } from "@vue/test-utils";
import type { App } from "vue";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

beforeEach(() => {
  vi.resetModules();
  document.body.innerHTML = '<div id="app"></div>';
});

afterEach(() => {
  document.querySelector<HTMLElement & { __vue_app__?: App }>("#app")?.__vue_app__?.unmount();
  document.body.replaceChildren();
  window.history.replaceState(null, "", "/");
  delete window.cloudos;
  delete window.cloudosMaintenance;
  vi.unstubAllEnvs();
});

async function start(path: string) {
  window.history.replaceState(null, "", path);
  await import("../src/main");
  await flushPromises();
}

function expectLocked() {
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("未开放本机操作");
  expect(document.querySelector('[data-action="maintenance-refresh"]')).not.toBeNull();
  expect(document.querySelector('form, input, [data-action="open-install"], [data-action="add-system-home"]')).toBeNull();
}

it.each(["/", "/#/login", "/#/app/dashboard", "/?cloudos=preview&menu=multi", "/?cloudos=boot-selector"])(
  "keeps %s locked without local bridges in production", async path => {
    vi.stubEnv("DEV", false);
    await start(path);
    expectLocked();
    expect(window.cloudos).toBeUndefined();
  }, 20000
);

it.each([undefined, "admin", "invalid"])("never queries maintenance with a missing or invalid runtime (%s)", async mode => {
  const request = vi.fn().mockResolvedValue({ ok: true, data: { environment: "installed", capabilities: [] } });
  if (mode) Object.assign(window, { cloudos: { uiMode: mode, discover: vi.fn() } });
  window.cloudosMaintenance = { request };
  await start("/?cloudos=boot-selector");
  expectLocked();
  expect(request).not.toHaveBeenCalled();
});

it("retries unknown status and opens only the live choices on an old hash", async () => {
  const discover = vi.fn();
  const request = vi.fn()
    .mockResolvedValueOnce({ ok: true, data: { environment: "unknown", capabilities: [] } })
    .mockResolvedValueOnce({ ok: true, data: { environment: "live", capabilities: ["install-preview", "capture-list"] } });
  Object.assign(window, { cloudos: { uiMode: "boot-selector", discover }, cloudosMaintenance: { request } });
  await start("/#/app/dashboard");
  expectLocked();
  document.querySelector<HTMLButtonElement>('[data-action="maintenance-refresh"]')!.click();
  await flushPromises();
  expect(request.mock.calls).toEqual([["status", {}], ["status", {}]]);
  expect(discover).not.toHaveBeenCalled();
  expect(document.querySelector('[data-action="open-install"]')).not.toBeNull();
  expect(document.querySelector('[data-action="open-capture"]')).not.toBeNull();
});

it("uses local discovery only after installed status, even on the former login route", async () => {
  const discover = vi.fn().mockResolvedValue({ systems: [], snapshots: [], targetDisks: [] });
  const request = vi.fn().mockResolvedValue({ ok: true, data: { environment: "installed", capabilities: [] } });
  Object.assign(window, { cloudos: { uiMode: "boot-selector", discover }, cloudosMaintenance: { request } });
  await start("/#/login");
  expect(request.mock.calls).toEqual([["status", {}]]);
  expect(discover).toHaveBeenCalledOnce();
  expect(document.querySelector("main.simple-desktop")).not.toBeNull();
});

it.each(["multi", "blank"])("supports browser-only %s preview", async menu => {
  await start(`/?cloudos=preview&menu=${menu}`);
  const discovery = await window.cloudos!.discover();
  if (!("systems" in discovery)) throw new Error(discovery.message);
  expect(discovery.systems.map(system => system.id)).toEqual(menu === "multi" ? ["lab"] : []);
});
