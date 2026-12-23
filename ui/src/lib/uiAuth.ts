import { get, writable } from "svelte/store";
import { apiUrl, mountPrefix } from "./apiPath";
import { incognito } from "../stores/incognito";

const sessionPath = "/api/ui/session";
const sessionHeader = "X-Llama-Swap-Session";
// Marks a probe that may renew the session: page loads, clicks and key
// presses. The probe after a refused request leaves it out, so requests the
// UI makes in the background never keep a session alive.
const renewHeader = "X-Llama-Swap-Renew";
const tokenPath = "/api/ui/token";
const modeHeader = "X-Llama-Swap-UI-Auth";
const needsLogin = writable(false);
export const loginRequired = { subscribe: needsLogin.subscribe };
// True while the UI runs on a browser session it can end, as opposed to no
// auth at all.
const sessionActive = writable(false);
export const signedIn = { subscribe: sessionActive.subscribe };

/** How often, at most, using the UI renews its browser session. */
export const RENEW_INTERVAL_MS = 60_000;
/**
 * How long a renewal, or sign-out's DELETE, may take before it is cancelled.
 * A cancelled request can no longer set or clear the cookie, so sign-out
 * waits at most this long for renewals in flight.
 */
export const SESSION_REQUEST_TIMEOUT_MS = 10_000;
let sessionRevision = 0;
let recheck: Promise<Response | undefined> | undefined;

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

/**
 * Reports a redirected or opaque response after this page has seen none
 * mode. The login proxy then answered in place of llama-swap.
 */
