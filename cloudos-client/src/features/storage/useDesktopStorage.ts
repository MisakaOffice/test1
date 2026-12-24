import { computed, ref } from "vue";
import { Modal as AModal, message } from "ant-design-vue";
import { type DataDiskItem } from "./PersonalDiskPanel.vue";
import { cloudOSDesktopCompactEstimateBytes, cloudOSDesktopReclaimableBytes } from "../../contracts/simple-types";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import { formatGiB } from "../../shared/formatGiB";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useInventory } from "../systems/useInventory";
import type { useDesktopStatus } from "../systems/useDesktopStatus";
import type { useInstanceDetails } from "../systems/useInstanceDetails";
import type { useImageActions } from "../images/useImageActions";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "instanceError" | "instanceNotice" | "newDataDiskName" | "instanceBusy"
    | "pending" | "imageUpdates" | "canEdit"
  > &
  Pick<ReturnType<typeof useInventory>, "refreshInstance"> &
  Pick<ReturnType<typeof useDesktopStatus>, "checkDesktop"> &
  Pick<ReturnType<typeof useInstanceDetails>, "refreshP3AndDataDisks"> &
  Pick<ReturnType<typeof useImageActions>, "imageActions" | "pendingImageOperation" | "runImage">;

export function useDesktopStorage(context: Context) {
  const {
    props, inspected, instanceError, instanceNotice, newDataDiskName, instanceBusy, pending, imageUpdates,
    canEdit, refreshInstance, checkDesktop, refreshP3AndDataDisks, imageActions, pendingImageOperation,
    runImage
  } = context;

  const newDataDiskMiB = ref(1024);
  async function createDataDisk(): Promise<void> {
    const item = inspected.value, name = newDataDiskName.value.trim();
    if (!props.canDatadisk || !item || !name || instanceBusy.value) return;
    instanceBusy.value = "datadisk"; instanceError.value = instanceNotice.value = "";
    try {
      await requestMaintenance("pool-datadisk-create", {name, osType: item.osType.toLowerCase(), capacityMiB: Number(newDataDiskMiB.value) || 1024});
      newDataDiskName.value = "";
      await refreshP3AndDataDisks();
      instanceNotice.value = `已按需创建个人数据盘「${name}」（未自动绑定）。`;
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  async function toggleBindDataDisk(disk: DataDiskItem, bind: boolean): Promise<void> {
    const item = inspected.value;
    if (!props.canDatadisk || !item || instanceBusy.value) return;
    instanceBusy.value = "datadisk"; instanceError.value = instanceNotice.value = "";
    try {
      const payload: Record<string, string> = {diskId: disk.diskId, instanceId: item.instanceId, osType: item.osType.toLowerCase()};
      if (item.source) payload.source = item.source;
      await requestMaintenance(bind ? "pool-datadisk-bind" : "pool-datadisk-unbind", payload);
      await refreshInstance(item);
      instanceNotice.value = bind ? `已绑定个人数据盘「${disk.name}」。` : `已解绑个人数据盘「${disk.name}」，个人数据保留。`;
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  const imageStorage = computed(() => inspected.value ? undefined : imageUpdates.value?.storage);
  const imageStorageWarning = computed(() => inspected.value ? undefined : imageUpdates.value?.storageWarning);
  const reclaimableBytes = computed(() => cloudOSDesktopReclaimableBytes(imageStorage.value));
  const canReclaim = computed(() => canEdit.value && !!imageStorage.value && reclaimableBytes.value > 0 && imageActions.value.includes("reclaim"));
  const compactEstimateBytes = computed(() => cloudOSDesktopCompactEstimateBytes(imageStorage.value));
  const compactEstimateLabel = computed(() => compactEstimateBytes.value > 0 ? `约可节省 ${formatGiB(compactEstimateBytes.value)}` : "需要评估");
  const canCompactBase = computed(() => canEdit.value && !!imageStorage.value && !imageStorage.value.baseDynamic && imageActions.value.includes("compact-base"));
  const compactingBase = computed(() => pending.value === "image" && pendingImageOperation.value === "compact-base");
  function reclaimSpace(): void {
    if (!canReclaim.value) return;
    const releasable = formatGiB(reclaimableBytes.value);
    AModal.confirm({
      title: "清理空间",
      content: `将删除未被任何还原点引用的残留子盘文件，可释放约 ${releasable}。不会改动 V0、已发布还原点或默认启动，也不会重启。`,
      okText: "清理",
      cancelText: "取消",
      onOk: () => {
        runImage("reclaim", (result) => {
          message.success(`已释放 ${formatGiB(result.imageUpdates?.reclaimed?.bytes ?? 0)}`);
          void Promise.resolve().then(checkDesktop);
        });
      }
    });
  }
  function compactBase(): void {
    if (!canCompactBase.value || !imageStorage.value) return;
    const estimate = compactEstimateBytes.value > 0 ? `预计可节省 ${formatGiB(compactEstimateBytes.value)}。` : "节省量需在压缩完成后才能确定。";
    const needed = formatGiB(Math.max(0, imageStorage.value.baseBytes - compactEstimateBytes.value));
    AModal.confirm({
      title: "压缩母盘",
      content: `将把 V0 母盘重写为动态（稀疏）VHDX，只丢弃全零与 NTFS 空闲块，系统内容、已发布还原点和默认启动保持不变。${estimate}过程需要约 ${needed} 临时空间，耗时数分钟，期间请勿关机或断电；完成前无法启动系统。`,
      okText: "开始压缩",
      cancelText: "取消",
      onOk: () => {
        runImage("compact-base", (result) => {
          message.success(`压缩完成，已节省 ${formatGiB(result.imageUpdates?.compactedBytes ?? 0)}`);
          void Promise.resolve().then(checkDesktop);
        });
      }
    });
  }

  return {
    createDataDisk, toggleBindDataDisk, imageStorage, imageStorageWarning, reclaimableBytes, canReclaim,
    compactEstimateLabel, canCompactBase, compactingBase, reclaimSpace, compactBase
  };
}
