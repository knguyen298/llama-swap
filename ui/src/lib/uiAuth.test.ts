import { get } from "svelte/store";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { reloadGuardMs, reloadStampKey } from "./uiAuth";

// uiAuth keeps its state per page load, which is one module instance here.
let { acceptSession, apiFetch, checkSession, loginRequired, mintUIToken, proxyLogin, uiAuthMode } =
  await import("./uiAuth");

async function loadPage() {
  vi.resetModules();
  ({ acceptSession, apiFetch, checkSession, loginRequired, mintUIToken, proxyLogin, uiAuthMode } =
    await import("./uiAuth"));
}

const fetchMock = vi.fn<typeof fetch>();
const reload = vi.fn();
const addEventListener = vi.fn();
let storage: Map<string, string>;
let storageFails = false;

const sessionStorageStub = {
  getItem: (key: string) => {
    if (storageFails) throw new DOMException("denied", "SecurityError");
    return storage.get(key) ?? null;
  },
  setItem: (key: string, value: string) => {
    if (storageFails) throw new DOMException("denied", "SecurityError");
    storage.set(key, value);
  },
};

function stubWindow(pathname: string) {
  vi.stubGlobal("window", {
    location: { pathname, origin: "http://swap.test", reload },
    sessionStorage: sessionStorageStub,
    addEventListener,
  });
}

beforeEach(async () => {
  fetchMock.mockReset();
  reload.mockReset();
  addEventListener.mockReset();
  storage = new Map();
  storageFails = false;
  vi.stubGlobal("fetch", fetchMock);
  stubWindow("/prefix/ui/");
  await loadPage();
});

afterEach(() => vi.unstubAllGlobals());

describe("UI session checks", () => {
  it.each([401, 403])("keeps an API %i local when the session is valid", async (status) => {
    const denial = new Response(null, { status });
    fetchMock.mockResolvedValueOnce(denial).mockResolvedValueOnce(new Response(null, { status: 204 }));

    await expect(apiFetch("/v1/models", { headers: { "X-Session-ID": "abc" } })).resolves.toBe(denial);

    const [path, init] = fetchMock.mock.calls[0]!;
    expect(path).toBe("/prefix/v1/models");
    expect(new Headers(init?.headers).get("X-Session-ID")).toBe("abc");
    expect(new Headers(init?.headers).get("X-Llama-Swap-UI")).toBe("1");
    expect(fetchMock.mock.calls[1]?.[0]).toBe("/prefix/api/ui/session");
    expect(get(loginRequired)).toBe(false);
  });

  it("shares the probe and opens sign-in when the server rejects the session", async () => {
    fetchMock
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(new Response(null, { status: 403 }))
      .mockResolvedValueOnce(new Response(null, { status: 401 }));

    await Promise.all([apiFetch("/v1/models"), apiFetch("/api/events")]);
    expect(fetchMock).toHaveBeenCalledTimes(3);
    expect(get(loginRequired)).toBe(true);
  });

  it("preserves the API error when the session check fails to reach the server", async () => {
    const denial = new Response(null, { status: 401 });
    fetchMock.mockResolvedValueOnce(denial).mockRejectedValueOnce(new TypeError("network error"));

    await expect(apiFetch("/v1/models")).resolves.toBe(denial);
    expect(get(loginRequired)).toBe(false);
  });

  it("cancels one caller while the shared session probe stays pending", async () => {
    const controller = new AbortController();
    let resolve!: (response: Response) => void;
    const promise = new Promise<Response>((done) => { resolve = done; });
    fetchMock
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(new Response(null, { status: 403 }))
      .mockReturnValueOnce(promise);

    const canceled = apiFetch("/v1/audio/speech", { signal: controller.signal });
    const surviving = apiFetch("/api/events");
    const assertion = expect(canceled).rejects.toMatchObject({ name: "AbortError" });
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
    controller.abort();
    await assertion;

    expect(fetchMock.mock.calls[2]?.[1]?.signal).toBeUndefined();
    expect(get(loginRequired)).toBe(false);
    resolve(new Response(null, { status: 401 }));
    await expect(surviving).resolves.toHaveProperty("status", 403);
    expect(get(loginRequired)).toBe(true);
  });

  it("ignores an old probe after successful reauthentication", async () => {
    let finishProbe!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { finishProbe = resolve; });
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 })).mockReturnValueOnce(pending);

    const request = apiFetch("/v1/models");
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    acceptSession();
    finishProbe(new Response(null, { status: 401 }));
    await request;
    expect(get(loginRequired)).toBe(false);
  });
});

