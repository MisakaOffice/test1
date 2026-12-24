import { computed } from "vue";
import type { useDesktopState } from "./useDesktopState";
import type { useInstanceEditor } from "./useInstanceEditor";
import type { useSystemMenu } from "./useSystemMenu";
import type { useDesktopRestore } from "../restore/useDesktopRestore";

type Context = Pick<ReturnType<typeof useDesktopState>, "props" | "inspected" | "desktop"> &
  Pick<ReturnType<typeof useInstanceEditor>, "inspection" | "inspectionError"> &
  Pick<ReturnType<typeof useSystemMenu>, "activeCard" | "startReason"> &
  Pick<ReturnType<typeof useDesktopRestore>, "statusHint">;

export function useSystemInfo(context: Context) {
  const {
    props, inspected, desktop, inspection, inspectionError, activeCard, startReason, statusHint
  } = context;

  const infoStatus = computed(() => {
    if (inspected.value) return inspectionError.value || inspection.value?.bootReason || (props.canInspect ? "正在检查此实例的映像与引导资源…" :
      inspected.value.bootReason || (activeCard.value && startReason(activeCard.value)) || "启动前需检查此实例");
    return (activeCard.value && startReason(activeCard.value)) || statusHint.value || (desktop.value?.ready ? "就绪" : "尚未就绪");
  });

  return {
    infoStatus
  };
}
