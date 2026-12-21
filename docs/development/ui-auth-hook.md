# Design: the uiAuth hook

Status: built on the fork's `feat/ui-auth` branch. It replaced the
`-listen-ui` flag. `auth-system.md` maps the code.

## Summary

The `uiAuth` hook lets an admin turn off the sign-in of the web UI. A
reverse proxy in front of llama-swap then does the login, for example
Authelia, oauth2-proxy or Cloudflare Access. API requests still need an API
key. The Playground and the Help page get a one-use token for each model
request, so they keep working without a sign-in.

Without the hook, llama-swap works exactly as upstream llama-swap does now.

## Background

This section describes upstream llama-swap v285. The design builds on it.

### Hooks

The `auth` configuration key is an ordered list of hooks. A hook is one
check that runs on every request. Upstream has four hooks:

| Hook | What it does |
|---|---|
| `apiKeys` | Accepts the keys in its list. Each key gets full access. |
| `authFile` | Accepts the keys in a separate file, each with its own grants. |
| `anonymous` | Accepts a request with no `Authorization` and no `X-API-Key` header. It gives only the grants in its settings. |
| `allow` | Accepts every request and gives it full access. It must be last. |

llama-swap runs the hooks from top to bottom. Each hook returns one of three
decisions:

- Allow ends the chain and attaches the hook's grants to the request.
- Deny means that the request carries a credential that this hook does not
  accept. The next hook runs.
- Pass means that the hook has no opinion, for example because the request
  carries no credential. The next hook runs.

If no hook allows the request, the request gets a 401. With no `auth` and no
`apiKeys`, llama-swap runs `[allow]`.

A hook only returns a decision. It cannot write a response, redirect, or
set a cookie (`auth-system.md`). A hook must not start goroutines.

The top-level `grants` key is a list of grant hooks. They run after a hook
allows a request. Each grant hook has a condition, for example on the
source address, the key name or the Tailcat node. A grant hook adds its
grants to each request that matches its condition.
A grant hook never lets in a request that the hooks refused.

### Grants

A grant is a permission that an allowed request carries. Each route needs
one access grant, so the grants sort the routes into groups:

| Grant | Routes |
|---|---|
| `inference` | The model endpoints, such as `/v1/chat/completions`, `/v1/audio/*`, `/v1/images/*`, `/v1/realtime`, `/sdapi/v1/*`, and the model list `/v1/models` |
| `upstream` | `/upstream/<model>/...`, `/comfyui/...` and `/audiocpp/...` |
| `operator` | The UI sign-in, `/api/*`, `/logs`, `/logs/stream`, `/metrics`, `/running` and `/unload` |
| `model: <pattern>` | Which models a request can use, together with `inference` or `upstream` |
| `allowHeaderFlag: <pattern>` | Which `x-llama-swap-<flag>` headers a request can send, such as `no-capture` |
| `skipCapture` | Keeps the request out of the capture store |

Full access is a fixed list, `grant.FullAccess`: `inference`, `operator`,
`upstream`, `model: "**"` and `allowHeaderFlag: "*"`. Upstream removed the
`root` grant in v285. The auth middleware removes each `x-llama-swap-*`
header that the request has no `allowHeaderFlag` grant for.

Some routes need no grant: `/health`, `/wol-health`, the redirects, the
static UI files under `/ui/` and `/favicon.ico`. The route table records the
grant of each route in `s.routeAccess`.

### UI sign-in

The UI loads its static files with no key. It then calls
`GET /api/ui/session`. If that call fails, the UI shows a sign-in form.

1. The user types an API key that has `operator`.
2. The server encrypts the key into the `llama-swap-ui-session` cookie. The
   cookie is `HttpOnly` and `SameSite=Strict`.
3. On each later request, `uiSessions.authRequests` decrypts the cookie. It
   makes two copies of the request. The hooks see a copy with the key in
   `Authorization`. The handler sees a copy without the session cookie.
4. The server accepts the cookie only from the UI's own page. It uses
   `sameOriginUIRequest`: `Sec-Fetch-Site` is `same-origin` or `none`, or,
   without that header, the `Origin` or `Referer` host equals `Host`. A
   request with none of these headers fails the test.
5. The cookie also holds the sign-in time, the last renewal and an expiry
   from `ui.session`. The UI renews the session on page load, clicks and
   key presses. A session probe that the cookie let in returns
   `X-Llama-Swap-Session: 1`. The UI then shows a sign-out button, which
   sends `DELETE /api/ui/session`.

`Sec-Fetch-Site` is a header that browsers add. It says whether the page
that started the request belongs to the same site. Scripts can fake it, but
another web page in a browser cannot.

### Playground and Help page

The Playground runs in the browser. It sends its requests to llama-swap's
own model routes, such as `POST /v1/chat/completions`, the same routes that
API clients use. No UI route sits in between. llama-swap then calls the
model server or the peer and streams the reply back.

The Help page is an agent loop in the browser. It reads its tools from
`POST /api/mcp`, which needs `operator`. It sends the chat to
`/v1/chat/completions` and calls `/api/mcp` again for each tool call.

Because of this, the Playground and the Help page need `inference` and a
`model` grant, as well as `operator`. In upstream, the session cookie gives
all three, because the key behind it has them.

### Other listeners

`-listen-tailcat` opens a second listener that uses the same hook chain.
Its clients do not pass through the login proxy.

## Problem

Many admins run the UI behind a login proxy. They want the proxy's login to
be the only login for the UI. They also want API clients to keep using keys.

Upstream cannot do both at once:

- The only hook that skips the sign-in is `allow`. `allow` also opens the
  model routes to every request without a key.
- The UI cannot skip the sign-in for its own pages only. The Playground
  calls the same model routes as API clients.

## Threat model

### Trusted

Anyone who passes the login proxy is trusted as an operator. They can use
every UI page, unload models and read the logs. This matches upstream, where
a user who signs in with an `operator` key gets the same pages.

### What tokens protect

Tokens keep the model routes closed to keyless requests. A proxy route can
skip the login for the model routes by path, for example for every request
under `/v1/`. A client on that route can fake `Sec-Fetch-Site: same-origin`.
Without tokens, that client gets `inference`. With tokens, it must first
call `POST /api/ui/token`. That route is under `/api/`, outside the bypass,
so the proxy asks for a login.

With `mode: none`, llama-swap issues no session cookie. Its only cookie is
the realtime token cookie, which works once and lasts 120 seconds. A stolen
token opens one request at most.

### What tokens do not protect

- A client that reaches llama-swap without the login proxy. It can fake the
  browser headers, get `operator` and make tokens.
- DNS rebinding. The hook does not check `Host`. If a browser can reach
  llama-swap without the proxy, for example on the local network, a web
  page can point its own host name at llama-swap's address. Its requests
  are then same-origin, so they get `operator`. The proxy requirement that
  only the proxy reaches llama-swap prevents this.
- Malware in the user's browser. It also holds the proxy's login cookie.
- The proxy's own login cookie. The proxy controls its lifetime and logout.

## End state

### Without the hook

Nothing changes.