export function loginProxyAnswered(response: Response): boolean {
  return noneModeSeen && redirectedByProxy(response);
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

// usedToken is false when the token route failed and response is its answer.
async function fetchWithToken(path: string, init?: RequestInit): Promise<{ response: Response; usedToken: boolean }> {
  const minted = await mintUIToken(init?.method ?? "GET", path, init?.signal);
  if (typeof minted !== "string") return { response: minted, usedToken: false };
  const headers = new Headers(init?.headers);
  headers.set("Authorization", `Bearer ${minted}`);
  return { response: await fetchUI(path, { ...init, headers }), usedToken: true };
}

// The WWW-Authenticate value of llama-swap's own 401 to a request with the
// X-Llama-Swap-UI header; see runAuthChain in internal/server/auth.go. A
// model server's or a peer's 401 passes through with the header it has.
const ownChallenge = 'Bearer realm="llama-swap"';

/**
 * The text of the 401 that apiFetch returns when llama-swap refused a token
 * and the session check passed. The server's own answer is left out.
 */
export const tokenRefusedMessage =
  "llama-swap refused this request. A proxy can cause this if it retries requests or adds key headers.";

function tokenRefused(): Response {
  return new Response(tokenRefusedMessage, { status: 401, statusText: tokenRefusedMessage });
}

export function isAuthRejection(response: Response): boolean {
  return response.status === 401 || response.status === 403;
}

/** Paths that reach a model, where a request may be captured. */
const inferencePrefixes = ["/v1/", "/sdapi/", "/upstream/"];

function fetchUI(path: string, init?: RequestInit): Promise<Response> {
  if (typeof window === "undefined") return fetch(apiUrl(path), init);

  const headers = new Headers(init?.headers);
  headers.set("X-Llama-Swap-UI", "1");
  if (get(incognito) && inferencePrefixes.some((p) => path.startsWith(p))) {
    headers.set("X-Llama-Swap-No-Capture", "true");
  }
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
  let usedToken = false;
  try {
    if (needsToken(path)) {
      ({ response, usedToken } = await fetchWithToken(path, init));
      // A token can expire while the browser holds the request in its queue,
      // and a config reload drops every open token.
      if (response.status === 401 && canResend(init?.body) && get(proxyLoginState) === "") {
        await response.body?.cancel();
        ({ response, usedToken } = await fetchWithToken(path, init));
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
  const proxyAnswered = loginProxyAnswered(response) && !isModelRoute(path);
  if (proxyChecks && typeof window !== "undefined" && revision === sessionRevision &&
    (isAuthRejection(response) || proxyAnswered) && get(proxyLoginState) === "") {
    const session = await recheckSession(init?.signal);
    // The login is fine and the 401 is llama-swap's own, so the token itself
    // was refused. A proxy that sends a request twice spends the token on the
    // first copy.
    if (usedToken && response.status === 401 && response.headers.get("WWW-Authenticate") === ownChallenge &&
      session?.ok && authMode === "none" && get(proxyLoginState) === "") {
      await response.body?.cancel();
      return tokenRefused();
    }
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

// Resolves to the session check's response, or undefined when it threw.
async function recheckSession(signal?: AbortSignal | null): Promise<Response | undefined> {
  signal?.throwIfAborted();

  const probe = recheck ??= checkSession().then(
    (response) => response,
    () => undefined, // Keep the original API response if the probe fails.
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
    const response = await Promise.race([probe, canceled]);
    signal.throwIfAborted();
    return response;
  } finally {
    signal.removeEventListener("abort", abort);
  }
}

// The renewing probes in flight. Their answers set the session cookie again,
// so signing out waits for all of them rather than racing any.
const renewals = new Set<Promise<void>>();
// While signing out, nothing starts a renewal.
let signingOut = false;
// Renewals answered with a session so far. A probe refused after one of
// those, though it was sent before, saw the cookie that renewal replaced.
let renewedSessions = 0;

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
 * Probes the browser session and reads the uiAuth mode. With renew, the
 * server also extends the session; only someone using the UI should ask for
 * that. After this page has seen none mode, a check that fails with 401 or
 * 403 reloads the page for the proxy login and never asks for a key, with or
 * without the mode header. In none mode, or soon after such a reload, a check
 * that the login proxy redirected or that throws also reloads. After this
 * page has seen none mode, a check that throws while the browser is offline
 * does not reload. It runs again when the browser comes back online.
 */
export async function checkSession(renew = false): Promise<Response> {
  const revision = sessionRevision;
  const renewedBefore = renewedSessions;
  const deadline = renew ? new AbortController() : undefined;
  const timer = deadline && setTimeout(() => deadline.abort(), SESSION_REQUEST_TIMEOUT_MS);
  const request = fetchUI(sessionPath, {
    cache: "no-store",
    headers: renew ? { [renewHeader]: "1" } : undefined,
    signal: deadline?.signal,
  });
  if (renew) {
    const settled = request.then(() => {}, () => {}).finally(() => clearTimeout(timer));
    renewals.add(settled);
    void settled.then(() => renewals.delete(settled));
  }
  let response: Response;
  try {
    response = await request;
  } catch (error) {
    // A redirect to a login page on another origin fails as a CORS error,
    // and the browser stays online. A renewal that ran past its own deadline
    // says nothing about the login.
    if (proxyLoginExpected() && !deadline?.signal.aborted) {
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
  const renewed = renew && response.ok && response.headers.get(sessionHeader) === "1";
  if (renewed) renewedSessions++;
  const refused = isAuthRejection(response) && renewedSessions === renewedBefore;
  if (revision === sessionRevision && refused) {
    needsLogin.set(true);
  }
  // Another failure, such as a proxy's 502, says nothing about the session.
  if (revision === sessionRevision && (response.ok || refused)) {
    sessionActive.set(response.ok && response.headers.get(sessionHeader) === "1");
  }
  // A renewal answered after another probe saw the old cookie refused has
  // just set a valid one, so the sign-in that probe asked for isn't needed.
  if (renewed) {
    needsLogin.set(false);
  }
  return response;
}

// The sign-out in progress, so a second press joins it rather than sending
// another DELETE.
let signOutAttempt: Promise<string | undefined> | undefined;

/**
 * Ends the browser session and starts the UI over. The new page drops
 * everything the signed-in UI loaded and shows sign-in as a page of its own.
 * Over the running UI, sign-in is a modal dialog, which makes the rest of the
 * page inert, and with it the fill menus password managers add to the page.
 * When the server can't be reached or refuses, the page stays as it is and
 * the returned message says why.
 *
 * Pressing the sign-out button counts as activity, so it can start a renewal
 * just before. A renewal's answer would set the cookie again if it came after
 * this one's, so this stops renewals and waits for those in flight to be
 * answered or cancelled at their deadline; it never deletes the cookie while
 * one could still land. A DELETE not answered within
 * SESSION_REQUEST_TIMEOUT_MS is reported as unconfirmed, and signing out can
 * be tried again.
 */
export function signOut(): Promise<string | undefined> {
  signOutAttempt ??= endSession().finally(() => {
    signOutAttempt = undefined;
  });
  return signOutAttempt;
}

async function endSession(): Promise<string | undefined> {
  signingOut = true;
  // Each renewal settles within SESSION_REQUEST_TIMEOUT_MS, answered or
  // cancelled.
  await Promise.all(renewals);
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), SESSION_REQUEST_TIMEOUT_MS);
  let response: Response;
  try {
    response = await fetchUI(sessionPath, { method: "DELETE", signal: controller.signal });
  } catch {
    signingOut = false;
    return controller.signal.aborted
      ? "llama-swap didn't confirm the sign-out. Try again."
      : "Could not reach llama-swap to sign out.";
  } finally {
    clearTimeout(timer);
  }
  if (!response.ok) {
    signingOut = false;
    return `Sign-out failed (HTTP ${response.status}).`;
  }
  window.location.reload();
}

/**
 * Renews the browser session while someone uses the UI. Moving between its
 * pages only fetches data, and the server renews a session from its probe
 * alone, so that requests the UI makes in the background never keep a tab
 * left open signed in. So a click or key press anywhere sends the probe, at
 * most once a minute; a session that has ended opens sign-in. Returns a
 * function that stops it.
 */
export function renewOnActivity(): () => void {
  // The session was just checked when the UI opened.
  let last = Date.now();
  let attempt = 0;
  const onActivity = () => {
    const now = Date.now();
    if (signingOut || now - last < RENEW_INTERVAL_MS) return;
    last = now;
    const mine = ++attempt;
    checkSession(true).catch(() => {
      // The server is unreachable; the next activity tries again, unless a
      // later renewal has started since.
      if (mine === attempt) last = 0;
    });
  };
  const options = { capture: true, passive: true };
  window.addEventListener("pointerdown", onActivity, options);
  window.addEventListener("keydown", onActivity, options);
  return () => {
    window.removeEventListener("pointerdown", onActivity, options);
    window.removeEventListener("keydown", onActivity, options);
  };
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
  signingOut = false;
  needsLogin.set(false);
  proxyLoginState.set("");
}
