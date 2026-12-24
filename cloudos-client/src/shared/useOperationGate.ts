import { computed, onScopeDispose, ref, shallowRef } from "vue";

export type Operation = "discover" | "status" | "start" | "mode" | "create" | "rollback" | "image";
type InstanceOperation = "rename" | "delete" | "deploy" | "p3-manage" | "p3-media" | "win-slot" | "win-mode" | "win-resolve" | "datadisk";

interface OperationHooks {
  blocked: () => boolean;
  onBegin?: () => void;
  onTimeout?: () => void;
  onSettled?: (operation: Operation) => void;
  failureMessage?: (operation: Operation, message: string, code: unknown, imageNeedsGrant: boolean) => string;
}

export function useOperationGate(hooks: OperationHooks) {
  const instanceBusy = ref<InstanceOperation>();
  const pending = ref<Operation>();
  const slowOperation = ref(false);
  const error = shallowRef<{ operation: Operation; message: string }>();
  const needsCheck = ref(false);
  const locked = computed(() => !!instanceBusy.value || hooks.blocked() || (pending.value !== undefined && pending.value !== "status"));
  let requestId = 0;
  let waitTimer: ReturnType<typeof setTimeout> | undefined;

  function invalidate(): void {
    requestId++;
    clearTimeout(waitTimer);
  }
  onScopeDispose(invalidate);

  function cancelStatus(): void {
    if (pending.value !== "status") return;
    invalidate();
    pending.value = undefined;
  }

  function progressGuard(operation: Operation) {
    const request = requestId;
    return () => request === requestId && pending.value === operation;
  }

  async function run<Result>(operation: Operation, invoke: () => Promise<Result>, apply: (result: Result) => void, imageNeedsGrant = true): Promise<void> {
    invalidate();
    const request = requestId;
    slowOperation.value = false;
    pending.value = operation;
    error.value = undefined;
    hooks.onBegin?.();
    waitTimer = setTimeout(() => {
      if (request !== requestId) return;
      if (operation === "discover" || operation === "status") {
        invalidate();
        hooks.onTimeout?.();
        pending.value = undefined;
        needsCheck.value = true;
        error.value = { operation, message: "检查系统超时，请重试。" };
      } else {
        slowOperation.value = true;
      }
    }, 30_000);
    try {
      const result = await invoke();
      if (request === requestId) apply(result);
    } catch (cause) {
      if (request !== requestId) return;
      needsCheck.value = true;
      const message = cause instanceof Error && cause.message ? cause.message : "操作未完成，请重新检查系统。";
      const code = cause instanceof Error ? cause.cause : undefined;
      error.value = { operation, message: hooks.failureMessage?.(operation, message, code, imageNeedsGrant) ?? message };
    } finally {
      if (request === requestId) {
        clearTimeout(waitTimer);
        pending.value = undefined;
        hooks.onSettled?.(operation);
      }
    }
  }

  return { instanceBusy, pending, slowOperation, error, needsCheck, locked, run, cancelStatus, progressGuard };
}
