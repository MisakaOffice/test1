import { computed, onBeforeUnmount } from "vue";
import { actionLabels, systemMenu, type SystemAction, type SystemCardModel as SystemCard } from "./system-menu";
import { isCloudOSDesktopImageUpdates } from "../../contracts/simple-types";
import { isRecord } from "../../contracts/maintenance";
import { requestMaintenance } from "../../adapters/maintenance";
import { requireAdminAuth } from "../auth/useAdminAuth";
import { type DesktopResult, importKey, type PanelSection, windowsStartBlock } from "./desktopTypes";
import type { useDesktopState } from "./useDesktopState";
import type { useInventory } from "./useInventory";
import type { useInstanceEditor } from "./useInstanceEditor";
import type { useDesktopStatus } from "./useDesktopStatus";
import type { useLanSession } from "../lan/useLanSession";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "supports" | "inspected" | "systems" | "systemId" | "desktop" | "repairState"
    | "showImageSettings" | "showLan" | "portableAction" | "showSnapshots" | "snapshotId" | "snapshotName"
    | "composingName" | "createdSnapshot" | "autoStartId" | "selectedValue" | "dialog" | "dialogSection"
    | "rememberTrigger" | "setSection" | "p3Layers" | "winMode" | "draftByKey"
    | "desktopByKey" | "boot" | "error" | "needsCheck" | "locked" | "cancelStatus" | "factoryBaseline"
    | "imageUpdates"
  > &
  Pick<ReturnType<typeof useInventory>, "imports" | "ambiguousIds" | "systemCards" | "windowsBoot" | "recordWindowsBoot"> &
  Pick<ReturnType<typeof useInstanceEditor>, "resetInstanceForm"> &
  Pick<ReturnType<typeof useDesktopStatus>, "runDesktop"> &
  Pick<ReturnType<typeof useLanSession>, "openLinuxLan">;