function tokenResponse(token: string): Response {
  return new Response(JSON.stringify({ token, expiresIn: 120 }), { status: 200 });
}

async function enterNoneMode() {
  fetchMock.mockResolvedValueOnce(new Response(null, { status: 204, headers: { "X-Llama-Swap-UI-Auth": "none" } }));
  await checkSession();
  acceptSession();
  fetchMock.mockReset();
}

function tokenRequest(call: number): { path: string; body: unknown } {
  const [path, init] = fetchMock.mock.calls[call]!;
  return { path: String(path), body: JSON.parse(String(init?.body)) };
}

function authorization(call: number): string | null {
  return new Headers(fetchMock.mock.calls[call]?.[1]?.headers).get("Authorization");
}

describe("UI tokens in none mode", () => {
  it("reads the mode from the session check", async () => {
    expect(uiAuthMode()).toBe("");
    await enterNoneMode();
    expect(uiAuthMode()).toBe("none");
  });

  it("keeps the mode when the session check fails with a server error", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 502 }));
    await checkSession();
    expect(uiAuthMode()).toBe("none");
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(uiAuthMode()).toBe("");
  });

  it("sends no token without the mode header", async () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 200 }));
    await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0]?.[0]).toBe("/prefix/v1/chat/completions");
    expect(authorization(0)).toBeNull();
  });

  it.each(["/api/version", "/logs/stream/m1", "/api/mcp"])("sends no token for %s", async (path) => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 200 }));
    await apiFetch(path);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(authorization(0)).toBeNull();
  });

  it.each([
    ["/v1/chat/completions", "POST", "/v1/chat/completions"],
    ["v1/chat/completions", "POST", "/v1/chat/completions"],
    ["/v1/audio/voices?model=a%20b", "GET", "/v1/audio/voices"],
    ["/sdapi/v1/loras?model=m1", "GET", "/sdapi/v1/loras"],
    ["/upstream/my%20model/?_=1", "GET", "/upstream/my%20model/"],
    ["/upstream/my model/", "GET", "/upstream/my%20model/"],
  ])("gets a token for %s", async (path, method, binding) => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-1")).mockResolvedValueOnce(new Response(null, { status: 200 }));

    const response = await apiFetch(path, method === "POST" ? { method, body: "{}" } : undefined);
    expect(response.status).toBe(200);
    expect(tokenRequest(0)).toEqual({ path: "/prefix/api/ui/token", body: { method, path: binding, prefix: "/prefix" } });
    expect(fetchMock.mock.calls[0]?.[1]?.method).toBe("POST");
    expect(authorization(1)).toBe("Bearer tok-1");
  });

  it("keeps the caller's headers next to the token", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-1")).mockResolvedValueOnce(new Response(null, { status: 200 }));
    await apiFetch("/v1/models", { headers: { "X-Session-ID": "abc" } });
    const headers = new Headers(fetchMock.mock.calls[1]?.[1]?.headers);
    expect(headers.get("X-Session-ID")).toBe("abc");
    expect(headers.get("X-Llama-Swap-UI")).toBe("1");
  });

  it("returns the token route's failure to the caller", async () => {
    await enterNoneMode();
    const full = new Response("too many open UI tokens", { status: 429 });
    fetchMock.mockResolvedValueOnce(full);
    await expect(apiFetch("/v1/models")).resolves.toBe(full);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("retries once with a new token on 401 before the session check", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(tokenResponse("tok-2"))
      .mockResolvedValueOnce(new Response(null, { status: 200 }));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(response.status).toBe(200);
    expect(fetchMock).toHaveBeenCalledTimes(4);
    expect(authorization(1)).toBe("Bearer tok-1");
    expect(authorization(3)).toBe("Bearer tok-2");
  });

  it("checks the session after the retry also fails", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(tokenResponse("tok-2"))
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(new Response(null, { status: 204, headers: { "X-Llama-Swap-UI-Auth": "none" } }));

    const response = await apiFetch("/v1/models");
    expect(response.status).toBe(401);
    expect(fetchMock).toHaveBeenCalledTimes(5);
    expect(fetchMock.mock.calls[4]?.[0]).toBe("/prefix/api/ui/session");
    expect(get(loginRequired)).toBe(false);
  });

  it.each([
    ["FormData", () => new FormData()],
    ["Blob", () => new Blob(["x"])],
    ["URLSearchParams", () => new URLSearchParams("a=1")],
  ])("retries a %s body", async (_, body) => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(tokenResponse("tok-2"))
      .mockResolvedValueOnce(new Response(null, { status: 200 }));
    const response = await apiFetch("/v1/audio/transcriptions", { method: "POST", body: body() });
    expect(response.status).toBe(200);
  });

  it("does not retry a body that cannot be sent twice", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(new Response(null, { status: 204, headers: { "X-Llama-Swap-UI-Auth": "none" } }));

    const stream = new ReadableStream({ start: (c) => c.close() });
    const response = await apiFetch("/v1/audio/transcriptions", { method: "POST", body: stream });
    expect(response.status).toBe(401);
    expect(fetchMock).toHaveBeenCalledTimes(3);
    expect(fetchMock.mock.calls[2]?.[0]).toBe("/prefix/api/ui/session");
  });

  it("does not retry a 403", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(new Response(null, { status: 403 }))
      .mockResolvedValueOnce(new Response(null, { status: 204, headers: { "X-Llama-Swap-UI-Auth": "none" } }));
    const response = await apiFetch("/v1/models");
    expect(response.status).toBe(403);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it("mints a realtime token with the bound path and the mount prefix", async () => {
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-rt"));
    await expect(mintUIToken("get", "/v1/realtime")).resolves.toBe("tok-rt");
    expect(tokenRequest(0).body).toEqual({ method: "GET", path: "/v1/realtime", prefix: "/prefix" });
  });

  it("sends an empty prefix without a mount prefix", async () => {
    stubWindow("/ui/");
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-rt"));
    await expect(mintUIToken("GET", "/v1/realtime")).resolves.toBe("tok-rt");
    expect(tokenRequest(0)).toEqual({ path: "/api/ui/token", body: { method: "GET", path: "/v1/realtime", prefix: "" } });
  });
});

