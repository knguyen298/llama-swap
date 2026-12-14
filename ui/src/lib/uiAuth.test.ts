import { get } from "svelte/store";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { acceptSession, apiFetch, checkSession, loginRequired, mintUIToken, uiAuthMode } from "./uiAuth";

const fetchMock = vi.fn<typeof fetch>();

beforeEach(async () => {
  fetchMock.mockReset();
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("window", { location: { pathname: "/prefix/ui/", origin: "http://swap.test" } });
  // A session check without the mode header leaves none mode.
  fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
  await checkSession();
  fetchMock.mockReset();
  acceptSession();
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
    expect(tokenRequest(0)).toEqual({ path: "/prefix/api/ui/token", body: { method, path: binding } });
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

  it("mints a realtime token with the bound path", async () => {
    fetchMock.mockResolvedValueOnce(tokenResponse("tok-rt"));
    await expect(mintUIToken("get", "/v1/realtime")).resolves.toBe("tok-rt");
    expect(tokenRequest(0).body).toEqual({ method: "GET", path: "/v1/realtime" });
  });
});