export function useSystemMenu(context: Context, emit: (event: "selected", id: string) => void) {
  const {
    props, supports, inspected, systems, systemId, desktop, repairState, showImageSettings, showLan,
    portableAction, showSnapshots, snapshotId, snapshotName, composingName, createdSnapshot, autoStartId,
    selectedValue, dialog, dialogSection, rememberTrigger, setSection, p3Layers, winMode, draftByKey,
    windowsBoot, recordWindowsBoot, desktopByKey, boot, error, needsCheck, locked, cancelStatus, factoryBaseline, imageUpdates,
    imports, ambiguousIds, systemCards, resetInstanceForm, runDesktop, openLinuxLan
  } = context;

  const osTypeLabels: Record<string, string> = { windows: "Windows", linux: "Linux", other: "其他" };
  function osTypeLabel(osType: string): string { return osTypeLabels[osType.toLowerCase()] ?? osType; }
  const ownFooter = computed(() => !!portableAction.value || showLan.value || dialogSection.value === "restore-switch" ||
    (dialogSection.value === "update-mode" && !!(inspected.value ? p3Layers.value : desktop.value)) ||
    (dialogSection.value === "merge" && !!(inspected.value ? p3Layers.value?.draft : desktop.value)));
  let menuEpoch = 0;
  const activeCard = computed(() => systemCards.value.find(card => card.value === selectedValue.value));
  const dialogTitle = computed(() => {
    const section = dialogSection.value;
    if (!section) return "";
    const labels: Record<PanelSection, string> = { ...actionLabels, "restore-switch": "切换为还原模式" };
    if (!inspected.value && !imageUpdates.value && !factoryBaseline.value) labels.snapshots = "快照管理";
    if (inspected.value ? p3Layers.value?.draft : desktop.value?.mode === "restore" && imageUpdates.value?.draft) labels["update-mode"] = "继续映像更新模式";
    return activeCard.value ? `${activeCard.value.name} · ${labels[section]}` : labels[section];
  });
  function startReason(card: SystemCard): string | undefined {
    if (!card.imported && card.value === systemId.value && !inspected.value && error.value?.operation === "status") return "系统状态读取失败，请重新检查";
    if (!card.imported) {
      const status = card.value === systemId.value ? desktop.value : desktopByKey.value[card.value];
      if (status?.mode === "keep" && status.imageUpdates?.draft) return "检测到旧更新草稿，请先切回还原模式，再处理草稿。";
    }
    if (card.source === "linux-p3") return props.p3Start ? undefined : "本机不支持此 Linux 实例启动";
    if (card.osType.toLowerCase() !== "windows") return "此系统尚未配置独立原生引导，不能启动。";
    if (card.imported) return windowsStartBlock(windowsBoot.value[card.value]) ?? (props.winStart ? undefined : "本机不支持此 Windows 实例启动");
  }
  let menuStatus: { key: string; request: Promise<DesktopResult> } | undefined;
  async function readMenuState(card: SystemCard): Promise<void> {
    const epoch = ++menuEpoch;
    menuStatus = undefined;
    const item = imports.value.find(candidate => importKey(candidate) === card.value);
    try {
      if (!card.imported && card.osType === "windows" && card.value !== systemId.value) {
        menuStatus = { key: card.value, request: props.runtime.desktopStatus(card.value) };
        const result = await menuStatus.request;
        if (epoch === menuEpoch && result.ok && result.systemId === card.value && (!result.imageUpdates || isCloudOSDesktopImageUpdates(result.imageUpdates, result.mode))) {
          desktopByKey.value = { ...desktopByKey.value, [card.value]: result };
        }
      } else if (item?.source === "linux-p3" && props.p3Manage && supports("pool-p3-draft")) {
        const result = await requestMaintenance("pool-p3-layers", { instanceId: item.instanceId });
        if (epoch === menuEpoch && isRecord(result) && result.instanceId === item.instanceId) draftByKey.value[card.value] = isRecord(result.draft);
      } else if (item && !item.source && item.osType.toLowerCase() === "windows" && props.canDeploy && props.canInspect) {
        const result = await requestMaintenance("pool-inspect", { instanceId: item.instanceId });
        if (epoch === menuEpoch && imports.value.includes(item)) recordWindowsBoot(item, result);
      }
    } catch {
      if (epoch !== menuEpoch) return;
      delete draftByKey.value[card.value];
    }
  }
  function cardMenu(card: SystemCard) {
    const windows = card.osType.toLowerCase() === "windows";
    if (!card.imported) {
      if (!windows) return systemMenu({ info: true });
      const status = card.value === systemId.value ? desktop.value : desktopByKey.value[card.value];
      const updates = status?.imageUpdates;
      const keep = updates && status?.mode === "keep";
      const draft = updates?.draft && !keep;
      const available = keep ? "请先在切换还原中切回还原模式" : true;
      return systemMenu({ info: true, boot: true, snapshots: true, images: true, export: !!updates, import: !!updates && available,
        storage: !!(updates?.storage || updates?.storageWarning), rename: props.canRenameSystem,
        merge: updates ? draft : status?.mode === "keep" && status.canSnapshot,
        "update-mode": available
      }, { snapshots: updates || status?.factoryBaseline ? "还原点" : "快照管理", "update-mode": draft ? "继续映像更新模式" : actionLabels["update-mode"] });
    }
    const deletable = ambiguousIds.value.has(card.value.split(":")[1]) ? "另一系统使用相同实例 ID，为避免误解绑个人盘，不能删除" : true;
    if (card.source === "linux-p3") {
      const manage = !!props.p3Manage;
      const draft = draftByKey.value[card.value];
      const free = draft ? "请先合并或放弃更新草稿" : true;
      return systemMenu({ info: true, boot: manage && supports("pool-p3-mode"), snapshots: manage && supports("pool-p3-slot"),
        datadisk: props.canDatadisk, images: manage, export: manage && supports("pool-devices", "pool-p3-export") && free,
        incremental: manage && supports("pool-devices", "pool-files", "pool-p3-update-preview", "pool-p3-update") && free,
        rename: manage && supports("pool-p3-rename"), delete: manage && supports("pool-p3-delete") && (draft ? free : deletable),
        merge: manage && supports("pool-p3-draft") && draft, "update-mode": manage && props.p3Start && supports("pool-p3-draft")
      }, { "update-mode": draft ? "继续映像更新模式" : actionLabels["update-mode"] });
    }
    const state = windowsBoot.value[card.value];
    const boot = props.capabilities?.includes("pool-win-mode") || (props.winStart && (windowsStartBlock(state) ?? true));
    return systemMenu({ info: true, boot: windows && boot, snapshots: windows && props.winStart && supports("pool-win-slot"),
      datadisk: windows && props.canDatadisk, deploy: windows && props.canDeploy && props.canInspect && state === "deployment-needed",
      rename: props.canRename, delete: props.canDelete && deletable });
  }
  function openPanel(card: SystemCard, section: SystemAction): void {
    if (locked.value) return;
    requireAdminAuth(() => {
      autoStartId.value = "";
      rememberTrigger(card, "menu");
      void readMenuState(card);
      selectSystem(card.value, section);
    });
  }
  function selectSystem(id: string, section?: PanelSection): void {
    if (locked.value) return;
    const imported = imports.value.find(item => importKey(item) === id);
    const system = systems.value.find(candidate => candidate.id === id);
    if (!imported && !system) return;
    boot.value = undefined;
    menuEpoch++;
    const changed = selectedValue.value !== id;
    dialog.value = undefined;
    if (changed) cancelStatus();
    inspected.value = imported;
    resetInstanceForm(imported ?? system);
    winMode.value = "restore";
    showSnapshots.value = section === "snapshots";
    showImageSettings.value = section === "images" && !imported;
    if (!imported) systemId.value = id;
    if (section) setSection(section);
    if (section === "images") {
      if (imported?.source === "linux-p3") openLinuxLan(imported.instanceId, imported.name);
      else if (!imported) showLan.value = true;
    }
    if (imported || !changed) return;
    emit("selected", id);
    desktop.value = undefined;
    error.value = undefined;
    repairState.value = undefined;
    needsCheck.value = false;
    snapshotId.value = "";
    snapshotName.value = "";
    composingName.value = false;
    createdSnapshot.value = undefined;
    const prefetched = section && menuStatus?.key === id ? menuStatus.request : undefined;
    menuStatus = undefined;
    if (system?.osType === "windows") runDesktop("status", target => prefetched ?? props.runtime.desktopStatus(target));
  }
  onBeforeUnmount(() => { menuEpoch++; });

  return {
    osTypeLabel, ownFooter, activeCard, dialogTitle, startReason, readMenuState, cardMenu, openPanel,
    selectSystem
  };
}