| Part | Behavior |
|---|---|
| UI pages | The sign-in form asks for a key with `operator`. |
| Playground, Help page | They use the encrypted session cookie. |
| API clients | They send keys, and the hook chain checks them. |
| Script routes (`/logs`, `/metrics`, `/running`, `GET /unload`) | They need a key with `operator`. |
| Upstream app pages | They need a key with `upstream` and a `model` grant. |
| `POST /api/ui/token` | The route does not exist. |

### With `mode: none`

| Part | Behavior |
|---|---|
| UI pages | No sign-in form. Every request from the UI's own page gets `operator`. |
| Playground, Help page | Each model request uses a one-use token. They work as they do with a sign-in. |
| API clients | No change. A request without a key gets a 401 or a 403. |
| Script routes | Non-browser clients need a key with `operator`. A logged-in browser can open them. Upstream's session cookie allows the same. |
| Upstream app pages | Off by default. `upstreamApps: true` opens them. |
| Load button on the Models page | It works. It uses a token. |
| Key sign-in | Off. The server ignores the session cookie and refuses the sign-in. |
| Login | The admin's reverse proxy does it. llama-swap does not. |

## Configuration

```yaml
auth:
  - use: uiAuth
    settings:
      mode: none            # required; the only value today
      upstreamApps: false   # optional; true also opens the upstream app pages
      models: ["**"]        # optional; models that UI tokens may use
  - use: authFile
    settings:
      path: /app/config/auth.yaml
```

- `mode` says how the hook knows the user. `none` means that a proxy in front
  of llama-swap did the login. Configuration load refuses any other value.
- `upstreamApps` adds the `upstream` grant to keyless UI requests. This opens
  `/upstream/<model>/`, `/comfyui/` and `/audiocpp/` as pages. With it on,
  a keyless same-origin request can also reach a model through
  `/upstream/<model>/v1/...` without a token. Scripts in those app pages run
  on llama-swap's origin, so they also get `operator`.
- `models` lists the model patterns for tokens and the upstream app pages.
  It uses the same pattern rules as the `model` grant. The default `**`
  includes peer models. `Validate()` refuses an empty entry. It also refuses
  an empty list (`models: []`), because a reader can take it as "no models"
  or as "every model".
  The hook constructor parses each pattern with `internal/auth/grant`.
- The list can hold at most one `uiAuth` hook.
  Configuration load refuses a list with both `uiAuth` and `allow`, because
  `allow` opens the model routes to keyless requests. It also refuses an
  `anonymous` hook before `uiAuth`, with
  `auth[N] (anonymous): must come after uiAuth`. With `-config-dir`,
  the files join in name order, and the rules apply to the joined list.
  The schema checks the `allow` rule in one file. It does not check the
  `anonymous` rule, because a draft-07 schema cannot compare the positions
  of two items in a list.
- An `anonymous` hook after `uiAuth` is allowed. It gets each request that
  `uiAuth` passes on: a keyless request without browser headers, or a
  cross-site one. If `anonymous` gives `inference`, such a request reaches
  the model routes with no key and no token.

## How the hook decides

A key is a value that `ExtractAPIKeyWithSource` finds in `Authorization`
(Bearer or Basic) or in `X-API-Key`. A malformed header holds no key. The
token cookie `llama-swap-ui-token` holding an open token is a credential.
The hook ignores any other value in that cookie, so a spent cookie or a
cookie that another site planted changes nothing.

The hook checks each request in this order:

1. If the request has keys in both `Authorization` and `X-API-Key`, the hook
   returns Pass. The key hooks then judge the keys.
2. If `Authorization: Bearer <value>` holds an open token, the hook takes the
   token out of its table. If the token is not expired and its binding
   matches the request, the hook allows the request. Otherwise it returns
   Deny. The token is gone in both cases. The hook ignores the token cookie
   on this request.
3. If the token cookie holds an open token and the request has no key, the
   hook takes the token out of its table. It then needs three things: the
   token is not expired, its binding matches, and `SameOriginUIRequest`
   accepts the request. With all three, the hook allows the request.
   Otherwise it returns Deny. Only the realtime
   WebSocket uses the cookie.
4. If the request has any other key, the hook returns Deny. The next hook
   checks the key, so a wrong key still gets a 401.
5. If the request has no key, the hook allows it only if
   `SameOriginUIRequest` accepts it. Otherwise it returns Pass, and the
   request ends with a 401.

The grants of an allowed request:

| Case | Credential | Grants |
|---|---|---|
| Keyless, same-origin | `CredentialUI` | `operator` and `allowHeaderFlag: no-capture`. With `upstreamApps: true`, also `upstream` and `models` |
| Token for an inference route | `CredentialUIToken` | `inference`, `models` and `allowHeaderFlag: no-capture` |
| Token for `GET /upstream/<model>/` | `CredentialUIToken` | `upstream`, `models` and `allowHeaderFlag: no-capture` |

The `allowHeaderFlag: no-capture` grant lets Incognito in the UI's
Settings work. With Incognito on, the UI sends `X-Llama-Swap-No-Capture` on
each model request, and the server then stores no capture of the request.
The hook gives no other header flag.

Grants then sort the routes, so the hook holds no list of routes. A keyless
request to `/v1/chat/completions` gets a 403, because `operator` does not
cover inference.

The hook does not use the `X-Llama-Swap-UI` header that the UI sends. Any
client can set it, and links to the upstream app pages cannot send it.

### Same-origin test

`sameOriginUIRequest` moved from `internal/server` to `internal/swaputil` as
`SameOriginUIRequest`, because the hook in `internal/auth` cannot import
`internal/server`. The session cookie code uses it from there.
`isCrossSiteBasicAuth` keeps its own test for the Basic check, because it
has other rules. It accepts a request with no browser headers. The hook
needs the stricter test, which refuses such a request.

If the browser sends no `Sec-Fetch-Site`, for example on a plain-HTTP
origin, the test reads `Host`. The proxy must pass the original `Host`
header. Traefik and most proxies do this by default.

A peer hop removes `Origin`, `Referer` and `Sec-Fetch-*`
(`StripBrowserRequestHeaders`). A request that one llama-swap forwards to a
peer llama-swap therefore cannot pass the test on the peer.

## Tokens

A token lets one Playground or Help request pass the inference check.

### Making a token

1. The UI sends `POST /api/ui/token` with the method and path of the request
   that it will send next, and its mount prefix. The prefix is the value
   that `apiUrl` puts in front of each request, and it is empty without a
   prefix. Example body:
   `{"method": "POST", "path": "/v1/chat/completions", "prefix": "/llama-swap"}`.
2. The route needs `operator`. It also refuses any request whose credential
   is not `CredentialUI`. An API key with only `operator` therefore cannot
   make tokens to get inference.
