import { writable, type Readable } from "svelte/store";
import { checkProxyLogin, isAuthRejection, loginProxyAnswered, loginRequired, streamFetch } from "../lib/uiAuth";

const LOG_LENGTH_LIMIT = 1024 * 100; /* 100KB of log data */
/** How long to wait before reopening a log stream that ended or failed. */
export const RECONNECT_DELAY_MS = 1000;
/** The longest wait between attempts after failures in a row. */
export const RECONNECT_MAX_DELAY_MS = 5000;

/**
 * Stream a model's log tail by opening a long-lived fetch to
 * GET /logs/stream/{modelId} and accumulating text into a store. The
 * returned store is Readable: callers never write to it. The stream is
 * closed automatically when the last subscriber unsubscribes.
 *
 * Like the UI's event streams, it stops while sign-in is required and starts
 * again after sign-in, since the view stays mounted behind the sign-in form.
 */
export function streamModelLog(modelId: string): Readable<string> {
  const store = writable<string>("");
  let controller: AbortController | null = null;
  let stopWatchingSignIn: (() => void) | null = null;

  // run streams until signal aborts. It reopens a stream the server ended,
  // as it does when the browser session that opened it would end even if
  // the session was renewed since, and retries server errors and lost
  // connections with growing waits. Another failure stops it: a refused
  // request until sign-in starts it again, and others, such as a model with
  // no local logs, for good.
  //
  // After the page has seen uiAuth none mode, streamFetch starts no session
  // check, so the loop starts one per failure burst. A burst runs from the
  // first failure to the next open stream. failures does not mark it,
  // because a stream that opens and then breaks does not reset failures.
  async function run(signal: AbortSignal) {
    let failures = 0;
    let checked = false;
    while (!signal.aborted) {
      let failed = false;
      try {
        const res = await streamFetch(`/logs/stream/${encodeURIComponent(modelId)}`, {
          method: "GET",
          signal,
        });
        const proxied = loginProxyAnswered(res);
        if (!res.ok || !res.body || proxied) {
          if (proxied) await res.body?.cancel();
          store.set(`Failed to load logs (HTTP ${res.status})\n`);
          if (!proxied && res.status < 500 && res.status !== 408 && res.status !== 429) {
            // This stop ends the loop, so it gets its own check.
            if (isAuthRejection(res)) await checkProxyLogin();
            return;
          }
          failed = true;
        } else {
          // A new stream starts with the log's history, which replaces what
          // was shown; a model that has logged nothing yet sends none.
          checked = false;
          store.set("");
          const reader = res.body.getReader();
          const decoder = new TextDecoder();
          let acc = "";
          // eslint-disable-next-line no-constant-condition
          while (true) {
            const { value, done } = await reader.read();
            if (done) break;
            acc += decoder.decode(value, { stream: true });
            if (acc.length > LOG_LENGTH_LIMIT) {
              acc = acc.slice(-LOG_LENGTH_LIMIT);
            }
            store.set(acc);
          }
        }
      } catch (err) {
        if (signal.aborted) return;
        console.error(`Failed to stream logs for ${modelId}:`, err);
        store.set(`Failed to load logs: ${String(err)}\n`);
        failed = true;
      }
      failures = failed ? failures + 1 : 0;
      if (failed && !checked) {
        checked = true;
        await checkProxyLogin();
        if (signal.aborted) return;
      }
      const wait = Math.min(RECONNECT_DELAY_MS * 2 ** Math.max(failures - 1, 0), RECONNECT_MAX_DELAY_MS);
      await new Promise<void>((resolve) => {
        const onAbort = () => {
          clearTimeout(timer);
          resolve();
        };
        const timer = setTimeout(() => {
          signal.removeEventListener("abort", onAbort);
          resolve();
        }, wait);
        signal.addEventListener("abort", onAbort, { once: true });
      });
    }
  }

  function stop() {
    controller?.abort();
    controller = null;
  }

  return {
    subscribe(sub: (v: string) => void) {
      const unsub = store.subscribe(sub);
      stopWatchingSignIn ??= loginRequired.subscribe((required) => {
        stop();
        if (!required) {
          controller = new AbortController();
          void run(controller.signal);
        }
      });
      return () => {
        unsub();
        stopWatchingSignIn?.();
        stopWatchingSignIn = null;
        stop();
        store.set("");
      };
    },
  };
}
