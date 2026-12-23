import { get } from "svelte/store";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { RENEW_INTERVAL_MS, SESSION_REQUEST_TIMEOUT_MS, reloadGuardMs, reloadStampKey } from "./uiAuth";

// uiAuth keeps its state per page load, which is one module instance here.
// The incognito store it reads loads again with it.
let {
  acceptSession,
  apiFetch,
  checkSession,
  loginRequired,
  mintUIToken,
  proxyLogin,
  renewOnActivity,
  signOut,
  signedIn,
  tokenRefusedMessage,
  uiAuthMode,
} = await import("./uiAuth");
let { incognito } = await import("../stores/incognito");

async function loadPage() {
  vi.resetModules();
  ({
    acceptSession,
    apiFetch,
    checkSession,
    loginRequired,
    mintUIToken,
    proxyLogin,
    renewOnActivity,
    signOut,
    signedIn,
    tokenRefusedMessage,
    uiAuthMode,
  } = await import("./uiAuth"));
  ({ incognito } = await import("../stores/incognito"));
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

describe("incognito", () => {
  afterEach(() => incognito.set(false));

  it("asks not to capture inference requests only while on", async () => {
    fetchMock.mockImplementation(async () => new Response(null, { status: 200 }));
    const sent = (i: number) => new Headers(fetchMock.mock.calls[i]?.[1]?.headers).get("X-Llama-Swap-No-Capture");

    await apiFetch("/v1/chat/completions", { method: "POST" });
    incognito.set(true);
    await apiFetch("/v1/chat/completions", { method: "POST" });
    await apiFetch("/sdapi/v1/txt2img", { method: "POST" });
    await apiFetch("/upstream/m/completion", { method: "POST" });
    await apiFetch("/api/metrics/activity");

    expect(sent(0)).toBeNull();
    expect(sent(1)).toBe("true");
    expect(sent(2)).toBe("true");
    expect(sent(3)).toBe("true");
    expect(sent(4)).toBeNull();
  });
});

describe("UI session lifetime", () => {
  it("knows it has a session to end only when the probe says so", async () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204, headers: { "X-Llama-Swap-Session": "1" } }));
    await checkSession();
    expect(get(signedIn)).toBe(true);

    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    await checkSession();
    expect(get(signedIn)).toBe(false);
  });

  it("keeps knowing it is signed in through a failure that is not about the session", async () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204, headers: { "X-Llama-Swap-Session": "1" } }));
    await checkSession();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 502 }));
    await checkSession();
    expect(get(signedIn)).toBe(true);

    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession();
    expect(get(signedIn)).toBe(false);
  });

  it("drops a sign-in prompt that a renewal answered after made unnecessary", async () => {
    let answerRenewal!: (r: Response) => void;
    fetchMock
      .mockImplementationOnce(() => new Promise<Response>((resolve) => { answerRenewal = resolve; }))
      .mockResolvedValueOnce(new Response(null, { status: 401 }));
    const renewal = checkSession(true);
    await checkSession(); // the old cookie, refused meanwhile
    expect(get(loginRequired)).toBe(true);
    answerRenewal(new Response(null, { status: 204, headers: { "X-Llama-Swap-Session": "1" } }));
    await renewal;
    expect(get(loginRequired)).toBe(false);
  });

  it("ignores a refusal of the cookie a renewal answered first has replaced", async () => {
    let answerRenewal!: (r: Response) => void;
    let answerProbe!: (r: Response) => void;
    fetchMock
      .mockImplementationOnce(() => new Promise<Response>((resolve) => { answerRenewal = resolve; }))
      .mockImplementationOnce(() => new Promise<Response>((resolve) => { answerProbe = resolve; }));
    const renewal = checkSession(true);
    const probe = checkSession(); // sent with the old cookie
    answerRenewal(new Response(null, { status: 204, headers: { "X-Llama-Swap-Session": "1" } }));
    await renewal;
    answerProbe(new Response(null, { status: 401 }));
    await probe;
    expect(get(loginRequired)).toBe(false);
    expect(get(signedIn)).toBe(true);

    fetchMock.mockResolvedValueOnce(new Response(null, { status: 401 }));
    await checkSession(); // sent after the renewal: a real refusal
    expect(get(loginRequired)).toBe(true);
  });

  it("asks to renew only when told to, never after a refused request", async () => {
    const renews = (call: number) => new Headers(fetchMock.mock.calls[call]?.[1]?.headers).get("X-Llama-Swap-Renew");
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    await checkSession(true);
    expect(renews(0)).toBe("1");
    await checkSession();
    expect(renews(1)).toBeNull();

    fetchMock.mockReset();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 403 })).mockResolvedValueOnce(new Response(null, { status: 204 }));
    await apiFetch("/v1/models");
    expect(fetchMock.mock.calls[1]?.[0]).toBe("/prefix/api/ui/session");
    expect(renews(1)).toBeNull();
  });

  it("signs out with DELETE, then reloads the page", async () => {
    const reload = vi.fn();
    vi.stubGlobal("window", { location: { pathname: "/prefix/ui/", reload } });
    fetchMock.mockImplementationOnce(async () => {
      expect(reload).not.toHaveBeenCalled();
      return new Response(null, { status: 204 });
    });
    await expect(signOut()).resolves.toBeUndefined();
    const [path, init] = fetchMock.mock.calls[0]!;
    expect(path).toBe("/prefix/api/ui/session");
    expect(init?.method).toBe("DELETE");
    expect(reload).toHaveBeenCalledOnce();
  });

  it("stays on the page and says why when signing out fails", async () => {
    const reload = vi.fn();
    vi.stubGlobal("window", { location: { pathname: "/prefix/ui/", reload } });
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(signOut()).resolves.toBe("Could not reach llama-swap to sign out.");
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 403 }));
    await expect(signOut()).resolves.toBe("Sign-out failed (HTTP 403).");
    expect(reload).not.toHaveBeenCalled();
  });

  it("waits for a renewal the sign-out press started, and starts none while signing out", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const listeners = new Map<string, () => void>();
    const reload = vi.fn();
    vi.stubGlobal("window", {
      location: { pathname: "/prefix/ui/", reload },
      addEventListener: (type: string, fn: () => void) => listeners.set(type, fn),
      removeEventListener: (type: string) => listeners.delete(type),
    });
    let answerRenewal!: (r: Response) => void;
    fetchMock
      .mockImplementationOnce(() => new Promise<Response>((resolve) => { answerRenewal = resolve; }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    const stop = renewOnActivity();
    try {
      // Pressing sign-out a minute after the last renewal starts one first.
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!();
      const signingOut = signOut();
      await new Promise((r) => setTimeout(r, 0));
      expect(fetchMock).toHaveBeenCalledTimes(1);

      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("keydown")!();
      expect(fetchMock).toHaveBeenCalledTimes(1); // no renewal while signing out

      answerRenewal(new Response(null, { status: 204, headers: { "X-Llama-Swap-Session": "1" } }));
      await expect(signingOut).resolves.toBeUndefined();
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(fetchMock.mock.calls[1]?.[1]?.method).toBe("DELETE");
      expect(reload).toHaveBeenCalledOnce();
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  it("waits for every renewal in flight, not just the latest", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const listeners = new Map<string, () => void>();
    const reload = vi.fn();
    vi.stubGlobal("window", {
      location: { pathname: "/prefix/ui/", reload },
      addEventListener: (type: string, fn: () => void) => listeners.set(type, fn),
      removeEventListener: (type: string) => listeners.delete(type),
    });
    const answers: ((r: Response) => void)[] = [];
    fetchMock
      .mockImplementationOnce(() => new Promise<Response>((resolve) => answers.push(resolve)))
      .mockImplementationOnce(() => new Promise<Response>((resolve) => answers.push(resolve)))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    const stop = renewOnActivity();
    try {
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!(); // a slow renewal
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!(); // a later one, answered first
      answers[1]!(new Response(null, { status: 204 }));
      const signingOut = signOut();
      await new Promise((r) => setTimeout(r, 0));
      expect(fetchMock).toHaveBeenCalledTimes(2);

      answers[0]!(new Response(null, { status: 204 }));
      await expect(signingOut).resolves.toBeUndefined();
      expect(fetchMock.mock.calls[2]?.[1]?.method).toBe("DELETE");
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  it("cancels a renewal that never answers at its deadline, then signs out", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    const listeners = new Map<string, () => void>();
    const reload = vi.fn();
    vi.stubGlobal("window", {
      location: { pathname: "/prefix/ui/", reload },
      addEventListener: (type: string, fn: () => void) => listeners.set(type, fn),
      removeEventListener: (type: string) => listeners.delete(type),
    });
    let renewalSignal: AbortSignal | undefined;
    fetchMock
      .mockImplementationOnce((_, init) => new Promise<Response>((_, reject) => {
        renewalSignal = init?.signal ?? undefined;
        renewalSignal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
      }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    const stop = renewOnActivity();
    try {
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!(); // never answered
      const signingOut = signOut();
      await vi.advanceTimersByTimeAsync(SESSION_REQUEST_TIMEOUT_MS - 1);
      expect(fetchMock).toHaveBeenCalledTimes(1); // no DELETE while it could still land
      await vi.advanceTimersByTimeAsync(1);
      await expect(signingOut).resolves.toBeUndefined();
      expect(renewalSignal?.aborted).toBe(true);
      expect(fetchMock.mock.calls[1]?.[1]?.method).toBe("DELETE");
      expect(reload).toHaveBeenCalledOnce();
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  it("renews again after signing in once more", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const listeners = new Map<string, () => void>();
    vi.stubGlobal("window", {
      location: { pathname: "/prefix/ui/", reload: vi.fn() },
      addEventListener: (type: string, fn: () => void) => listeners.set(type, fn),
      removeEventListener: (type: string) => listeners.delete(type),
    });
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    const stop = renewOnActivity();
    try {
      await expect(signOut()).resolves.toBeUndefined();
      acceptSession();
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!();
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(new Headers(fetchMock.mock.calls[1]?.[1]?.headers).get("X-Llama-Swap-Renew")).toBe("1");
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  it("reports a DELETE that isn't answered in time as unconfirmed, and can try again", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    const reload = vi.fn();
    vi.stubGlobal("window", { location: { pathname: "/prefix/ui/", reload } });
    fetchMock
      .mockImplementationOnce((_, init) => new Promise<Response>((_, reject) => {
        init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
      }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    try {
      const first = signOut();
      expect(signOut()).toBe(first); // a second press joins the first
      await vi.advanceTimersByTimeAsync(SESSION_REQUEST_TIMEOUT_MS);
      await expect(first).resolves.toBe("llama-swap didn't confirm the sign-out. Try again.");
      expect(fetchMock).toHaveBeenCalledTimes(1);
      expect(reload).not.toHaveBeenCalled();

      await expect(signOut()).resolves.toBeUndefined();
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(reload).toHaveBeenCalledOnce();
    } finally {
      vi.useRealTimers();
    }
  });

  it("doesn't let a late failure undo the throttle of a newer renewal", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const listeners = new Map<string, () => void>();
    vi.stubGlobal("window", {
      location: { pathname: "/prefix/ui/", reload: vi.fn() },
      addEventListener: (type: string, fn: () => void) => listeners.set(type, fn),
      removeEventListener: (type: string) => listeners.delete(type),
    });
    let failFirst!: (e: Error) => void;
    fetchMock
      .mockImplementationOnce(() => new Promise<Response>((_, reject) => { failFirst = reject; }))
      .mockResolvedValue(new Response(null, { status: 204 }));
    const stop = renewOnActivity();
    try {
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!(); // stalls
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!(); // the newer renewal
      failFirst(new TypeError("Failed to fetch"));
      await new Promise((r) => setTimeout(r, 0));
      listeners.get("keydown")!(); // seconds after the newer one
      expect(fetchMock).toHaveBeenCalledTimes(2);
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  it("renews again after a sign-out that failed", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const listeners = new Map<string, () => void>();
    vi.stubGlobal("window", {
      location: { pathname: "/prefix/ui/", reload: vi.fn() },
      addEventListener: (type: string, fn: () => void) => listeners.set(type, fn),
      removeEventListener: (type: string) => listeners.delete(type),
    });
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 500 })).mockResolvedValue(new Response(null, { status: 204 }));
    const stop = renewOnActivity();
    try {
      await expect(signOut()).resolves.toBe("Sign-out failed (HTTP 500).");
      vi.setSystemTime(Date.now() + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!();
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(new Headers(fetchMock.mock.calls[1]?.[1]?.headers).get("X-Llama-Swap-Renew")).toBe("1");
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  it("probes on a click or key press at most once a minute, until stopped", () => {
    vi.useFakeTimers();
    try {
      vi.setSystemTime(1_800_000_000_000);
      const listeners = new Map<string, () => void>();
      vi.stubGlobal("window", {
        location: { pathname: "/prefix/ui/" },
        addEventListener: (type: string, fn: () => void) => listeners.set(type, fn),
        removeEventListener: (type: string) => listeners.delete(type),
      });
      fetchMock.mockResolvedValue(new Response(null, { status: 204 }));

      const stop = renewOnActivity();
      listeners.get("pointerdown")!();
      expect(fetchMock).not.toHaveBeenCalled(); // the UI just checked on load

      vi.setSystemTime(1_800_000_000_000 + RENEW_INTERVAL_MS);
      listeners.get("pointerdown")!();
      listeners.get("keydown")!();
      expect(fetchMock).toHaveBeenCalledTimes(1);
      expect(fetchMock.mock.calls[0]?.[0]).toBe("/prefix/api/ui/session");
      expect(new Headers(fetchMock.mock.calls[0]?.[1]?.headers).get("X-Llama-Swap-Renew")).toBe("1");

      vi.setSystemTime(1_800_000_000_000 + 2 * RENEW_INTERVAL_MS);
      listeners.get("keydown")!();
      expect(fetchMock).toHaveBeenCalledTimes(2);

      stop();
      expect(listeners.size).toBe(0);
    } finally {
      vi.useRealTimers();
    }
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

  it("ignores a renewal that runs past its own deadline on a page that reloaded moments ago", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      storage.set(reloadStampKey, String(Date.now() - 1_000));
      fetchMock.mockImplementationOnce((_, init) => new Promise<Response>((_, reject) => {
        init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
      }));
      const check = expect(checkSession(true)).rejects.toMatchObject({ name: "AbortError" });
      await vi.advanceTimersByTimeAsync(SESSION_REQUEST_TIMEOUT_MS);
      await check;
      expect(reload).not.toHaveBeenCalled();
      expect(get(proxyLogin)).toBe("");
    } finally {
      vi.useRealTimers();
    }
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

describe("a refused token while the session is fine", () => {
  function refusal(text: string, challenge: string | null): Response {
    return new Response(text, { status: 401, headers: challenge === null ? {} : { "WWW-Authenticate": challenge } });
  }

  // Two token requests that each get a 401, and the session check after them.
  // Returns the second 401.
  function refusedTwice(session: Response | Error, challenge: string | null = 'Bearer realm="llama-swap"'): Response {
    const last = refusal("refused tok-2", challenge);
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(refusal("refused tok-1", challenge))
      .mockResolvedValueOnce(tokenResponse("tok-2"))
      .mockResolvedValueOnce(last);
    if (session instanceof Error) fetchMock.mockRejectedValueOnce(session);
    else fetchMock.mockResolvedValueOnce(session);
    return last;
  }

  it("checks the session first, then returns a short 401 without token details", async () => {
    await enterNoneMode();
    refusedTwice(noneSession(204));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(fetchMock.mock.calls[4]?.[0]).toBe("/prefix/api/ui/session");
    expect(response.status).toBe(401);
    expect(response.statusText).toBe(tokenRefusedMessage);
    const text = await response.text();
    expect(text).toBe("llama-swap refused this request. A proxy can cause this if it retries requests or adds key headers.");
    expect(text).not.toContain("tok-");
    expect(reload).not.toHaveBeenCalled();
    expect(get(loginRequired)).toBe(false);
  });

  it("shows the message in the Playground and the Help page", async () => {
    await enterNoneMode();
    refusedTwice(noneSession(204));
    const { streamChatCompletion } = await import("./chatApi");
    const stream = streamChatCompletion("m1", [{ role: "user", content: "hi" }]);
    await expect(stream.next()).rejects.toThrow(`Chat API error: 401 - ${tokenRefusedMessage}`);
  });

  it.each([
    ["no challenge", null],
    ["another realm", 'Bearer realm="gpu-server"'],
    ["llama-swap's Basic challenge", 'Basic realm="llama-swap"'],
    ["llama-swap's challenge with more after it", 'Bearer realm="llama-swap", error="invalid_token"'],
  ])("returns a 401 with %s as it is, with its body unread", async (_, challenge) => {
    await enterNoneMode();
    const answer = refusedTwice(noneSession(204), challenge);

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(fetchMock.mock.calls[4]?.[0]).toBe("/prefix/api/ui/session");
    expect(response).toBe(answer);
    expect(response.bodyUsed).toBe(false);
    expect(response.status).toBe(401);
    expect(await response.text()).toBe("refused tok-2");
    expect(reload).not.toHaveBeenCalled();
  });

  it("shows a model server's own 401 in the Playground", async () => {
    await enterNoneMode();
    refusedTwice(noneSession(204), null);
    const { streamChatCompletion } = await import("./chatApi");
    const stream = streamChatCompletion("m1", [{ role: "user", content: "hi" }]);
    await expect(stream.next()).rejects.toThrow("Chat API error: 401 - refused tok-2");
  });

  it("takes the reload path when the session check fails", async () => {
    await enterNoneMode();
    refusedTwice(noneSession(401));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(await response.text()).toBe("refused tok-2");
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(proxyLogin)).toBe("reloading");
  });

  it("keeps the server's answer when the session check throws", async () => {
    await enterNoneMode();
    refusedTwice(new TypeError("Failed to fetch"));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(await response.text()).toBe("refused tok-2");
  });

  it("keeps the server's answer when the session check fails with a server error", async () => {
    await enterNoneMode();
    refusedTwice(new Response(null, { status: 502 }));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(await response.text()).toBe("refused tok-2");
    expect(reload).not.toHaveBeenCalled();
  });

  it("keeps the server's answer when a config reload removed the hook", async () => {
    await enterNoneMode();
    refusedTwice(new Response(null, { status: 204 }));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(await response.text()).toBe("refused tok-2");
    expect(uiAuthMode()).toBe("");
  });

  it("keeps a 403 from the model route", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(tokenResponse("tok-1"))
      .mockResolvedValueOnce(new Response("model not allowed", { status: 403 }))
      .mockResolvedValueOnce(noneSession(204));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(response.status).toBe(403);
    expect(await response.text()).toBe("model not allowed");
  });

  it("keeps a 401 from the token route", async () => {
    await enterNoneMode();
    fetchMock
      .mockResolvedValueOnce(new Response("token route refused", { status: 401 }))
      .mockResolvedValueOnce(new Response("token route refused", { status: 401 }))
      .mockResolvedValueOnce(noneSession(204));

    const response = await apiFetch("/v1/chat/completions", { method: "POST", body: "{}" });
    expect(response.status).toBe(401);
    expect(await response.text()).toBe("token route refused");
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
