import { Buffer } from "node:buffer";
import type { CloudOSDesktopProgress, CloudOSDesktopResult } from "../../src/contracts/simple-types";
import type { CloudOSOperationFailure } from "../../src/contracts/types";
import { desktopCommandFlags, parseDesktopOutput, unsupportedDesktopRuntime, type DesktopRequest } from "./cloudos-desktop-protocol";
import { desktopProgressReader } from "./cloudos-desktop-progress";
import type { DesktopProgressCommand } from "../cloudos-ipc";
import { execRuntimeCommand, maxRuntimeOutputBytes, spawnDesktopCommand } from "./cloudos-runtime-exec";

const desktopRuntimeFailed: CloudOSOperationFailure = {
  ok: false, errorCode: "CLOUDOS_RUNTIME_FAILED", message: "CloudOS 桌面运行时执行失败。"
};

function runStreamingDesktopCommand(
  request: Extract<DesktopRequest, { command: DesktopProgressCommand }>,
  onProgress?: (progress: CloudOSDesktopProgress) => void
): Promise<CloudOSDesktopResult> {
  const child = spawnDesktopCommand(request.command, desktopCommandFlags(request));
  return new Promise((resolve) => {
    const output: Buffer[] = [];
    let outputBytes = 0;
    let oversized = false;
    let processError: NodeJS.ErrnoException | undefined;
    const parseProgress = onProgress && desktopProgressReader(request.command, onProgress);
    const readProgress = (chunk: Buffer): void => {
      if (!processError && !oversized) parseProgress?.(chunk);
    };

    const readOutput = (chunk: Buffer): void => {
      if (oversized) return;
      outputBytes += chunk.length;
      if (outputBytes > maxRuntimeOutputBytes) {
        oversized = true;
        output.length = 0;
      } else {
        output.push(chunk);
      }
    };
    const recordError = (error: NodeJS.ErrnoException): void => { processError ??= error; };

    child.on("error", recordError);
    child.stdout.on("error", recordError);
    child.stderr.on("error", recordError);
    child.stdout.on("data", readOutput);
    if (parseProgress) child.stderr.on("data", readProgress);
    else child.stderr.resume();

    child.once("close", (exitCode, signal) => {
      child.off("error", recordError);
      child.stdout.off("error", recordError);
      child.stderr.off("error", recordError);
      child.stdout.off("data", readOutput);
      if (parseProgress) child.stderr.off("data", readProgress);

      if (processError?.code === "ENOENT") return resolve(unsupportedDesktopRuntime);
      if (processError || signal || exitCode === null || (exitCode !== 0 && outputBytes === 0)) return resolve(desktopRuntimeFailed);
      const result = parseDesktopOutput(oversized ? "" : Buffer.concat(output, outputBytes).toString("utf8"), request);
      resolve(exitCode !== 0 && result.ok ? desktopRuntimeFailed : result);
    });
  });
}

export async function runCloudOSDesktopCommand(
  request: DesktopRequest, onProgress?: (progress: CloudOSDesktopProgress) => void
): Promise<CloudOSDesktopResult> {
  if (process.platform !== "linux") return unsupportedDesktopRuntime;
  try {
    if (request.command === "desktop-create" || request.command === "desktop-start" || request.command === "desktop-rollback") {
      return await runStreamingDesktopCommand(request, onProgress);
    }
    const timeout = request.command === "desktop-status" ? 15_000 : undefined;
    const { stdout } = await execRuntimeCommand(request.command, desktopCommandFlags(request), timeout);
    return parseDesktopOutput(stdout, request);
  } catch (error) {
    const failed = error as NodeJS.ErrnoException & { stdout?: string };
    if (failed.stdout) {
      const response = parseDesktopOutput(failed.stdout, request);
      if (!response.ok) return response;
    }
    return failed.code === "ENOENT" ? unsupportedDesktopRuntime : desktopRuntimeFailed;
  }
}
