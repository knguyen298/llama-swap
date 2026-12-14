## v282-combined (Dec 14, 2026)

Fork build of upstream main at `acba906` (v282 plus 11 commits) with
`feat/ui-auth-port`.

### Breaking changes

- The `auth.ui` setting is gone. Upstream now uses `auth` for its list of
  auth hooks, so a config with `auth: {ui: none}` does not load.
- The web UI no longer sends its requests under `/ui/`. It uses the same
  paths as upstream.
- The log-bucket speed histogram is gone. Upstream's new Activity page
  replaces it.

### Fork changes

- `-listen-ui <addr>` opens a second listener. It serves the same routes as
  the main listener.
- `uiAuth` is the auth hook list for that listener. It has the same format
  as `auth`. If you do not set it, the listener uses `auth`. Set
  `uiAuth: [{use: allow}]` to let a reverse proxy, such as Authelia, handle
  the web UI login.
- When `-listen-ui` is set, the main listener accepts only API keys. It
  ignores the web UI session cookie, and it answers `/ui/` with a 404.
- If no hook checked a credential, the UI listener refuses requests that a
  browser marks as started by another site. It also refuses
  WebSocket upgrades from another origin.
- The UI listener removes the `Cookie` header before it sends a request on
  to a model server or a peer.
- The guide `docs/kb/guides/api-integration/api-keys-and-auth.md` shows a
  Traefik setup for the two listeners.

### Upgrade steps

1. Remove `auth: {ui: none}` from your config.
2. Add `uiAuth: [{use: allow}]`.
3. Start llama-swap with `-listen-ui`. Do not publish that port.
4. Point the proxy's login router at the UI port. Point the `/v1/` key
   router at the main port.
5. Remove `Remote-*` headers from the forward-auth middleware for
   llama-swap. llama-swap does not use them.

From upstream v280 to v282:

- Auth runs as a list of hooks with grants. An `authFile` gives each key
  its own grants, and it can store keys as SHA-256 hashes.
- The web UI uses an API-key sign-in form in place of the browser Basic
  login.
- `-listen` accepts a Unix socket.
- The Activity page has new charts and diagnostics.
- Several router, redaction and playground fixes are included.