function noneSession(status: number): Response {
  return new Response(null, { status, headers: { "X-Llama-Swap-UI-Auth": "none" } });
}

function withType(response: Response, props: { redirected?: boolean; type?: ResponseType }): Response {
  for (const [key, value] of Object.entries(props)) Object.defineProperty(response, key, { value });
  return response;
}

describe("expired proxy login in none mode", () => {
  it.each([401, 403])("reloads the page when the session check gets %i", async (status) => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(noneSession(status));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(Number(storage.get(reloadStampKey))).toBeGreaterThan(0);
    expect(get(proxyLogin)).toBe("reloading");
    expect(get(loginRequired)).toBe(false);
    expect(uiAuthMode()).toBe("none");
  });

  it("reloads when the session check fails as a network or CORS error", async () => {
    await enterNoneMode();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(checkSession()).rejects.toThrow(TypeError);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(loginRequired)).toBe(false);
  });

  it.each([
    ["redirected", { redirected: true }],
    ["opaque redirect", { type: "opaqueredirect" as ResponseType }],
    ["opaque", { type: "opaque" as ResponseType }],
  ])("reloads when the session check gets a %s response", async (_, props) => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(withType(new Response("<html>login</html>", { status: 200 }), props));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(uiAuthMode()).toBe("none");
  });

  it("reloads once for an API request whose session check fails, and never asks for a key", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 })).mockResolvedValueOnce(noneSession(401));
    const response = await apiFetch("/api/version");
    expect(response.status).toBe(401);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(loginRequired)).toBe(false);
  });

  it("shows the proxy message instead of reloading again within the guard time", async () => {
    await enterNoneMode();
    storage.set(reloadStampKey, String(Date.now() - 5_000));
    fetchMock.mockResolvedValueOnce(noneSession(401));
    await checkSession();
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("stuck");
    expect(get(loginRequired)).toBe(false);
  });

  it("reloads again once the guard time has passed", async () => {
    await enterNoneMode();
    storage.set(reloadStampKey, String(Date.now() - reloadGuardMs - 1));
    fetchMock.mockResolvedValueOnce(noneSession(401));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("does not reload without sessionStorage, since the guard cannot work", async () => {
    await enterNoneMode();
    storageFails = true;
    fetchMock.mockResolvedValueOnce(noneSession(401));
    await checkSession();
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("stuck");
  });

  it("shows the proxy message on a fresh page that reloaded moments ago", async () => {
    storage.set(reloadStampKey, String(Date.now() - 1_000));
    expect(uiAuthMode()).toBe("");
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(checkSession()).rejects.toThrow(TypeError);
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("stuck");
  });

  it("keeps upstream behavior without the hook", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(checkSession()).rejects.toThrow(TypeError);
    fetchMock.mockResolvedValueOnce(withType(new Response(null, { status: 204 }), { redirected: true }));
    await checkSession();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("");
    expect(get(loginRequired)).toBe(true);
  });

  it.each([
    ["HTML", () => new Response("<html>login</html>", { status: 200, headers: { "Content-Type": "text/html" } })],
    ["JSON without a token", () => new Response(JSON.stringify({ ok: true }), { status: 200 })],
    ["a redirect", () => withType(tokenResponse("tok-1"), { redirected: true })],
  ])("treats a token response with %s as a failed session", async (_, response) => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(response());

    const result = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(result.status).toBe(401);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(get(loginRequired)).toBe(false);
  });

  it("returns a 401 from mintUIToken for a non-JSON 2xx, without throwing", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response("<html>login</html>", { status: 200 }));
    const minted = await mintUIToken("GET", "/v1/realtime");
    expect(minted).toBeInstanceOf(Response);
    expect((minted as Response).status).toBe(401);
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("clears the proxy state when a session is accepted", async () => {
    await enterNoneMode();
    storage.set(reloadStampKey, String(Date.now()));
    fetchMock.mockResolvedValueOnce(noneSession(401));
    await checkSession();
    expect(get(proxyLogin)).toBe("stuck");
    acceptSession();
    expect(get(proxyLogin)).toBe("");
  });
});

