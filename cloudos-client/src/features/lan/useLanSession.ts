import { computed, shallowRef } from "vue";
import type { CloudOSLanSnapshot } from "../../contracts/lan-types";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useInventory } from "../systems/useInventory";
import type { useDesktopStatus } from "../systems/useDesktopStatus";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "systemId" | "desktop" | "showImageSettings" | "showLan" | "receiveNew"
    | "linuxLan" | "checkingLan" | "autoStartId" | "dialog" | "setSection" | "locked"
  > &
  Pick<ReturnType<typeof useInventory>, "loadImports" | "showGrid"> &
  Pick<ReturnType<typeof useDesktopStatus>, "discoverSystems">;

export function useLanSession(context: Context) {
  const {
    props, inspected, systemId, desktop, showImageSettings, showLan, receiveNew, linuxLan, checkingLan,
    autoStartId, dialog, setSection, locked, loadImports, showGrid, discoverSystems
  } = context;

  const lanDialog = computed(() => receiveNew.value || !!linuxLan.value || showGrid.value);
  function openLinuxLan(instanceId: string, name: string): void {
    if (locked.value || !props.p3Manage) return;
    autoStartId.value = "";
    linuxLan.value = { instanceId, name };
    showLan.value = true;
  }
  const resumeLan = shallowRef<CloudOSLanSnapshot>();
  function closeLan(recheck: boolean): void {
    const refreshPool = !!linuxLan.value || receiveNew.value;
    receiveNew.value = false;
    linuxLan.value = undefined;
    showLan.value = false;
    resumeLan.value = undefined;
    if (showGrid.value) { showImageSettings.value = false; dialog.value = undefined; }
    if (recheck) {
      if (refreshPool && props.listImports) void loadImports();
      inspected.value = undefined;
      desktop.value = undefined;
      systemId.value = "";
      discoverSystems();
    }
  }
  async function resumeSession(): Promise<void> {
    if (!checkingLan.value) return;
    try {
      const state = await props.runtime.desktopLan("status", {});
      if (state.ok && (state.result.role !== "off" || state.result.phase === "registering")) {
        resumeLan.value = state.result;
        if (state.result.windowsFirstInstall || state.result.linuxInstance === "new") {
          receiveNew.value = true;
          showLan.value = true;
          return;
        }
        if (state.result.linuxInstance) {
          linuxLan.value = { instanceId: state.result.linuxInstance, name: "Linux" };
          showLan.value = true;
          return;
        }
        showImageSettings.value = true;
        showLan.value = true;
        setSection("images");
      }
    } catch {
      return;
    } finally {
      checkingLan.value = false;
    }
  }

  return {
    lanDialog, openLinuxLan, resumeLan, closeLan, resumeSession
  };
}
