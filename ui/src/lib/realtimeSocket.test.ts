import { describe, expect, it, vi } from "vitest";
import { openRealtimeSocket, type RealtimeSocketDeps } from "./realtimeSocket";

class FakeSocket {
  onopen: ((event: Event) => void) | null = null;
  onclose: ((event: CloseEvent) => void) | null = null;
  close = vi.fn();
  constructor(readonly url: string) {}
  open() {
    this.onopen?.(new Event("open"));
  }
  fail(code = 1006) {
    this.onclose?.({ code, reason: "" } as CloseEvent);
  }
}

function setup(mode: string, mint: RealtimeSocketDeps["mint"] = async () => "tok") {
  const sockets: FakeSocket[] = [];
  const deps = {
    create: vi.fn((url: string) => {
      const socket = new FakeSocket(url);
      sockets.push(socket);
      return socket as unknown as WebSocket;
    }),
    mint: vi.fn(mint),
    mode: () => mode,
  };
  return { deps, sockets };
}

const url = "ws://swap.test/v1/realtime?model=m1";

describe("openRealtimeSocket", () => {
  it("opens without a token outside none mode", async () => {
    const { deps, sockets } = setup("");
    const opening = openRealtimeSocket(url, new AbortController().signal, deps);
    await vi.waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.open();
    await expect(opening).resolves.toBe(sockets[0]);
    expect(deps.mint).not.toHaveBeenCalled();
  });

  it("does not reconnect outside none mode", async () => {
    const { deps, sockets } = setup("");
    const opening = openRealtimeSocket(url, new AbortController().signal, deps);
    await vi.waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.fail();
    await expect(opening).rejects.toThrow("connection closed (code 1006)");
    expect(deps.create).toHaveBeenCalledTimes(1);
  });

  it("mints a token before the socket in none mode", async () => {
    const { deps, sockets } = setup("none");
    const opening = openRealtimeSocket(url, new AbortController().signal, deps);
    await vi.waitFor(() => expect(sockets).toHaveLength(1));
    expect(deps.mint).toHaveBeenCalledWith("GET", "/v1/realtime", expect.any(AbortSignal));
    sockets[0]!.open();
    await expect(opening).resolves.toBe(sockets[0]);
  });

  it("mints again and reconnects once after a socket closes before open", async () => {
    const { deps, sockets } = setup("none");
    const opening = openRealtimeSocket(url, new AbortController().signal, deps);
    await vi.waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.fail();
    await vi.waitFor(() => expect(sockets).toHaveLength(2));
    expect(deps.mint).toHaveBeenCalledTimes(2);
    sockets[1]!.open();
    await expect(opening).resolves.toBe(sockets[1]);
  });

  it("reports the error when the second socket also fails", async () => {
    const { deps, sockets } = setup("none");
    const opening = openRealtimeSocket(url, new AbortController().signal, deps);
    await vi.waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.fail();
    await vi.waitFor(() => expect(sockets).toHaveLength(2));
    sockets[1]!.fail(1008);
    await expect(opening).rejects.toThrow("connection closed (code 1008)");
    expect(deps.create).toHaveBeenCalledTimes(2);
    expect(deps.mint).toHaveBeenCalledTimes(2);
  });

  it("reports a failed token request without opening a socket", async () => {
    const { deps } = setup("none", async () => new Response(null, { status: 429 }));
    await expect(openRealtimeSocket(url, new AbortController().signal, deps)).rejects.toThrow("HTTP 429");
    expect(deps.create).not.toHaveBeenCalled();
  });

  it("closes a pending socket on abort", async () => {
    const { deps, sockets } = setup("none");
    const controller = new AbortController();
    const opening = openRealtimeSocket(url, controller.signal, deps);
    await vi.waitFor(() => expect(sockets).toHaveLength(1));
    controller.abort();
    await expect(opening).rejects.toMatchObject({ name: "AbortError" });
    expect(sockets[0]!.close).toHaveBeenCalled();
    expect(deps.create).toHaveBeenCalledTimes(1);
  });
});