describe("a 401 without the mode header", () => {
  it.each([401, 403])("reloads on a %i from the session check after none mode", async (status) => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status }));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(proxyLogin)).toBe("reloading");
    expect(get(loginRequired)).toBe(false);
  });

  it("shows the key form on a fresh page", async () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("");
    expect(get(loginRequired)).toBe(true);
  });

  it("forgets none mode after a reload", async () => {
    await enterNoneMode();
    await loadPage();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(reload).not.toHaveBeenCalled();
    expect(get(loginRequired)).toBe(true);
  });

  it("checks the session after a 401 from a UI route, then reloads", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 })).mockResolvedValueOnce(new Response(null, { status: 401 }));
    const response = await apiFetch("/api/version");
    expect(response.status).toBe(401);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.calls[1]?.[0]).toBe("/prefix/api/ui/session");
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(loginRequired)).toBe(false);
  });

  it.each([
    ["a redirected response", { redirected: true }],
    ["an opaque redirect", { type: "opaqueredirect" as ResponseType }],
    ["an opaque response", { type: "opaque" as ResponseType }],
  ])("checks the session after %s from a UI route", async (_, props) => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(withType(new Response("<html>login</html>", { status: 200 }), props))
      .mockResolvedValueOnce(new Response(null, { status: 401 }));
    await apiFetch("/api/events");
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.calls[1]?.[0]).toBe("/prefix/api/ui/session");
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("does not check the session after a redirect without none mode", async () => {
    fetchMock.mockResolvedValueOnce(withType(new Response(null, { status: 200 }), { redirected: true }));
    await apiFetch("/api/version");
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("does not check the session after a redirect from a model route", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(withType(new Response(null, { status: 200 }), { redirected: true }));
    await apiFetch("/upstream/m1/");
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(reload).not.toHaveBeenCalled();
  });

  it("does not reload on a 401 from a model request with a token", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(tokenResponse("tok-2"))
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(noneSession(204));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(response.status).toBe(401);
    expect(fetchMock.mock.calls[4]?.[0]).toBe("/prefix/api/ui/session");
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("");
    expect(get(loginRequired)).toBe(false);
  });

  it("does not reload a second time within the guard time", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);

    await loadPage();
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(proxyLogin)).toBe("stuck");
    expect(get(loginRequired)).toBe(false);
  });
});