3. The route parses the path with `url.ParseRequestURI`. It finds the
   route with `mux.Handler` and the route's grant in the route table, both
   on the parsed URL. It accepts a path with the `inference` grant. It also
   accepts `GET /upstream/<model>/` (the Load button). For that path,
   `swaputil.FindModelInPath` finds the model in the decoded path, and the
   rest of the path must be `/`.
   - A malformed body gets a 400. So does a path that is not a rooted path,
     or that has a query string, a scheme or a host.
   - A prefix that is not empty must be a clean rooted path: it starts with
     `/`, does not end with `/`, `path.Clean` leaves it unchanged, and it
     holds no `..`. It cannot hold a query, a fragment, a scheme or a host,
     a space, a control character, a non-ASCII byte, `;` or `\`. Any other
     prefix gets a 400. A missing prefix is empty.
   - A path that the route does not accept gets a 403. This includes a path
     that is not clean, such as `/v1/../v1/models`: for it, `mux.Handler`
     returns the pattern of the path that it redirects to.
4. The server makes 32 random bytes and returns them base64url-encoded:
   `{"token": "...", "expiresIn": 120}`.
5. For `GET /v1/realtime`, the route also sets the token as the cookie
   `llama-swap-ui-token`. The cookie is `HttpOnly` and `SameSite=Strict`, and
   has `Max-Age=120`. Its path is the prefix from the request plus
   `/v1/realtime`, so it is `/v1/realtime` with no prefix and never `/`. It
   is `Secure` over HTTPS. `Secure` comes from `uiSessionCookieFor`, the
   same code that the session cookie uses.
   - The session cookie still takes its prefix from the `Referer`. The
     server issues it only without the hook. A change to it changes the
     no-hook path.
6. The server adds the route only for a configuration with a `uiAuth` hook.
   Upstream adds `/api/mcp` only for a configuration with the help agent on.
   This route follows the same practice. `TestServer_RouteAccess` lists it.

### Binding

A token is bound to one method and one path:

- The UI sends the path in the form that the browser sends it. It takes the
  path that it passes to `apiFetch`, before `apiUrl` adds a mount prefix,
  and runs it through `new URL(path, location.origin).pathname`. This
  encodes spaces and other characters as the browser does, and it drops the
  query string. A proxy that strips a mount prefix removes it before
  llama-swap, so the paths match.
- The route stores `EscapedPath()` of the parsed path.
- The hook compares the token's method with `r.Method` and its path with
  `r.URL.EscapedPath()`. Both must match exactly.
- Exact binding keeps a Load token from opening any other upstream path. It
  also keeps an inference token to the one route that the UI asked for.
- `loadModel` in `ui/src/stores/api.ts` encodes each `/`-separated part of
  the model ID with `encodeURIComponent`. A `/` in the ID stays a path
  separator, as in upstream, and a space becomes `%20`.
- A token is not bound to one model. The `model` grant matches the model ID
  after aliases, profiles and selectors resolve it, and that happens after
  auth. So a token carries the `models` patterns.

### Token rules

- A token works once. The hook finds and deletes it under one lock, so two
  requests sent at the same time with one token cannot both pass.
- A token expires 120 seconds after it is made. The auth check runs before
  the model handler, so a slow model load does not count.
- A token has no prefix and no other mark. It looks like any random key.
- The table stores the SHA-256 of each token, never the token. The lookup
  hashes the presented value once, as `hook_authfile.go` does for keys.
- The table holds at most 256 open tokens. Each new token and each lookup
  first removes expired tokens, under the same lock. If the table is still
  full, the route answers 429, and the UI shows the error as it shows any
  failed request.
- Tokens live in the hook. A configuration reload builds new hooks, so open
  tokens stop working. The UI retry covers this.
- Two realtime tabs share one cookie name. A second token replaces the first
  cookie. The realtime page then retries once, as "Realtime" describes.
- The server does not clear a spent token cookie. It expires after 120
  seconds, and the hook ignores it because it no longer holds an open token.

### Log name

Each token gets a random name, such as `ui-token-3f9a1c2e7b04d851`: 16 hex
characters from 8 bytes of `crypto/rand`, made apart from the token. The
token route logs each new token at info level with its name, method, path
and client address, for example
`ui token ui-token-3f9a1c2e7b04d851 made for POST /v1/chat/completions from 192.0.2.7`.
The address is the one the access log shows. The hook sets the name as the identity's subject. Upstream writes the subject only to the auth debug
log. So `inflightTracker.Add` copies the subject into the entry's
`Metadata` as `auth_subject`, but only for `CredentialUIToken`. Each
in-flight request then shows which token opened it. Other hooks keep their
current behavior.

- The name never comes from the token, so logs leak no part of a token.
  It is not a counter, so logs do not show how many tokens the server made.
- The server sets the name after it finds the token. A client cannot set it.

The in-flight ID comes from the counter `nextID` in `inflightTracker.Add`.
`CreateInflightMiddleware` calls it after auth. The token comes from an earlier request. So at the time the
server makes the token, no request ID exists yet. The token is used up at
the start of the request it opens, so it opens exactly one request.

## Session cookie and forwarding

With a `uiAuth` hook in the configuration, the auth middleware changes in
three ways:

1. It calls `runAuthChain` with `acceptSession` false. The server then
   removes the `llama-swap-ui-session` cookie without reading it. A cookie
   from an earlier sign-in therefore cannot turn the mode off.
2. `POST /api/ui/session` answers 404, because the key sign-in is off.
3. `uiSessionAuthRequests` removes the whole `Cookie` header from the copy
   that the handler sees. The hooks still see the token cookie on their
   copy. Without the hook, a request without a session cookie keeps one
   request for both copies. With the hook, the function makes two copies
   for every request that has a `Cookie` header. No second removal step is
   added. The proxy's login cookie then never reaches a model server, a peer
   or an upstream app.

After a hook allows a request with `CredentialUIToken`, the middleware also
removes `Authorization` from the handler's copy. It does this after the
grant hooks run. Captures already redact `Authorization` and `Cookie`.

Since v284 a peer hop removes `Authorization` and `X-API-Key`, but not for
a peer with `enablePassthroughAuth: true`. A local model server gets the
client's `Authorization` unless the model sets `disablePassthroughAuth`. So
the removal of the token stays in the middleware.

With the hook, the session probe does not read the session cookie. It never
sends `X-Llama-Swap-Session` and never renews a cookie. The UI then shows no
sign-out button, and it never renews a session. `DELETE /api/ui/session`
works as it does without the hook. It expires a cookie that the server
ignores. No session ends a stream, because no request carries a session.

Only `Cookie` and the token's `Authorization` are removed. The login proxy
adds identity headers, such as `Remote-User`, `Cf-Access-Jwt-Assertion` or
`X-Forwarded-Access-Token`. These still reach local model servers, peers
and upstream apps, as in upstream. Captures record them too. An admin who does
not want model servers to see them removes them in the proxy.

Upstream apps that depend on their own cookies do not work with the hook in
the configuration. The guide says so next to `upstreamApps`.

## Tailcat

Configuration load refuses a `uiAuth` hook together with
`tailcat.admin: true`. A Tailcat client does not pass through the login
proxy, so it must not get `operator` from fake browser headers.

Without `tailcat.admin`, the Tailcat listener passes only the model routes,
`/health` and the model lists. A keyless request with fake browser headers
gets `operator`, so the model routes answer 403. It cannot reach the token
route. All listeners keep one hook chain. A grant hook changes this. For
example, a `tailcatNode` grant hook that gives `inference` opens the model
routes to such a request. See "Grant hooks" below.

## Grant hooks

Grant hooks also run for `CredentialUI` and `CredentialUIToken` requests.
They add their grants to the UI's requests and to tokens, as they do for
any request that the chain allows. llama-swap does not limit these grants.
The person who writes a grant rule chooses who gets it.

- A keyless request with fake browser headers counts as a UI request. It
  gets the grants of each matching grant hook, as an `anonymous` request
  does.
- A `keyName(*)` condition matches a token, because its subject is
  `ui-token-...`.
- Behind a proxy, `sourceIP` sees the proxy's address.

Tailcat example: this grant hook gives `inference` to every Tailcat client.

```yaml
grants:
  - use: tailcatNode
    settings:
      nodes: ["*"]
    grants: [inference, {model: small-model}]
