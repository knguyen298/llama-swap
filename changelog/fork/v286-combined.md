## v286-combined (Dec 23, 2026)

Fork build of upstream v286 (`4d1736d`) with the final design of
`feat/ui-auth`. The upstream changes are in `changelog/v286.md`.

### Upgrade steps

1. In the `auth` list, move every key hook (`apiKeys` or `authFile`) above
   `uiAuth`. If a key hook is below `uiAuth`, llama-swap does not start.
2. If the list has an `anonymous` hook, keep it below `uiAuth`.
3. Make sure that every model has a `cmd`. Upstream v286 does not load a
   model with an empty `cmd`.
4. Run llama-swap with `-validate` to test the configuration before you
   restart the server.

This example has the correct order:

```yaml
auth:
  - use: apiKeys
    settings:
      keys: ["${env.LLAMA_SWAP_KEY}"]
  - use: uiAuth
    settings:
      mode: none
```

### Fork changes since v285-combined

- `uiAuth` uses the code of the upstream `anonymous` hook for requests from
  the web UI, with a fixed list of grants.
- A request with a wrong key gets a 401, also from the web UI.
- A header that holds no readable key, such as an empty `Authorization`,
  does not stop a request from the web UI.
- Configuration load refuses a key hook below `uiAuth`, and an empty
  pattern in `models`.
- One-use tokens have no names. Any request that presents a token uses it
  up. llama-swap reads the token cookie only on `/v1/realtime`.
- Token requests have an empty subject, so a `keyName` grant rule never
  matches them.
- The new Videos tab of the Playground works with one-use tokens.
- The in-flight table shows `llama-swap UI` in the User Agent column for a
  request that a token opened.
- If llama-swap refuses a token and the login is still good, the Playground
  and the Help page show a short text with the likely cause. An error from
  a model server shows the text of that server.
- The new document `docs/development/ui-auth-scenarios.md` shows the result
  of each kind of request, with diagrams.
