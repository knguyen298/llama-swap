import { mintUIToken, uiAuthMode } from "./uiAuth";

export interface RealtimeSocketDeps {
  create: (url: string) => WebSocket;
  mint: (method: string, path: string, signal?: AbortSignal | null) => Promise<string | Response>;
  mode: () => string;
}

const browserDeps: RealtimeSocketDeps = {
  create: (url) => new WebSocket(url),
  mint: mintUIToken,
  mode: uiAuthMode,
};

/**
 * Opens the realtime WebSocket and resolves with it once it is open.
 *
 * A browser cannot set headers on a WebSocket, so in none mode this first
 * gets a token that the server sets as a cookie. Script cannot read the
 * status of a failed handshake, so when the socket closes before it opens in
 * none mode, this gets a new token and connects once more.
 *
 * It rejects with the close reason, with the token route's failure, or with
 * signal's reason when signal aborts.
 */
export async function openRealtimeSocket(url: string, signal: AbortSignal, deps: RealtimeSocketDeps = browserDeps): Promise<WebSocket> {
  const tokens = deps.mode() === "none";
  for (let attempt = 0; ; attempt++) {
    if (tokens) {
      const minted = await deps.mint("GET", "/v1/realtime", signal);
      if (typeof minted !== "string") {
        await minted.body?.cancel();
        throw new Error(`could not get a realtime token (HTTP ${minted.status})`);
      }
    }
    signal.throwIfAborted();
    try {
      return await waitForOpen(deps.create(url), signal);
    } catch (error) {
      if (signal.aborted || !tokens || attempt > 0) throw error;
    }
  }
}

function waitForOpen(socket: WebSocket, signal: AbortSignal): Promise<WebSocket> {
  return new Promise((resolve, reject) => {
    const done = () => {
      signal.removeEventListener("abort", abort);
      socket.onopen = null;
      socket.onclose = null;
    };
    const abort = () => {
      done();
      socket.close();
      reject(signal.reason);
    };
    signal.addEventListener("abort", abort, { once: true });
    socket.onopen = () => {
      done();
      resolve(socket);
    };
    socket.onclose = (event) => {
      done();
      reject(new Error(event.reason || `connection closed (code ${event.code})`));
    };
  });
}
