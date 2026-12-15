---
title: API keys, access control, and keeping secrets out of your config
summary: Require API keys with apiKeys or an auth hook chain, limit keys with authFile, let a reverse proxy log in web UI users with the uiAuth hook.
category: guides
tags: [security, api-keys, auth, authfile, grants, roles, secrets, env, rate-limit, users, permissions, access-control, hash, sha256, uiauth, web-ui, reverse-proxy, authelia, traefik, login]
config_keys: [apiKeys, auth, macros, peers.*.apiKey, models.*.env]
updated: 2026-12-15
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
- `uiAuth`: turns off the web UI sign-in, for a reverse proxy that logs
  users in. API requests still need a key. See
  [the uiAuth hook](#letting-a-reverse-proxy-log-in-web-ui-users-the-uiauth-hook).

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

## Letting a reverse proxy log in web UI users: the uiAuth hook

If a proxy such as Authelia, oauth2-proxy or Cloudflare Access already logs
people in, the `uiAuth` hook makes that login the only one for the web UI.
API clients keep using keys:

```yaml
auth:
  - use: uiAuth
    settings:
      mode: none            # required; the only mode
      upstreamApps: false   # optional; true also opens the upstream app pages
      models: ["**"]        # optional; models that the web UI may use
  - use: apiKeys
    settings:
      keys: ["${env.LLAMA_SWAP_KEY}"]
```

What changes with the hook:

- The web UI shows no sign-in form. Every request from the UI's own page
  gets the `operator` grant: every UI page, unloads and logs.
- The Playground, the Help page and the Load button get a one-use token
  from `POST /api/ui/token` for each model request. A token works once,
  expires after 120 seconds and can use the models in `models`.
- A request without a key that does not come from the UI's own page gets a
  `401`. A request without a key from the UI's own page to a model route,
  without a token, gets a `403`.
- API keys work as before. A wrong key still gets a `401`.
- The key sign-in is off: `POST /api/ui/session` answers `404`, and an old
  session cookie is ignored.
- No cookie reaches a model server, a peer or an upstream app. Only
  `Cookie` and the token's `Authorization` are removed. Identity headers
  that the proxy adds, such as `Remote-User`, `Cf-Access-Jwt-Assertion` or
  `X-Forwarded-Access-Token`, still reach local model servers, as they do
  without the hook. Remove them in the proxy if a model server should not
  see them.
- `upstreamApps: true` opens `/upstream/<model>/`, `/comfyui/` and
  `/audiocpp/` to the web UI. These pages then get model access without a
  token. Upstream apps that need their own cookies do not work.

The list can hold one `uiAuth` hook, in any position. It cannot hold
`allow` as well, because `allow` lets every request in without a key.

### Proxy setup

llama-swap cannot check these rules. You must make sure that:

- Only the login proxy can reach llama-swap, on every published port.
- A proxy rule that skips the login covers only model paths, such as
  `/v1/` and `/sdapi/`, or requires a key. A rule that skips the login for
  `/api/` gives `operator` to anyone. With `upstreamApps: true`, it must
  not cover `/upstream/`, `/comfyui/` or `/audiocpp/` either.
- The proxy passes `Authorization` and `X-API-Key` from the browser
  unchanged and adds no `Authorization` header of its own.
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
  example on the same network: the hook does not check `Host`, so DNS
  rebinding makes the page's requests same-origin.
- **A proxy that logs users in with HTTP Basic, or adds a Bearer header.**
  The web UI's requests then carry a key, and the hook leaves them to the
  key hooks, which refuse them. Use a cookie-based login.
- **The proxy changes `Host`.** Browsers without fetch metadata then fail
  the same-origin test, and the web UI gets `401`.
- **`uiAuth` with `tailcat.admin: true`** fails to load. Tailcat clients do
  not pass through the login proxy.
- **An upstream app link returns `403`.** Set `upstreamApps: true`.
- **The proxy login ends while the UI is open.** The UI reloads the page,
  so the proxy asks for a login again. It never shows the key form.
- **The UI does not reload after the login ends.** The proxy sends its
  login page as a `200` answer, with no redirect and no `401`. The UI
  cannot tell that answer from a real one. Set the proxy to redirect or to
  answer `401`.
- **"Could not reach the UI after logging in. Your proxy may be
  misconfigured."** The UI reloaded less than 30 seconds ago and still gets
  a login page or a `401` from `/api/ui/session`. Check that the proxy sends
  `/api/` to llama-swap after the login and keeps `Host`.
- With `-config-dir`, two files that each add a `uiAuth` hook fail with
  `only one uiAuth hook is allowed`. A file with `uiAuth` and another with
  `allow` fail with `cannot be used with allow`.

Each new token is logged at info level with a random name, such as
`ui-token-3f9a1c2e7b04d851`. The in-flight list shows the same name as `auth_subject` on
the request that the token opened.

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

- `reference/config/apiKeys`, `reference/config/peers`
- `guides/configuration/macros` — how env macros resolve
