import { get } from "svelte/store";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// modelLogs and uiAuth share one uiAuth instance, as on one page load.
let uiAuth: typeof import("../lib/uiAuth");
let modelLogs: typeof import("./modelLogs");

const fetchMock = vi.fn<typeof fetch>();
const reload = vi.fn();
let storage: Map<string, string>;
let close: (() => void) | undefined;

function noneSession(status: number): Response {
  return new Response(null, { status, headers: { "X-Llama-Swap-UI-Auth": "none" } });
}

function isSession(input: RequestInfo | URL): boolean {
  return String(input).endsWith("/api/ui/session");
}

function sessionCalls(): number {
  return fetchMock.mock.calls.filter(([input]) => isSession(input)).length;
}

function logCalls(): number {
  return fetchMock.mock.calls.filter(([input]) => String(input).endsWith("/logs/stream/m1")).length;
}

function logStream(): Response {
  return new Response("log line\n", { status: 200 });
}

// A stream that opens, sends one line, then breaks.
function brokenStream(): Response {
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(new TextEncoder().encode("log line\n"));
      controller.error(new TypeError("network error"));
    },
  });
  return new Response(body, { status: 200 });
}

function redirected(): Response {
  const response = new Response("<html>login</html>", { status: 200 });
  Object.defineProperty(response, "redirected", { value: true });
  return response;
}

async function enterNoneMode() {
  fetchMock.mockResolvedValueOnce(noneSession(204));
  await uiAuth.checkSession();
  uiAuth.acceptSession();
  fetchMock.mockReset();
}

// Opens the log view and waits through several backoff waits.
async function runLogs(waits: number) {
  close = modelLogs.streamModelLog("m1").subscribe(() => {});
  await vi.advanceTimersByTimeAsync(0);
  for (let i = 0; i < waits; i++) await vi.advanceTimersByTimeAsync(modelLogs.RECONNECT_MAX_DELAY_MS);
}

beforeEach(async () => {
  vi.useFakeTimers();
  vi.spyOn(console, "error").mockImplementation(() => {});
  fetchMock.mockReset();
  reload.mockReset();
  storage = new Map();
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("window", {
    location: { pathname: "/ui/", origin: "http://swap.test", reload },
    addEventListener: vi.fn(),
    sessionStorage: {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
    },
  });
  vi.resetModules();
  uiAuth = await import("../lib/uiAuth");
  modelLogs = await import("./modelLogs");
});

afterEach(() => {
  close?.();
  close = undefined;
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("model log failures after none mode", () => {
  it.each([
    ["a thrown fetch", () => Promise.reject(new TypeError("Failed to fetch"))],
    ["a 502", () => Promise.resolve(new Response("bad gateway", { status: 502 }))],
    ["a redirect", () => Promise.resolve(redirected())],
  ])("starts one session check for a burst of %s", async (_, failure) => {
    await enterNoneMode();
    fetchMock.mockImplementation((input) => isSession(input) ? Promise.resolve(noneSession(204)) : failure());

    await runLogs(4);
    expect(logCalls()).toBeGreaterThanOrEqual(4);
    expect(sessionCalls()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
  });

  it("starts a new check after a stream opens and a new failure follows", async () => {
    await enterNoneMode();
    let calls = 0;
    fetchMock.mockImplementation((input) => {
      if (isSession(input)) return Promise.resolve(noneSession(204));
      calls++;
      return calls === 3 ? Promise.resolve(logStream()) : Promise.reject(new TypeError("Failed to fetch"));
    });

    await runLogs(5);
    expect(logCalls()).toBeGreaterThanOrEqual(5);
    expect(sessionCalls()).toBe(2);
  });

  it("starts a new check when a stream opens after failures and then breaks", async () => {
    await enterNoneMode();
    let calls = 0;
    fetchMock.mockImplementation((input) => {
      if (isSession(input)) return Promise.resolve(noneSession(204));
      calls++;
      return calls === 3 ? Promise.resolve(brokenStream()) : Promise.reject(new TypeError("Failed to fetch"));
    });

    await runLogs(5);
    expect(logCalls()).toBeGreaterThanOrEqual(5);
    expect(sessionCalls()).toBe(2);
  });

  it("checks the session once for a 401, and stops", async () => {
    await enterNoneMode();
    fetchMock.mockImplementation((input) => Promise.resolve(isSession(input) ? noneSession(204) : new Response(null, { status: 401 })));

    await runLogs(3);
    expect(logCalls()).toBe(1);
    expect(sessionCalls()).toBe(1);
  });

  it("reloads once when the session check fails", async () => {
    await enterNoneMode();
    fetchMock.mockImplementation(() => Promise.reject(new TypeError("Failed to fetch")));

    await runLogs(3);
    expect(sessionCalls()).toBe(1);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(get(uiAuth.proxyLogin)).toBe("reloading");
  });
});

describe("model log failures without none mode", () => {
  it.each([
    ["a thrown fetch", () => Promise.reject(new TypeError("Failed to fetch"))],
    ["a 502", () => Promise.resolve(new Response("bad gateway", { status: 502 }))],
    ["a redirect", () => Promise.resolve(redirected())],
  ])("starts no session check for %s", async (_, failure) => {
    fetchMock.mockImplementation(failure);

    await runLogs(3);
    expect(logCalls()).toBeGreaterThanOrEqual(3);
    expect(sessionCalls()).toBe(0);
    expect(reload).not.toHaveBeenCalled();
  });

  it("checks the session for a 401 and shows the key form", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(new Response(null, { status: 401 })));

    await runLogs(3);
    expect(logCalls()).toBe(1);
    expect(sessionCalls()).toBe(1);
    expect(get(uiAuth.loginRequired)).toBe(true);
    expect(reload).not.toHaveBeenCalled();
  });
});
