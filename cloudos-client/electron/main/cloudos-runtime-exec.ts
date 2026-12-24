import { execFile, spawn } from "node:child_process";
import { promisify } from "node:util";
import type { CloudOSCommand } from "./cloudos-runtime-commands";
import type { DesktopProgressCommand } from "../cloudos-ipc";

const execFileAsync = promisify(execFile);
export const maxRuntimeOutputBytes = 16 * 1024 * 1024;

export const CLOUDOS_RUNTIME_SCRIPT = process.env.CLOUDOS_RUNTIME ?? "/usr/local/libexec/cloudos-runtime";
const CLOUDOS_RUNTIME_USE_SUDO = process.env.CLOUDOS_RUNTIME_SUDO === "1";

function runtimeInvocation(command: CloudOSCommand, flags: string[]) {
  const args = [command, ...flags];
  const executable = CLOUDOS_RUNTIME_USE_SUDO ? "/usr/bin/sudo" : CLOUDOS_RUNTIME_SCRIPT;
  const executableArgs = CLOUDOS_RUNTIME_USE_SUDO ? ["-n", CLOUDOS_RUNTIME_SCRIPT, ...args] : args;
  return { executable, executableArgs };
}

export function execRuntimeCommand(command: CloudOSCommand, flags: string[], timeout?: number) {
  const { executable, executableArgs } = runtimeInvocation(command, flags);
  return execFileAsync(executable, executableArgs, {
    windowsHide: true,
    maxBuffer: maxRuntimeOutputBytes,
    timeout
  });
}

export function spawnDesktopCommand(command: DesktopProgressCommand, flags: string[]) {
  const { executable, executableArgs } = runtimeInvocation(command, flags);
  return spawn(executable, executableArgs, { shell: false, windowsHide: true, stdio: ["ignore", "pipe", "pipe"] });
}
