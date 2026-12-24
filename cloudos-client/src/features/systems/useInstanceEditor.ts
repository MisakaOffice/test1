import { computed, ref, shallowRef, watch } from "vue";
import { hasText, isRecord } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import { isWindowsMode, type WindowsMode } from "./desktopTypes";
import type { useDesktopState } from "./useDesktopState";
import type { useInventory } from "./useInventory";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "addNotice" | "inspected" | "inspectRetry" | "instanceError" | "instanceNotice" | "systems"
    | "dialog" | "panelOpen" | "dialogSection" | "p3Layers" | "instanceBusy" | "locked"
    | "selectedSystem"
  > &
  Pick<ReturnType<typeof useInventory>, "imports" | "ambiguousIds" | "loadImports" | "recordWindowsBoot" | "windowsBoot">;

export function useInstanceEditor(context: Context) {
  const {
    props, addNotice, inspected, inspectRetry, instanceError, instanceNotice, systems, dialog, panelOpen,
    dialogSection, p3Layers, recordWindowsBoot, instanceBusy, locked, selectedSystem, imports, ambiguousIds,
    loadImports, windowsBoot
  } = context;

  type LinuxInspection = {layout: string; assets: string; return: string};
  const inspection = shallowRef<{instanceId: string; needsDeployment: boolean; bootReason: string; canDelete: boolean; deleteReason: string; linux?: LinuxInspection; defaultMode?: WindowsMode}>();
  const confirmDeployment = ref(false);
  const inspectionError = ref("");
  const editName = ref("");
  const confirmDelete = ref(false);
  const trimmedEditName = computed(() => editName.value.trim());
  const renameTarget = computed(() => inspected.value
    ? (inspected.value.source === "linux-p3"
      ? (props.p3Manage ? { kind: "p3" as const, id: inspected.value.instanceId, name: inspected.value.name } : undefined)
      : (props.canRename ? { kind: "pool" as const, id: inspected.value.instanceId, name: inspected.value.name } : undefined))
    : (props.canRenameSystem && selectedSystem.value ? { kind: "system" as const, id: selectedSystem.value.id, name: selectedSystem.value.name } : undefined));
  const canSaveName = computed(() => !!renameTarget.value && !instanceBusy.value && !!trimmedEditName.value && trimmedEditName.value !== renameTarget.value.name);
  const deleteAllowed = computed(() => inspected.value?.source === "linux-p3"
    ? (!!props.p3Manage && !!p3Layers.value && !p3Layers.value.draft)
    : (!props.canInspect || (inspection.value?.instanceId === inspected.value?.instanceId && inspection.value?.canDelete === true)));
  const canDeleteInstance = computed(() => !!inspected.value && !ambiguousIds.value.has(inspected.value.instanceId) &&
    (inspected.value.source === "linux-p3" ? !!props.p3Manage : !!props.canDelete) &&
    deleteAllowed.value && !instanceBusy.value && confirmDelete.value);
  function resetInstanceForm(item?: { name: string }): void {
    editName.value = item?.name ?? "";
    confirmDelete.value = false;
    instanceBusy.value = undefined;
    instanceError.value = "";
    instanceNotice.value = "";
  }
  async function renameInstance(): Promise<void> {
    const target = renameTarget.value;
    if (!target || !canSaveName.value) return;
    const name = trimmedEditName.value;
    instanceBusy.value = "rename";
    instanceError.value = "";
    instanceNotice.value = "";
    try {
      if (target.kind === "p3") {
        await requestMaintenance("pool-p3-rename", { instanceId: target.id, name });
        await loadImports();
        const refreshed = imports.value.find((item) => item.source === "linux-p3" && item.instanceId === target.id);
        const current = inspected.value;
        inspected.value = refreshed ?? (current ? { ...current, name } : undefined);
      } else if (target.kind === "pool") {
        await requestMaintenance("pool-rename", { instanceId: target.id, name });
        await loadImports();
        const refreshed = imports.value.find((item) => !item.source && item.instanceId === target.id);
        const current = inspected.value;
        inspected.value = refreshed ?? (current ? { ...current, name } : undefined);
      } else {
        await requestMaintenance("factory-rename", { systemId: target.id, name });
        systems.value = systems.value.map((system) => system.id === target.id ? { ...system, name } : system);
      }
      editName.value = name;
      instanceNotice.value = "名称已更新为 " + name + "。";
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; }
  }
  async function deleteInstance(): Promise<void> {
    const target = inspected.value;
    if (!target || !canDeleteInstance.value) return;
    instanceBusy.value = "delete";
    instanceError.value = "";
    instanceNotice.value = "";
    try {
      await requestMaintenance(target.source === "linux-p3" ? "pool-p3-delete" : "pool-delete", { instanceId: target.instanceId });
      await loadImports();
      inspected.value = undefined;
      dialog.value = undefined;
      addNotice.value = "已删除系统 " + target.name + "。";
      resetInstanceForm();
    } catch (cause) { instanceError.value = maintenanceError(cause); instanceBusy.value = undefined; }
  }

  async function deployInstance(): Promise<void> {
    const id = inspected.value?.instanceId;
    if (!props.canDeploy || !id || inspected.value?.source || inspection.value?.instanceId !== id || !inspection.value.needsDeployment || !confirmDeployment.value || locked.value) return;
    instanceBusy.value = "deploy";
    instanceError.value = instanceNotice.value = "";
    try {
      const receipt = await requestMaintenance("pool-deploy-boot", {instanceId:id});
      if (!isRecord(receipt) || receipt.schemaVersion !== 1 || receipt.instanceId !== id || receipt.status !== "registered" ||
          typeof receipt.firmwareEntry !== "string" || !/^Boot[0-9A-F]{4}$/.test(receipt.firmwareEntry)) throw new Error("未收到此实例的有效部署回执，请重新检查。");
      instanceNotice.value = `已登记专属启动项 ${receipt.firmwareEntry}，未重启电脑。`;
      if (typeof addNotice.value === "string" && addNotice.value.includes(`已导入 ${inspected.value?.name ?? ""}。`)) addNotice.value = "";
      delete windowsBoot.value[`pool:${id}`];
    } catch (cause) { instanceError.value = maintenanceError(cause); }
    finally { instanceBusy.value = undefined; confirmDeployment.value = false; inspectRetry.value++; }
  }
  watch([() => panelOpen.value && props.canInspect && (dialogSection.value === "info" || dialogSection.value === "deploy" ||
    (dialogSection.value === "delete" && !inspected.value?.source)) ? inspected.value : undefined, inspectRetry], async ([item], _, onCleanup) => {
    let current = true;
    onCleanup(() => { current = false; });
    inspection.value = undefined;
    inspectionError.value = "";
    confirmDeployment.value = false;
    confirmDelete.value = false;
    if (!item) return;
    const {instanceId: id, source} = item;
    try {
      const data = await requestMaintenance("pool-inspect", source ? {instanceId: id, source} : {instanceId: id});
      if (!current) return;
      if (!isRecord(data) || data.instanceId !== id || data.source !== source || typeof data.bootable !== "boolean" || !hasText(data.bootReason) ||
          typeof data.canDelete !== "boolean" || typeof data.deleteReason !== "string") throw new Error("无法核实所选实例的检查结果。");
      let linux: LinuxInspection | undefined;
      const isLinux = inspected.value?.osType === "linux";
      if (isLinux && data.linuxInspection !== undefined) {
        const report = data.linuxInspection;
        if (!isRecord(report) || !hasText(report.layout) || !hasText(report.assets) || !hasText(report.return)) throw new Error("Linux 分层检查结果不完整，请重新检查此实例。");
        linux = {layout: report.layout, assets: report.assets, return: report.return};
      }
      const windows = !source && item.osType.toLowerCase() === "windows";
      const defaultMode = windows ? data.defaultMode ?? "restore" : undefined;
      if (defaultMode !== undefined && !isWindowsMode(defaultMode)) throw new Error("无法核实 Windows 默认启动模式。");
      const needsDeployment = windows && data.bootState === "deployment-needed";
      if (windows) recordWindowsBoot(item, data);
      inspection.value = {instanceId: id, needsDeployment, bootReason: data.bootReason, canDelete: data.canDelete, deleteReason: data.deleteReason, linux, defaultMode};
    } catch (cause) { if (current) inspectionError.value = maintenanceError(cause); }
  }, { flush: "sync" });

  return {
    inspection, confirmDeployment, inspectionError, editName, confirmDelete, renameTarget, canSaveName,
    deleteAllowed, canDeleteInstance, resetInstanceForm, renameInstance, deleteInstance, deployInstance
  };
}
