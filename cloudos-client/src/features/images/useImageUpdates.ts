import { computed } from "vue";
import { formatLanRevision } from "../../adapters/confirmation-text";
import { isCloudOSDesktopSnapshotProgress } from "../../contracts/simple-types";
import { isRecord } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import { importKey } from "../systems/desktopTypes";
import type { useDesktopState } from "../systems/useDesktopState";
import type { useInventory } from "../systems/useInventory";
import type { useDesktopStatus } from "../systems/useDesktopStatus";
import type { useImageActions } from "./useImageActions";
import type { useDesktopRestore } from "../restore/useDesktopRestore";
import type { useSystemBoot } from "../boot/useSystemBoot";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "inspected" | "instanceError" | "instanceNotice" | "desktop" | "snapshotId"
    | "snapshotCreation" | "createdSnapshot" | "dialogSection" | "p3Layers" | "draftByKey" | "instanceBusy"
    | "pending" | "imageUpdates" | "baseline" | "canEdit" | "p3ManageLocked" | "closePanel"
  > &
  Pick<ReturnType<typeof useInventory>, "refreshInstance"> &
  Pick<ReturnType<typeof useDesktopStatus>, "runDesktop"> &
  Pick<ReturnType<typeof useImageActions>, "imageActions" | "runImage"> &
  Pick<ReturnType<typeof useDesktopRestore>,
    | "canKeep" | "canUseSnapshots" | "imageKeepMode" | "keepChanges"
  > &
  Pick<ReturnType<typeof useSystemBoot>, "startInstance">;

