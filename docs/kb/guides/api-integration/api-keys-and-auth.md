---
title: API keys, access control, and keeping secrets out of your config
summary: Require API keys with apiKeys or an auth hook chain, limit keys with authFile, let a reverse proxy log in web UI users with -listen-ui and uiAuth.
category: guides
tags: [security, api-keys, auth, authfile, grants, roles, secrets, env, rate-limit, users, permissions, access-control, hash, sha256, web-ui, reverse-proxy, authelia, traefik, listen-ui]
config_keys: [apiKeys, auth, uiAuth, macros, peers.*.apiKey, models.*.env]
updated: 2026-12-14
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
key is removed or the server restarts, sign in again. The UI can load its
sign-in page and static assets before authentication. If sign-in reports too
many attempts, wait a moment and try again.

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
      - root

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
| `root` | everything |
| `inference` | the model endpoints (`/v1/chat/completions`, `/v1/embeddings`, ...) and `/v1/models` |
| `model: <pattern>` | using the models the pattern matches, through `inference` or `upstream` |
| `upstream` | `/upstream/<model>/`, `/comfyui/` and `/audiocpp/` |
| `operator` | the web UI, `/api/*`, `/logs`, `/metrics`, `/running` and `/unload`, for every model |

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

## Basic auth is refused on cross-site requests

Browsers may automatically attach cached HTTP Basic credentials to requests.
llama-swap rejects Basic-authenticated requests that browser fetch metadata
marks cross-origin, or whose `Origin` host differs from `Host` on a
non-GET request from a browser without fetch metadata.

Bearer and `x-api-key` credentials are not affected, nor are non-browser
clients. If a browser app on another origin gets that 403, have it send
`Authorization: Bearer <key>` instead of relying on the browser's Basic login.

## Letting a reverse proxy log in web UI users: -listen-ui and uiAuth

If a proxy such as Authelia already logs people in, you can let it guard the
web UI and keep API keys for API clients. Start llama-swap with a second
listener:

```console
$ llama-swap -config config.yaml -listen 127.0.0.1:8080 -listen-ui 127.0.0.1:8081
```

Both listeners serve the same routes. The difference is the auth chain:

- The main listener (`-listen`) checks `auth` (or `apiKeys`).
- The UI listener (`-listen-ui`) checks `uiAuth`. If `uiAuth` is not set, it
  checks `auth`, the same as the main listener.

`uiAuth` is a hook list in the same format as `auth`. With
`uiAuth: [{use: allow}]`, the UI listener lets every request in, so the proxy
decides who gets in:

```yaml
apiKeys:
  - "${env.LLAMA_SWAP_KEY}"
uiAuth:
  - use: allow
```

What each listener does while `-listen-ui` is set:

- The main listener accepts only a key that the client sends itself
  (`Authorization`, `x-api-key` or Basic). It ignores the web UI's sign-in
  cookie. If you open `/ui/` there, you get `404 not found: the web UI is
  served on the -listen-ui address`. Open the web UI through the proxy.
- The main listener still serves `/api/*`, `/logs`, `/metrics` and the other
  operator pages to keys with the `operator` grant. Only the proxy's routing
  keeps those paths off the public API route.
- The UI listener refuses requests that another site starts. See
  [Requests from other sites](#requests-from-other-sites-on-the-ui-listener).
- The UI listener removes all cookies before a request goes to a model
  server, a peer or an `/upstream/` app. Apps under `/upstream/` on the UI
  listener get no cookies.

Both listeners take a TCP address or `unix:///absolute/path`. They share
`-tls-cert-file` and `-tls-key-file`: with TLS set, both use it, and the
proxy must use `https://` for both. In the docker image, set
`LLAMA_SWAP_LISTEN_UI`. Tailcat clients always use `auth`.

**In Docker**, `127.0.0.1` inside the container is not reachable from the
proxy's container. Put both containers on one Docker network, listen on
`0.0.0.0:8081` inside the container, and do not publish port 8081 (no
`ports:` entry for it).

### A Traefik layout

The proxy sends API clients that carry a key to the main listener. It sends
everything else through the login to the UI listener. This example is
Traefik v3 dynamic configuration. Traefik v2 calls the matcher
`HeadersRegexp`. `authelia` is the `forwardAuth` middleware that you
already use.

```yaml
http:
  routers:
    llama-swap-api:            # API clients: no login, key checked by llama-swap
      rule: "Host(`llm.example.com`) && PathPrefix(`/v1/`) && HeaderRegexp(`Authorization`, `^Bearer sk-`)"
      priority: 100
      service: llama-swap-main
    llama-swap-ui:             # browsers: login first
      rule: "Host(`llm.example.com`)"
      priority: 10
      middlewares: [authelia]
      service: llama-swap-ui
  services:
    llama-swap-main:
      loadBalancer:
        servers: [{url: "http://127.0.0.1:8080"}]
    llama-swap-ui:
      loadBalancer:
        servers: [{url: "http://127.0.0.1:8081"}]
```

- The rule matches keys that start with `sk-`. Change it if your keys do not.
- Clients that send the key as `x-api-key` or with Basic auth do not match
  that rule. They go to the login router and fail there. Add a rule for them
  if you need one.
- Add other paths that API clients use, such as `/upstream/`, to the first
  router.
- llama-swap needs no `authResponseHeaders` from Authelia. Leave `Remote-*`
  headers out of the `forwardAuth` middleware that you use for llama-swap.
  llama-swap passes request headers on to model servers and peers.
- Keep Traefik's default `passHostHeader: true`. The checks for requests
  from other sites compare `Origin` with the `Host` header.

### Requests from other sites on the UI listener

The proxy's login cookie goes with every request to its host, including
requests that a page on another site starts. So the UI listener refuses
these with `403`:

- A request that a hook allowed with no key of its own (the `allow` hook),
  when the browser marks it as started by another site (`Sec-Fetch-Site:
  cross-site` or `same-site`). A link from another site to `/ui/` still
  opens the web UI. A browser without fetch metadata gets the 403 when
  `Origin` differs from `Host` on a request that is not a GET or HEAD.
- A WebSocket upgrade whose `Origin` differs from `Host`, with any
  credential.

Requests with neither `Sec-Fetch-Site` nor `Origin`, such as a script
through the proxy, are not refused.

### What goes wrong

- **The UI listener is reachable without the proxy.** With `allow`, anyone
  who can reach that port gets the whole web UI, including inference, model
  unloads and logs. Bind it to loopback, or in Docker do not publish it.
  At startup llama-swap logs a warning that names the address and says if
  it is not loopback.
- **A proxy rule that skips the login points at the UI listener.** If you
  already have a rule that skips the login for `/v1/` or `/api/`, point it
  at the main listener. On the UI listener with `allow`, that rule opens
  those paths to everyone.
- **A web UI request goes to the main listener.** The web UI sends no key,
  so the main listener answers `401`. For example, the Playground calls
  `/v1/chat/completions`. If the first router matches it, the Playground
  fails with a 401. Keep the `Authorization` check in that rule.
- **The proxy changes the `Host` header** (`passHostHeader: false` in
  Traefik). Then `Origin` no longer matches `Host`. WebSocket connections
  from the web UI get `403`, and so do requests that change state from
  browsers without fetch metadata.
- **`uiAuth` without `-listen-ui`** does nothing. llama-swap logs a warning,
  and does not read files that `uiAuth` names.
- With `-config-dir`, `uiAuth` lists from several files are joined in
  filename order, like `auth`.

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

- `reference/config/apiKeys` (also covers `auth` and `uiAuth`), `reference/config/peers`
- `guides/configuration/macros` — how env macros resolve
