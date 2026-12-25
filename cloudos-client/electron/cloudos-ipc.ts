export const CLOUDOS_IPC_CHANNELS = {
  discover: "cloudos:discover",
  materialize: "cloudos:materialize",
  restoreSnapshot: "cloudos:restore-snapshot",
  importSystem: "cloudos:import-system",
  listImportMedia: "cloudos:list-import-media",
  browseImportMedia: "cloudos:browse-import-media",
  importMediaImage: "cloudos:import-media-image",
  layerList: "cloudos:layer-list",
  layerPrepare: "cloudos:layer-prepare",
  layerPublish: "cloudos:layer-publish",
  layerReset: "cloudos:layer-reset",
  layerBootPlan: "cloudos:layer-boot-plan",
  nativeStatus: "cloudos:native-status",
  nativeLayout: "cloudos:native-layout",
  nativePrepare: "cloudos:native-prepare",
  nativeStart: "cloudos:native-start",
  nativeReset: "cloudos:native-reset",
  nativeDataCreate: "cloudos:native-data-create",
  nativeSnapshot: "cloudos:native-snapshot",
  nativePublish: "cloudos:native-publish",
  collectDiagnostics: "cloudos:collect-diagnostics",
  reboot: "cloudos:reboot",
  shutdown: "cloudos:shutdown"
} as const;

export const CLOUDOS_DESKTOP_IPC_CHANNELS = {
  "desktop-status": "cloudos:desktop-status",
  "desktop-mode": "cloudos:desktop-mode",
  "desktop-create": "cloudos:desktop-create",
  "desktop-rollback": "cloudos:desktop-rollback",
  "desktop-start": "cloudos:desktop-start",
  "desktop-image": "cloudos:desktop-image"
} as const;

export const CLOUDOS_PORTABLE_IPC_CHANNELS = {
  "desktop-portable-devices": "cloudos:desktop-portable-devices",
  "desktop-portable-list": "cloudos:desktop-portable-list",
  "desktop-portable-preview": "cloudos:desktop-portable-preview",
  "desktop-portable-export": "cloudos:desktop-portable-export",
  "desktop-portable-import": "cloudos:desktop-portable-import",
  "desktop-portable-status": "cloudos:desktop-portable-status",
  "desktop-portable-cancel": "cloudos:desktop-portable-cancel"
} as const;

export const CLOUDOS_DESKTOP_SNAPSHOT_PROGRESS_CHANNEL = "cloudos:desktop-snapshot-progress";
export const CLOUDOS_LAN_IPC_CHANNELS = {
  status: "cloudos:desktop-lan-status",
  interfaces: "cloudos:desktop-lan-interfaces",
  enter: "cloudos:desktop-lan-enter",
  discover: "cloudos:desktop-lan-discover",
  lookup: "cloudos:desktop-lan-lookup",
  send: "cloudos:desktop-lan-send",
  accept: "cloudos:desktop-lan-accept",
  reject: "cloudos:desktop-lan-reject",
  cancel: "cloudos:desktop-lan-cancel",
  leave: "cloudos:desktop-lan-leave",
  reference: "cloudos:desktop-lan-reference",
  discard: "cloudos:desktop-lan-discard"
} as const;
export const CLOUDOS_ADMIN_AUTH_CHANNELS = {
  login: "cloudos:admin-login",
  status: "cloudos:admin-status",
  logout: "cloudos:admin-logout"
} as const;
export const CLOUDOS_DESKTOP_RESTORE_PROGRESS_CHANNEL = "cloudos:desktop-restore-progress";
export type DesktopProgressCommand = "desktop-create" | "desktop-rollback" | "desktop-start";
