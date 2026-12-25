import { scryptSync, timingSafeEqual } from "node:crypto";

export const DEFAULT_ADMIN_PASSWORD = "OpenTCI@123";
const PASSWORD_SALT = "opentci-admin-auth-v1";
const PASSWORD_HASH = Buffer.from("7963865c86b1d8a3e9bf55dba751b36c0af7077a786fb455e98293024e4db584", "hex");
const MAX_ATTEMPTS = 5;
const LOCKOUT_MS = 30_000;

type InvokeEvent = Electron.IpcMainInvokeEvent;
type Sender = InvokeEvent["sender"];

interface AdminSession {
  frame: NonNullable<InvokeEvent["senderFrame"]>;
  onNavigate: (details: { isMainFrame?: boolean; isSameDocument?: boolean }) => void;
}

interface FailureState {
  attempts: number;
  lockedUntil: number;
}

export interface AdminAuthReply {
  ok: boolean;
  authenticated: boolean;
  message?: string;
}

const publicMaintenanceOperations = new Set([
  "status",
  "pool-inventory", "pool-inspect", "pool-p3-check", "pool-win-check",
  "pool-p3-start", "pool-win-start", "pool-win-warm", "pool-win-return",
  "pool-p3-layers",
  "install-preview", "install-apply", "capture-list", "capture-export"
]);

export function maintenanceRequiresAdmin(operation: string): boolean {
  return !publicMaintenanceOperations.has(operation);
}

export function createCloudOSAdminAuth(now: () => number = () => Date.now()) {
  const sessions = new WeakMap<Sender, AdminSession>();
  const failures = new WeakMap<Sender, FailureState>();

  function clear(event: Pick<InvokeEvent, "sender">): void {
    const session = sessions.get(event.sender);
    if (session && typeof event.sender.removeListener === "function") {
      event.sender.removeListener("did-start-navigation", session.onNavigate);
    }
    sessions.delete(event.sender);
  }

  function isAuthenticated(event: InvokeEvent): boolean {
    try {
      const session = sessions.get(event.sender);
      if (!session) return false;
      if (typeof event.sender.isDestroyed === "function" && event.sender.isDestroyed()) return false;
      if (event.senderFrame !== session.frame || session.frame.detached) {
        clear(event);
        return false;
      }
      return true;
    } catch {
      return false;
    }
  }

  function login(event: InvokeEvent, password: unknown): AdminAuthReply {
    if (isAuthenticated(event)) return { ok: true, authenticated: true };
    const state = failures.get(event.sender) ?? { attempts: 0, lockedUntil: 0 };
    if (state.lockedUntil > now()) {
      const seconds = Math.max(1, Math.ceil((state.lockedUntil - now()) / 1000));
      return { ok: false, authenticated: false, message: `密码错误次数过多，请 ${seconds} 秒后再试。` };
    }
    const candidate = typeof password === "string" && password.length > 0 && password.length <= 128
      ? scryptSync(password, PASSWORD_SALT, PASSWORD_HASH.length)
      : Buffer.alloc(PASSWORD_HASH.length);
    const valid = timingSafeEqual(candidate, PASSWORD_HASH);
    if (!valid) {
      state.attempts++;
      if (state.attempts >= MAX_ATTEMPTS) {
        state.attempts = 0;
        state.lockedUntil = now() + LOCKOUT_MS;
      }
      failures.set(event.sender, state);
      return { ok: false, authenticated: false, message: state.lockedUntil > now() ? "密码错误次数过多，已锁定 30 秒。" : "管理员密码错误，请重新输入。" };
    }

    failures.delete(event.sender);
    clear(event);
    const frame = event.senderFrame;
    if (!frame || frame.detached) {
      return { ok: false, authenticated: false, message: "当前登录窗口已失效，请重试。" };
    }
    const onNavigate = (details: { isMainFrame?: boolean; isSameDocument?: boolean }) => {
      if ((details.isMainFrame ?? true) && !details.isSameDocument) clear(event);
    };
    sessions.set(event.sender, { frame, onNavigate });
    if (typeof event.sender.on === "function") event.sender.on("did-start-navigation", onNavigate);
    return { ok: true, authenticated: true };
  }

  function status(event: InvokeEvent): AdminAuthReply {
    const authenticated = isAuthenticated(event);
    return { ok: true, authenticated };
  }

  function logout(event: InvokeEvent): AdminAuthReply {
    clear(event);
    return { ok: true, authenticated: false };
  }

  return { login, logout, status, isAuthenticated, clear };
}

export const adminAuth = createCloudOSAdminAuth();