```

With the `uiAuth` hook, a Tailcat client without a key sends fake browser
headers. `uiAuth` allows it with `operator`, and the grant hook adds
`inference` and the `model` grant. The client then reaches the model
routes with no key and no token. Without `uiAuth`, the chain needs
`anonymous` to let such a client in. The guide shows this example.

## UI changes

### Mode detection

The UI calls `GET /api/ui/session` at startup. With a `uiAuth` hook in the
configuration, every response to that call adds
`X-Llama-Swap-UI-Auth: none`, also a 401 or a 403. If the check fails, the
UI therefore still knows the mode. The UI stores the mode of each response.
Without the header, the UI works as it does now.

### Expired proxy login

The proxy's login can end while the UI is open. In `none` mode the key
sign-in is off, and its POST gets a 404. So the UI never shows the key form
in `none` mode. In place of it, `checkSession` in `ui/src/lib/uiAuth.ts`
reloads the page with `location.reload()`, so the browser goes through the
proxy's login again. In `none` mode, it reloads for a session check that:

- gets a 401 or a 403,
- fails as a network or CORS error, which is how a redirect to a login page
  on another origin looks to `fetch`. The browser must be online for this
  case. "Offline" below gives the exception.
- or gets an opaque or redirected response.

The login proxy can answer the session check with its own 401 or 403. That
answer has no mode header. So the UI keeps a flag in memory. A session
check that sees `X-Llama-Swap-UI-Auth: none` sets the flag. While the flag
is set, every 401 or 403 from the session check takes the reload path, with
or without the header. The flag is not in `sessionStorage`, so a reload
clears it. On a fresh page, a 401 or 403 without the header shows the key
form, as it does without the hook.

A thrown or opaque check carries no header, so the UI uses the mode from
the last check. After a reload that mode is gone. A reload stamp from the
last 30 seconds then counts as `none` mode.

Loop guard: the UI writes the reload time to `sessionStorage`. If a reload
happened in the last 30 seconds, it does not reload. It shows the message
`Could not reach the UI after logging in. Your proxy may be misconfigured.`
with a Reload button. If `sessionStorage` cannot be written, the guard cannot
work, so the UI shows the message and does not reload. The `proxyLogin`
store holds the state, and `SessionGate.svelte` shows a spinner while the
page reloads, or the message.

A request that gets a 401 or a 403 makes `apiFetch` start a session check,
as it does without the hook. While the flag is set, an opaque or redirected
response from a UI route also starts the check. A UI route is any path
outside `/v1/`, `/sdapi/` and `/upstream/`. The session check then decides
whether to reload. A model route is different. Its request carries a
one-use token, and a used or late token also gets a 401. So `apiFetch`
never reloads for a model route. It retries once and then runs the session
check, as step 5 of "apiFetch" describes. A redirect from a model route
does not start the check.

A login proxy often puts its login page on another subdomain, such as
`auth.example.com`. When the login ends, the proxy redirects each UI
request there. `fetch` follows the redirect, the browser blocks the answer
as a CORS error, and `fetch` throws. While the flag is set, a thrown
request to a UI route also starts the session check. The caller still gets
the original error. A thrown request to a model route does not start the
check. A request that the caller stopped, with an `AbortError`, does not
start it either. Two failures at the same time share one check.

The token route `POST /api/ui/token` is a UI route. The proxy redirects it
too. So while the flag is set, a thrown token request in `mintUIToken`
starts the session check, and `mintUIToken` then throws the original
error. The Playground and the realtime page both get their tokens there.
`apiFetch` itself starts no check for this throw, because the request it
sends is for a model route. An `AbortError` starts no check.

The live updates come from two event streams, `/api/events` and
`/api/events/logs`. `connectServerEvents` in `ui/src/lib/serverEvents.ts`
opens each one with `fetch` and reads the body. It does not use
`EventSource`. When a stream fails, the code waits 1 to 5 seconds and
connects again. A failed stream is a thrown `fetch`, an answer that is not
a 2xx event stream, or a body that ends. While the flag is set, the stream
starts one session check per failure burst, not one per retry. A burst
starts at the first failure. The next open stream ends it. The
stream calls `streamFetch`, so `apiFetch` does not also start a check for
each retry. Without the flag, a stream failure starts no new check, and a
401 still starts one, as it does today.

The model log view uses the same rule. `streamModelLog` in
`ui/src/stores/modelLogs.ts` opens `/logs/stream/<model>` with
`streamFetch`. Upstream's loop there retries a thrown request, a 5xx, a 408
or a 429 with a wait of 1 to 5 seconds. While the flag is set, the first
failed attempt of a burst starts one session check, and the next open
stream ends the burst. A redirected or opaque response counts as a failed
attempt, because the login proxy sent it. A 401 or a 403 stops the loop,
as upstream does, so it starts its own check first. Without the flag,
`streamFetch` works as `apiFetch` does, and the loop starts no check.

Offline: a network drop or a laptop that wakes from sleep also makes
requests throw. The session check then throws too, and a reload shows the
browser's error page. So while the flag is set, a session check that throws
while `navigator.onLine` is false does not reload. It also does not write
the reload stamp. In place of the reload, the UI waits for the window
`online` event once and then runs the session check again. If that check
fails, the page reloads as usual. Only one `online` listener waits at a
time. A 401, a 403 and a redirect still reload, online or not. A blocked
cross-origin redirect throws while the browser is online, so that case
still reloads. A fresh page without the flag shows the loop guard message
as before.

Known limit: the offline case needs the browser to report that it is
offline. After a wake from sleep, `navigator.onLine` can be true before
the network works. A check that throws then reloads onto the browser's
error page.

Known limit: some login proxies send their login page as a 200 response,
with no redirect. A UI route or the session check then looks like it
worked, and the UI does not reload. The UI does not handle this case. The
token route is different. Its answer must hold a token, so `mintUIToken`
treats a 200 login page as a failed session, as the next paragraph says.

`mintUIToken` treats a token response that holds no token as a failed
session and takes the same reload path. This covers three cases. The first
is a 2xx that is not JSON, such as a login page served as 200 HTML. The
second is JSON without a string `token`. The third is an opaque or
redirected response. `mintUIToken` returns a 401 response to its caller and
does not throw. After the reload starts, `mintUIToken` sends no more
requests, and `apiFetch` skips its retry and its session check.

If the token route answers 404, a configuration reload removed the hook.
`mintUIToken` then runs the session check. That check gets no mode header,
so the UI leaves `none` mode. The flag is still set, so a 401 or 403 from
the check reloads the page once. The fresh page has no flag, and its check
shows the key form. If the loop guard stops the reload, the Reload button
leads to the key form. A 404 from a model route does not start the check.

### apiFetch

The token logic goes into the existing `apiFetch` in `ui/src/lib/uiAuth.ts`.
No call site changes.

1. Without the mode header, `apiFetch` works as it does now.
2. In `none` mode, `apiFetch` adds a leading `/` to the path and drops the
   query string. If the result starts with `/v1/`, `/sdapi/` or
   `/upstream/`, it gets a token first. It uses `init.method`, or `GET`.
3. It then adds `Authorization: Bearer <token>` and sends the request.
4. If the token route fails, `apiFetch` returns that response to the
   caller, which shows it as any failed request. Two failures do more
   first, as "Expired proxy login" describes: a 404 runs the session
   check, and an answer without a token reloads the page and returns a 401.
5. If the server answers 401, it gets a new token and sends the request once
   more. This retry runs before the existing `recheckSession` call on 401
   and 403. If the retry also fails, `recheckSession` runs. A browser can hold a request in its queue. For example, the request
   can wait behind six open HTTP/1.1 streams on the parallel test page. The
   token can then expire before the request leaves.
6. The retry runs only for a body that can be sent twice: no body, a string,
   `FormData`, `Blob` or `URLSearchParams`. The UI sends JSON strings and
   `FormData` today.
7. While the flag from "Expired proxy login" is set, an opaque or
   redirected response from a UI route also runs `recheckSession`. A
   response from a model route does not.
8. While the flag is set, a thrown request to a UI route also runs
   `recheckSession`, and `apiFetch` then throws the original error. An
   `AbortError` or a model route does not run it. For a model route, a
   thrown token request runs the check in `mintUIToken`. `streamFetch` is
   `apiFetch` for the event streams and the model log view. While the flag
   is set, it runs no session check, because the caller runs one per
   failure burst.

The token logic sits in one exported function, `mintUIToken(method, path)`.
`apiFetch` and the realtime page both call it. It returns the token. If the
token route fails, it returns that route's response. If the token request
throws, it throws the error, after a session check while the flag is set.
It sends the mount prefix from
`mountPrefix()` in `ui/src/lib/apiPath.ts`, the value that `apiUrl` uses.

The prefix list covers every model route that the UI calls: chat, messages,
responses, rerank, speech, voices, transcription, image generation,
`txt2img`, loras, the model list, and the Load button.

### Realtime

Browsers cannot set headers on a WebSocket. Before `new WebSocket(url)`,
the realtime page calls `mintUIToken("GET", "/v1/realtime")`. The browser
then sends the token cookie with the WebSocket request. Upstream also uses a
cookie here: the browser attaches the session cookie to the WebSocket
request.

Script in a page cannot read the status of a failed WebSocket handshake. So
if the socket closes before its `open` event, the page mints a new token and
connects once more. If that also fails, the page shows the error, as it
did before. This logic is `openRealtimeSocket` in
`ui/src/lib/realtimeSocket.ts`, so a unit test can reach it.

Browsers always send `Origin` on a WebSocket handshake. `SameOriginUIRequest`
reads `Sec-Fetch-Site` first, and `Origin` without it. The test therefore
works with both kinds of browser.

### Help page

The Help page calls `/api/mcp`, which needs only `operator`. Its chat calls
go through `apiFetch`. Each step of the agent loop gets its own token.

## Other routes

| Routes | Behavior with `mode: none` |
|---|---|
| `/logs`, `/logs/stream`, `/metrics`, `GET /unload`, `/running` | Non-browser clients need a key with `operator`, as in upstream. |
| `/upstream/`, `/comfyui/`, `/audiocpp/` pages | Off by default. `upstreamApps: true` opens them to anyone who passes the proxy. |
| `/api/mcp` from outside MCP clients | Same as upstream. They need a key with `operator`. |
| Public routes | No change. |
| `POST /api/ui/session` | 404. The key sign-in is off. |

## Proxy requirements

The admin must make sure that:

- Only the login proxy can reach llama-swap. This includes every published
  port, and browsers on the local network. Without this rule, DNS rebinding
  gives a web page `operator`, because the hook does not check `Host`.
- A proxy route that skips the login covers only model paths, such as
  `/v1/` and `/sdapi/`, or requires a key. A route that skips the login for
  `/api/` gives `operator` to anyone.
- With `upstreamApps: true`, a proxy route that skips the login does not
  cover `/upstream/`, `/comfyui/` or `/audiocpp/`. Keyless requests on those
  paths get model access without a token.
- The proxy passes `Authorization` and `X-API-Key` from the browser
  unchanged, and it adds no `Authorization` header of its own. A proxy that
  logs users in with HTTP Basic, or that adds a Bearer header, does not work
  with `mode: none`.

llama-swap cannot enforce these rules, and the guide must say so.

### Reference setup

The design uses this Traefik setup to test each case on paper. It runs one
llama-swap port, 8080:

- Router A: ``PathPrefix(`/v1/`) && HeaderRegexp(`Authorization`, `^Bearer sk-`)``,
  priority 100, no login, to port 8080. API keys start with `sk-`.
- Router B: all other requests for the host, priority 99, through the login
  middleware, to port 8080.

Walk-through:

1. A user opens `/ui/`. Router B sends the request through the login. The
   static files are public.
2. The UI calls `/api/*`. The calls are keyless and same-origin, so the hook
   gives `operator`, and no sign-in form appears.
3. The user sends a chat. The UI gets a token through router B. It then
   sends `/v1/chat/completions` with the token. A token is random, so it can
   start with `sk-`, and router A can take the request. Either router works,
   because the hook accepts the token without the login. Only router B can
   make a token, because the token route is under `/api/`.
4. An API client sends `Bearer sk-good` through router A. The hook passes it
   on, and `authFile` checks it. `Bearer sk-wrong` gets a 401.
5. A user without a login gets the proxy's login page for every request
   without `Bearer sk-`.
6. Another site sends a request from a logged-in browser. The request is
   cross-site, so the hook refuses it. That site cannot make tokens or call
   `/unload`.
7. A client sends `Bearer sk-x` with fake browser headers to `/api/version`
   through router B. It needs a login first. Router A does not take it,
   because the path is not under `/v1/`.

## Later modes

The `mode` setting leaves room for other ways to know the user:

- `mode: headers`: the hook reads user and group headers, only from listed
  proxy addresses, and maps users or groups to grants. Keyless requests then
  get the mapped grants, and tokens carry that user's model limits. All of
  it fits inside the hook.
- `mode: oidc`: the hook cannot redirect or set cookies. So the login route
  and the callback route live outside the hook. The hook checks the session
  that the callback sets. Tokens work the same way.
- `mode: password` is not needed. Without the hook, the UI uses upstream's
  key sign-in.

## Design decisions

| Decision | Reason |
|---|---|
| One hook on one port, in place of a second port | The maintainer prefers new auth logic as a hook (see "Maintainer guidance"). A second port adds a listener and a way to pick hook lists, which is not a hook. |
| Keyless requests get `operator` only | `operator` covers every UI page and no model route. |
| Tokens for model requests | See "Threat model". A proxy route that skips the login by path does not open the model routes. |
| One credential per request | The hook never chooses between two credentials. The key hooks judge every key. |
| Token in `Authorization`, with no prefix | It travels like any API key, and captures already redact the header. A prefix gives an attacker a way to tell tokens from keys. The cost: a proxy that logs users in with HTTP Basic does not work. Upstream has a smaller form of this limit: it ignores the session cookie on any request with `Authorization`, so a Basic-login proxy must remove its header before it forwards. |
| Only a token cookie with an open token is a credential | A spent cookie, or one that another site on the same domain planted, cannot lock the UI out. |
| Exact path binding | A Load token cannot open other upstream paths. |
| No encryption of the token | The token holds no secret. It is a random value that the server looks up. The encrypted cookie in upstream holds a real API key, so it needs encryption. |
| One use and 120 seconds | One use limits a stolen token to one request. The expiry covers a browser queue. The UI retries once. |
| Not bound to a request ID | The token comes from an earlier request, so the ID does not exist yet. A one-use token opens exactly one request in any case. The `auth_subject` metadata links each request to its token. |
| Not bound to a model | Model aliases and selectors resolve after auth. `models` limits what a token can use. |
| Cookie only for the realtime WebSocket | Browsers cannot set headers on a WebSocket. One cookie name for all requests breaks parallel requests. The cookie path also needs the same-origin test, because `SameSite=Strict` admits other origins on the same site. |
| Session cookie off with the hook | A stale cookie from an earlier sign-in turns the mode off. |
| `uiAuth` refused with `tailcat.admin: true` | Tailcat clients do not pass through the login proxy. Refusing the pair keeps one hook chain for every listener. |
| Token logic in `apiFetch` | No call site changes, and no new call can miss the token. |
| Upstream app pages off by default | They give model access with no token. The admin turns them on with `upstreamApps`. |
| Script routes unchanged for non-browser clients | They keep upstream's behavior. |
| Reload on a failed session check in `none` mode | The key sign-in is off, so the key form cannot help. A reload sends the browser through the proxy's login. If the proxy is misconfigured, the 30-second guard stops a loop. |
| Mode header on every session response with the hook | If the check fails, the UI still needs the mode. Without it, the UI shows the key form. |
| A 401 or 403 without the header reloads after this page saw `none` | The login proxy answers with its own 401 or 403, and that answer has no mode header. The flag stays in memory only. After a reload, a check without the header shows the key form, so a removed hook still leads to the key form. |
| A redirect from a UI route starts a session check after `none` | A login proxy can redirect any request, not only the session check. The session check then decides. Model routes are left out, because a used or late token also gets a 401. |
| A thrown UI request starts a session check after `none` | A login proxy on another subdomain makes a redirected request throw as a CORS error. A reload on a failed background request is the usual behavior of an app behind a login proxy. The caller still gets the error. An `AbortError` is the caller's own choice, so it starts no check. |
| A thrown token request starts a session check after `none` | The token route is a UI route, so a login proxy redirects it as it redirects other UI routes. The Playground and the realtime page reach the proxy first through this route. |
| No reload for a thrown session check while the browser is offline | A reload while offline shows the browser's error page, and the UI is lost. The check runs again on the `online` event. The browser stays online for a blocked cross-origin redirect, so that case still reloads. |
| One session check per event stream failure burst | The stream connects again every 1 to 5 seconds. One check per burst finds an ended login without one request per retry. |
| The model log view keeps upstream's retry loop and adds the burst check to it | The loop already retries with its own waits, so no second retry logic is needed. The check runs in the loop's failure path, before the wait. The loop's failure count does not mark the burst, because a stream that opens and then breaks does not reset it. So a flag marks the burst, as in `serverEvents.ts`. The loop uses `streamFetch`, because `apiFetch` starts a check for each thrown retry. |
| No reload for a login page sent as 200 | A 200 answer looks like success. The UI cannot tell it from a real answer without a check on every response. The token route is the exception, because its answer must hold a token. |
| Cookie prefix from the token request | The `Referer` can be missing or cut by a referrer policy, and the old fallback dropped the prefix. The UI knows its prefix. A cookie at `/` goes with every request. |
| Random token names | A counter shows how many tokens the server made. |
| No `allow` with `uiAuth` | `allow` opens the model routes to keyless requests, which the tokens exist to keep closed. |
| `anonymous` must come after `uiAuth` | The first hook that allows a request wins. Before `uiAuth`, `anonymous` takes every keyless request, so the UI gets only its grants and the realtime token cookie is never read. After `uiAuth`, `anonymous` gets only the requests that `uiAuth` passes on. The admin chooses its grants. With `inference`, keyless clients reach the model routes, as the guide says. |
| Grant hooks add grants to UI requests and tokens, and the docs say so | Grant hooks are the admin's own rules, and llama-swap runs them the same way for each request that the chain allows. A special rule for `uiAuth` adds a second way to read a grant hook. The person who writes a grant rule chooses who gets it. The guide shows the Tailcat example, so the admin sees the effect before writing the rule. |
| UI requests and tokens get `allowHeaderFlag: no-capture` | Without the grant, the middleware removes the Incognito header, and Incognito has no effect. The flag only keeps a request out of the capture store. It gives no access. The hook gives no other flag, because the UI sends no other flag. |

## Fit with the maintainer's standard

### Maintainer guidance

The maintainer wrote this on issue 1103 about the hook design in PR 1420:

```text
The new design reduces that risk and reduces maintainer review effort.
It's easier to approve a new auth hook when it only implements the
existing interfaces and users can choose to use them or not.
```

### Hook steps

The hook follows "Adding a hook" in `auth-system.md`:

1. `internal/config/auth.go`: `AuthHookUIAuth`, `AuthUIAuthSettings` with
   `Validate()`, one line in `authHookSettings`.
2. `internal/auth/hook_uiauth.go`: the hook and its token table.
3. `internal/auth/auth.go`: one line in `constructors`.
4. `docs/config-schema.json`: the enum value and an `if`/`then` branch.
5. The guide `docs/kb/guides/api-integration/api-keys-and-auth.md`, the
   commented example in `docs/config.example.yaml`, and tests.

These parts sit outside the hook, because a hook can only return a
decision:

- `internal/auth/identity.go`: `CredentialUI` and `CredentialUIToken`, with
  their `String()` cases.
- `auth.UITokens(hooks)`: finds the `uiAuth` hook through the unexported
  `namedHook` wrapper. The token route uses it to make tokens and to read
  the mode. It is a new exported path into one hook's state.
- `validateAuthHooks`: the "at most one `uiAuth`" rule, the "no
  `allow` with `uiAuth`" rule and the "`anonymous` after `uiAuth`" rule.
- The token route and the `X-Llama-Swap-UI-Auth` header on the session
  check.
- The session cookie rule and the removal of `Authorization` and `Cookie`
  in `runAuthChain` and `uiSessions.authRequests`.
- The Tailcat rule in configuration load.
- `SameOriginUIRequest` in `internal/swaputil`.
- The `auth_subject` metadata in `inflightTracker.Add`.
- The token logic in `apiFetch` and the realtime change in the UI.

## Removed from the fork

- The `-listen-ui` flag, `listen_ui.go` and `internal/server/listen_ui.go`,
  and the `LLAMA_SWAP_LISTEN_UI` docker variable.
- `EffectiveUIAuth()`, `uiAuthHooks`, `auth.NewHooksFor`, and the
  `uiAuth` `$ref` in `docs/config-schema.json`.
- `ServeUIHTTP`, the UI context mark, `refuseCrossOriginWebSocket`, and the
  main-port 404 for `/ui/`. The same-origin test on the token cookie covers
  cross-origin WebSockets.
- The "Listeners and uiAuth" section of `auth-system.md`, and its
  architecture bullets for `listen_ui.go` and `EffectiveUIAuth`.
- The guide section on `-listen-ui`.

Configuration for users of `v282-combined`, on one port with no
`-listen-ui`:

```yaml
auth:
  - use: uiAuth
    settings:
      mode: none
  - use: apiKeys
    settings:
      keys: ["sk-..."]
```

## How we test it

### Automated tests

`internal/auth`, `TestAuth_UIAuth...`:

- A keyless same-origin request is allowed with `operator` and
  `allowHeaderFlag: no-capture` only. A token gets
  `allowHeaderFlag: no-capture` too. Neither gets another header flag or
  `skipCapture`.
- A keyless cross-site request returns Pass. A keyless request with no
  browser headers returns Pass.
- A token is allowed once. A second use, an expired token, a token with the
  wrong method and a token on the wrong path return Deny.
- A token in `Authorization` together with `X-API-Key` returns Pass.
- A token cookie on a cross-origin request returns Deny.
- A token cookie that holds no open token is ignored. A keyless same-origin
  request with it is allowed, and a token in `Authorization` with it is
  allowed.
- Two requests with one token at the same time: exactly one passes.
- An unknown Bearer value returns Deny, and the next hook still runs.
- Expired tokens leave the table on the next mint or lookup.
- A token that expires after `take` finds it, and before `allowToken`
  checks it, returns Deny. The test steps the clock between the two.
- A token sent as the password in `Authorization: Basic` returns Deny and
  stays in the table.
- Token names are `ui-token-` and 16 hex characters, and do not repeat.
- `upstreamApps` adds `upstream` and `models`.
- Constructor and `Validate` errors: an unknown mode, an empty or bad
  pattern.

`internal/config`:

- `settings` decode and errors.
- Two `uiAuth` hooks refused, `uiAuth` with `allow` refused, and
  `anonymous` before `uiAuth` refused, with the index of the first such
  `anonymous`. Each also across `-config-dir` files. `anonymous` after
  `uiAuth` loads.
- `-validate` fails for `anonymous` before `uiAuth` and passes for
  `anonymous` after it (`TestRunValidate_UIAuthAfterAnonymous`).
- `uiAuth` with `tailcat.admin: true` refused.
- Schema cases in `TestConfig_SchemaChecksAuthHooks`.

`internal/server`:

- Keyless same-origin `/api/version` returns 200. Keyless `/v1/models`
  returns 403.
- The token route refuses an API key with `operator`. It refuses a path
  without the `inference` grant, and an upstream path deeper than
  `/upstream/<model>/`, also one that ends in `/`, such as
  `/upstream/m1/v1/`. If the token table is full, it answers 429.
- The token route refuses a prefix that is not clean with a 400. The
  realtime cookie path is the prefix plus `/v1/realtime`, and
  `/v1/realtime` with an empty prefix, whatever the `Referer` says.
- A token sent as a Basic password gets a 401.
- A token request reaches a test model server without `Authorization` or
  `Cookie`. The test also sends it through a real peer hop, with
  `router.NewPeer` and a test peer server. It arrives without
  `Authorization`, `X-API-Key`, `Cookie` or `Origin`, and with
  `Remote-User`.
- Over a real WebSocket handshake (`httptest.NewServer` and
  `github.com/coder/websocket`), the realtime token cookie opens one
  connection. A second handshake with the same cookie gets a 403. A
  cross-origin handshake with the cookie gets a 401, and the cookie is
  spent.
- With `upstreamApps: true`, a keyless same-origin request opens
  `/upstream/<model>/` for a model in `models`, and gets a 403 for another
  model. Model routes still answer 403.
- A token for a model outside `models` gets a 403, also for a peer model
  and a Load token.
- After a configuration reload (a new chain), open tokens and the realtime cookie
  no longer work.
- `GET /api/ui/session` sends `X-Llama-Swap-UI-Auth: none` with the hook,
  also on a 401. Without the hook it never sends the header, also not on a
  204 with a session cookie.
- A stale `llama-swap-ui-session` cookie with a valid key does not change
  the result of a keyless same-origin request.
- `POST /api/ui/session` returns 404 with the hook.
- A keyless same-origin request to a model route on a Tailcat listener
  without `admin` gets a 403. (The `tailcat.admin` refusal is tested in
  `internal/config`.)
- A token request and a keyless same-origin request to
  `/upstream/<model>/` keep `X-Llama-Swap-No-Capture` at the model server,
  and `canSkipCaptures` is true. Without the hook, an `anonymous` request
  with the same headers loses the header.
- The in-flight entry of a token request has `auth_subject`. The entry of a
  key request has none.
- `TestServer_RouteAccess` runs without the hook, where
  `POST /api/ui/token` is absent, and with the hook, where it lists it.
- A Load token for a model ID with a space opens `/upstream/<model>/`, and
  so does one for a model ID with `/`, such as `/upstream/org/m2/`.
- The token route logs each new token with its name and client address.
- Without the hook, every existing auth test passes with no change.

UI:

- `apiFetch` gets a token only in `none` mode and only for paths under
  `/v1/`, `/sdapi/` or `/upstream/`.
- `apiFetch` matches `v1/chat/completions` without a leading `/`, and a
  path with a query string.
- `apiFetch` retries once on 401 before `recheckSession`, and not for a
  body that cannot be sent twice.
- The realtime page mints again and reconnects once after a socket closes
  before `open`.
- The token request carries the mount prefix, or an empty prefix.
- In `none` mode, a session check that gets 401 or 403, fails as a network
  error, or gets an opaque or redirected response reloads the page once.
  The key form never opens (`loginRequired` stays false). A second failure
  within 30 seconds shows the message, and so does a page that cannot write
  `sessionStorage`. Without the hook, none of this happens.
- After this page saw `none` mode, a 401 or 403 without the header from the
  session check reloads the page. On a fresh page, the same answer shows the
  key form, also after an earlier module instance saw `none` mode.
- After `none` mode, a 401 from a UI route starts the session check, and a
  401 from that check reloads. An opaque or redirected response from a UI
  route also starts the check. Without `none` mode, a redirect does not.
- A 401 from a model request with a token does not reload. A redirect from a
  model route does not start the check.
- After `none` mode, a thrown request to a UI route starts one session
  check and throws the original error. A failed check reloads the page. A
  thrown model request, an `AbortError`, and a thrown request without
  `none` mode start no check. Two thrown requests at the same time start
  one check. The loop guard stops a second reload.
- After `none` mode, a thrown token request starts one session check, and a
  failed check reloads the page. This works through `apiFetch` and through
  `mintUIToken` for the realtime token. A thrown token request without
  `none` mode and an `AbortError` start no check.
- After `none` mode, a session check that throws while `navigator.onLine`
  is false does not reload and writes no reload stamp. It adds one `online`
  listener. When `online` fires, the check runs again. If that check fails,
  the page reloads. Two offline failures add one listener. After the
  listener runs, a new offline failure adds a new one. A 401, a 403 or a
  redirect still reloads while offline. A fresh page with a recent stamp
  still shows the loop guard message. In `serverEvents.test.ts`, an
  offline stream failure does not reload, and the `online` event runs the
  check again.
- In `serverEvents.test.ts`, after `none` mode, a burst of stream failures
  starts one session check. The test covers a thrown `fetch`, a 502, a 401
  and a redirect, each over several retries. A stream that opens and drops
  starts a new check. Without `none` mode, a thrown `fetch` or a 502 starts
  no check, and a 401 shows the key form.
- In `modelLogsSession.test.ts`, after `none` mode, a burst of model log
  failures starts one session check. The test covers a thrown `fetch`, a
  502 and a redirect, each over several retries. After a stream opens, a
  new failure starts a new check, also when the stream opened after
  earlier failures and then breaks. A 401 starts one check and stops the
  loop. A failed check reloads once. Without `none` mode, a thrown
  `fetch`, a 502 or a redirect starts no check, and a 401 shows the key
  form.
- The loop guard stops a second reload within 30 seconds, also on a fresh
  page that sees `none` mode again.
- A renewing session check that runs past its own 10-second deadline does
  not reload, also on a page with a recent reload stamp.
- A token response that is HTML, JSON without a token, or redirected takes
  the reload path and returns a 401 without throwing.
- A 404 from the token route runs the session check and leaves `none` mode,
  also for the realtime token. In the first case the check gets a 401, so
  the page reloads once, and the fresh page then shows the key form. A 404
  from a model route does not start the check.
- `loadModel` keeps `/` in a model ID and encodes a space as `%20`.

No test renders `SessionGate.svelte`. The one Playwright spec covers the
chat message only, so these tests check the stores in `uiAuth.ts`. Each
test loads a new instance of the `uiAuth.ts` module, which stands for a
fresh page.

`make test-dev` must pass.

### Manual tests with curl

Run a dev server with `mode: none` and an `apiKeys` hook with `sk-good`.
Each row is one request. The headers column lists only the headers that the
request sends.

| Request | Headers | Expected |
|---|---|---|
| `GET /api/version` | none | 401 |
| `GET /api/version` | `Sec-Fetch-Site: same-origin` | 200 |
| `GET /api/version` | `Sec-Fetch-Site: cross-site` | 401 |
| `GET /v1/models` | `Sec-Fetch-Site: same-origin` | 403 |
| `GET /v1/models` | `Authorization: Bearer sk-good` | 200 |
| `GET /v1/models` | `Authorization: Bearer sk-wrong` | 401 |
| `GET /metrics` | none | 401 |
| `GET /metrics` | `Authorization: Bearer sk-good` | 200 |
| `POST /api/ui/token` | `Sec-Fetch-Site: same-origin` | 200 with a token |
| `POST /api/ui/token` | `Authorization: Bearer sk-good` | 403 |
| `POST /api/ui/session` | `Sec-Fetch-Site: same-origin` | 404 |
| `POST /v1/chat/completions` | a new token for that path | 200 |
| The same request again | the same token | 401 |
| `GET /v1/models` | a token made for `/v1/chat/completions` | 401 |
| `POST /v1/chat/completions` | a token older than 120 seconds | 401 |
| `GET /api/ui/session` | none | 401 with `X-Llama-Swap-UI-Auth: none` |
| `GET /api/ui/session` | `Sec-Fetch-Site: same-origin` | 204 with `X-Llama-Swap-UI-Auth: none` |
| `POST /api/ui/token` for `GET /v1/realtime`, `"prefix": "/llama-swap"` | `Sec-Fetch-Site: same-origin` | 200, cookie `Path=/llama-swap/v1/realtime` |
| `POST /api/ui/token` for `GET /v1/realtime`, no prefix | `Sec-Fetch-Site: same-origin` | 200, cookie `Path=/v1/realtime` |
| `POST /api/ui/token`, `"prefix": "/a/../b"` | `Sec-Fetch-Site: same-origin` | 400 |

Then remove the hook from the configuration and run the same requests. Each
request without a key gets a 401, and the token route returns 404. The one
exception is the keyless `POST /api/ui/session`: upstream's sign-in check
refuses a sign-in without a Bearer key with a 403 before the hook chain
runs. No response carries `X-Llama-Swap-UI-Auth`. A list with `uiAuth` and
`allow` fails `-validate` with `cannot be used with allow`. A list with
`anonymous` before `uiAuth` fails `-validate` with
`must come after uiAuth`.

### Manual tests in a browser

Run the same server behind a login proxy, with `mode: none`:

1. Open `/ui/`. The proxy asks for a login. Then the UI loads with no
   sign-in form.
2. Send a chat on the Playground. The reply streams.
3. Send several chats at once on the parallel test page. Each one works.
4. Ask a question on the Help page. The agent calls its tools and answers.
5. Use the speech, transcription, image and realtime pages. Each one works.
6. Press Load on the Models page. The model loads.
7. Open an upstream app link. It returns 403. Set `upstreamApps: true`, and
   the app opens.
8. Open the in-flight list during a chat. The request shows
   `auth_subject: ui-token-` and 16 hex characters.
9. Log out of the proxy in another tab, then use the UI. The page reloads
   and the proxy asks for a login. No key form appears.
10. Set the proxy to answer a request without a login with its own 401 or
    403, not a redirect. Repeat step 9. The page reloads, and no key form
    appears.
11. Set the proxy to redirect to a login page on the same origin. Log out
    in another tab, then open the Activity page. The UI checks the session
    and reloads.
12. Open the UI. Then set the proxy to let `/ui/` through, but to redirect
    `/api/` to a login page on the same origin. Open the Activity page.
    The page reloads once. Then it shows the message
    `Could not reach the UI after logging in.` with a Reload button.
13. Put the proxy's login page on another subdomain, such as
    `auth.example.com`, with llama-swap on `llama.example.com`. Open the
    Models page. Log out on the login subdomain in another tab. Then open
    the Activity page in the UI. The page reloads and the proxy shows its
    login page. The browser console shows a CORS error. No key form
    appears.
14. Serve the UI under a mount prefix, such as `/llama-swap/ui/`. Open the
    realtime page. The token cookie path is `/llama-swap/v1/realtime`, and
    the socket opens.
15. Open the Activity page. Turn off the network, for example with the
    browser's offline mode in its developer tools. Open the Models page and
    wait 10 seconds. The page does not reload, and no browser error page
    appears. Turn the network on. The page stays, and the live updates
    start again. Then turn off the network again, open the Activity page,
    and delete the proxy's login cookie in the developer tools. Turn the
    network on. The page reloads and the proxy shows its login page.

Then remove the hook while the UI is open, and send a chat. The page
reloads once and then shows the sign-in form. After a sign-in with an
`operator`, `inference` and `model` key, steps 2 to 6 work as before.

### Tests through the proxy

Run these from a network that no proxy rule lets through without a login.
While logged in, also send a Playground chat. It shows that the proxy passes
the token in `Authorization`.

| Request | Expected |
|---|---|
| Open `/ui/` with no login | The proxy's login page |
| `curl /v1/models` with no key | The proxy's login page |
| `curl /v1/models` with `Bearer sk-wrong` | 401 from llama-swap |
| `curl /v1/models` with `Bearer sk-good` | The model list |
