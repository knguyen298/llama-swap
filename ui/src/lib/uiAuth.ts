import { get, writable } from "svelte/store";
import { apiUrl, mountPrefix } from "./apiPath";

const sessionPath = "/api/ui/session";
const tokenPath = "/api/ui/token";
const modeHeader = "X-Llama-Swap-UI-Auth";
const needsLogin = writable(false);
export const loginRequired = { subscribe: needsLogin.subscribe };
let sessionRevision = 0;
let recheck: Promise<void> | undefined;

// "none" when the server's uiAuth hook lets a login proxy do the sign-in.
// Model requests then need a one-use token from tokenPath.
let authMode = "";
const tokenPrefixes = ["/v1/", "/sdapi/", "/upstream/"];

// Set when a session check in this page load sees the none mode header.
// The login proxy can answer a later check with its own 401 or 403, which
// has no header. The flag stays in memory, so after a reload a check
// without the header shows the key form again.
let noneModeSeen = false;

export function uiAuthMode(): string {
  return authMode;
}

// In none mode a failed session check means that the login proxy's login
// ended. The UI then reloads the page, so the browser goes through the
// proxy's login again. "reloading" means that the reload has started.
// "stuck" means that a reload happened less than reloadGuardMs ago and the
// check still fails, so the proxy is likely misconfigured.
export type ProxyLoginState = "" | "reloading" | "stuck";
const proxyLoginState = writable<ProxyLoginState>("");
export const proxyLogin = { subscribe: proxyLoginState.subscribe };
export const reloadStampKey = "llama-swap-ui-auth-reload";
export const reloadGuardMs = 30_000;

function lastReload(): number {
  try {
    return Number(window.sessionStorage.getItem(reloadStampKey)) || 0;
  } catch {
    return 0;
  }
}

function reloadedRecently(): boolean {
  const last = lastReload();
  return last > 0 && Date.now() - last < reloadGuardMs;
}

// A page that reloaded for the proxy login has lost the mode it had. A
// recent reload stamp says that it was in none mode.
function proxyLoginExpected(): boolean {
  return authMode === "none" || (typeof window !== "undefined" && reloadedRecently());
}

function reloadForProxyLogin(): void {
  if (typeof window === "undefined" || get(proxyLoginState) !== "") return;
  let stamped = false;
  if (!reloadedRecently()) {
    try {
      window.sessionStorage.setItem(reloadStampKey, String(Date.now()));
      stamped = true;
    } catch {
      // Without the stamp the loop guard cannot work, so do not reload.
    }
  }
  if (!stamped) {
    proxyLoginState.set("stuck");
    return;
  }
  proxyLoginState.set("reloading");
  window.location.reload();
}

// A login proxy answers an expired login with a redirect to its login page.
// fetch follows it, or hides it when it goes to another origin.
function redirectedByProxy(response: Response): boolean {
  return response.redirected || response.type === "opaque" || response.type === "opaqueredirect";
}

// The token route did not answer with a token, so the login proxy did.
function proxyLoginFailure(): Response {
  reloadForProxyLogin();
  return new Response("The login proxy answered in place of llama-swap.", { status: 401 });
}

async function readToken(response: Response): Promise<string | undefined> {
  try {
    const body = (await response.json()) as { token?: unknown } | null;
    return typeof body?.token === "string" && body.token !== "" ? body.token : undefined;
  } catch {
    return undefined;
  }
}

// The path the server binds a token to: rooted, encoded as the browser sends
// it, without the query string or the mount prefix.
function tokenBinding(path: string): string {
  const origin = typeof window !== "undefined" && window.location?.origin ? window.location.origin : "http://localhost";
  return new URL(path.startsWith("/") ? path : "/" + path, origin).pathname;
}

/**
 * Gets a one-use token for the next request with method and path. The
 * server also sets the token as a cookie for GET /v1/realtime, under the
 * mount prefix. Returns the token, or the token route's response when it
 * fails. When the login proxy answers in place of the token route, it
 * reloads the page for the proxy login and returns a 401 response. When
 * the token request throws, it rethrows the error, after a session check
 * if this page has seen none mode.
 */
export async function mintUIToken(method: string, path: string, signal?: AbortSignal | null): Promise<string | Response> {
  if (get(proxyLoginState) !== "") return proxyLoginFailure();
  let response: Response;
  try {
    response = await fetchUI(tokenPath, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ method: method.toUpperCase(), path: tokenBinding(path), prefix: mountPrefix() }),
      cache: "no-store",
      signal,
    });
  } catch (error) {
    // The token route is a UI route, so a throw can be a login proxy's
    // redirect to another origin. apiFetch leaves it out, because the
    // request path is a model route.
    if (!isAbort(error, signal)) await checkProxyLogin();
    throw error;
  }
  if (redirectedByProxy(response)) return proxyLoginFailure();
  if (response.status === 404) {
    // A config reload removed the uiAuth hook. The session check then
    // leaves none mode.
    if (typeof window !== "undefined") await recheckSession(signal);
    return response;
  }
  if (!response.ok) return response;
  return (await readToken(response)) ?? proxyLoginFailure();
}

