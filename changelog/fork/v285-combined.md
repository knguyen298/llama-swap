## v285-combined (Dec 21, 2026)

Fork build of upstream v285 (`8b453f3`) with `feat/ui-auth`. The upstream
changes are in `changelog/v284.md` and `changelog/v285.md`.

### Upgrade steps

1. Read the upstream notes for v284 and v285. An auth hook that uses the
   `root` grant no longer loads. Peers no longer receive client keys unless
   a peer sets `enablePassthroughAuth`.
2. If your `auth` list has an `anonymous` hook, put it after the `uiAuth`
   hook. Configuration load refuses `anonymous` before `uiAuth`.

A configuration with only the `uiAuth` and `apiKeys` hooks works without
changes.

### Fork changes since v283-combined

- The `uiAuth` hook works with the v285 auth changes, the new UI sessions
  and sign-out, the `anonymous` hook and the grant hooks.
- In `mode: none`, the UI shows no sign-out button and no key form. The
  server does not renew or set a session cookie.
- Incognito works in `mode: none`. UI requests and one-use tokens can send
  the no-capture header.
- Configuration load refuses an `anonymous` hook before the `uiAuth` hook.
  Before `uiAuth`, `anonymous` takes every request without a key, so the UI
  requests never reach `uiAuth`.
- An `anonymous` hook after `uiAuth` stays allowed. If it gives the
  `inference` grant, model routes are open to requests without a key.
- Grant hooks also add grants to UI requests and one-use tokens. The person
  who writes a grant rule chooses who gets the grant.
- The model log page starts one session check for each run of failed
  retries, as the live status connection does.
- The one-use token still removes its own `Authorization` header before
  llama-swap sends a request on. Local models and peers with
  `enablePassthroughAuth` do not receive it.