describe("token route 404 after a config reload", () => {
  it("checks the session, reloads once, then shows the key form", async () => {
    await enterNoneMode();
    const missing = new Response("not found", { status: 404 });
    fetchMock.mockResolvedValueOnce(missing).mockResolvedValueOnce(new Response(null, { status: 401 }));

    await expect(apiFetch("/v1/chat/completions", { method: "POST", body: "{}" })).resolves.toBe(missing);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.calls[1]?.[0]).toBe("/prefix/api/ui/session");
    expect(uiAuthMode()).toBe("");
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(loginRequired)).toBe(false);

    await loadPage();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(proxyLogin)).toBe("");
    expect(get(loginRequired)).toBe(true);
  });

  it("checks the session for a realtime token too", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 404 })).mockResolvedValueOnce(new Response(null, { status: 204 }));
    const minted = await mintUIToken("GET", "/v1/realtime");
    expect((minted as Response).status).toBe(404);
    expect(fetchMock.mock.calls[1]?.[0]).toBe("/prefix/api/ui/session");
    expect(uiAuthMode()).toBe("");
  });

  it("does not check the session for a 404 from the model route", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-1")).mockResolvedValueOnce(new Response(null, { status: 404 }));
    const response = await apiFetch("/upstream/gone/");
    expect(response.status).toBe(404);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(uiAuthMode()).toBe("none");
  });
});

function sessionCalls(): number {
  return fetchMock.mock.calls.filter(([path]) => String(path).endsWith("/api/ui/session")).length;
}

