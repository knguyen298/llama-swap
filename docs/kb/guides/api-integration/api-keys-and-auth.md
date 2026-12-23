---
title: API keys, access control, and keeping secrets out of your config
summary: Require API keys with apiKeys or an auth hook chain, limit keys with authFile grants, let keyless requests in with anonymous, let a login proxy sign in UI users with uiAuth, add grants by request.
category: guides
tags: [security, api-keys, auth, authfile, anonymous, grants, roles, grant-hooks, source-ip, tailcat, lan, no-capture, skip-capture, secrets, env, rate-limit, users, permissions, access-control, hash, sha256, uiauth, web-ui, reverse-proxy, authelia, traefik, login]
config_keys: [apiKeys, auth, grants, macros, peers.*.apiKey, peers.*.enablePassthroughAuth, models.*.env, models.*.disablePassthroughAuth, ui.session, ui.session.ttl, ui.session.maxLifetime, ui.session.secret]
updated: 2026-12-21
---

# API keys and keeping secrets out of your config

## Requiring a key

By default llama-swap allows requests without credentials. To require a key
for API requests, add `apiKeys`:

```yaml
apiKeys:
  - "sk-hunter2"
```

API clients may present it as `Authorization: Bearer <key>`, `x-api-key: <key>`, or
the password in HTTP Basic.

Open `/ui/` and enter your API key in the sign-in form. Your password manager
can fill the key as a password. The browser keeps an encrypted session cookie.
llama-swap checks the key against the current config on each request. If the
key is removed, sign in again. The UI can load its sign-in page and static
assets before authentication. If sign-in reports too many attempts, wait a
moment and try again.

A session ends once it goes unused for a week, and 30 days after sign-in at
the latest. Loading the UI, clicking or typing in it renews the session, at
most once a minute; requests a page makes in the background do not, so a tab
left open still signs out, and its live log and event views stop then too.
Working only in an upstream's own web UI through llama-swap, such as ComfyUI
or llama-server's, doesn't renew it either. While someone is using the UI,
its live log and event views reconnect about once per `ttl`, which briefly
refreshes the page they are on; with a short `ttl` that happens often. A
restart signs everyone out, unless `ui.session.secret` is set:

```yaml
ui:
  session:
    ttl: 168h                                 # idle timeout; 0s for none
    maxLifetime: 720h                         # from sign-in; 0s for no cap
    secret: "${env.LLAMA_SWAP_UI_SECRET}"     # 32+ characters
```

`ttl` and `maxLifetime` are `0s` or at least `5m`, and a bare `0` without a
unit is refused. When both are set, `maxLifetime` can't be shorter than
`ttl`, including the 168h default, so `maxLifetime: 24h` on its own is
refused: set a `ttl` of 24h or less with it. A `secret` that is set but
empty, such as an env macro whose variable is empty, is an error rather than
no secret; keep the macro in quotes as above, since unquoted an empty value
reads as no secret at all. Instances with the same secret and keys share a
sign-in when the browser reaches them at the same host name and path, such
as behind one load balancer, since the cookie belongs to that host and the
UI's path. Lowering `ttl` or `maxLifetime` applies to sessions already
signed in: one ends once unused for the new `ttl`, or the new `maxLifetime`
after sign-in.

The sign-out button at the bottom of the sidebar ends the session in that
browser. Close the UI's other tabs first: one renewing the session at that
moment can sign the browser back in, and if one did, sign out again.
Sessions are not stored on the server, so sign-out can't end a copy of the
cookie taken earlier, which lasts until it expires, or, with both `ttl` and
`maxLifetime` at `0s`, until the secret or the key changes. To end every
session, change `secret` (or restart without one); to end one key's
sessions, remove the key.

Generate a real one:

```console
$ printf "sk-%s\n" "$(head -c 48 /dev/urandom | base64)"
```

Multiple keys are allowed, which is how you rotate without downtime: add the
new key, move clients over, remove the old one.

