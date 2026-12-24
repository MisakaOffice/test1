import { onBeforeUnmount, ref, watch } from "vue";
import { type DataDiskItem } from "../storage/PersonalDiskPanel.vue";
import { hasText, isByteCount, isRecord, isUniqueList } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import { importKey, type PanelSection, type P3LayerInfo } from "./desktopTypes";
import type { useDesktopState } from "./useDesktopState";
import type { usePortableMedia } from "../portable/usePortableMedia";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "inspectRetry" | "instanceError" | "instanceNotice" | "panelOpen"
    | "dialogSection" | "p3Mode" | "p3Layers" | "dataDisks" | "draftByKey" | "instanceBusy"
  > &
  Pick<ReturnType<typeof usePortableMedia>, "closeP3Media" | "runP3Media">;

export function useInstanceDetails(context: Context) {
  const {
    props, inspected, inspectRetry, instanceError, instanceNotice, panelOpen, dialogSection, p3Mode,
    p3Layers, dataDisks, draftByKey, instanceBusy, closeP3Media, runP3Media
  } = context;

  const p3LayerError = ref("");
  let layerEpoch = 0;
  const loadingDetails = ref(false);
  const layerActions: PanelSection[] = ["info", "boot", "snapshots", "merge", "update-mode", "export", "incremental", "delete"];
  async function readP3Layers(instanceId: string): Promise<P3LayerInfo> {
    const layers = await requestMaintenance("pool-p3-layers", { instanceId });
    if (!isRecord(layers) || layers.instanceId !== instanceId || (layers.defaultMode !== "restore" && layers.defaultMode !== "persist") ||
        (layers.defaultSlot !== "v0" && layers.defaultSlot !== "v1") || typeof layers.hasPersistentLayer !== "boolean" ||
        typeof layers.hasV1 !== "boolean" || typeof layers.conflictWithV1 !== "boolean" || !isByteCount(layers.currentRevision) || !isByteCount(layers.nextRevision) ||
        (layers.defaultSlot === "v1" && !layers.hasV1) || (layers.draft !== undefined && (!isRecord(layers.draft) ||
          (layers.draft.baseSlot !== "v0" && layers.draft.baseSlot !== "v1") || !isByteCount(layers.draft.baseRevision))) ||
        (layers.hasPersistentLayer && layers.persistentSlot !== "v0" && layers.persistentSlot !== "v1")) throw new Error("无法核实 Linux 启动模式和工作层。");
    return layers as unknown as P3LayerInfo;
  }
  async function refreshP3AndDataDisks(): Promise<void> {
    const epoch = ++layerEpoch;
    const item = inspected.value;
    const section = dialogSection.value;
    loadingDetails.value = false;
    p3LayerError.value = "";
    p3Layers.value = undefined;
    p3Mode.value = "restore";
    dataDisks.value = [];
    if (!item || !panelOpen.value || !section) return;
    if (props.p3Manage && item.source === "linux-p3" && layerActions.includes(section)) {
      loadingDetails.value = true;
      try {
        const layers = await readP3Layers(item.instanceId);
        if (epoch !== layerEpoch) return;
        draftByKey.value[importKey(item)] = !!layers.draft;
        p3Mode.value = layers.defaultMode;
        p3Layers.value = layers;
        if ((section === "export" || section === "incremental") && !instanceBusy.value && !instanceNotice.value && !layers.draft) {
          void runP3Media(section === "export" ? "export" : "update");
        }
      } catch (cause) {
        if (epoch !== layerEpoch) return;
        p3LayerError.value = maintenanceError(cause);
      } finally { if (epoch === layerEpoch) loadingDetails.value = false; }
    }
    if (props.canDatadisk && section === "datadisk") {
      loadingDetails.value = true;
      try {
        const disks = await requestMaintenance("pool-datadisk-list");
        if (epoch !== layerEpoch) return;
        if (!isUniqueList(disks, (disk): disk is DataDiskItem => isRecord(disk) && hasText(disk.diskId) && hasText(disk.name) &&
          hasText(disk.osType) && isByteCount(disk.capacityBytes), disk => disk.diskId)) throw new Error("无法核实个人盘清单。");
        dataDisks.value = disks;
      } catch (cause) { if (epoch === layerEpoch) instanceError.value = maintenanceError(cause); }
      finally { if (epoch === layerEpoch) loadingDetails.value = false; }
    }
  }
  watch([() => panelOpen.value ? inspected.value : undefined, dialogSection, inspectRetry], () => {
    closeP3Media();
    void refreshP3AndDataDisks();
  }, { flush: "sync" });
  onBeforeUnmount(() => { layerEpoch++; });

  return {
    p3LayerError, loadingDetails, readP3Layers, refreshP3AndDataDisks
  };
}
