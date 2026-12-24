import { Buffer } from "node:buffer";
import { TextDecoder } from "node:util";
import {
  CLOUDOS_DESKTOP_RESTORE_PHASES, isCloudOSDesktopRestoreProgress, isCloudOSDesktopSnapshotProgress,
  type CloudOSDesktopProgress, type CloudOSDesktopRestoreProgress
} from "../../src/contracts/simple-types";
import type { DesktopProgressCommand } from "../cloudos-ipc";

const maxProgressLineBytes = 1024;

export function desktopProgressReader(
  command: DesktopProgressCommand, deliver: (progress: CloudOSDesktopProgress) => void
): (chunk: Buffer) => void {
  const line = Buffer.alloc(maxProgressLineBytes);
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let size = 0;
  let discarding = false;
  let lastRestore: CloudOSDesktopRestoreProgress | undefined;

  return (chunk) => {
    let start = 0;
    while (start < chunk.length) {
      const newline = chunk.indexOf(0x0a, start);
      const end = newline === -1 ? chunk.length : newline;
      if (!discarding) {
        if (size + end - start > line.length) {
          discarding = true;
        } else {
          chunk.copy(line, size, start, end);
          size += end - start;
        }
      }
      if (newline === -1) return;

      let value: unknown;
      if (!discarding && size) {
        try {
          value = JSON.parse(decoder.decode(line.subarray(0, size)));
        } catch {
          value = undefined;
        }
      }
      size = 0;
      discarding = false;
      start = newline + 1;
      if (command === "desktop-create") {
        if (isCloudOSDesktopSnapshotProgress(value)) deliver(value);
      } else if (isCloudOSDesktopRestoreProgress(value, command === "desktop-start")) {
        if (lastRestore && (CLOUDOS_DESKTOP_RESTORE_PHASES.indexOf(value.phase) < CLOUDOS_DESKTOP_RESTORE_PHASES.indexOf(lastRestore.phase) ||
          (value.phase === lastRestore.phase && (value.total !== lastRestore.total || value.done <= lastRestore.done)))) continue;
        lastRestore = value;
        deliver(value);
      }
    }
  };
}
