import { CLOUDOS_FACTORY_BASELINE_ID, isCloudOSDesktopImageUpdates, isCloudOSDesktopRepair, isCloudOSDesktopSnapshotName, samePublishedImage } from "../../contracts/simple-types";
import type { DesktopResult, DesktopStatus } from "./desktopTypes";
import { type Operation } from "../../shared/useOperationGate";
import type { useDesktopState } from "./useDesktopState";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "systems" | "systemId" | "desktop" | "repairState" | "repairAutoStarted"
    | "showLan" | "snapshotId" | "autoStartId" | "panelOpen" | "setSection" | "desktopByKey" | "error"
    | "needsCheck" | "locked" | "run" | "selectedSystem" | "imageUpdates" | "selectedRestorePoint"
    | "canRecheck"
  >;

export function useDesktopStatus(context: Context) {
  const {
    props, inspected, systems, systemId, desktop, repairState, repairAutoStarted, showLan, snapshotId,
    autoStartId, panelOpen, setSection, desktopByKey, error, needsCheck, locked, run, selectedSystem,
    imageUpdates, selectedRestorePoint, canRecheck
  } = context;

  function runDesktop(
    operation: Exclude<Operation, "discover">,
    invoke: (id: string) => Promise<DesktopResult>,
    onSuccess?: (status: DesktopStatus) => void,
    imageNeedsGrant?: boolean
  ): void {
    const id = systemId.value;
    void run(operation, () => invoke(id), (result) => {
      if (result?.ok === false) {
        if (operation !== "status" && result.errorCode === "cancelled") {
          error.value = { operation, message: result.message };
          return;
        }
        throw new Error(result.message, { cause: result.errorCode });
      }
      if (result?.ok !== true || result.systemId !== id ||
        (result.mode !== "keep" && result.mode !== "restore") || typeof result.baseline !== "string" ||
        typeof result.ready !== "boolean" || typeof result.canSnapshot !== "boolean" ||
        (result.reason !== undefined && typeof result.reason !== "string") || !Array.isArray(result.snapshots) ||
        (result.imageUpdates !== undefined && !isCloudOSDesktopImageUpdates(result.imageUpdates, result.mode)) ||
        (operation === "mode" && imageUpdates.value && (!result.imageUpdates || result.imageUpdates.persistent ||
          result.imageUpdates.draft !== imageUpdates.value.draft || !samePublishedImage(imageUpdates.value, result.imageUpdates))) ||
        (result.repair !== undefined && (!isCloudOSDesktopRepair(result.repair) || !result.imageUpdates || (operation !== "status" && operation !== "start"))) ||
        ((operation === "image" || (operation === "start" && imageUpdates.value)) && !result.imageUpdates) ||
        (result.factoryBaseline !== undefined && (!result.factoryBaseline || result.factoryBaseline.id !== CLOUDOS_FACTORY_BASELINE_ID ||
          !isCloudOSDesktopSnapshotName(result.factoryBaseline.name) || result.canSnapshot || result.snapshots.length !== 0 ||
          (!result.imageUpdates && result.baseline !== (result.mode === "restore" ? CLOUDOS_FACTORY_BASELINE_ID : "")))) ||
        !result.snapshots.every((item) => item && typeof item.id === "string" && item.id !== "" &&
          typeof item.name === "string" && typeof item.createdAt === "string")) {
        throw new Error("无法核实所选系统的状态。");
      }
      desktop.value = result;
      needsCheck.value = false;
      desktopByKey.value = { ...desktopByKey.value, [id]: result };
      if (!selectedRestorePoint.value) snapshotId.value = "";
      if (operation === "status") {
        repairState.value = result.repair?.phase === "scheduled" ? undefined : result.repair;
        if (!panelOpen.value && !inspected.value && result.repair?.phase === "completed" && result.ready && !repairAutoStarted.value) {
          repairAutoStarted.value = true;
          autoStartId.value = id;
        }
      }
      onSuccess?.(result);
    }, imageNeedsGrant);
  }

  function checkDesktop(): void {
    if (!systemId.value || locked.value) return;
    runDesktop("status", (id) => props.runtime.desktopStatus(id));
  }
  function discoverSystems(): void {
    void run("discover", () => props.runtime.discover(), (result) => {
      if (!("systems" in result)) throw new Error(result.message);
      systems.value = result.systems.map(({ id, name, osType, version }) => ({ id, name, osType, version }));
      needsCheck.value = false;
      const initial = systems.value.find(system => system.id === props.initialSystemId);
      if (initial || (!props.initialSystemId && systems.value.length === 1)) {
        systemId.value = (initial ?? systems.value[0]).id;
        if (selectedSystem.value?.osType === "windows") {
          if (initial && !showLan.value) setSection("boot");
          runDesktop("status", (id) => props.runtime.desktopStatus(id));
        }
      }
    });
  }

  function recheck(): void {
    if (!canRecheck.value) return;
    if (systemId.value) checkDesktop();
    else discoverSystems();
  }

  return {
    runDesktop, checkDesktop, discoverSystems, recheck
  };
}
