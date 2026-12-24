import { onMounted } from "vue";
import { type BootMode, type DesktopProps, type ImportedSystem, importKey, windowsStartBlock } from "./desktopTypes";
import type { SystemCardModel } from "./system-menu";
import { useDesktopState } from "./useDesktopState";
import { useInventory } from "./useInventory";
import { useInstanceEditor } from "./useInstanceEditor";
import { useDesktopStatus } from "./useDesktopStatus";
import { useLanSession } from "../lan/useLanSession";
import { useAddSystem } from "./useAddSystem";
import { useSystemMenu } from "./useSystemMenu";
import { usePortableMedia } from "../portable/usePortableMedia";
import { useInstanceDetails } from "./useInstanceDetails";
import { useImageActions } from "../images/useImageActions";
import { useInstanceRestore } from "../restore/useInstanceRestore";
import { useDesktopRestore } from "../restore/useDesktopRestore";
import { useSystemBoot } from "../boot/useSystemBoot";
import { useImageUpdates } from "../images/useImageUpdates";
import { useDesktopStorage } from "../storage/useDesktopStorage";
import { useSystemInfo } from "./useSystemInfo";
import { useDefaultBoot } from "./useDefaultBoot";

export function useDesktop(props: Readonly<DesktopProps>, emit: (event: "selected", id: string) => void) {
  const desktopState = useDesktopState(props);
  const inventory = useInventory(desktopState);
  const defaultBoot = useDefaultBoot({ ...desktopState, ...inventory });
  const instanceEditor = useInstanceEditor({ ...desktopState, ...inventory });
  const desktopStatus = useDesktopStatus(desktopState);
  const lanSession = useLanSession({ ...desktopState, ...inventory, ...desktopStatus });
  const addSystem = useAddSystem({ ...desktopState, ...inventory });
  const systemMenu = useSystemMenu({ ...desktopState, ...inventory, ...instanceEditor, ...desktopStatus, ...lanSession }, emit);
  const portableMedia = usePortableMedia({ ...desktopState, ...inventory, ...desktopStatus });
  const instanceDetails = useInstanceDetails({ ...desktopState, ...portableMedia });
  const imageActions = useImageActions({ ...desktopState, ...desktopStatus });
  const instanceRestore = useInstanceRestore({ ...desktopState, ...inventory });
  const desktopRestore = useDesktopRestore({ ...desktopState, ...inventory, ...desktopStatus, ...imageActions });
  const systemBoot = useSystemBoot({ ...desktopState, ...inventory, ...desktopStatus, ...systemMenu, ...instanceDetails, ...desktopRestore });
  const imageUpdates = useImageUpdates({ ...desktopState, ...inventory, ...desktopStatus, ...imageActions, ...desktopRestore, ...systemBoot });
  const desktopStorage = useDesktopStorage({ ...desktopState, ...inventory, ...desktopStatus, ...instanceDetails, ...imageActions });
  const systemInfo = useSystemInfo({ ...desktopState, ...instanceEditor, ...systemMenu, ...desktopRestore });

  function startCard(card: SystemCardModel) {
    const target = card.imported && inventory.imports.value.find(item => importKey(item) === card.value);
    if (!target || !inventory.needsWindowsInspection(target)) return systemBoot.startCard(card);
    if (!systemBoot.cardCanStart(card)) return;
    desktopState.rememberTrigger(card, "start");
    desktopState.autoStartId.value = "";
    systemMenu.selectSystem(card.value);
    void startInstance(target);
  }
  function warmCard(card: SystemCardModel) {
    const target = card.imported && inventory.imports.value.find(item => importKey(item) === card.value);
    if (target && systemBoot.cardCanStart(card)) inventory.warmWindows(target);
  }

  async function startInstance(target: ImportedSystem, mode?: BootMode) {
    if (target.source || target.osType.toLowerCase() !== "windows") return systemBoot.startInstance(target, mode);
    const { inspected, locked, boot, instanceError, panelOpen } = desktopState;
    if (locked.value || inspected.value !== target || !props.winStart) return;
    const key = importKey(target);
    instanceError.value = "";
    if (inventory.needsWindowsInspection(target)) {
      boot.value = { key, phase: "checking", message: "正在检查此 Windows 实例的独立引导…" };
      const failure = await inventory.inspectWindowsStart(target);
      boot.value = undefined;
      if (inspected.value !== target) return;
      if (failure) {
        if (panelOpen.value) instanceError.value = failure;
        else boot.value = { key, phase: "failed", message: failure };
        return;
      }
    }
    const reason = windowsStartBlock(inventory.windowsBoot.value[key]);
    if (reason) {
      if (panelOpen.value) instanceError.value = reason;
      return;
    }
    return systemBoot.startInstance(target, mode);
  }

  onMounted(() => {
    desktopStatus.discoverSystems();
    if (props.listImports) void inventory.loadImports();
    void lanSession.resumeSession();
  });

  return {
    ...desktopState, ...inventory, ...instanceEditor, ...desktopStatus, ...lanSession, ...addSystem,
    ...systemMenu, ...portableMedia, ...instanceDetails, ...imageActions, ...instanceRestore,
    ...desktopRestore, ...systemBoot, ...imageUpdates, ...desktopStorage, ...systemInfo, ...defaultBoot, startCard, warmCard, startInstance
  };
}

export type DesktopModel = ReturnType<typeof useDesktop>;
