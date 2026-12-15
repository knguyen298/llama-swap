import { get } from "svelte/store";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// serverEvents and uiAuth share one uiAuth instance, as on one page load.
let uiAuth: typeof import("./uiAuth");
let serverEvents: typeof import("./serverEvents");

const fetchMock = vi.fn<typeof fetch>();
const reload = vi.fn();
const addEventListener = vi.fn();
let storage: Map<string, string>;
let close: (() => void) | undefined;

function noneSession(status: number): Response {
  return new Response(null, { status, headers: { "X-Llama-Swap-UI-Auth": "none" } });
}

function eventStream(): Response {
  return new Response("data: {}\n\n", { status: 200, headers: { "Content-Type": "text/event-stream" } });
}

function isSession(input: RequestInfo | URL): boolean {
  return String(input).endsWith("/api/ui/session");
}

function sessionCalls(): number {
  return fetchMock.mock.calls.filter(([input]) => isSession(input)).length;
}

function streamCalls(): number {
  return fetchMock.mock.calls.filter(([input]) => String(input).endsWith("/api/events")).length;
}

async function enterNoneMode() {
  fetchMock.mockResolvedValueOnce(noneSession(204));
  await uiAuth.checkSession();
  uiAuth.acceptSession();
  fetchMock.mockReset();
}

// Opens the stream, lets it fail and retry, and waits through the backoff.
async function runStream(retries: number) {
  close = serverEvents.connectServerEvents("/api/events", () => {}, () => {});
  await vi.advanceTimersByTimeAsync(0);
  for (let i = 0; i < retries; i++) await vi.advanceTimersByTimeAsync(5_000);
}

beforeEach(async () => {
  vi.useFakeTimers();
  fetchMock.mockReset();
  reload.mockReset();
  addEventListener.mockReset();
  storage = new Map();
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("window", {
    location: { pathname: "/ui/", origin: "http://swap.test", reload },
    addEventListener,
    sessionStorage: {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
    },
  });
  vi.resetModules();
  uiAuth = await import("./uiAuth");
  serverEvents = await import("./serverEvents");
});

afterEach(() => {
  close?.();
  close = undefined;
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("event stream failures after none mode", () => {
  it.each([
    ["a thrown fetch", () => Promise.reject(new TypeError("Failed to fetch"))],
    ["a 502", () => Promise.resolve(new Response("bad gateway", { status: 502 }))],
    ["a 401", () => Promise.resolve(new Response(null, { status: 401 }))],
    ["a redirect", () => {
      const response = new Response("<html>login</html>", { status: 200 });
      Object.defineProperty(response, "redirected", { value: true });
      return Promise.resolve(response);
    }],
  ])("starts one session check for a burst of %s", async (_, failure) => {
    await enterNoneMode();
    fetchMock.mockImplementation((input) => isSession(input) ? Promise.resolve(noneSession(204)) : failure());

    await runStream(4);
    expect(streamCalls()).toBeGreaterThanOrEqual(4);
    expect(sessionCalls()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
  });

  it("starts a new check after the stream opens and drops again", async () => {
    await enterNoneMode();
    fetchMock.mockImplementation((input) => Promise.resolve(isSession(input) ? noneSession(204) : eventStream()));

    await runStream(2);
    expect(streamCalls()).toBeGreaterThanOrEqual(3);
    expect(sessionCalls()).toBe(streamCalls());
  });

  it("reloads once when the stream fails and the session check fails", async () => {
    await enterNoneMode();
    fetchMock.mockImplementation(() => Promise.reject(new TypeError("Failed to fetch")));

    await runStream(3);
    expect(sessionCalls()).toBe(1);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(uiAuth.proxyLogin)).toBe("reloading");
  });

  it("shows the proxy message instead of a second reload within the guard time", async () => {
    await enterNoneMode();
    storage.set(uiAuth.reloadStampKey, String(Date.now() - 5_000));
    fetchMock.mockImplementation(() => Promise.reject(new TypeError("Failed to fetch")));

    await runStream(3);
    expect(sessionCalls()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
    expect(get(uiAuth.proxyLogin)).toBe("stuck");
  });
});

describe("event stream failures while offline", () => {
  it("does not reload, and checks again when the network returns", async () => {
    await enterNoneMode();
    vi.stubGlobal("navigator", { onLine: false });
    fetchMock.mockImplementation(() => Promise.reject(new TypeError("Failed to fetch")));

    await runStream(3);
    expect(sessionCalls()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
    expect(storage.has(uiAuth.reloadStampKey)).toBe(false);
    const online = addEventListener.mock.calls.filter(([type]) => type === "online");
    expect(online).toHaveLength(1);

    vi.stubGlobal("navigator", { onLine: true });
    fetchMock.mockImplementation((input) => isSession(input) ? Promise.resolve(noneSession(204)) : new Promise(() => {}));
    online[0]![1]();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(sessionCalls()).toBe(2);
    expect(reload).not.toHaveBeenCalled();
    expect(get(uiAuth.proxyLogin)).toBe("");
  });
});

describe("event stream failures without none mode", () => {
  it.each([
    ["a thrown fetch", () => Promise.reject(new TypeError("Failed to fetch"))],
    ["a 502", () => Promise.resolve(new Response("bad gateway", { status: 502 }))],
  ])("starts no session check for %s", async (_, failure) => {
    fetchMock.mockImplementation(failure);

    await runStream(3);
    expect(streamCalls()).toBeGreaterThanOrEqual(3);
    expect(sessionCalls()).toBe(0);
    expect(reload).not.toHaveBeenCalled();
  });

  it("checks the session for each 401 and stops at the key form", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(new Response(null, { status: 401 })));

    await runStream(3);
    expect(streamCalls()).toBe(1);
    expect(sessionCalls()).toBe(1);
    expect(get(uiAuth.loginRequired)).toBe(true);
    expect(reload).not.toHaveBeenCalled();
  });
});