Every key in `apiKeys` has full access. To limit a key to some models, or
keep it out of the web UI, use an [`authFile`](#keys-with-limited-access-authfile).
llama-swap has no per-key rate limiting or user accounts; put a reverse proxy
or API gateway in front of it when you need those.

**`apiKeys` is not a substitute for a firewall.** llama-swap starts processes
on your machine. Do not expose it to the internet on the strength of a bearer
token alone.

## The auth chain

`auth` is the longer form of `apiKeys`. It is an ordered list of hooks.
llama-swap runs them in order until one allows the request. If none does,
the request gets a `401`.

```yaml
auth:
  - use: apiKeys
    settings:
      keys: ["${env.LLAMA_SWAP_KEY}"]
```

The hooks:

- `apiKeys`: allows a request whose key is in `settings.keys`, with full
  access.
- `authFile`: allows a request whose key is in a separate YAML file, with
  that key's grants. See below.
- `allow`: allows every request, with full access. It must be the last hook.
  On its own it is the same as setting no auth at all.
- `anonymous`: allows a request with no `Authorization` or `x-api-key`
  header, with only `settings.grants` (none if left out). A request that
  sends either header, even empty or with a wrong key, is not anonymous: it
  gets a 401 if no other hook accepts it.
- `uiAuth`: turns off the web UI sign-in, for a reverse proxy that logs
  users in. API requests still need a key. It comes below every key hook.
  See [the uiAuth hook](#letting-a-reverse-proxy-log-in-web-ui-users-the-uiauth-hook).

To let requests without a key use one model while keys keep their own access:

```yaml
auth:
  - use: authFile
    settings:
      path: /etc/llama-swap/auth.yaml
  - use: anonymous
    settings:
      grants: [inference, {model: small-model}]
```

`anonymous` without `operator` can't use the web UI, so the UI still asks for
a key. With no grants, anonymous requests get a 403 everywhere unless a grant
hook adds some, for example `tailcatNode` for clients on the Tailcat listener.

**Warning: check your `grants` list before adding `anonymous`.** Grant hooks
also apply to anonymous requests. With a `sourceIP` hook that grants
`operator`, anyone in that range can then use the web UI and unload models
without a key. To keep such a grant for keyed requests, use a `rules` hook
that also needs a key name: `sourceIP(192.168.1.0/24) & keyName(*)`.

`apiKeys: [...]` at the top level means exactly the same as an `auth` list
with one `apiKeys` hook. You can't set both: config loading fails with
`apiKeys and auth cannot both be set`. With neither, every request is
allowed.

With `-config-dir`, `auth` lists from several files are joined in filename
order. So an `allow` in an early file followed by hooks in a later one fails
with `must be the last hook`.

Set `logLevel: debug` to see which hook allowed, denied or passed each
request, and the name of the `authFile` key that was used. Refused requests
are logged at info level.

A refused key moves on to the next hook. **Don't put `allow` after
`apiKeys` or `authFile`**: a wrong or revoked key would then get full access.

## Keys with limited access: authFile

`authFile` reads keys from their own file. Each key gets grants that say what
it may do. The file is re-read when it changes, so you can add and revoke keys
without a config reload, and running models keep running.

```yaml
# config.yaml
auth:
  - use: authFile
    settings:
      path: /etc/llama-swap/auth.yaml   # must be absolute
  - use: apiKeys                         # optional: still works if the file breaks
    settings:
      keys: ["${env.ADMIN_KEY}"]
```

```yaml
# /etc/llama-swap/auth.yaml
roles:
  - name: chat
    grants:
      - inference
      - model: "qwen**"
  - name: admin
    grants:
      - inference
      - operator
      - upstream
      - model: "**"

keys:
  - name: laptop
    # the hash of the key sk-laptop-..., see Hashed keys below
    key: sha256:e1cdd657f6ab8a651e522c5c778af8b584b32f3a4bebd49bdec10d7f5fbc0ee9
    roles: [chat]
  - name: assistant
    key: sk-assistant-...
    roles: [chat]
    grants:
      - model: "openrouter/deepseek-*"
  - name: ops
    key: sk-ops-...
    roles: [admin]
```

A key's grants are its own `grants` plus those of every role in `roles`.
Grants only add: a key can never have less than its roles.

| Grant | Allows |
|---|---|
| `inference` | the model endpoints (`/v1/chat/completions`, `/v1/embeddings`, ...) and `/v1/models` |
| `model: <pattern>` | using the models the pattern matches, through `inference` or `upstream` |
| `upstream` | `/upstream/<model>/`, `/comfyui/` and `/audiocpp/` |
| `operator` | the web UI, `/api/*`, `/logs`, `/metrics`, `/running` and `/unload`, for every model |
| `allowHeaderFlag: <pattern>` | sending the `x-llama-swap-<flag>` headers the pattern matches (see [grant hooks](#extra-grants-by-request-grants)) |
| `skipCapture` | nothing extra: the key's requests and responses are never stored as captures |

- There is no grant for everything. Full access is `inference`,
  `operator`, `upstream` and `model: "**"`, plus `allowHeaderFlag: "*"` if
  the key should send header flags. The old `root` grant was removed and
  llama-swap won't start with it.
- `inference` and `upstream` do nothing without a `model` grant. `/v1/models`
  lists only the models the key's `model` grants match.
- In a `model` pattern, `*` matches within one `/`-separated part and `**`
  across parts. It is checked against the model's real ID after aliases,
  selectors and profiles are applied. Peer models are checked as
  `<peer>/<model>`. `qwen*` matches `qwen-7b` but not `gpu-box/qwen-7b`.
- Signing in to the web UI needs `operator`. The sign-in form refuses other
  keys with "Access denied".
- The Playground in the web UI needs `operator`, `inference` and a `model`
  grant.
- Every `name` is required, unique within its list, and may use letters,
  digits, `.`, `_` and `-`. The key's name, never the key, is what the logs
  show.
- `key` is the key as clients send it, or [its hash](#hashed-keys).
  `${env.*}` is not expanded. A key that contains `:` is written as
  `plain:<key>`, e.g. `plain:abc:def` for `abc:def`.
- Keep the file readable only by llama-swap, e.g. `chmod 600`. Even with
  hashes, it says which keys exist and what each may do.

### Hashed keys

`key` takes `sha256:` and the key's SHA-256 in hex in place of the key, so
the file holds no key. Clients still send the key itself.

```sh
KEY="sk-$(head -c 48 /dev/urandom | base64)"    # give this to the client
printf %s "$KEY" | openssl dgst -sha256 -r | sed 's/^/sha256:/; s/ .*//'
```

The second line prints the `key` value. What goes wrong:

- **Use `printf %s`, not `echo`.** `echo` adds a newline, so the hash is of
  a different key and the key is refused with a 401.
- **Generate keys; don't choose them.** A hash only hides a key that can't
  be guessed: anyone who can read the file can test guesses against it
  without ever contacting llama-swap.
- **Hashing an unset `$KEY`** gives the hash of an empty key, or with `echo`
  of a lone newline. Either makes the file invalid.
- **Keep the `sha256:` prefix.** Without it, the hash is taken as a plain
  key: the real key is refused, and the hash works as a key.

When the file changes:

- **At startup**, a missing or invalid file is an error and llama-swap does
  not start.
- **While running**, a change is picked up within about 2 seconds. If the new
  file is missing or invalid, a warning is logged and **every key in it is
  refused** until it is fixed. The warning gives the line, not the text, so
  a key in the wrong place stays out of the log. The last good keys are not kept, so a key you
  just removed can't keep working. Hooks after `authFile`, like the `apiKeys`
  above, still run.

Any of these makes the file invalid: an unknown field or grant, a key or
role without a name, a duplicate name or key (also between a key and its
hash), a `key` whose part before the first `:` isn't `sha256` or `plain`, a
`sha256:` key that isn't 64 hex digits or is the hash of an empty key, a
role without grants, a key with no grants from either `grants` or `roles`,
or a role name that doesn't exist. `keys: []` is valid and lets no key in.

What the errors mean:

- `401 unauthorized`: the key is not in the file, or the file is invalid.
  Look for the warning in the log.
- `403 forbidden: inference not granted` (or `upstream`, `operator`): the
  key is valid but lacks that grant.
- `403 forbidden: model not allowed: <id>`: no `model` grant matches `<id>`.
  For a peer model, the pattern must include the peer name.

## Extra grants by request: grants

The top-level `grants` list adds grants to a request that `auth` already
let in, based on what is true of it: where it came from, which key it used,
or a header. Every hook runs, and each one that matches adds its `grants`.
Grant hooks never let in a request that `auth` refused.

```yaml
grants:
  # the LAN may use the web UI
  - use: sourceIP
    settings:
      cidrs: ["192.168.1.0/24", "fd00::/8"]
    grants: [operator]

  # CI keys may opt out of captures
  - use: keyName
    settings:
      names: ["ci-*"]
    grants:
      - allowHeaderFlag: no-capture

  # set by a trusted proxy, see the warning below
  - use: header
    settings:
      name: X-Team
      values: [research]          # omit to match any value
    grants:
      - model: "research/**"

  # several conditions together; each rule has its own grants
  - use: rules
    settings:
      rules:
        - when: "sourceIP(10.0.0.0/8) & (keyName(ci-*) | header(X-CI, yes))"
          grants: [inference, {model: "**"}]
```

- `sourceIP` checks the address of the direct connection.
  `X-Forwarded-For` is ignored, so behind a reverse proxy every request
  comes from the proxy's address.
- `keyName` matches the name of the `authFile` key that let the request in.
  `*` matches any run of characters. `apiKeys` and `allow` name no key, so it
  never matches their requests.
- `tailcatNode` matches requests that came over the
  [Tailcat](../operations/tailcat.md) listener from one of `nodes`, the
  client node keys `tailcat printpub` shows. `"*"` matches any Tailcat
  client. Tailcat is only the transport: the `auth` chain must still let the
  request in, with a key or through `anonymous`.
- `header` matches when the header is present, or when one of its values
  equals one of `values` exactly. `Host` works too. Header values are
  hidden in the config the MCP tools show.
- `rules` has no `grants` of its own. In each rule, `when` combines the same
  conditions with `&` (and), `|` (or) and parentheses. Arguments are plain
  text. Quote one with `"..."` when it holds `,`, `(`, `)` or `"`. There is
  no "not".
- `grants` use the `authFile` syntax.
- `apiKeys` and `allow` give full access (`inference`, `operator`,
  `upstream`, `model: "**"`, `allowHeaderFlag: "*"`), so grant hooks only
  matter for them when they add `skipCapture`. Otherwise use them with
  `authFile`.

**Warning: clients choose their own headers.** Anyone who can reach
llama-swap can send `X-Team: research`. Use `header` only when a proxy in
front of llama-swap sets or strips that header, and keep llama-swap off any
other network path.

### Header flags

A request can change how llama-swap handles it with a
`x-llama-swap-<flag>` header, but only with the `allowHeaderFlag` grant for
that flag. Without the grant, the header is removed before the request is
forwarded to a model or peer. `allowHeaderFlag: "*"`
allows every flag. `apiKeys` and `allow` give it. The `uiAuth` hook gives
only `no-capture`, to the web UI.

| Header | Effect |
|---|---|
| `x-llama-swap-no-capture: true` | the request and response are not stored as a capture |

To skip captures without the client sending a header, grant `skipCapture`
instead. `apiKeys` and `allow` don't give it, so they keep capturing unless
a grant hook adds it. This one matches `authFile` keys named `ci-*`;
`apiKeys` and `allow` requests have no key name, so use `sourceIP` for
them:

```yaml
grants:
  - use: keyName
    settings:
      names: ["ci-*"]
    grants: [skipCapture]
```

The web UI sends `x-llama-swap-no-capture` on its inference requests when
**Settings > Privacy > Incognito** is on. A skipped capture is logged at
debug level.

A granted flag is forwarded to [peers](../connectivity/remote-peers.md), but each
peer decides with its own grants for the key it receives. A peer that runs
an older llama-swap, or gives that key no `allowHeaderFlag` grant, still
stores its own capture.

What goes wrong:

- **llama-swap won't start**: a bad CIDR, a `tailcatNode` entry that isn't a
  full `nodekey:` (lowercase hex), an unknown condition in `when`,
  the removed `root` grant, a hook without `grants`, or `grants` on a `rules`
  hook. The error gives the hook's position, e.g.
  `grants[1] (rules): settings.rules[0].when: col 12: ...`.
- **A grant doesn't apply**: check `sourceIP` against the address llama-swap
  sees, which is in the log line of an unauthorized request. Debug logs show
  `grants[0]:sourceIP: match ...` for every match.

## Basic auth is refused on cross-site requests

Browsers may automatically attach cached HTTP Basic credentials to requests.
llama-swap rejects Basic-authenticated requests that browser fetch metadata
marks cross-origin, or whose `Origin` host differs from `Host` on a
non-GET request from a browser without fetch metadata.

Bearer and `x-api-key` credentials are not affected, nor are non-browser
clients. If a browser app on another origin gets that 403, have it send
`Authorization: Bearer <key>` instead of relying on the browser's Basic login.

## Letting a reverse proxy log in web UI users: the uiAuth hook

A proxy such as Authelia, oauth2-proxy or Cloudflare Access can log people
in. The `uiAuth` hook then makes that login the only one for the web UI.
API clients keep their keys. In one line: `uiAuth` is `anonymous` with
fixed grants, limited to requests from the UI page, plus one-use tokens for
the Playground, Help and the Load button.

```yaml
auth:
  - use: apiKeys            # key hooks first
    settings:
      keys: ["${env.LLAMA_SWAP_KEY}"]
  - use: uiAuth             # below every key hook
    settings:
      mode: none            # required; the only mode
      upstreamApps: false   # optional; true also opens the upstream app pages
      models: ["**"]        # optional; models that the web UI can use
```

What changes with the hook:

- The web UI shows no sign-in form. Every request without a key from the
  UI's own page gets the `operator` grant: every UI page, unloads and logs.
- The Playground, the Help page and the Load button get a one-use token
  from `POST /api/ui/token` for each model request. A token works once,
  expires after 120 seconds and can use the models in `models`. Each
  request that sends a token as its `Bearer` value uses it up, also a
  request that fails. The realtime page sends its token in a cookie, with
  the same result.
- A request without a key that does not come from the UI's own page gets a
  `401`. A request without a key from the UI's own page to a model route,
  without a token, gets a `403`.
- API keys work as before. A wrong key gets a `401`, also from the UI's own
  page. With a token in `Authorization`, the token decides, and an
  `x-api-key` beside it is ignored.
- A header that holds no key, such as an empty `Authorization`, `Bearer`
  with no value, `Authorization: Negotiate ...` or an empty `x-api-key`,
  does not stop the web UI. `anonymous` refuses such a header, and
  `uiAuth` ignores it for requests from the UI's own page only.
- The key sign-in is off: `POST /api/ui/session` answers `404`, and an old
  session cookie is ignored. `ui.session` has no effect, and the sidebar
  shows no sign-out button. Use the proxy's logout.
- No cookie reaches a model server, a peer or an upstream app. Only
  `Cookie` and the token's `Authorization` are removed. Identity headers
  that the proxy adds, such as `Remote-User`, `Cf-Access-Jwt-Assertion` or
  `X-Forwarded-Access-Token`, reach local model servers, as they do
  without the hook. If a model server must not see them, remove them in
  the proxy.
- `Settings > Privacy > Incognito` works. The web UI's requests and
  tokens get `allowHeaderFlag: no-capture`, and no other header flag.
- `upstreamApps: true` opens `/upstream/<model>/`, `/comfyui/` and
  `/audiocpp/` to the web UI. These pages then get model access without a
  token. Upstream apps that need their own cookies do not work.

The order of the list is fixed: key hooks first, then `uiAuth`, then any
`anonymous` hooks. `uiAuth` and the key hooks never let in the same
request, so the order changes no result. It keeps the list readable from
the most specific hook to the broadest. The list can hold one `uiAuth`
hook. It cannot hold `allow` as well, because `allow` lets every request in
without a key.

**Warning:** `anonymous` after `uiAuth` with the `inference` grant opens
the model routes to requests without a key. `uiAuth` passes on each request
without a key that does not come from the UI's own page, such as a `curl`
call. `anonymous` then lets it in with its grants:

```yaml
auth:
  - use: apiKeys
    settings:
      keys: ["${env.LLAMA_SWAP_KEY}"]
  - use: uiAuth
    settings:
      mode: none
  - use: anonymous    # anyone who reaches llama-swap can use small-model
    settings:
      grants: [inference, {model: small-model}]
```

### Grant hooks and the web UI

[Grant hooks](#extra-grants-by-request-grants) also add grants to the web
UI's requests and tokens. llama-swap does not limit these grants. The
person who writes a grant rule chooses who gets it.

- A request with fake browser headers counts as a web UI request, so it
  gets the same grants.
- A `keyName` condition never matches a web UI request or a token. They
  have no key name. So `keyName(*)` keeps a grant for requests with a key.
- Behind the proxy, `sourceIP` sees the proxy's address.

For example, this hook gives `inference` to every Tailcat client:

```yaml
grants:
  - use: tailcatNode
    settings:
      nodes: ["*"]
    grants: [inference, {model: small-model}]
```

With `uiAuth`, a Tailcat client without a key can send fake browser
headers. `uiAuth` lets it in with `operator`, and the hook adds
`inference`. The client then uses `small-model` with no key and no token.
Without `uiAuth`, the client needs a key or an `anonymous` hook. If only
some clients need the grant, list their node keys in `nodes`.

### Proxy setup

llama-swap cannot enforce these rules. You must make sure that:

- Only the login proxy can reach llama-swap, on every published port.
- A proxy rule that skips the login covers only model paths, such as
  `/v1/` and `/sdapi/`, or requires a key. A rule that skips the login for
  `/api/` gives `operator` to anyone. With `upstreamApps: true`, it must
  not cover `/upstream/`, `/comfyui/` or `/audiocpp/` either.
- The proxy passes `Authorization` and `X-API-Key` from the browser
  unchanged, and it adds no key of its own, such as HTTP Basic or a Bearer
  value.
- The proxy passes the original `Host` header (Traefik's default
  `passHostHeader: true`).

A Traefik v3 example, where API keys start with `sk-` and `authelia` is
your `forwardAuth` middleware:

```yaml
http:
  routers:
    llama-swap-api:     # API clients: no login, llama-swap checks the key
      rule: "Host(`llm.example.com`) && PathPrefix(`/v1/`) && HeaderRegexp(`Authorization`, `^Bearer sk-`)"
      priority: 100
      service: llama-swap
    llama-swap-ui:      # everything else: login first
      rule: "Host(`llm.example.com`)"
      priority: 99
      middlewares: [authelia]
      service: llama-swap
  services:
    llama-swap:
      loadBalancer:
        servers: [{url: "http://llama-swap:8080"}]
```

### What goes wrong

- **llama-swap is reachable without the proxy.** Anyone who can reach it
  can fake the browser headers and get `operator`, then make tokens. This
  includes a web page in a browser that can reach llama-swap directly, for
  example on the same network. The hook does not read `Host`, so DNS
  rebinding makes the requests of that page same-origin.
- **A proxy that logs users in with HTTP Basic, or adds a Bearer header.**
  The web UI's requests then carry a key. `uiAuth` refuses every key that
  is not a token, so the UI gets `401`. If the proxy removes the header
  after the login, the UI pages work, but the Playground does not. Its
  token replaces the Basic login in `Authorization`, so the proxy refuses
  the model requests. Use a cookie-based login.
- **The proxy sends a request again after llama-swap received it.** Some
  proxies retry after a timeout or a broken connection. The first copy
  uses up the token, so the second copy gets `401`. Turn off retries for
  llama-swap in the proxy.
- **The proxy rewrites the path.** A token works only for the method and
  the path that the UI asked for. A proxy that changes the path, other
  than the removal of a mount prefix, makes every token fail with `401`.
- **The proxy changes `Host`.** Browsers without fetch metadata then fail
  the same-origin test, and the web UI gets `401`.
- **A local model whose `proxy` is another llama-swap with `uiAuth`.** A
  local model gets the browser headers of the web UI's requests. The second
  llama-swap then treats them as requests from its own web UI. They get
  `operator` there, and Playground requests get `403`. Add that server
  under `peers`, because llama-swap removes the browser headers for a peer.
- **`auth[1] (apiKeys): must come before uiAuth`.** A key hook is below
  `uiAuth`. Move every key hook above `uiAuth`. With `-config-dir`, a file
  with a key hook that sorts after the file with `uiAuth` fails the same
  way. The schema cannot compare list positions. llama-swap reports it at
  startup, at reload and with `-validate`.
- **`auth[0] (anonymous): must come after uiAuth`.** Before `uiAuth`,
  `anonymous` takes every request without a key, the web UI's too. Move
  `anonymous` below `uiAuth`. A file with `anonymous` that sorts before the
  file with `uiAuth` fails the same way.
- With `-config-dir`, two files that each add a `uiAuth` hook fail with
  `only one uiAuth hook is allowed`. A file with `uiAuth` and another with
  `allow` fail with `cannot be used with allow`.
- **`uiAuth` with `tailcat.admin: true`** fails to load. Tailcat clients do
  not pass through the login proxy.
- **An upstream app link returns `403`.** Set `upstreamApps: true`.
- **A keyless request gets more than `operator`.** A grant hook matches
  it. See [Grant hooks and the web UI](#grant-hooks-and-the-web-ui).
- **The proxy login ends while the UI is open.** The UI reloads the page,
  so the proxy asks for a login again. It never shows the key form.
- **The UI does not reload after the login ends.** The proxy sends its
  login page as a `200` answer, with no redirect and no `401`. The UI
  cannot tell that answer from a real one. Set the proxy to redirect or to
  answer `401`.
- **`llama-swap refused this request. A proxy can cause this if it retries requests or adds key headers.`**
  When llama-swap refuses a token and the login is still good, the
  Playground or the Help page shows this message. Look for a proxy that
  sends a request again, rewrites the path or adds a key. If a model
  server answers `401` itself, the page shows the error text of that
  server.
- **`Could not reach the UI after logging in. Your proxy may be misconfigured.`**
  The UI reloaded less than 30 seconds ago and still gets a login page or a
  `401` from `/api/ui/session`. Make sure that the proxy sends `/api/` to
  llama-swap after the login and keeps `Host`.

llama-swap logs each new token at debug level with the method and the
path. In the in-flight list, the User Agent column of a request that a
token opened shows `llama-swap UI`.

## Keep the keys out of the file

Use env macros so the config itself is safe to commit:

```yaml
apiKeys:
  - "${env.LLAMA_SWAP_KEY}"
  - "${env.LLAMA_SWAP_KEY_ROTATE}"
```

`${env.VAR}` is substituted before anything else. **If the variable is not set,
config loading fails with an error** — which is what you want. A typo becomes a
startup failure rather than an instance running with an empty key list.

The same applies anywhere a secret appears:

```yaml
peers:
  openrouter:
    proxy: https://openrouter.ai/api
    apiKey: ${env.OPENROUTER_API_KEY}
    models: [z-ai/glm-4.7, moonshotai/kimi-k2-0905]

models:
  hf-model:
    env:
      - "HF_TOKEN=${env.HF_TOKEN}"
    cmd: llama-server --port ${PORT} -hf some/repo
```

## How peer keys are used

`peers.*.apiKey` is injected into outgoing requests to that peer, as **both**
`Authorization: Bearer <key>` and `x-api-key: <key>`. Leave it blank and no key
is added. It accepts a macro, so use `${env.*}`.

This is the key llama-swap presents *to* the peer. It is unrelated to the
`apiKeys` clients present *to* llama-swap.

## Client keys sent upstream

The `Authorization` and `x-api-key` headers a client sends to llama-swap are
**stripped before a request goes to a peer**, so a peer never sees the key
for your llama-swap. To forward them, for example when the peer checks the
same keys:

```yaml
peers:
  gpu-box:
    proxy: http://gpu-box:8080
    enablePassthroughAuth: true
```

**This is dangerous.** Every client key, including full-access ones, is sent
to the peer and anyone who can read its logs or traffic. Never enable it for
a third-party API. A peer `apiKey`, when set, still replaces the forwarded
headers.

Local models get the client's headers by default, which some upstreams (such
as `llama-server --api-key`) rely on. To strip them for one model:

```yaml
models:
  qwen:
    cmd: llama-server --port ${PORT} -m qwen.gguf
    disablePassthroughAuth: true
```

If a peer starts answering `401` after upgrading, it was relying on the
client's key: set its `apiKey`, or `enablePassthroughAuth: true` if you
trust it.

## What ends up in your config file

Worth being aware of, because config files get pasted into issues and chats:

- `apiKeys` — literal keys, unless you used env macros
- `peers.*.apiKey` — literal peer keys, same
- `models.*.env` — literal `NAME=value` pairs
- `models.*.cmd` / `cmdStop` — full command lines, which often carry
  `--api-key` flags and absolute paths
- `macros` — **after** env substitution has already run

That last one is the non-obvious one: a macro like
`llama: "llama-server --api-key ${env.KEY}"` holds the resolved secret once the
config is loaded.

Before sharing a config, strip those. Redact rather than delete so the shape of
the problem survives.

## Related

- `reference/config/apiKeys`, `reference/config/peers`
- `guides/configuration/macros` — how env macros resolve
