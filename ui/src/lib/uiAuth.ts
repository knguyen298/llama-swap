import { writable } from "svelte/store";
import { apiUrl } from "./apiPath";

const sessionPath = "/api/ui/session";
const tokenPath = "/api/ui/token";
const needsLogin = writable(false);
export const loginRequired = { subscribe: needsLogin.subscribe };
let sessionRevision = 0;
let recheck: Promise<void> | undefined;

// "none" when the server's uiAuth hook lets a login proxy do the sign-in.
// Model requests then need a one-use token from tokenPath.
let authMode = "";
const tokenPrefixes = ["/v1/", "/sdapi/", "/upstream/"];

export function uiAuthMode(): string {
  return authMode;
}

// The path the server binds a token to: rooted, encoded as the browser sends
// it, without the query string or the mount prefix.
function tokenBinding(path: string): string {
  const origin = typeof window !== "undefined" && window.location?.origin ? window.location.origin : "http://localhost";
  return new URL(path.startsWith("/") ? path : "/" + path, origin).pathname;
}

/**
 * Gets a one-use token for the next request with method and path. The
 * server also sets the token as a cookie for GET /v1/realtime. Returns the
 * token, or the token route's response when it fails.
 */
export async function mintUIToken(method: string, path: string, signal?: AbortSignal | null): Promise<string | Response> {
  const response = await fetchUI(tokenPath, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ method: method.toUpperCase(), path: tokenBinding(path) }),
    cache: "no-store",
    signal,
  });
  if (!response.ok) return response;
  const { token } = (await response.json()) as { token: string };
  return token;
}

function needsToken(path: string): boolean {
  return authMode === "none" && tokenPrefixes.some((prefix) => tokenBinding(path).startsWith(prefix));
}

// Bodies that fetch can send a second time.
function canResend(body: RequestInit["body"]): boolean {
  return body == null || typeof body === "string" || body instanceof FormData ||
    body instanceof Blob || body instanceof URLSearchParams;
}

async function fetchWithToken(path: string, init?: RequestInit): Promise<Response> {
  const minted = await mintUIToken(init?.method ?? "GET", path, init?.signal);
  if (typeof minted !== "string") return minted;
  const headers = new Headers(init?.headers);
  headers.set("Authorization", `Bearer ${minted}`);
  return fetchUI(path, { ...init, headers });
}

export function isAuthRejection(response: Response): boolean {
  return response.status === 401 || response.status === 403;
}

function fetchUI(path: string, init?: RequestInit): Promise<Response> {
  if (typeof window === "undefined") return fetch(apiUrl(path), init);

  const headers = new Headers(init?.headers);
  headers.set("X-Llama-Swap-UI", "1");
  return fetch(apiUrl(path), { ...init, headers });
}

export async function apiFetch(path: string, init?: RequestInit): Promise<Response> {
  const revision = sessionRevision;
  let response: Response;
  if (needsToken(path)) {
    response = await fetchWithToken(path, init);
    // A token can expire while the browser holds the request in its queue,
    // and a config reload drops every open token.
    if (response.status === 401 && canResend(init?.body)) {
      await response.body?.cancel();
      response = await fetchWithToken(path, init);
    }
  } else {
    response = await fetchUI(path, init);
  }
  if (typeof window !== "undefined" && revision === sessionRevision && isAuthRejection(response)) {
    await recheckSession(init?.signal);
  }
  return response;
}

async function recheckSession(signal?: AbortSignal | null): Promise<void> {
  signal?.throwIfAborted();

  const probe = recheck ??= checkSession().then(
    () => {},
    () => {}, // Keep the original API response if the probe fails.
  ).finally(() => {
    if (recheck === probe) recheck = undefined;
  });

  if (!signal) return probe;

  let abort!: () => void;
  const canceled = new Promise<never>((_, reject) => {
    abort = () => reject(signal.reason);
    signal.addEventListener("abort", abort, { once: true });
  });

  try {
    await Promise.race([probe, canceled]);
    signal.throwIfAborted();
  } finally {
    signal.removeEventListener("abort", abort);
  }
}

export async function checkSession(): Promise<Response> {
  const revision = sessionRevision;
  const response = await fetchUI(sessionPath, { cache: "no-store" });
  // A server error says nothing about the mode, so it keeps the last one.
  if (response.ok || isAuthRejection(response)) {
    authMode = response.ok && response.headers.get("X-Llama-Swap-UI-Auth") === "none" ? "none" : "";
  }
  if (revision === sessionRevision && isAuthRejection(response)) {
    needsLogin.set(true);
  }
  return response;
}

export async function signIn(key: string): Promise<Response> {
  const response = await fetchUI(sessionPath, {
    method: "POST",
    headers: { Authorization: `Bearer ${key}` },
  });
  return response.ok ? checkSession() : response;
}

export function acceptSession(): void {
  sessionRevision++;
  recheck = undefined;
  needsLogin.set(false);
}