describe("a thrown request after none mode", () => {
  it("checks the session after a thrown UI request, reloads, and rethrows the error", async () => {
    await enterNoneMode();
    const error = new TypeError("Failed to fetch");
    fetchMock.mockRejectedValueOnce(error).mockRejectedValueOnce(new TypeError("Failed to fetch"));

    await expect(apiFetch("/api/version")).rejects.toBe(error);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.calls[1]?.[0]).toBe("/prefix/api/ui/session");
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(loginRequired)).toBe(false);
  });

  it("does not reload when the session check passes", async () => {
    await enterNoneMode();
    const error = new TypeError("Failed to fetch");
    fetchMock.mockRejectedValueOnce(error).mockResolvedValueOnce(noneSession(204));
    await expect(apiFetch("/api/version")).rejects.toBe(error);
    expect(sessionCalls()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
  });

  it("does not check the session after a thrown model request", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-1")).mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(apiFetch("/v1/chat/completions", { method: "POST", body: "{}" })).rejects.toThrow(TypeError);
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-2")).mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(apiFetch("/upstream/m1/")).rejects.toThrow(TypeError);
    expect(fetchMock).toHaveBeenCalledTimes(4);
    expect(sessionCalls()).toBe(0);
    expect(reload).not.toHaveBeenCalled();
  });

  it("does not check the session after the caller aborts", async () => {
    await enterNoneMode();
    const controller = new AbortController();
    controller.abort();
    fetchMock.mockRejectedValueOnce(controller.signal.reason);
    await expect(apiFetch("/api/version", { signal: controller.signal })).rejects.toMatchObject({ name: "AbortError" });
    fetchMock.mockRejectedValueOnce(new DOMException("aborted", "AbortError"));
    await expect(apiFetch("/api/version")).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(reload).not.toHaveBeenCalled();
  });

  it("does not check the session without none mode", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(apiFetch("/api/version")).rejects.toThrow(TypeError);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("");
  });

  it("starts one session check for two failures at the same time", async () => {
    await enterNoneMode();
    let finishCheck!: (response: Response) => void;
    const check = new Promise<Response>((resolve) => { finishCheck = resolve; });
    fetchMock
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockReturnValueOnce(check);

    const first = expect(apiFetch("/api/version")).rejects.toThrow(TypeError);
    const second = expect(apiFetch("/api/events")).rejects.toThrow(TypeError);
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
    finishCheck(new Response(null, { status: 401 }));
    await Promise.all([first, second]);
    expect(sessionCalls()).toBe(1);
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("shows the proxy message instead of a second reload within the guard time", async () => {
    await enterNoneMode();
    storage.set(reloadStampKey, String(Date.now() - 5_000));
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(apiFetch("/api/version")).rejects.toThrow(TypeError);
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("stuck");
  });
});

function tokenCalls(): number {
  return fetchMock.mock.calls.filter(([path]) => String(path).endsWith("/api/ui/token")).length;
}

describe("a thrown token request after none mode", () => {
  it("checks the session, reloads, and rethrows the error", async () => {
    await enterNoneMode();
    const error = new TypeError("Failed to fetch");
    fetchMock.mockRejectedValueOnce(error).mockRejectedValueOnce(new TypeError("Failed to fetch"));

    await expect(apiFetch("/v1/chat/completions", { method: "POST", body: "{}" })).rejects.toBe(error);
    expect(tokenCalls()).toBe(1);
    expect(sessionCalls()).toBe(1);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(loginRequired)).toBe(false);
  });

  it("checks the session for a realtime token too", async () => {
    await enterNoneMode();
    const error = new TypeError("Failed to fetch");
    fetchMock.mockRejectedValueOnce(error).mockRejectedValueOnce(new TypeError("Failed to fetch"));

    await expect(mintUIToken("GET", "/v1/realtime")).rejects.toBe(error);
    expect(sessionCalls()).toBe(1);
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("does not check the session without none mode", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(mintUIToken("GET", "/v1/realtime")).rejects.toThrow(TypeError);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("");
  });

  it("does not check the session after the caller aborts", async () => {
    await enterNoneMode();
    const controller = new AbortController();
    controller.abort();
    fetchMock.mockRejectedValueOnce(controller.signal.reason);
    await expect(apiFetch("/v1/chat/completions", { method: "POST", body: "{}", signal: controller.signal }))
      .rejects.toMatchObject({ name: "AbortError" });
    fetchMock.mockRejectedValueOnce(new DOMException("aborted", "AbortError"));
    await expect(mintUIToken("GET", "/v1/realtime")).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(sessionCalls()).toBe(0);
    expect(reload).not.toHaveBeenCalled();
  });
});

