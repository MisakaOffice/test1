import { readonly, ref } from "vue";

const loginOpen = ref(false);
const password = ref("");
const busy = ref(false);
const error = ref("");
const authenticated = ref(false);
let pendingAction: (() => void) | undefined;

async function submitAdminLogin(): Promise<void> {
  if (busy.value || !password.value) return;
  const bridge = typeof window !== "undefined" ? window.cloudosMaintenance?.loginAdmin : undefined;
  if (typeof bridge !== "function") {
    error.value = "管理员登录接口不可用，请配对升级界面和运行时。";
    return;
  }
  busy.value = true;
  error.value = "";
  const candidate = password.value;
  password.value = "";
  try {
    const result = await bridge(candidate);
    if (!result?.ok || !result.authenticated) {
      error.value = result?.message || "管理员密码错误，请重新输入。";
      return;
    }
    authenticated.value = true;
    loginOpen.value = false;
    const action = pendingAction;
    pendingAction = undefined;
    action?.();
  } catch (cause) {
    error.value = cause instanceof Error && cause.message ? cause.message : "管理员登录失败，请稍后重试。";
  } finally {
    busy.value = false;
  }
}

export function requireAdminAuth(action: () => void): void {
  if (authenticated.value) {
    action();
    return;
  }
  pendingAction = action;
  password.value = "";
  error.value = "";
  loginOpen.value = true;
}

export function closeAdminLogin(): void {
  if (busy.value) return;
  loginOpen.value = false;
  password.value = "";
  error.value = "";
  pendingAction = undefined;
}

export async function logoutAdmin(): Promise<void> {
  authenticated.value = false;
  loginOpen.value = false;
  pendingAction = undefined;
  try {
    await window.cloudosMaintenance?.logoutAdmin?.();
  } catch {
    // 本地会话已退出。
  }
}

export function resetAdminAuthState(): void {
  loginOpen.value = false;
  password.value = "";
  busy.value = false;
  error.value = "";
  authenticated.value = false;
  pendingAction = undefined;
}

export function setAdminAuthenticatedForTest(value: boolean): void {
  resetAdminAuthState();
  authenticated.value = value;
}

export function useAdminAuth() {
  return {
    loginOpen,
    password,
    busy: readonly(busy),
    error,
    authenticated: readonly(authenticated),
    submitAdminLogin,
    closeAdminLogin,
    logoutAdmin
  };
}
