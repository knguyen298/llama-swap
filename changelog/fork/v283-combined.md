## v283-combined (Dec 15, 2026)

Fork build of upstream v283 (`e1bd8cb`) with `feat/ui-auth`. The upstream
changes are in `changelog/v283.md`.

### Upgrade steps

A configuration that works with `v282-combined.2` works with this release
without changes.

### Fork changes since v282-combined.2

- In `mode: none`, the UI reloads the page when the login proxy session ends.
  The reload sends the browser back through the proxy to the sign-in page.
- If the page already saw `mode: none`, the UI starts a session check after
  these events:
  - a 401 or 403 answer from the session check, with or without the mode
    header,
  - a failed UI request or token request, for example a login redirect to
    another domain that the browser blocks,
  - a failed live status or log connection.
- If a second failure occurs within 30 seconds of a reload, the UI shows a
  message with a Reload button. It does not reload again.
- While the browser reports that it is offline, the UI does not reload. After
  the network returns, the UI checks the session again.
- If the hook is configured, a failed session check now returns the
  `X-Llama-Swap-UI-Auth` header.
- The realtime cookie path follows the mount prefix that the UI sends. A UI
  under a path prefix, such as `/llama-swap`, now opens the realtime page.
- Each one-use token gets a random name in the log, for example
  `ui-token-3f9a1c2e7b04d851`.
- The Load button encodes each part of a model ID. A model ID that contains
  `?`, `#` or `%` now loads.
- Configuration load refuses the `uiAuth` hook together with the `allow`
  hook. The `allow` hook lets every request in without a key.
- A leftover top-level `uiAuth` key no longer stops the load. llama-swap
  ignores it, as it ignores any unknown key.
- The guide `docs/kb/guides/api-integration/api-keys-and-auth.md` now says
  which headers the hook removes. Identity headers from the proxy, such as
  `Remote-User`, still reach model servers.
- The guide also warns about DNS rebinding (a web page that makes the
  browser reach llama-swap by a different name). The hook does not check
  `Host`. Make sure that browsers can reach llama-swap only through the
  proxy.

### Known limit

A proxy that answers with its login page as a normal 200 response does not
start a reload on UI routes. Traefik forward auth answers with a redirect,
so this limit does not apply to it.
