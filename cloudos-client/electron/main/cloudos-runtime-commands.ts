import { DESKTOP_COMMANDS, type DesktopCommand } from "./cloudos-desktop-protocol";
import { PORTABLE_COMMANDS, type PortableCommand } from "./cloudos-portable-protocol";

const IMPORT_MEDIA_COMMANDS = ["list-import-media", "browse-import-media", "import-media-image"] as const;
const LAYER_COMMANDS = ["layer-list", "layer-prepare", "layer-publish", "layer-reset", "layer-boot-plan"] as const;
const NATIVE_SELECTION_COMMANDS = ["native-status", "native-prepare", "native-start", "native-reset"] as const;
const NATIVE_COMMANDS = [...NATIVE_SELECTION_COMMANDS, "native-layout", "native-data-create", "native-snapshot", "native-publish"] as const;

export const CLOUDOS_COMMANDS = [
  "discover",
  "materialize",
  "restore-snapshot",
  "import-system",
  ...IMPORT_MEDIA_COMMANDS,
  ...LAYER_COMMANDS,
  ...NATIVE_COMMANDS,
  ...DESKTOP_COMMANDS,
  ...PORTABLE_COMMANDS,
  "diagnostics",
  "reboot",
  "shutdown"
] as const;

export type CloudOSCommand = (typeof CLOUDOS_COMMANDS)[number];
export type ImportMediaCommand = (typeof IMPORT_MEDIA_COMMANDS)[number];
export type LayerCommand = (typeof LAYER_COMMANDS)[number];
export type NativeSelectionCommand = (typeof NATIVE_SELECTION_COMMANDS)[number];
export type NativeCommand = (typeof NATIVE_COMMANDS)[number];

export function isAllowedCloudOSCommand(command: string): command is CloudOSCommand {
  return (CLOUDOS_COMMANDS as readonly string[]).includes(command);
}

export function isImportMediaCommand(command: CloudOSCommand): command is ImportMediaCommand {
  return (IMPORT_MEDIA_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

export function isLayerCommand(command: CloudOSCommand): command is LayerCommand {
  return (LAYER_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

export function isNativeCommand(command: CloudOSCommand): command is NativeCommand {
  return (NATIVE_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

export function isDesktopCommand(command: CloudOSCommand): command is DesktopCommand {
  return (DESKTOP_COMMANDS as readonly CloudOSCommand[]).includes(command);
}

export function isPortableCommand(command: CloudOSCommand): command is PortableCommand {
  return (PORTABLE_COMMANDS as readonly CloudOSCommand[]).includes(command);
}
