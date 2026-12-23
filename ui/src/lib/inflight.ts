import type { InflightJob, InflightRequestEntry } from "./types";

export function requestHeader(
  headers: Record<string, string> | undefined,
  name: string
): string {
  if (!headers) return "";
  const wanted = name.toLowerCase();
  for (const [key, value] of Object.entries(headers)) {
    if (key.toLowerCase() === wanted) return value;
  }
  return "";
}

// The server sets this client entry only on a request that a uiAuth token
// opened; see inflightUIClient in internal/server/inflight.go.
const uiClient = "llama-swap UI";

/** The User Agent column's text: the UI's label on a token request, else the header. */
export function inflightUserAgent(request: Pick<InflightRequestEntry, "metadata" | "req_headers">): string {
  if (request.metadata?.client === uiClient) return uiClient;
  return requestHeader(request.req_headers, "User-Agent");
}

export function sessionID(
  headers: Record<string, string> | undefined,
  sessionHeaders: string[]
): string {
  for (const name of sessionHeaders) {
    const value = requestHeader(headers, name);
    if (value) return value;
  }
  return "";
}

export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = bytes / 1024;
  let unit = units[0];
  for (let i = 1; i < units.length && value >= 1024; i++) {
    value /= 1024;
    unit = units[i];
  }
  return `${value.toFixed(value >= 10 ? 1 : 2)} ${unit}`;
}

export function liveElapsedMs(
  serverElapsedMs: number,
  receivedAtMs: number | undefined,
  nowMs: number
): number {
  return serverElapsedMs + Math.max(0, nowMs - (receivedAtMs ?? nowMs));
}

export function jobStatus(job: InflightJob): string {
  if (job.state === "completed") return "waiting for download";
  if (job.state === "running" && job.progress !== undefined) return `running ${job.progress}%`;
  return job.state;
}

/**
 * Cancelling a finished job deletes nothing itself, but lets a waiting swap
 * stop the server that still has the result.
 */
export function cancelLabel(job: InflightJob | undefined): string {
  if (!job) return "Cancel request";
  return job.state === "completed" ? "Release model (video may be lost)" : "Cancel job";
}
