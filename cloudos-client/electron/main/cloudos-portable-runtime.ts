import { unsupportedDesktopRuntime } from "./cloudos-desktop-protocol";
import {
  parsePortableOutput, portableCommandArgs, type PortableCommand, type PortableReply, type PortableRequest
} from "./cloudos-portable-protocol";
import { execRuntimeCommand } from "./cloudos-runtime-exec";

export function runCloudOSPortableCommand<Command extends PortableCommand>(
  request: PortableRequest & { command: Command }
): Promise<PortableReply<Command>>;
export async function runCloudOSPortableCommand(request: PortableRequest): Promise<PortableReply> {
  if (process.platform !== "linux") return unsupportedDesktopRuntime;
  try {
    const timeout = request.command === "desktop-portable-preview" ? 90_000 :
      request.command === "desktop-portable-devices" || request.command === "desktop-portable-list" ? 40_000 : 15_000;
    const { stdout } = await execRuntimeCommand(request.command, portableCommandArgs(request), timeout);
    return parsePortableOutput(stdout, request);
  } catch (error) {
    const failed = error as NodeJS.ErrnoException & { stdout?: string; stderr?: string; killed?: boolean };
    if (failed.stdout) {
      const response = parsePortableOutput(failed.stdout, request);
      if (!response.ok && response.errorCode !== "invalid-runtime-response") return response;
    }
    if (failed.code === "ENOENT") return unsupportedDesktopRuntime;
    if (failed.killed || failed.code === "ETIMEDOUT") {
      return { ok: false, errorCode: "portable-timeout", message: "移动盘映像操作等待超时，未能确认结果。请检查设备和任务状态。" };
    }
    const detail = failed.stderr?.trim().slice(0, 1800);
    return { ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED", message: `移动盘映像运行时执行失败。${detail ? ` ${detail}` : ""}` };
  }
}
