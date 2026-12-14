## v282-combined.2 (Dec 14, 2026)

Fork build of upstream main at `acba906` (v282 plus 11 commits) with
`feat/ui-auth`.

### Breaking changes

- The `-listen-ui` flag and the top-level `uiAuth` key are gone. A
  configuration with a top-level `uiAuth` key does not load. The error says that `uiAuth`
  is now a hook in the `auth` list.
- llama-swap uses one port again.

### Fork changes

- The `uiAuth` hook in the `auth` list turns off the web UI sign-in. A login
  proxy, such as Authelia, then handles the login. Set `mode: none`.
- With the hook, each request from the UI's own page gets the `operator`
  grant. Other clients and other sites need a key.
- The Playground, the Help page and the Load button get a one-use token from
  `POST /api/ui/token` for each model request. Model routes stay closed to
  requests without a key or a token.
- `upstreamApps: true` opens the upstream app pages. `models` limits the
  models that tokens can use.
- With the hook, llama-swap ignores the UI session cookie and refuses the
  key sign-in. It also removes the `Cookie` header before it sends a request
  on.
- Configuration load refuses the hook together with `tailcat.admin: true`.
- The design is in `docs/development/ui-auth-hook.md`. The guide
  `docs/kb/guides/api-integration/api-keys-and-auth.md` shows the setup.

### Upgrade steps

1. Remove `-listen-ui` from the start command.
2. Remove the top-level `uiAuth` key.
3. Move the top-level `apiKeys` into an `apiKeys` hook. llama-swap refuses
   `apiKeys` together with `auth`.
4. Add the `uiAuth` hook as the first item of `auth`:

   ```yaml
   auth:
     - use: uiAuth
       settings:
         mode: none
     - use: apiKeys
       settings:
         keys: ["sk-..."]
   ```

5. Point every proxy router at the main port. A proxy route that skips the
   login must require a key, or cover only model paths such as `/v1/`.
6. Make sure that the proxy passes `Authorization` unchanged. A proxy that
   logs users in with HTTP Basic does not work with `mode: none`.
