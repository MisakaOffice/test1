import { computed, ref, shallowRef, watch } from "vue";
import type { CloudOSPortableAction } from "../../contracts/portable-types";
import { hasText, isByteCount, isRecord, isUniqueList } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useInventory } from "../systems/useInventory";
import type { useDesktopStatus } from "../systems/useDesktopStatus";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "instanceError" | "instanceNotice" | "portableAction" | "imageNotice"
    | "panelOpen" | "dialogSection" | "p3Layers" | "instanceBusy" | "imageUpdates" | "canEdit"
    | "p3ManageLocked" | "closePanel"
  > &
  Pick<ReturnType<typeof useInventory>, "showGrid" | "refreshInstance"> &
  Pick<ReturnType<typeof useDesktopStatus>, "checkDesktop">;

export function usePortableMedia(context: Context) {
  const {
    props, inspected, instanceError, instanceNotice, portableAction, imageNotice, panelOpen, dialogSection,
    p3Layers, instanceBusy, imageUpdates, canEdit, p3ManageLocked, closePanel, showGrid, refreshInstance,
    checkDesktop
  } = context;

  type P3Device = { id: string; label: string };
  type P3File = { name: string; sizeBytes: number };
  type P3Preview = { manifestSha256: string; sourceSystem: string; revision: number; bytes: number };
  const p3Media = ref<"export" | "update">();
  const p3Devices = shallowRef<P3Device[]>([]);
  const p3Files = shallowRef<P3File[]>([]);
  const p3Device = ref("");
  const p3File = ref("");
  const p3Preview = shallowRef<P3Preview>();
  const p3ExportNameValid = computed(() => /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.cloudos\.qcow2$/.test(p3File.value) &&
    !/^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])\./i.test(p3File.value));
  const p3MediaLocked = computed(() => p3ManageLocked.value || !p3Layers.value || !!p3Layers.value.draft);
  watch([p3Device, p3File], () => { p3Preview.value = undefined; }, { flush: "sync" });
  function closeP3Media(): void {
    p3Media.value = undefined;
    p3Devices.value = [];
    p3Files.value = [];
    p3Device.value = p3File.value = "";
    p3Preview.value = undefined;
  }
  function isManifestDigest(value: unknown): value is string {
    return typeof value === "string" && /^[a-f0-9]{64}$/i.test(value);
  }
  async function runP3Media(step: "export" | "update" | "files" | "preview" | "confirm"): Promise<void> {
    const item = inspected.value, layers = p3Layers.value;
    if (!props.p3Manage || item?.source !== "linux-p3" || !layers || p3MediaLocked.value) return;
    instanceBusy.value = "p3-media";
    instanceError.value = instanceNotice.value = "";
    try {
      if (step === "export" || step === "update") {
        closeP3Media();
        p3Media.value = step;
        if (step === "export") p3File.value = `linux-${item.instanceId}-r${layers.currentRevision}.cloudos.qcow2`;
        const devices = await requestMaintenance("pool-devices");
        if (!isUniqueList(devices, (device): device is P3Device => isRecord(device) && hasText(device.id) && typeof device.label === "string", device => device.id)) throw new Error("移动盘清单无效。");
        p3Devices.value = devices;
        return;
      }
      const device = p3Device.value, file = p3File.value;
      if (!p3Devices.value.some(entry => entry.id === device)) return;
      if (step === "files") {
        p3File.value = "";
        p3Files.value = [];
        const files = await requestMaintenance("pool-files", { device });
        if (!isUniqueList(files, (entry): entry is P3File => isRecord(entry) && hasText(entry.name) && isByteCount(entry.sizeBytes), entry => entry.name)) throw new Error("移动盘映像清单无效。");
        p3Files.value = files;
        return;
      }
      const args = { instanceId: item.instanceId, device, file };
      if (p3Media.value === "export" && step === "confirm" && p3ExportNameValid.value) {
        const result = await requestMaintenance("pool-p3-export", args);
        if (!isRecord(result) || result.instanceId !== item.instanceId || result.file !== file || !isManifestDigest(result.manifestSha256)) throw new Error("未收到匹配的 Linux 导出回执，请核对移动盘。");
        closeP3Media();
        instanceNotice.value = `已导出 ${file}。清单 SHA-256：${result.manifestSha256}`;
        return;
      }
      if (p3Media.value !== "update" || !p3Files.value.some(entry => entry.name === file)) return;
      const preview = p3Preview.value;
      p3Preview.value = undefined;
      if (step === "preview") {
        const data = await requestMaintenance("pool-p3-update-preview", args);
        if (!isRecord(data) || !isManifestDigest(data.manifestSha256) || !hasText(data.sourceSystem) || data.slot !== "V1" ||
            !isByteCount(data.revision) || data.revision <= layers.currentRevision || !isByteCount(data.bytes) || !data.bytes) throw new Error("未收到有效的较新 V1 清单和摘要，不能更新。");
        if (item === inspected.value && device === p3Device.value && file === p3File.value) {
          p3Preview.value = { manifestSha256: data.manifestSha256, sourceSystem: data.sourceSystem, revision: data.revision, bytes: data.bytes };
        }
      } else if (preview) {
        const result = await requestMaintenance("pool-p3-update", { ...args, manifestSha256: preview.manifestSha256 });
        if (!isRecord(result) || result.instanceId !== item.instanceId) throw new Error("未收到匹配的 Linux 更新回执，请重新检查此实例。");
        await refreshInstance(item);
        instanceNotice.value = `已从移动盘更新至 V1 r${preview.revision}，可在首页点击「启动系统」。`;
      }
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  function openPortable(action: CloudOSPortableAction): void {
    if (!canEdit.value || !imageUpdates.value) return;
    imageNotice.value = "";
    portableAction.value = action;
  }

  function closePortable(recheck: boolean): void {
    portableAction.value = undefined;
    if (showGrid.value) closePanel();
    if (recheck) checkDesktop();
  }
  watch([dialogSection, canEdit, imageUpdates], ([action, editable, updates]) => {
    if (panelOpen.value && !inspected.value && editable && updates && (action === "import" || action === "export")) openPortable(action);
  });

  return {
    p3Media, p3Devices, p3Files, p3Device, p3File, p3Preview, p3ExportNameValid, p3MediaLocked, closeP3Media,
    runP3Media, closePortable
  };
}