function onlineListeners(): Array<() => void> {
  return addEventListener.mock.calls.filter(([type]) => type === "online").map(([, listener]) => listener);
}

describe("a failed session check while offline", () => {
  beforeEach(() => vi.stubGlobal("navigator", { onLine: false }));

  it("does not reload or write the stamp, and waits for the network", async () => {
    await enterNoneMode();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockRejectedValueOnce(new TypeError("Failed to fetch"));

    await expect(apiFetch("/api/version")).rejects.toThrow(TypeError);
    expect(sessionCalls()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
    expect(storage.has(reloadStampKey)).toBe(false);
    expect(get(proxyLogin)).toBe("");
    expect(onlineListeners()).toHaveLength(1);
    expect(addEventListener.mock.calls[0]?.[2]).toEqual({ once: true });
  });

  it("checks again when the browser is back online, then reloads if the check still fails", async () => {
    await enterNoneMode();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(checkSession()).rejects.toThrow(TypeError);
    expect(reload).not.toHaveBeenCalled();

    vi.stubGlobal("navigator", { onLine: true });
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    onlineListeners()[0]!();
    await vi.waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    expect(sessionCalls()).toBe(2);
    expect(Number(storage.get(reloadStampKey))).toBeGreaterThan(0);
  });

  it("does not reload when the check passes after the network returns", async () => {
    await enterNoneMode();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(checkSession()).rejects.toThrow(TypeError);

    vi.stubGlobal("navigator", { onLine: true });
    fetchMock.mockResolvedValueOnce(noneSession(204));
    onlineListeners()[0]!();
    await vi.waitFor(() => expect(sessionCalls()).toBe(2));
    expect(reload).not.toHaveBeenCalled();
    expect(get(proxyLogin)).toBe("");
  });

  it("registers one listener for two failures, and a new one after it runs", async () => {
    await enterNoneMode();
    fetchMock.mockRejectedValue(new TypeError("Failed to fetch"));
    await expect(apiFetch("/api/version")).rejects.toThrow(TypeError);
    await expect(apiFetch("/api/events")).rejects.toThrow(TypeError);
    expect(sessionCalls()).toBe(2);
    expect(onlineListeners()).toHaveLength(1);

    onlineListeners()[0]!();
    await vi.waitFor(() => expect(sessionCalls()).toBe(3));
    expect(onlineListeners()).toHaveLength(2);
    expect(reload).not.toHaveBeenCalled();
  });

  it.each([401, 403])("still reloads for a %i", async (status) => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(new Response(null, { status }));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(onlineListeners()).toHaveLength(0);
  });

  it("still reloads for a redirect", async () => {
    await enterNoneMode();
    fetchMock.mockResolvedValueOnce(withType(new Response("<html>login</html>", { status: 200 }), { redirected: true }));
    await checkSession();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(onlineListeners()).toHaveLength(0);
  });

  it("waits for the network after a thrown token request", async () => {
    await enterNoneMode();
    fetchMock.mockRejectedValue(new TypeError("Failed to fetch"));
    await expect(apiFetch("/v1/chat/completions", { method: "POST", body: "{}" })).rejects.toThrow(TypeError);
    expect(sessionCalls()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
    expect(onlineListeners()).toHaveLength(1);
  });

  it("keeps the proxy message on a fresh page that reloaded moments ago", async () => {
    storage.set(reloadStampKey, String(Date.now() - 1_000));
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(checkSession()).rejects.toThrow(TypeError);
    expect(get(proxyLogin)).toBe("stuck");
    expect(addEventListener).not.toHaveBeenCalled();
  });

  it("keeps upstream behavior without the hook", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(checkSession()).rejects.toThrow(TypeError);
    expect(addEventListener).not.toHaveBeenCalled();
    expect(reload).not.toHaveBeenCalled();
  });
});
