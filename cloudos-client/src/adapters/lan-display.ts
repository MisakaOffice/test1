import type { CloudOSLanMetrics } from "../contracts/lan-types";
import { formatPortableSize } from "./confirmation-text";

export function formatLanMetrics({ forwardedBytes, retryCount, bytesPerSecond }: CloudOSLanMetrics): string {
  return [bytesPerSecond === undefined ? "" : `${formatPortableSize(bytesPerSecond)}/s`,
    retryCount === undefined ? "" : `重试 ${retryCount} 次`,
    forwardedBytes === undefined ? "" : `已转发 ${formatPortableSize(forwardedBytes)}`].filter(Boolean).join(" · ");
}

export function formatLanResume(resumedBytes?: number): string {
  return resumedBytes ? `续传已校验 ${formatPortableSize(resumedBytes)}（未重复下载）` : "";
}
