import { computed, ref } from "vue";
import { formatLanRevision, CLOUDOS_DESKTOP_IMAGE_ACTIONS } from "../../adapters/confirmation-text";
import { canRunCloudOSDesktopImage, cloudOSDesktopImageNeedsGrant, cloudOSDesktopImageStartsWindows, isPersistentImageOperation, matchesPersistentImageResult } from "../../contracts/simple-types";
import type { CloudOSDesktopImageOperation, CloudOSImageSlot } from "../../contracts/simple-types";
import type { DesktopStatus } from "../systems/desktopTypes";
import { formatGiB } from "../../shared/formatGiB";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useDesktopStatus } from "../systems/useDesktopStatus";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "startRequested" | "imageNotice" | "imageUpdates" | "canEdit" | "desktop"
  > &
  Pick<ReturnType<typeof useDesktopStatus>, "runDesktop">;

export function useImageActions(context: Context) {
  const {
    props, startRequested, imageNotice, imageUpdates, canEdit, desktop, runDesktop
  } = context;

  const imageActions = computed(() => {
    const updates = imageUpdates.value;
    const mode = desktop.value?.mode;
    return updates && mode ? (Object.keys(CLOUDOS_DESKTOP_IMAGE_ACTIONS) as CloudOSDesktopImageOperation[])
      .filter((operation) => canRunCloudOSDesktopImage(updates, operation, mode)) : [];
  });
  function imageSlotLabel(slot: CloudOSImageSlot): string {
    const updates = imageUpdates.value;
    if (slot === "V0") return "V0 · 根还原点";
    if (updates?.publishedRevision) return `${formatLanRevision(updates.publishedRevision)} · 最新已发布更新`;
    return "V1 · 最新已发布更新（旧版／待比对）";
  }
  const pendingImageOperation = ref<CloudOSDesktopImageOperation>();
  function runImage(operation: CloudOSDesktopImageOperation, onSuccess?: (result: DesktopStatus) => void): void {
    const updates = imageUpdates.value;
    if (!canEdit.value || !updates || !imageActions.value.includes(operation)) return;
    pendingImageOperation.value = operation;
    runDesktop("image", async (id) => {
      const result = await props.runtime.desktopImage(id, operation);
      if (result.ok && isPersistentImageOperation(operation) && !matchesPersistentImageResult(updates, operation, result)) {
        throw new Error("无法核实不还原工作层的处理结果。");
      }
      return result;
    }, (result) => {
      if (cloudOSDesktopImageStartsWindows(operation)) {
        startRequested.value = true;
      } else if (operation === "reclaim") {
        imageNotice.value = `清理空间已完成，已释放 ${formatGiB(result.imageUpdates?.reclaimed?.bytes ?? 0)}。`;
      } else if (operation === "compact-base") {
        imageNotice.value = `母盘压缩已完成，已节省 ${formatGiB(result.imageUpdates?.compactedBytes ?? 0)}。`;
      } else {
        const action = operation === "rollback" ? "切换默认启动" : CLOUDOS_DESKTOP_IMAGE_ACTIONS[operation];
        imageNotice.value = `${action}已完成。默认启动：${result.imageUpdates?.version}。`;
      }
      onSuccess?.(result);
    }, cloudOSDesktopImageNeedsGrant(updates, operation));
  }
  function switchImageSlot(slot: CloudOSImageSlot): void {
    if (!canEdit.value || !imageActions.value.includes("rollback") || slot !== imageUpdates.value?.previous) return;
    runImage("rollback");
  }

  return {
    imageActions, imageSlotLabel, pendingImageOperation, runImage, switchImageSlot
  };
}