export function useImageUpdates(context: Context) {
  const {
    props, inspected, instanceError, instanceNotice, desktop, snapshotId, snapshotCreation, createdSnapshot,
    dialogSection, p3Layers, draftByKey, instanceBusy, pending, imageUpdates, baseline, canEdit,
    p3ManageLocked, closePanel, refreshInstance, runDesktop, imageActions, runImage, canKeep,
    canUseSnapshots, imageKeepMode, keepChanges, startInstance
  } = context;

  async function manageP3Draft(action: "begin" | "publish" | "discard"): Promise<void> {
    const item = inspected.value;
    if (!props.p3Manage || !item || item.source !== "linux-p3" || p3ManageLocked.value || !p3Layers.value) return;
    if (action === "begin" && p3Layers.value.draft) { void startInstance(item, "draft"); return; }
    if (action !== "begin" && !p3Layers.value.draft) return;
    instanceBusy.value = "p3-manage"; instanceError.value = instanceNotice.value = "";
    try {
      const result = await requestMaintenance("pool-p3-draft", {instanceId: item.instanceId, action});
      if (!isRecord(result) || result.instanceId !== item.instanceId) throw new Error("未收到此实例的草稿操作回执。");
      draftByKey.value[importKey(item)] = action === "begin";
      if (action !== "begin") {
        await refreshInstance(item);
        instanceNotice.value = action === "publish" ? "已合并更新草稿并发布为新 V1。" : "已放弃更新草稿。";
      }
    } catch (cause) { instanceError.value = maintenanceError(cause); return; }
    finally { instanceBusy.value = undefined; }
    if (action === "begin" && inspected.value === item && dialogSection.value === "update-mode") void startInstance(item, "draft");
  }
  const draftDescription = computed(() => {
    const layers = p3Layers.value;
    if (!layers) return "";
    const slot = layers.draft?.baseSlot ?? (layers.hasV1 ? "v1" : "v0");
    const base = slot === "v1" ? `V1 r${layers.draft?.baseRevision ?? layers.currentRevision}` : "V0";
    return `${layers.draft ? `继续基于 ${base} 的更新草稿` : `从最新发布的 ${base} 创建独立更新草稿`}，通过启动检查后进入系统。修改系统盘后请重启并选择「合并映像」。普通启动不会进入草稿。`;
  });
  const p3Versions = computed(() => {
    const layers = p3Layers.value;
    if (!layers?.draft) return;
    const before = layers.hasV1 ? `V1 r${layers.currentRevision}` : "V0";
    return { before, after: `V1 r${layers.nextRevision}`, discard: `${before}（保持不变，草稿内容丢弃）` };
  });
  const mergeKind = computed<"publish" | "snapshot" | undefined>(() => {
    if (inspected.value || !desktop.value) return undefined;
    if (imageUpdates.value) return imageActions.value.includes("publish") ? "publish" : undefined;
    return desktop.value.mode === "keep" && canUseSnapshots.value ? "snapshot" : undefined;
  });
  const canMerge = computed(() => !!mergeKind.value && canEdit.value);
  const discardTarget = computed(() => baseline.value ?? desktop.value?.snapshots.slice().sort((left, right) => right.createdAt.localeCompare(left.createdAt))[0]);
  const canDiscardMerge = computed(() => canEdit.value && (mergeKind.value === "publish" ? imageActions.value.includes("discard") : mergeKind.value === "snapshot" && !!discardTarget.value));
  const mergeVersions = computed(() => {
    const updates = imageUpdates.value;
    if (updates) {
      const current = updates.publishedRevision && (!updates.persistent || updates.version === "V1") ? formatLanRevision(updates.publishedRevision) : updates.version;
      const next = updates.publishedRevision ? formatLanRevision(updates.publishedRevision + 1) : "V1 r1";
      const discard = updates.persistent ? "（保持不变，不还原期间的更改丢弃）" : "（保持不变，草稿内容丢弃）";
      return { before: current + "（当前默认启动）", after: next + "（新的还原点）", discard: current + discard };
    }
    const point = baseline.value;
    const target = discardTarget.value;
    const before = point ? "快照「" + point.name + "」（当前还原基准）" : "未设置还原基准（映像更新模式）";
    return { before, after: "新快照（以合并时间命名，设为还原基准）", discard: target ? "快照「" + target.name + "」（下次启动还原到此，未保存的更改丢弃）" : "无可用快照，无法放弃合并" };
  });
  function confirmMerge(): void {
    const kind = mergeKind.value;
    closePanel();
    if (!kind || !canMerge.value) return;
    if (kind === "publish") { runImage("publish"); return; }
    const now = new Date();
    const pad = (value: number) => String(value).padStart(2, "0");
    const name = "合并 " + [now.getFullYear(), pad(now.getMonth() + 1), pad(now.getDate())].join("-") + " " + pad(now.getHours()) + ":" + pad(now.getMinutes());
    const previousIds = new Set(desktop.value?.snapshots.map(({ id }) => id));
    snapshotCreation.value = { name };
    createdSnapshot.value = undefined;
    runDesktop("create", (id) => props.runtime.desktopCreate(id, name, (progress) => {
      if (pending.value === "create" && isCloudOSDesktopSnapshotProgress(progress)) snapshotCreation.value = { name, progress };
    }), (result) => {
      snapshotCreation.value = undefined;
      const created = result.snapshots.find((snapshot) => snapshot.name === name && !previousIds.has(snapshot.id));
      if (!created) throw new Error("本机未返回所请求的快照。");
      createdSnapshot.value = created;
      snapshotId.value = created.id;
      runDesktop("mode", (id) => props.runtime.desktopMode(id, "restore", created.id));
    });
  }
  function discardMerge(): void {
    const kind = mergeKind.value;
    closePanel();
    if (!canDiscardMerge.value) return;
    if (kind === "publish") { runImage("discard"); return; }
    const point = discardTarget.value;
    if (point) runDesktop("mode", (id) => props.runtime.desktopMode(id, "restore", point.id));
  }
  const updateModeOperation = computed<"update" | "resume" | "keep" | undefined>(() => {
    if (inspected.value || !desktop.value) return undefined;
    const updates = imageUpdates.value;
    if (updates) {
      if (imageKeepMode.value) return undefined;
      return imageActions.value.includes("resume") ? "resume" : imageActions.value.includes("update") ? "update" : undefined;
    }
    return canKeep.value ? "keep" : undefined;
  });
  const canEnterUpdateMode = computed(() => !!updateModeOperation.value && canEdit.value);
  const updateDescription = computed(() => {
    if (updateModeOperation.value === "keep") return "进入后，下次启动将保留对 系统盘 的所有更改（安装软件、创建文件等），完成更改后请重启电脑点击对应映像选择 合并映像 选项完成更改。";
    if (!updateModeOperation.value) return "当前状态下不能进入映像更新模式，请检查启动状态和还原设置。";
    return `进入后将${updateModeOperation.value === "resume" ? "继续现有的更新草稿并" : "基于当前还原点创建更新草稿并"}启动 Windows，下次启动保留对 系统盘 的所有更改；完成更改后请重启电脑，点击对应映像选择「合并映像」发布为新还原点。`;
  });
  function confirmUpdateMode(): void {
    const operation = updateModeOperation.value;
    closePanel();
    if (!operation || !canEnterUpdateMode.value) return;
    if (operation === "keep") { keepChanges(); return; }
    runImage(operation);
  }

  return {
    manageP3Draft, draftDescription, p3Versions, mergeKind, canMerge, canDiscardMerge, mergeVersions,
    confirmMerge, discardMerge, updateModeOperation, canEnterUpdateMode, updateDescription,
    confirmUpdateMode
  };
}