function isModelRoute(path: string): boolean {
  return tokenPrefixes.some((prefix) => tokenBinding(path).startsWith(prefix));
}

function needsToken(path: string): boolean {
  return authMode === "none" && isModelRoute(path);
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

function isAbort(error: unknown, signal?: AbortSignal | null): boolean {
  return signal?.aborted === true || (error instanceof Error && error.name === "AbortError");
}

export function apiFetch(path: string, init?: RequestInit): Promise<Response> {
  return fetchAndCheck(path, init, true);
}

/**
 * apiFetch for a stream that retries by itself. After this page has seen
 * none mode, it starts no session check. The stream calls
 * checkProxyLogin once per failure burst in place of one check per retry.
 */
export function streamFetch(path: string, init?: RequestInit): Promise<Response> {
  return fetchAndCheck(path, init, false);
}

async function fetchAndCheck(path: string, init: RequestInit | undefined, checkEach: boolean): Promise<Response> {
  const revision = sessionRevision;
  const proxyChecks = checkEach || !noneModeSeen;
  let response: Response;
  try {
    if (needsToken(path)) {
      response = await fetchWithToken(path, init);
      // A token can expire while the browser holds the request in its queue,
      // and a config reload drops every open token.
      if (response.status === 401 && canResend(init?.body) && get(proxyLoginState) === "") {
        await response.body?.cancel();
        response = await fetchWithToken(path, init);
      }
    } else {
      response = await fetchUI(path, init);
    }
  } catch (error) {
    // A login proxy that redirects to another origin makes fetch throw a
    // CORS error. The caller still gets the error.
    if (proxyChecks && revision === sessionRevision && !isModelRoute(path) && !isAbort(error, init?.signal)) {
      await checkProxyLogin();
    }
    throw error;
  }
  // A redirect from a UI route means that the login proxy answered. A model
  // route is left out: its token check gives a 401 for a used or late token.
  const proxyAnswered = noneModeSeen && redirectedByProxy(response) && !isModelRoute(path);
  if (proxyChecks && typeof window !== "undefined" && revision === sessionRevision &&
    (isAuthRejection(response) || proxyAnswered) && get(proxyLoginState) === "") {
    await recheckSession(init?.signal);
  }
  return response;
}

/**
 * Starts a session check after a failed UI request, or joins the one that
 * runs. It does nothing unless this page has seen none mode, so the check
 * can only lead to a reload for the proxy login.
 */
export async function checkProxyLogin(): Promise<void> {
  if (typeof window === "undefined" || !noneModeSeen || get(proxyLoginState) !== "") return;
  await recheckSession();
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

// Set while a listener waits for the browser to come back online.
let onlineWait = false;

function browserOffline(): boolean {
  return typeof navigator !== "undefined" && navigator.onLine === false;
}

// A reload while offline shows the browser's error page, so the check runs
// again when the network returns.
function checkWhenOnline(): void {
  if (onlineWait) return;
  onlineWait = true;
  window.addEventListener("online", () => {
    onlineWait = false;
    void checkProxyLogin();
  }, { once: true });
}

/**
 * Checks the session and reads the mode. After this page has seen none
 * mode, a check that fails with 401 or 403 reloads the page for the proxy
 * login and never asks for a key, with or without the mode header. In none
 * mode, or soon after such a reload, a check that the login proxy redirected
 * or that throws also reloads. After this page has seen none mode, a check
 * that throws while the browser is offline does not reload. It runs again
 * when the browser comes back online.
 */
export async function checkSession(): Promise<Response> {
  const revision = sessionRevision;
  let response: Response;
  try {
    response = await fetchUI(sessionPath, { cache: "no-store" });
  } catch (error) {
    // A redirect to a login page on another origin fails as a CORS error,
    // and the browser stays online.
    if (proxyLoginExpected()) {
      if (noneModeSeen && browserOffline()) checkWhenOnline();
      else reloadForProxyLogin();
    }
    throw error;
  }
  if (redirectedByProxy(response) && proxyLoginExpected()) {
    reloadForProxyLogin();
    return response;
  }
  // A server error says nothing about the mode, so it keeps the last one.
  // The server sends the mode on 401 and 403 too.
  if (response.ok || isAuthRejection(response)) {
    authMode = response.headers.get(modeHeader) === "none" ? "none" : "";
  }
  if (response.headers.get(modeHeader) === "none") noneModeSeen = true;
  if (noneModeSeen && isAuthRejection(response)) {
    reloadForProxyLogin();
    return response;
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
  proxyLoginState.set("");
}
