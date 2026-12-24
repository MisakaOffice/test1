import { flushPromises, mount } from "@vue/test-utils";
import { computed, ref, shallowRef } from "vue";
import { afterEach, describe, expect, it, vi } from "vitest";
import DefaultBootSettings from "../src/features/systems/DefaultBootSettings.vue";
import { parseDefaultBootStatus, useDefaultBoot } from "../src/features/systems/useDefaultBoot";
import type { DesktopModel } from "../src/features/systems/useDesktop";
import type { DesktopProps, ImportedSystem } from "../src/features/systems/desktopTypes";

const instanceId = "0123456789abcdef0123456789abcdef";
const poolId = "fedcba9876543210fedcba9876543210";
const capabilities = ["default-boot-status", "default-boot-set", "default-boot-clear"];
const linuxItem: ImportedSystem = {
  instanceId,
  name: "Linux 11",
  osType: "linux",
  version: "V0",
  defaultMode: "restore",
  defaultSlot: "V0",
  source: "linux-p3"
};

function makeDefaultBoot(imports = [linuxItem]) {
  const props: DesktopProps = {
    runtime: {} as DesktopProps["runtime"],
    capabilities
  };
  const systemImports = shallowRef(imports);
  const locked = ref(false);
  const defaultBoot = useDefaultBoot({
    props,
    supports: (...operations: string[]) => operations.every(operation => capabilities.includes(operation)),
    imports: systemImports,
    locked: computed(() => locked.value)
  });
  return { defaultBoot, systemImports, locked };
}

function deferred<Result>() {
  let resolve!: (result: Result) => void;
  const promise = new Promise<Result>((complete) => { resolve = complete; });
  return { promise, resolve };
}

afterEach(() => {
  vi.unstubAllGlobals();
});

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

  it("keeps a committed default boot change when an older status read resolves afterwards", async () => {
    const staleStatus = deferred<{ ok: true; data: unknown }>();
    const request = vi.fn(async (operation: string) => {
      if (operation === "default-boot-status") return staleStatus.promise;
      if (operation === "default-boot-set") {
        return {
          ok: true,
          data: {
            configured: true,
            kind: "linux",
            instanceId,
            slot: "v0",
            mode: "restore",
            timeoutMs: 3000
          }
        };
      }
      throw new Error(operation);
    });
    vi.stubGlobal("cloudosMaintenance", { request });
    const { defaultBoot } = makeDefaultBoot();

    const loading = defaultBoot.loadDefaultBoot();
    await flushPromises();
    expect(request).toHaveBeenCalledWith("default-boot-status", {});
    await defaultBoot.setDefaultBoot(defaultBoot.defaultBootCandidates.value[0]);
    expect(defaultBoot.defaultBoot.value?.configured).toBe(true);

    staleStatus.resolve({ ok: true, data: { configured: false } });
    await loading;

    expect(defaultBoot.defaultBoot.value).toMatchObject({ configured: true, instanceId });
  });

  it("disables refresh while the desktop is locked", () => {
    const { defaultBoot, locked } = makeDefaultBoot();
    defaultBoot.showDefaultBoot.value = true;
    locked.value = true;
    const model = {
      ...defaultBoot,
      locked,
      supports: (...operations: string[]) => operations.every(operation => capabilities.includes(operation))
    } as unknown as DesktopModel;

    const wrapper = mount(DefaultBootSettings, { props: { model } });

    expect(wrapper.get('[data-action="default-boot-refresh"]').attributes("disabled")).toBeDefined();
  });

  it("does not write default boot settings while the desktop is locked", async () => {
    const request = vi.fn();
    vi.stubGlobal("cloudosMaintenance", { request });
    const { defaultBoot, locked } = makeDefaultBoot();
    locked.value = true;

    await defaultBoot.setDefaultBoot(defaultBoot.defaultBootCandidates.value[0]);

    expect(request).not.toHaveBeenCalled();
    expect(defaultBoot.defaultBootBusy.value).toBe("");
  });

  it("keeps same-ID Windows and Linux candidates independent", async () => {
    const windows: ImportedSystem = {
      ...linuxItem,
      name: "Windows 11",
      osType: "windows",
      defaultMode: "persist",
      bootDeploymentReserved: true,
      source: undefined
    };
    const pending = deferred<{ ok: true; data: unknown }>();
    const request = vi.fn(async (operation: string) => {
      if (operation === "default-boot-set") return pending.promise;
      throw new Error(operation);
    });
    vi.stubGlobal("cloudosMaintenance", { request });
    const { defaultBoot, locked } = makeDefaultBoot([linuxItem, windows]);
    const candidates = defaultBoot.defaultBootCandidates.value;
    expect(candidates).toHaveLength(2);
    expect(candidates[0].key).not.toBe(candidates[1].key);

    defaultBoot.showDefaultBoot.value = true;
    const model = {
      ...defaultBoot,
      locked,
      supports: (...operations: string[]) => operations.every(operation => capabilities.includes(operation))
    } as unknown as DesktopModel;
    const wrapper = mount(DefaultBootSettings, { props: { model } });

    const setting = defaultBoot.setDefaultBoot(candidates[0]);
    await wrapper.vm.$nextTick();
    expect(wrapper.findAll('[data-action="default-boot-set"].ant-btn-loading')).toHaveLength(1);
    pending.resolve({
      ok: true,
      data: { configured: true, kind: "linux", instanceId, slot: "v0", mode: "restore" }
    });
    await setting;
  });

  it("keeps legacy non-P3 Linux instances unavailable for direct boot", () => {
    const legacy: ImportedSystem = { ...linuxItem, name: "旧 Linux", source: undefined };
    const { defaultBoot } = makeDefaultBoot([legacy]);

    expect(defaultBoot.defaultBootCandidates.value[0]).toMatchObject({
      available: false,
      reason: "仅支持 Linux P3 实例池中的系统"
    });
  });
});
