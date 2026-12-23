import { describe, expect, it } from "vitest";
import {
  cancelLabel, formatBytes, inflightUserAgent, jobStatus, liveElapsedMs, requestHeader, sessionID,
} from "./inflight";

describe("inflight helpers", () => {
  it("looks up headers case-insensitively", () => {
    expect(requestHeader({ "User-Agent": "agent" }, "user-agent")).toBe("agent");
  });

  it("uses configured session header precedence", () => {
    const headers = { "X-Litellm-Session-Id": "second", "X-Session-Id": "first" };
    expect(sessionID(headers, ["x-session-id", "x-litellm-session-id"])).toBe("first");
  });

  it("labels a token request as the UI in place of its user agent", () => {
    const req_headers = { "User-Agent": "Mozilla/5.0" };
    expect(inflightUserAgent({ req_headers, metadata: { client: "llama-swap UI" } })).toBe("llama-swap UI");
  });

  it.each([
    ["no metadata", undefined],
    ["other metadata", { selector: "fast" }],
    ["another client", { client: "my-app" }],
  ])("shows the user agent of a request with %s", (_, metadata) => {
    expect(inflightUserAgent({ req_headers: { "user-agent": "curl/8.0" }, metadata })).toBe("curl/8.0");
    expect(inflightUserAgent({ req_headers: {}, metadata })).toBe("");
  });

  it("formats byte counts", () => {
    expect(formatBytes(42)).toBe("42 B");
    expect(formatBytes(2048)).toBe("2.00 KB");
  });

  it("describes background jobs", () => {
    expect(jobStatus({ id: "a", state: "queued", progress: 0 })).toBe("queued");
    expect(jobStatus({ id: "a", state: "running", progress: 45 })).toBe("running 45%");
    expect(jobStatus({ id: "a", state: "running" })).toBe("running");
    expect(jobStatus({ id: "a", state: "completed", progress: 100 })).toBe("waiting for download");
  });

  it("labels cancelling by what it does", () => {
    expect(cancelLabel(undefined)).toBe("Cancel request");
    expect(cancelLabel({ id: "a", state: "running" })).toBe("Cancel job");
    expect(cancelLabel({ id: "a", state: "completed" })).toBe("Release model (video may be lost)");
  });

  it("advances server elapsed time from a client-local receipt time", () => {
    expect(liveElapsedMs(250, 1_000, 2_500)).toBe(1_750);
  });
});
