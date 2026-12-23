# The uiAuth hook

`uiAuth` is an auth hook in this fork of llama-swap. It lets a reverse
proxy in front of llama-swap do the login for the web UI. Examples of such
a proxy are Authelia, oauth2-proxy and Cloudflare Access. With the hook,
the web UI shows no key sign-in form, and API clients still need an API
key. The Playground, the Help page and the Load button get a one-use token
for each model request, so they work without a key.

In one line, as the user guide says it:

```text
uiAuth is anonymous with fixed grants, limited to requests from the UI page,
plus one-use tokens for the Playground, Help and the Load button.
```

Without a `uiAuth` hook in the configuration, llama-swap works exactly as
upstream llama-swap does.

## Terms

| Term | Meaning |
|---|---|
| Hook | One entry of the `auth` list. It looks at a request and returns a decision. |
| Key hook | A hook that accepts API keys, such as `apiKeys` or `authFile`. |
| Grant | A permission that an allowed request carries, such as `operator`. |
| Grant hook | An entry of the top-level `grants` list. It adds grants to a request that a hook allowed. |
| Credential kind | The value that `id.Credential()` returns. It says how the request proved who it is. |
| Login proxy | The reverse proxy that logs users in before it sends their requests to llama-swap. |
| Readable key | A value that llama-swap can read as an API key: the password of `Authorization: Basic`, the value of `Authorization: Bearer`, or a non-empty `X-API-Key` header. |
| Keyless request | A request with no readable key. |
| Request from the UI page | A keyless request that passes the same-origin test. The same-origin test is `swaputil.SameOriginUIRequest`. |
| Token | A one-use value from `POST /api/ui/token`. It opens one model request. |
| Present a token | Send a token as the `Authorization: Bearer` value, or in the token cookie of a keyless `/v1/realtime` request. The UI uses only these two ways. The hook looks for a token only there. |
| Open token | A token that the server made, that is not expired, and that no request presented. |
| Session probe | One `GET /api/ui/session` request from the UI. The UI sends it at startup and after some failed requests. |
| Mode header | The `X-Llama-Swap-UI-Auth` response header. It tells the UI that a `uiAuth` hook is in the configuration. |
| Failure run | The failed attempts of an event stream or a model log stream, from the first failure to the next stream that opens. |
| Tailcat | A second llama-swap listener for clients on a Tailscale network. It uses the same hook chain. |
| In-flight list | The list of running requests that the UI shows on its Activity page. |
| Capture store | The store where llama-swap keeps a copy of requests and responses for the UI. |

## Background: upstream's auth system

The design builds on the auth system of upstream llama-swap v285.
`docs/development/auth-system.md` is the maintainer's map of that system.

### Hooks and decisions

The `auth` configuration key is an ordered list of hooks. Upstream has four
hooks:

| Hook | What it does |
|---|---|
| `apiKeys` | Accepts the keys in its list. Each key gets full access. |
| `authFile` | Accepts the keys in a separate file. Each key has its own grants and a name. |
| `anonymous` | Accepts a request with no `Authorization` header and no `X-API-Key` header. It gives only the grants in its `settings.grants`. |
| `allow` | Accepts every request and gives it full access. It must be the last hook. |

llama-swap runs the hooks from top to bottom. Each hook gets a fresh
`auth.Identity` and returns one of three decisions:

- `Allow` ends the chain. The request carries the identity of this hook,
  with its credential kind, its subject and its grants.
- `Deny` means that the request carries a credential that this hook does
  not accept. The next hook runs.
- `Pass` means that the hook has no opinion. The next hook runs.

`Deny` and `Pass` have the same effect. Only the debug log shows the
difference. If no hook allows the request, the request gets a 401. With no
`auth` key and no `apiKeys` key, llama-swap runs `[allow]`.

A hook only returns a decision. It cannot write a response, redirect, set a
cookie or add a route. A hook must not start goroutines.

The subject is a name that the allowing hook can set with `id.SetSubject`.
`authFile` sets the name of the key. `apiKeys`, `allow` and `anonymous` set
no subject.

### Grants

A grant is a permission that an allowed request carries. Each route that
goes through the auth chain needs one access grant:

| Grant | Routes |
|---|---|
| `inference` | The model endpoints, such as `/v1/chat/completions`, `/v1/audio/*`, `/v1/images/*`, `/v1/realtime` and `/sdapi/v1/*`, and the model list `/v1/models` |
| `upstream` | `/upstream/<model>/...`, `/comfyui/...` and `/audiocpp/...` |
| `operator` | `/api/*`, `/logs`, `/logs/stream`, `/metrics`, `/running` and `/unload` |

Other grants limit or change a request:

| Grant | Effect |
|---|---|
| `model: <pattern>` | Which models a request can use, together with `inference` or `upstream` |
| `allowHeaderFlag: <pattern>` | Which `x-llama-swap-<flag>` headers a request can send, such as `no-capture` |
| `skipCapture` | Keeps the request out of the capture store |

Full access is the fixed list `grant.FullAccess`: `inference`, `operator`,
`upstream`, `model: "**"` and `allowHeaderFlag: "*"`. The auth middleware
removes each `x-llama-swap-*` header that the request has no
`allowHeaderFlag` grant for.

Some routes need no grant: `/health`, `/wol-health`, the redirects, the
static UI files under `/ui/` and `/favicon.ico`. The route table records
the grant of each route in `s.routeAccess`.

### Grant hooks

The top-level `grants` key is a list of grant hooks. They run after a hook
allows a request. Each grant hook has a condition, for example on the
source address, the key name or the Tailcat node. A grant hook adds its
grants to each request that matches its condition. A grant hook never lets
in a request that the hooks refused.

The `keyName` condition matches the subject. Upstream's matcher returns no
match for an empty subject before it reads any pattern
(`internal/auth/granthook_keyname.go`):

```go
func (m keyNameMatcher) match(_ *http.Request, id *Identity) bool {
	subject := id.Subject()
	if subject == "" {
		return false
	}
	...
```

Upstream's guide uses `keyName(*)` to mean "a request that used a key", for
example in `sourceIP(192.168.1.0/24) & keyName(*)`.

### The UI sign-in

The UI loads its static files with no key. It then sends a session probe.
If the probe fails, the UI shows a sign-in form:

1. The user types an API key that has `operator`.
2. The server encrypts the key into the `llama-swap-ui-session` cookie. The
   cookie is `HttpOnly` and `SameSite=Strict`.
3. On each later request, `uiSessions.authRequests` decrypts the cookie. It
   makes two copies of the request. The hooks see a copy with the key in
   `Authorization`. The handler sees a copy without the session cookie.
4. The server accepts the cookie only from the UI's own page. It uses the
   same-origin test.
5. The cookie also holds the sign-in time, the last renewal and an expiry
   from `ui.session`. The UI renews the session on page load, clicks and key
   presses. A session probe that the cookie let in returns
   `X-Llama-Swap-Session: 1`. The UI then shows a sign-out button.

The same-origin test, `swaputil.SameOriginUIRequest`, accepts a request in
two cases. In the first case, `Sec-Fetch-Site` is `same-origin` or `none`.
In the second case, the request has no `Sec-Fetch-Site`, and the host of
`Origin` or `Referer` is equal to `Host`. A request with none of these
headers fails the test. Browsers add `Sec-Fetch-Site`. A script outside a
browser can fake it, but another web page in a browser cannot.

### Playground, Help page and Load button

The Playground runs in the browser. It sends its requests to the model
routes, such as `POST /v1/chat/completions`, the same routes that API
clients use. No UI route sits in between.

The Help page is an agent loop in the browser. It reads its tools from
`POST /api/mcp`, which needs `operator`. It sends the chat to
`/v1/chat/completions` and calls `/api/mcp` again for each tool call.

The Load button on the Models page sends `GET /upstream/<model>/`.

These pages therefore need `inference` or `upstream` and a `model` grant,
as well as `operator`. With upstream's sign-in, the session cookie gives
all of them, because the key behind it has them.

### Peer hops and passthrough

A peer is another llama-swap that this llama-swap sends requests to. A
peer hop removes `Authorization` and `X-API-Key` (upstream #1494,
`StripAuthHeaders`). It does not remove them for a peer with
`enablePassthroughAuth: true`. A local model server gets the client's
`Authorization` unless the model sets `disablePassthroughAuth`. A peer hop
also removes `Origin`, `Referer` and `Sec-Fetch-*`
(`StripBrowserRequestHeaders`).

### The Tailcat listener

`-listen-tailcat` opens a second listener that uses the same hook chain.
Its clients do not go through the login proxy.

### Upstream rules that the design follows

`auth-system.md` sets these rules for hooks:

| Rule | How `uiAuth` follows it |
|---|---|
| Only `Allow` gives access. | `uiAuth` gives grants only with `Allow`. |
| Set the credential kind on `Allow`. | `uiAuth` sets `CredentialUI` or `CredentialUIToken`. |
| Set the subject only for a hook that knows who the request is. | `uiAuth` sets no subject. See "Token logs and the in-flight list". |
| Compare secrets in constant time against every candidate. | `take` compares the token digest with every open token. |
| `Validate` reports each error that needs no I/O. | `Validate` parses each `models` pattern. |
| Each package asks access questions through `can...` functions in its `authgrants.go`. | `canMintUIToken` answers the token route's question. |
| A hook cannot write a response or set a cookie. | The token route and the cookie live in `internal/server`. |
| Build everything in the constructor. | `uiAuth` departs from this rule for its token table. See "Departures from upstream rules". |

## Problem

Many admins run the UI behind a login proxy. They want the proxy's login to
be the only login for the UI. They also want API clients to keep their
keys.

Upstream cannot do both at once:

- Two hooks can skip the sign-in: `allow`, and `anonymous` with
  `operator`. Both apply to every keyless request, not only to requests
  from the UI page.
- `allow` also opens the model routes to every request without a key.
  `anonymous` with `operator` gives `operator` to every keyless client,
  also a client that never went through the proxy.
- The UI cannot skip the sign-in for its own pages only. The Playground
  calls the same model routes as API clients.

## Threat model

### Trusted

llama-swap trusts anyone who passes the login proxy as an operator. They can use
every UI page, unload models and read the logs. This matches upstream,
where a user who signs in with an `operator` key gets the same pages.

### What tokens protect

Tokens keep the model routes closed to keyless requests. A proxy route can
skip the login for the model routes by path, for example for every request
under `/v1/`. A client on that route can fake `Sec-Fetch-Site: same-origin`.
Without tokens, that client gets `inference`. With tokens, the client must
first call `POST /api/ui/token`. That route is under `/api/`, outside the
bypass, so the proxy asks for a login.

With `uiAuth`, llama-swap issues no session cookie. Its only cookie is the
realtime token cookie, which works once and lasts 120 seconds. A stolen
token opens one request at most. Any request that presents an open token
uses it up, so a token never gets a second try.

### Out of scope

The design does not protect against these cases:

- Tokens that the user leaks. A browser extension, a log or a HAR file can
  hold a token. A leaked open token opens one request.
- A proxy that lets `/api/` skip the login. Any client then gets
  `operator` and makes tokens.
- Direct access and DNS rebinding. A client that reaches llama-swap
  without the login proxy can fake the browser headers, get `operator` and
  make tokens. The hook does not read `Host`. Take a browser that can reach
  llama-swap without the proxy, for example on the local network. It can
  load a web page whose host name points at llama-swap's address. The requests
  of that page are then same-origin, so they get `operator`. The proxy rule
  that only the proxy reaches llama-swap prevents both.
- A cross-site scripting flaw in the UI. Script on the UI's own origin
  passes the same-origin test, so it gets `operator` and makes tokens.

The proxy's own login cookie is also outside the design. The proxy
controls its lifetime and its logout.

## Behavior

### Without the hook

| Part | Behavior |
|---|---|
| UI pages | The sign-in form asks for a key with `operator`. |
| Playground, Help page | They use the encrypted session cookie. |
| API clients | They send keys, and the hook chain judges them. |
| Script routes (`/logs`, `/metrics`, `/running`, `GET /unload`) | They need a key with `operator`. |
| Upstream app pages | They need a key with `upstream` and a `model` grant. |
| `POST /api/ui/token` | The route does not exist. |

### With `uiAuth`

| Part | Behavior |
|---|---|
| UI pages | No sign-in form. Every request from the UI page gets `operator`. |
| Playground, Help page | Each model request uses a one-use token. They work as they do with a sign-in. |
| Load button | It uses a token. |
| API clients | No change. A wrong key gets a 401. A request without a key gets a 401 or a 403. |
| Script routes | Non-browser clients need a key with `operator`. A browser that passed the login can open them, as with upstream's session cookie. |
| Upstream app pages | Off by default. `upstreamApps: true` opens them. |
| Key sign-in | Off. The server ignores the session cookie and answers the sign-in with 404. |
| Login | The admin's login proxy does it. llama-swap does not. |

## Configuration

```yaml
auth:
  - use: apiKeys            # key hooks first
    settings:
      keys: ["${env.LLAMA_SWAP_KEY}"]
  - use: uiAuth             # below every key hook
    settings:
      mode: none            # required; the only value
      upstreamApps: false   # optional; true also opens the upstream app pages
      models: ["**"]        # optional; models that the web UI can use
  - use: anonymous          # optional; only below uiAuth
    settings:
      grants: [inference, {model: small-model}]
```

| Key | Meaning |
|---|---|
| `mode` | How the hook knows the user. `none` means that a login proxy in front of llama-swap did the login. Configuration load refuses any other value. |
| `upstreamApps` | Adds `upstream` and the `models` patterns to requests from the UI page. This opens `/upstream/<model>/`, `/comfyui/` and `/audiocpp/` as pages. |
| `models` | The model patterns for tokens and for the upstream app pages. It uses the pattern rules of the `model` grant. The default `**` includes peer models. |

About `upstreamApps: true`: a request from the UI page can then reach a
model through `/upstream/<model>/v1/...` without a token. Scripts in those
app pages run on llama-swap's origin, so they also get `operator`.

`AuthUIAuthSettings.Validate` refuses these values:

- A `mode` that is empty or not `none`.
- An empty `models` list (`models: []`). A reader can take it as "no models"
  or as "every model".
- A `models` entry that `grant.Parse("model", ...)` refuses, such as an
  empty or blank entry. The error names the entry, for example
  `settings.models[1]`.

### Order rules

Configuration load applies these rules to the `auth` list. `-validate`
reports the same errors. With `-config-dir`, the files join in name order,
and the rules apply to the joined list.

| Rule | Error |
|---|---|
| `uiAuth` comes below every hook except `anonymous`. | `auth[1] (apiKeys): must come before uiAuth; put every key hook above uiAuth` |
| `anonymous` comes below `uiAuth`. | `auth[0] (anonymous): must come after uiAuth; ...` |
| `allow` cannot be in a list with `uiAuth`. | `auth[0] (uiAuth): cannot be used with allow; ...` |
| The list holds at most one `uiAuth`. | `auth[2] (uiAuth): only one uiAuth hook is allowed, ...` |
| `uiAuth` cannot be used with `tailcat.admin: true`. | `auth[0] (uiAuth): cannot be used with tailcat.admin: true` |

Each order error names the first hook that breaks the rule. The other
errors name a `uiAuth` hook. A valid list
therefore has this form: key hooks, then `uiAuth`, then zero or more
`anonymous` hooks. The first rule does not name `allow`. A list with
`uiAuth` and `allow` gets the `allow` error.

The first rule follows the practice of an ordered rulebase, such as a list
of firewall rules: the most specific rules come first, and the broadest
rule comes last. The user's own key hooks judge the keys that the user
defines, before `uiAuth` runs. The key hooks and `uiAuth` read the same
key from a request. A key hook allows only its own keys, and `uiAuth`
allows only an open token. So the first rule changes no result. It makes
each configuration read in one way.

The second rule exists because the first hook that allows a request wins.
Above `uiAuth`, `anonymous` takes every keyless request. The UI then gets
only the grants of `anonymous`, and `uiAuth` never reads the realtime token
cookie.

`docs/config-schema.json` refuses `uiAuth` with `allow` in one file. A
draft-07 schema cannot compare the positions of two items in a list. So
only configuration load applies the order rules.

### Upgrade

A configuration that puts `uiAuth` above a key hook does not load. Move
each key hook above `uiAuth`. The fork has no `-listen-ui` flag. A
configuration for one port puts `uiAuth` in the `auth` list, as in the
example above.

## How uiAuth decides

`hookUIAuth.Auth` in `internal/auth/hook_uiauth.go` judges one credential
per request:

```go
func (h *hookUIAuth) Auth(r *http.Request, id *Identity) (Decision, error) {
	if key, bearer := readableKey(r); key != "" {
		if bearer {
			if tok, ok := h.take(key); ok {
				return h.allowToken(r, id, tok), nil
			}
		}
		return Deny, nil
	}
	if r.URL.Path == UIRealtimePath {
		for _, c := range r.CookiesNamed(UITokenCookie) {
			if tok, ok := h.take(c.Value); ok {
				if !swaputil.SameOriginUIRequest(r) {
					return Deny, nil
				}
				return h.allowToken(r, id, tok), nil
			}
		}
	}
	if !swaputil.SameOriginUIRequest(r) {
		return Pass, nil
	}
	d, err := h.uiPage.Auth(withoutKeyHeaders(r), id) // upstream's anonymous code
	if d == Allow {
		id.SetCredential(CredentialUI)
	}
	return d, err
}
```

`readableKey` is a short helper. It reads the key as
`swaputil.ExtractAPIKeyWithSource` does, and it reports whether the key is
a Bearer value. That function reads `Authorization` before `X-API-Key`.

### Step 1: the key rule

If the request has a readable key, `uiAuth` decides on the key alone:

1. If the `Authorization` header holds a Bearer value, the hook looks it
   up as a token. If the value is an open token, the token step decides.
   The hook ignores any `X-API-Key` header beside the token.
2. Any other readable key gets `Deny`. The next hook runs. With no hook
   that accepts the key, the answer is a 401.

Reason: a wrong key is an error, and the safe answer is a refusal. A
request with a wrong key never gets the grants of the UI page. This also
follows the comment on upstream's `anonymous` hook: the hook refuses a
wrong key, and the key does not quietly get the anonymous grants.

| Request | Decision of `uiAuth` |
|---|---|
| `Authorization: Bearer <open token>` | Token step |
| `Authorization: Bearer <open token>` and `X-API-Key: <value>` | Token step. The hook ignores `X-API-Key`. |
| `Authorization: Bearer <other value>` | `Deny` |
| `Authorization: Basic` with a password, also a token as the password | `Deny`. The hook does not look up a Basic password, so a token stays open. |
| `X-API-Key: <value>` | `Deny` |

### Step 2: the token step

`take` removes the token from the table and returns it. `allowToken` then
needs two things: the token is not expired, and the method and the escaped
path of the request are equal to those of the token. With both, the hook
allows the request. Otherwise it returns `Deny`. The token is gone in both
cases. So any request that presents an open token uses it up, also a
request that the token step refuses. The hook ignores the token cookie on
a request with a Bearer token.

### Step 3: the realtime token cookie

The token cookie `llama-swap-ui-token` is a credential only while it holds
an open token. The hook ignores any other value in that cookie. A spent
cookie, or a cookie that another site on the same domain planted, changes
nothing. Only the realtime WebSocket uses the cookie, so the hook reads it
only on the path `/v1/realtime` (`UIRealtimePath`). On every other route,
the cookie has no effect and its token stays open.

For a realtime request with no readable key and an open token in the
cookie, `take` removes the token first. Then the same-origin test runs. A
request from the UI page goes to the token step. A request that fails the
test gets `Deny`, so the answer is a 401. The token is gone in both cases.

### Step 4: the same-origin test

A keyless request without an open token cookie that fails the same-origin
test gets `Pass`. `uiAuth` does not call the anonymous code for it. The
next hook runs, for example an `anonymous` hook below `uiAuth`.

### Step 5: the UI page part

A request from the UI page with no open token cookie goes to upstream's
`anonymous` code. The hook gives that code a copy of the request without
its key headers. If the anonymous code allows, `uiAuth` sets
`CredentialUI`.

#### The anonymous code

`newHookUIAuth` builds one `anonymous` hook with upstream's constructor
`newHookAnonymous`. It passes a `*config.AuthAnonymousSettings` with a
fixed grant list:

| Configuration | Grants in the list |
|---|---|
| Always | `operator`, `allowHeaderFlag: no-capture` |
| `upstreamApps: true` | Also `upstream`, and one `model` grant for each `models` pattern |

The hook keeps the result as an `authorizer` value, the interface that
every hook implements. `uiAuth` does not use a struct literal. If upstream
changes how `anonymous` decides, `uiAuth` uses the changed code with no
fork change. If upstream changes the constructor, the fork does not compile
until someone fixes the call, so a rebase shows the change.

Reason: the fork keeps no second copy of "allow a keyless request with
these grants". The grant list is fixed, so a user cannot give `inference`
to requests whose browser headers a client can fake.

#### The header step

Upstream's `anonymous` returns `Pass` for every request that has an
`Authorization` or `X-API-Key` header, also an empty one. Its comment gives
the reason:

```go
// Presence, not value: a client whose key variable is unset sends an empty
// header, and Get would also miss a second value after an empty one.
```

`uiAuth` departs from that rule for requests from the UI page only. The
function `withoutKeyHeaders` makes a shallow copy of the request with a
copy of its headers. It removes `Authorization` and `X-API-Key` from the
copy. The anonymous code judges the copy. The real request keeps its
headers, so llama-swap sends them on as usual.

Only a header that holds no readable key reaches this step, because step 1
takes every readable key. Examples are an empty `Authorization`, `Bearer`
with no value, another scheme such as `Negotiate`, and an empty
`X-API-Key`.

Reason: a login proxy can add such a header to every request, and the UI
must keep working behind it. The departure gives nothing extra. A client
that fakes the browser headers gets `operator` with no header too.

### Grants of an allowed request

| Case | Credential kind | Grants |
|---|---|---|
| Request from the UI page | `CredentialUI` | `operator` and `allowHeaderFlag: no-capture`. With `upstreamApps: true`, also `upstream` and the `models` patterns. |
| Token for an inference route | `CredentialUIToken` | `inference`, the `models` patterns and `allowHeaderFlag: no-capture` |
| Token for `GET /upstream/<model>/` | `CredentialUIToken` | `upstream`, the `models` patterns and `allowHeaderFlag: no-capture` |

The grants sort the routes, so the hook holds no list of routes. A request
from the UI page to `/v1/chat/completions` without a token gets a 403,
because `operator` does not cover inference.

The `allowHeaderFlag: no-capture` grant lets Incognito work. Incognito is a
switch in the UI under `Settings > Privacy`. With Incognito on, the UI
sends `X-Llama-Swap-No-Capture` on each model request, and the server
stores no capture of the request. The hook gives no other header flag,
because the UI sends no other flag.

The hook does not use the `X-Llama-Swap-UI` header that the UI sends. Any
client can set it, and links to the upstream app pages cannot send it.

### The same-origin test in detail

`SameOriginUIRequest` lives in `internal/swaputil`, because the hook in
`internal/auth` cannot import `internal/server`. The session cookie code
uses it from there too. `isCrossSiteBasicAuth` keeps its own test for
Basic credentials. That test accepts a request with no browser headers.
The hook needs the stricter test, which refuses such a request.

If the browser sends no `Sec-Fetch-Site`, for example on a plain-HTTP
origin, the test reads `Host`. The proxy must pass the original `Host`
header. Traefik and most proxies do this by default.

A request that one llama-swap sends to a peer llama-swap has no browser
headers, because the peer hop removes them. It therefore fails the test on
the peer.

## Tokens

A token lets one Playground, Help or Load request pass the access test of
one model route.

### Making a token

1. The UI sends `POST /api/ui/token` with the method and path of the
   request that it sends next, and its mount prefix. The prefix is the
   value that `apiUrl` puts in front of each request. It is empty without a
   prefix. Example body:
   `{"method": "POST", "path": "/v1/chat/completions", "prefix": "/llama-swap"}`.
2. The route needs `operator`. It also asks `canMintUIToken(r)` in
   `internal/server/authgrants.go`. That function is true only for
   `CredentialUI`. So an API key with only `operator` cannot make tokens to
   get inference. A refused request gets a 403.
3. The route parses the path with `url.ParseRequestURI`. It finds the route
   with `mux.Handler` and the grant of the route in the route table. It
   accepts a path with the `inference` grant. It also accepts
   `GET /upstream/<model>/` for the Load button. For that path,
   `swaputil.FindModelInPath` finds the model in the decoded path, and the
   rest of the path must be `/`.
   - A malformed body gets a 400. So does a path that is not a rooted path,
     or that has a query string, a scheme or a host.
   - A prefix that is not empty must be a clean rooted path. It starts with
     `/`, does not end with `/`, `path.Clean` leaves it unchanged, and it
     holds no `..`. It cannot hold a query, a fragment, a scheme, a host, a
     space, a control character, a non-ASCII byte, `;` or `\`. Any other
     prefix gets a 400. A missing prefix is empty.
   - A path that the route does not accept gets a 403. This includes a path
     that is not clean, such as `/v1/../v1/models`. For such a path,
     `mux.Handler` returns the pattern of the path that it redirects to.
4. The server makes 32 random bytes. It returns them base64url-encoded:
   `{"token": "...", "expiresIn": 120}`.
5. For `GET /v1/realtime`, the route also sets the token as the cookie
   `llama-swap-ui-token`. The cookie is `HttpOnly` and `SameSite=Strict`,
   with `Max-Age=120`. Its path is the prefix from the request plus
   `/v1/realtime`. So it is `/v1/realtime` with no prefix, and never `/`.
   The cookie is `Secure` over HTTPS. `Secure` comes from
   `uiSessionCookieFor`, the code that the session cookie uses.
6. The server adds the route only for a configuration with a `uiAuth` hook.
   Upstream adds `/api/mcp` only for a configuration with the help agent
   on, and this route follows the same practice. `TestServer_RouteAccess`
   lists the route.

### Binding

A token is bound to one method and one path:

- The UI sends the path in the form that the browser sends it. It takes
  the path that it gives to `apiFetch`, before `apiUrl` adds a mount
  prefix. It runs the path through `new URL(path, location.origin).pathname`.
  This encodes spaces and other characters as the browser does, and it
  drops the query string. A proxy that strips a mount prefix removes it
  before llama-swap, so the paths match.
- The route stores `EscapedPath()` of the parsed path.
- The hook compares the method of the token with `r.Method`, and its path
  with `r.URL.EscapedPath()`. Both must match exactly.
- Exact binding keeps a Load token from opening any other upstream path. It
  also keeps an inference token to the one route that the UI asked for.
- `loadModel` in `ui/src/stores/api.ts` encodes each `/`-separated part of
  the model ID with `encodeURIComponent`. A `/` in the ID stays a path
  separator, as in upstream. A space becomes `%20`.
- A token is not bound to one model. The `model` grant matches the model ID
  after aliases, profiles and selectors resolve it, and that happens after
  auth. So a token carries the `models` patterns.

### Token rules

- A token works once. `take` finds and deletes it under one lock. Two
  requests with one token at the same time cannot both pass.
- Any request that presents an open token uses it up. `take` deletes the
  token before the token step checks it. A request on the wrong path, with
  the wrong method or from another site therefore spends the token too.
- If a request sends a token as a Basic password or in `X-API-Key`, the
  token stays open. The same is true for a token in the cookie beside a
  readable key, or in the cookie on a route other than `/v1/realtime`. The
  UI never sends a token in these ways, so the hook does not look for one
  there.
- A token expires 120 seconds after the server makes it. The auth step runs
  before the model handler, so a slow model load does not count.
- A token has no prefix and no other mark. It looks like any random key.
- The server makes 32 random bytes with `crypto/rand` and encodes them as
  base64url. The table keeps one entry per open token: the SHA-256 digest,
  the method, the path, the access grant and the expiry. It never stores
  the token.
- `take` hashes the presented value once. It compares that digest with the
  digest of every open token with `crypto/subtle.ConstantTimeCompare`, and
  it does not stop at the first match. The table holds 256 tokens at most,
  so this loop is short. `authFile` compares its key digests in the same
  way.
- The table holds at most 256 open tokens. Each new token and each lookup
  first remove the expired tokens, under the same lock. If the table is
  still full, the route answers 429 with `Retry-After: 1`. The UI shows the
  error as it shows any failed request.
- The tokens live in the hook. A configuration reload builds new hooks, so
  open tokens stop working. The UI retry covers this.
- Two realtime tabs share one cookie name. A second token replaces the
  first cookie. The realtime page then tries once more, as "Realtime"
  describes.
- The server does not clear a spent token cookie. The cookie expires after
  120 seconds. The hook ignores it, because it holds no open token.

### Token logs and the in-flight list

The token route logs each new token at debug level with the method and the
path only:

```text
ui token made for POST /v1/chat/completions
```

The log line holds no part of the token. A token has no name.

A token request has an empty subject. Reason: upstream's `keyName` grant
condition matches the subject, and upstream's guide uses `keyName(*)` to
mean "a request that used a key". With a subject, such a rule also gives
its grants to every token. For example, a rule that gives a wider `model`
grant to `keyName(*)` then lets a token use models outside `models`. The
matcher returns no match for an empty subject, as "Grant hooks" shows. The
hooks `apiKeys`, `allow` and `anonymous` also set no subject.

`inflightTracker.Add` in `internal/server/inflight.go` adds the metadata
entry `client: llama-swap UI` to a token request. It reads the credential
kind, `CredentialUIToken`, for this. For a request with this entry, the
User Agent column of the in-flight table on the Activity page shows the
text `llama-swap UI`. For every other request, the column shows the
`User-Agent` header, as in upstream. The table has the same columns as
upstream's table. The function `inflightUserAgent` in
`ui/src/lib/inflight.ts` chooses the text.

The in-flight ID comes from the counter `nextID` in `inflightTracker.Add`.
`CreateInflightMiddleware` calls it after auth. The token comes from an
earlier request, so no request ID exists at the time the server makes the
token. The request that a token opens spends it at the start, so
it opens exactly one request.

## Outside the hook

A hook can only return a decision. These parts of the design therefore sit
in `internal/server`, as upstream's rules say for a browser flow.

### routes()

`routes()` in `internal/server/server.go` calls `auth.UITokens(s.authHooks)`.
This function finds the `uiAuth` hook through the unexported `namedHook`
wrapper. With a result that is not nil, `routes()` does three things:

1. It builds the auth middleware with `runAuthChain` and `acceptSession`
   false.
2. It adds `POST /api/ui/token` with the `operator` grant.
3. It gives the token table to the session route, which then answers the
   key sign-in with 404 and sends the mode header.

### Session cookie and forwarding

With a `uiAuth` hook in the configuration, the auth middleware changes in
three ways:

1. `runAuthChain` runs with `acceptSession` false. The server removes the
   `llama-swap-ui-session` cookie without reading it. A cookie from an
   earlier sign-in therefore cannot turn the hook off.
2. `POST /api/ui/session` answers 404, because the key sign-in is off.
3. `uiSessions.authRequests` removes the whole `Cookie` header from the copy
   that the handler sees. The hooks see the token cookie on their copy.
   With the hook, the function makes two copies for every request that has
   a `Cookie` header. The proxy's login cookie then never reaches a model
   server, a peer or an upstream app.

After a hook allows a request with `CredentialUIToken`, `runAuthChain` also
removes `Authorization` from the copy that the handler sees. It does this
after the grant hooks run. Captures already redact `Authorization` and
`Cookie`.

The token is a llama-swap credential. A model server or a peer must not get
it. The peer hop removes `Authorization`, but not for a peer with
`enablePassthroughAuth: true`. A local model server gets `Authorization`
unless the model sets `disablePassthroughAuth`. So the removal of the token
stays in the middleware.

The middleware removes only `Cookie` and the token's `Authorization`. The login proxy
adds identity headers, such as `Remote-User`, `Cf-Access-Jwt-Assertion` or
`X-Forwarded-Access-Token`. These reach local model servers, peers and
upstream apps, as in upstream. Captures record them too. An admin who does
not want model servers to see them removes them in the proxy.

Upstream apps that depend on their own cookies do not work with the hook in
the configuration. The user guide says so next to `upstreamApps`.

### The session route

With the hook, the session probe does not read the session cookie. It
never sends `X-Llama-Swap-Session` and never renews a cookie. The UI then
shows no sign-out button and never renews a session.
`DELETE /api/ui/session` works as it does without the hook. It expires a
cookie that the server ignores. No session ends a stream, because no
request carries a session.

Every response to `GET /api/ui/session` carries the mode header
`X-Llama-Swap-UI-Auth: none`, also a 401 or a 403. So the UI knows the
mode after a failed probe too.

### Tailcat

Configuration load refuses a `uiAuth` hook together with
`tailcat.admin: true`. A Tailcat client does not go through the login
proxy, so it must not get `operator` from fake browser headers.

Without `tailcat.admin`, the Tailcat listener passes only the model routes,
`/health` and the model lists. A keyless request with fake browser headers
gets `operator`, so the model routes answer 403. It cannot reach the token
route. All listeners keep one hook chain. A grant hook can change this, as
the next section shows.

### Grant hooks

Grant hooks also run for `CredentialUI` and `CredentialUIToken` requests.
They add their grants to the UI's requests and to tokens, as they do for
any request that the chain allows. llama-swap does not limit these grants.
The person who writes a grant rule chooses who gets it.

- A keyless request with fake browser headers counts as a request from the
  UI page. It gets the grants of each matching grant hook, as an
  `anonymous` request does.
- A `keyName` condition never matches a request from the UI page or a
  token request, because both have an empty subject.
- Behind a proxy, `sourceIP` sees the address of the proxy.

Tailcat example: this grant hook gives `inference` to every Tailcat client.

```yaml
grants:
  - use: tailcatNode
    settings:
      nodes: ["*"]
    grants: [inference, {model: small-model}]
```

With `uiAuth`, a Tailcat client without a key sends fake browser headers.
`uiAuth` allows it with `operator`, and the grant hook adds `inference` and
the `model` grant. The client then reaches the model routes with no key and
no token. Without `uiAuth`, the chain needs `anonymous` to let such a
client in. The user guide shows this example.

## UI behavior

### Mode detection

The UI sends a session probe at startup. With the mode header in the
response, the UI turns on its token logic. The UI stores the mode of each
response. Without the header, the UI works as upstream's UI does.

### apiFetch

The token logic lives in `apiFetch` in `ui/src/lib/uiAuth.ts`. No call site
changes.

1. Without the mode header, `apiFetch` works as upstream's `apiFetch` does.
2. In `none` mode, `apiFetch` adds a leading `/` to the path and drops the
   query string. For a result that starts with `/v1/`, `/sdapi/` or
   `/upstream/`, it gets a token first. It uses `init.method`, or `GET`.
3. It then adds `Authorization: Bearer <token>` and sends the request.
4. If the token route fails, `apiFetch` returns that response to the
   caller. The caller shows it as any failed request. Two failures do more,
   as "Expired proxy login" describes. A 404 starts a session probe. An
   answer without a token reloads the page and returns a 401.
5. If the server answers 401, `apiFetch` gets a new token and sends the
   request once more. This retry runs before `recheckSession` on a 401 or
   a 403. If the retry also fails, `recheckSession` runs. Reason: a browser
   can hold a request in its queue, for example behind six open HTTP/1.1
   streams on the parallel test page. The token can then expire before the
   request leaves.
6. The retry runs only for a body that the UI can send twice: no body, a
   string, `FormData`, `Blob` or `URLSearchParams`. The UI sends JSON
   strings and `FormData`.
7. If a request with a token still gets a 401, the session probe runs
   first. If the probe fails, the reload path runs, as "Expired proxy
   login" describes. If the probe answers 2xx with the mode header, the
   login is good. `apiFetch` then reads the `WWW-Authenticate` header of
   the 401. With exactly `Bearer realm="llama-swap"`, llama-swap refused
   the token itself. The UI sets the `X-Llama-Swap-UI` header on every
   request, and `runAuthChain` answers a refused request with that header
   with this challenge. `apiFetch` drops this answer and returns a new 401
   response with the refused-token text below. The text holds no token
   details.
8. A 401 with another challenge, or with none, comes from a model server,
   a peer or the login proxy. `apiFetch` returns that response with its
   body unread. A probe that throws or gets a 5xx also keeps the server's
   answer. So does a 403, and a failure of the token route.

The Playground and the Help page show the text of a failed response in
their error, for example
`Chat API error: 401 - llama-swap refused this request. ...`. For the 401
of a model server, they show the text of that server.

The refused-token text:

```text
llama-swap refused this request. A proxy can cause this if it retries requests or adds key headers.
```

The token logic sits in one exported function, `mintUIToken(method, path)`.
`apiFetch` and the realtime page both call it. It returns the token. If the
token route fails, it returns the response of that route. If the token
request throws, it throws the error. It sends the mount prefix from
`mountPrefix()` in `ui/src/lib/apiPath.ts`, the value that `apiUrl` uses.

The prefix list covers every model route that the UI calls: chat, messages,
responses, rerank, speech, voices, transcription, image generation,
`txt2img`, loras, the model list and the Load button.

### Realtime

Browsers cannot set headers on a WebSocket. Before `new WebSocket(url)`,
the realtime page calls `mintUIToken("GET", "/v1/realtime")`. The browser
then sends the token cookie with the WebSocket request. Upstream also uses
a cookie here: the browser attaches the session cookie to the WebSocket
request.

Script in a page cannot read the status of a failed WebSocket handshake.
So if the socket closes before its `open` event, the page makes a new token
and connects once more. If that also fails, the page shows the error. This
logic is `openRealtimeSocket` in `ui/src/lib/realtimeSocket.ts`, so a unit
test can reach it.

Browsers always send `Origin` on a WebSocket handshake. The same-origin
test reads `Sec-Fetch-Site` first, and `Origin` without it. The test
therefore works with both kinds of browser.

### Help page

The Help page calls `/api/mcp`, which needs only `operator`. Its chat calls
go through `apiFetch`. Each step of the agent loop gets its own token.

### Expired proxy login

The proxy's login can end while the UI is open. With the hook, the key
sign-in is off, so the key form cannot help. In place of the key form,
`checkSession` in `ui/src/lib/uiAuth.ts` reloads the page with
`location.reload()`. The browser then goes through the proxy's login again.
In `none` mode, the UI reloads for a session probe with one of these
results:

- a 401 or a 403,
- a network or CORS error, which is how a redirect to a login page on
  another origin looks to `fetch` (the browser must be online, see
  "Offline wait"),
- an opaque or redirected response.

#### The none-mode flag

The login proxy can answer the session probe with its own 401 or 403. That
answer has no mode header. So the UI keeps a flag in memory. A session
probe with the mode header sets the flag. While the flag is set, every 401
or 403 from the session probe takes the reload path, with or without the
header. The flag is not in `sessionStorage`, so a reload clears it. On a
fresh page, a 401 or 403 without the header shows the key form, as it does
without the hook.

A thrown or opaque probe carries no header, so the UI uses the mode from
the last probe. After a reload that mode is gone. A reload stamp from the
last 30 seconds then counts as `none` mode.

#### Loop guard and stuck message

The UI writes the reload time to `sessionStorage`. If a reload happened in
the last 30 seconds, the UI does not reload. It shows the message
`Could not reach the UI after logging in. Your proxy may be misconfigured.`
with a Reload button. If `sessionStorage` does not accept the write, the
guard cannot work. The UI then shows the message and does not reload. The
`proxyLogin` store holds the state. `SessionGate.svelte` shows a spinner
while the page reloads, or the message.

#### Which failures start a session probe

| Failure while the flag is set | Result |
|---|---|
| A 401 or 403 from any route | `apiFetch` starts a session probe, as it does without the hook. For a model route, the token retry runs first. After a good probe, a 401 for a token with the challenge of llama-swap gets the refused-token text. |
| An opaque or redirected response from a UI route | A session probe |
| A thrown request to a UI route | A session probe. The caller gets the original error. |
| A thrown token request in `mintUIToken` | A session probe. `mintUIToken` then throws the original error. |
| A thrown request or a redirect from a model route | No session probe |
| An `AbortError` | No session probe. The caller chose to stop the request. |

A UI route is any path outside `/v1/`, `/sdapi/` and `/upstream/`. A model
route is different, because its request carries a one-use token, and a used
or late token also gets a 401. So `apiFetch` never reloads for a model
route. Two failures at the same time share one session probe.

A login proxy often puts its login page on another subdomain, such as
`auth.example.com`. After the login ends, the proxy redirects each UI
request there. `fetch` follows the redirect, the browser blocks the answer
as a CORS error, and `fetch` throws. This is why a thrown UI request starts
a session probe.

The token route `POST /api/ui/token` is a UI route, and the proxy redirects
it too. The Playground and the realtime page reach the proxy first through
this route. `apiFetch` itself starts no probe for this throw, because the
request that it sends is for a model route.

#### Answers without a token

`mintUIToken` treats a token response that holds no token as a failed
session and takes the reload path. This covers three cases. The first is a
2xx that is not JSON, such as a login page sent as 200 HTML. The second is
JSON without a string `token`. The third is an opaque or redirected
response. `mintUIToken` returns a 401
response to its caller and does not throw. After the reload starts,
`mintUIToken` sends no more requests, and `apiFetch` skips its retry and
its session probe.

If the token route answers 404, a configuration reload removed the hook.
`mintUIToken` then starts a session probe. That probe gets no mode header,
so the UI leaves `none` mode. The flag is set, so a 401 or 403 from the
probe reloads the page once. The fresh page has no flag, and its probe
shows the key form. If the loop guard stops the reload, the Reload button
leads to the key form. A 404 from a model route does not start a probe.

#### One session probe per failure run

The live updates come from two event streams, `/api/events` and
`/api/events/logs`. `connectServerEvents` in `ui/src/lib/serverEvents.ts`
opens each one with `fetch` and reads the body. It does not use
`EventSource`. After a stream fails, the code waits 1 to 5 seconds and
connects again. A failed stream is a thrown `fetch`, an answer that is not
a 2xx event stream, or a body that ends.

While the flag is set, the stream starts one session probe per failure
run, not one per retry. The stream calls `streamFetch`, so `apiFetch` does
not also start a probe for each retry. Without the flag, a stream failure
starts no probe, and a 401 starts one, as in upstream.

The model log view uses the same rule. `streamModelLog` in
`ui/src/stores/modelLogs.ts` opens `/logs/stream/<model>` with
`streamFetch`. Upstream's loop there retries a thrown request, a 5xx, a 408
or a 429 after a wait of 1 to 5 seconds. While the flag is set, the first
failed attempt of a failure run starts one session probe. The next open
stream ends the run. A redirected or opaque response counts as a failed
attempt, because the login proxy sent it. A 401 or a 403 stops the loop, as
in upstream, so it starts its own probe first. Without the flag,
`streamFetch` works as `apiFetch` does, and the loop starts no probe.

`streamFetch` is `apiFetch` for the event streams and the model log view.
While the flag is set, it starts no session probe, because the caller
starts one per failure run.

#### Offline wait

A network drop or a laptop that wakes from sleep also makes requests throw.
The session probe then throws too, and a reload shows the error page of the
browser. So while the flag is set, a session probe that throws while
`navigator.onLine` is false does not reload. It also does not write the
reload stamp. In place of the reload, the UI waits once for the window
`online` event and then sends the session probe again. If that probe fails,
the page reloads as usual. Only one `online` listener waits at a time.

A 401, a 403 and a redirect reload, online or not. A blocked cross-origin
redirect throws while the browser is online, so that case reloads. A fresh
page without the flag shows the loop guard message.

## Other routes

| Routes | Behavior with `uiAuth` |
|---|---|
| `/logs`, `/logs/stream`, `/metrics`, `GET /unload`, `/running` | Non-browser clients need a key with `operator`, as in upstream. |
| `/upstream/`, `/comfyui/`, `/audiocpp/` pages | Off by default. `upstreamApps: true` opens them to anyone who passes the proxy. |
| `/api/mcp` from MCP clients outside the UI | As in upstream. They need a key with `operator`. |
| Public routes | No change. |
| `POST /api/ui/session` | 404. The key sign-in is off. |

## Proxy requirements

The admin must make sure that:

- Only the login proxy can reach llama-swap. This includes every published
  port, and browsers on the local network. Without this rule, DNS rebinding
  gives a web page `operator`, because the hook does not read `Host`.
- A proxy route that skips the login covers only model paths, such as `/v1/`
  and `/sdapi/`, or requires a key. A route that skips the login for `/api/`
  gives `operator` to anyone.
- With `upstreamApps: true`, a proxy route that skips the login does not
  cover `/upstream/`, `/comfyui/` or `/audiocpp/`. Keyless requests on those
  paths get model access without a token.
- The proxy passes `Authorization` and `X-API-Key` from the browser
  unchanged. It adds no readable key of its own. A proxy that logs users in
  with HTTP Basic, or that adds a Bearer value, does not work with `uiAuth`.
  A header with no readable key, such as `Authorization: Negotiate ...`,
  does no harm.
- The proxy does not send a request again after llama-swap received it.
  The first copy uses up the token.
- The proxy does not rewrite the path, except to remove a mount prefix. A
  token works only for the path that the UI asked for.
- The proxy passes the original `Host` header.

llama-swap cannot enforce these rules. The user guide says so.

### Reference setup

The design uses this Traefik setup to walk through each case. It runs one
llama-swap port, 8080:

- Router A: ``PathPrefix(`/v1/`) && HeaderRegexp(`Authorization`, `^Bearer sk-`)``,
  priority 100, no login, to port 8080. API keys start with `sk-`.
- Router B: all other requests for the host, priority 99, through the login
  middleware, to port 8080.

The `auth` list is `apiKeys` with `sk-good`, then `uiAuth`.

1. A user opens `/ui/`. Router B sends the request through the login. The
   static files are public.
2. The UI calls `/api/*`. The calls are keyless and same-origin. `apiKeys`
   returns `Pass`, `uiAuth` gives `operator`, and no sign-in form appears.
3. The user sends a chat. The UI gets a token through router B. It then
   sends `/v1/chat/completions` with the token. A token is random, so it
   can start with `sk-`, and router A can take the request. Either router
   works, because the hook accepts the token without the login. Only router
   B can make a token, because the token route is under `/api/`.
4. An API client sends `Bearer sk-good` through router A. `apiKeys` allows
   it, and `uiAuth` does not run. `Bearer sk-wrong` gets `Deny` from
   `apiKeys` and from `uiAuth`, so it gets a 401.
5. A user without a login gets the proxy's login page for every request
   without `Bearer sk-`.
6. Another site sends a request from a browser that passed the login. The
   request is cross-site, so `uiAuth` returns `Pass`, and the request gets a
   401. That site cannot make tokens or call `/unload`.
7. A client sends `Bearer sk-x` with fake browser headers to `/api/version`
   through router B. It needs a login first. Router A does not take it,
   because the path is not under `/v1/`.

## Code map

### Fork components

| Component | What it does | Upstream code it reuses | Reason |
|---|---|---|---|
| `uiAuth` hook (`hook_uiauth.go`) | Lets requests from the UI page in with fixed grants. | `newHookAnonymous` and `hookAnonymous.Auth` | A login proxy logs users in, and llama-swap cannot see that login. Fixed grants stop a user from giving `inference` to requests that a client can fake. |
| Key rule (`readableKey`) | Sends an open Bearer token to the token step and refuses every other readable key. | `swaputil.ExtractAPIKeyWithSource` | Tokens arrive in `Authorization`. A wrong key gets a 401, which is the safe answer. |
| Header step (`withoutKeyHeaders`) | Gives the anonymous code a copy of the request without key headers. | none | The anonymous code passes every request with a key header. A login proxy can add its own header, and the UI must keep working. |
| Same-origin test (`swaputil.SameOriginUIRequest`) | Accepts only requests from the UI's own page. | The session cookie test of upstream | Another web page in a browser cannot fake `Sec-Fetch-Site`. |
| One-use tokens | Let one Playground, Help or Load request reach one model route. | none | The browser sends these requests to the model routes itself. A grant for the UI page lets any client with fake browser headers reach the models. A token comes only from the token route, which needs the login. |
| Token limits | One use, any request that presents the token spends it, 120 seconds, one method and path, 256 open tokens at most. | none | A leaked token is worth one request at most. The limit on open tokens stops a client in a loop from filling memory. |
| Constant-time lookup (`take`) | Compares the token digest with every open token. | The digest practice of `authFile`, `crypto/subtle` | Upstream's rule for secret comparison. |
| Token route (`ui_token.go`) | Makes tokens with `POST /api/ui/token`. | `routeTable`, `mux.Handler`, `swaputil.FindModelInPath` | A hook cannot add a route or write a response. |
| `canMintUIToken` (`authgrants.go`) | Answers whether a request can make a token. | The `can...` pattern | Upstream asks each access question through a `can...` function. |
| Token log line (`ui_token.go`) | Logs each new token at debug level with the method and the path. | `ProxyLogs.Debugf` | The admin can follow the UI's model requests. The line holds no part of the token. |
| Empty subject | Keeps `keyName` conditions off tokens. | `keyNameMatcher` | `keyName(*)` means "a request that used a key". |
| Realtime cookie | Carries a token to the realtime WebSocket. | `uiSessionCookieFor` | A browser cannot set an `Authorization` header on a WebSocket. |
| Credential kinds (`identity.go`) | Mark a request as a UI page request or a token request. | `Credential` | Other code must tell these requests from key requests. It removes the token header and labels the in-flight entry. |
| Token header removal (`runAuthChain`) | Removes the token's `Authorization` before llama-swap sends the request on. | none | The token is a llama-swap credential. A local model server or a peer with `enablePassthroughAuth` must not get it. |
| Session changes (`ui_auth.go`) | Ignore the session cookie, stop renewal, answer the sign-in with 404 and send the mode header. | `uiSessions` | The proxy owns the login. A second login path confuses users. The UI needs the mode header to reload in place of the key form. |
| Order rules (`validateAuthHooks`) | Refuse `uiAuth` above a key hook, `anonymous` above `uiAuth`, and `uiAuth` with `allow` or `tailcat.admin`. | The structure of `validateAuthHooks` | The list reads from the most specific hook to the broadest. Above `uiAuth`, `anonymous` takes the UI's requests. `allow` opens the model routes that the tokens keep closed. |
| `models` parsing (`Validate`) | Parses each pattern at configuration load. | `grant.Parse` | Upstream reports each error that needs no I/O at configuration load. |
| In-flight label (`inflight.go`, `inflight.ts`) | Adds `client: llama-swap UI` to the metadata of a token request. The User Agent column of the in-flight table then shows `llama-swap UI`. | `inflightTracker.Add`, `requestHeader` | The admin sees which requests the UI opened with a token. A token request has no subject to show. |
| Refused-token text (`uiAuth.ts`) | Replaces the 401 of llama-swap for a token with a short text after a good session probe. Every other 401 stays as it is. | `apiFetch`, `recheckSession` | The user sees why the Playground or the Help page failed, with no token details. |
| UI tokens (`uiAuth.ts`) | The Playground, Help and the Load button get a token before each model request. | `apiFetch` | The model routes need a token with `uiAuth`. |
| Proxy logout reload | Reloads the page after a request shows that the proxy login ended. | `checkSession` | A browser blocks a login redirect to another domain on a background request. Only a page load reaches the login page. |
| Loop guard and stuck message | Stops a second reload within 30 seconds and shows a message. | none | A failure that is not a logout must not cause a reload loop. |
| Offline wait | Waits for the network before a new session probe. | none | A reload while offline replaces the page with the error page of the browser. |
| One probe per failure run | Starts one session probe for each failure run. | The retry loops of `serverEvents.ts` and `modelLogs.ts` | Live connections retry every few seconds. A probe for each retry sends too many requests. |

### Upstream components that the feature reuses

| Upstream component | Use in the design |
|---|---|
| `newHookAnonymous`, `hookAnonymous.Auth` | The UI page part of `uiAuth` |
| `config.AuthAnonymousSettings`, `grant.List` | The fixed grant list |
| `grant.Parse` | The `models` patterns |
| `runAuthChain` (upstream's `CreateAuthMiddleware`) | Runs `uiAuth` as any other hook |
| `routeTable`, `s.routeAccess` | The access grant of each route, also for the token route |
| `uiSessions`, `uiSessionCookieFor` | The session route and the cookie attributes |
| `swaputil.ExtractAPIKeyWithSource` | Reads the readable key |
| `StripAuthHeaders`, `StripBrowserRequestHeaders` | The peer hop |
| `keyNameMatcher` | Refuses an empty subject |
| `inflightTracker` | The in-flight list |

### Hook steps

The hook follows "Adding a hook" in `auth-system.md`:

1. `internal/config/auth.go`: `AuthHookUIAuth`, `AuthUIAuthSettings` with
   `Validate()`, and one line in `authHookSettings`.
2. `internal/auth/hook_uiauth.go`: the hook, its anonymous hook and its
   token table.
3. `internal/auth/auth.go`: one line in `constructors`.
4. `docs/config-schema.json`: the enum value and an `if`/`then` branch.
5. The user guide `docs/kb/guides/api-integration/api-keys-and-auth.md`,
   the commented example in `docs/config.example.yaml`, and tests.

These parts sit outside the hook, because a hook can only return a
decision:

- `internal/auth/identity.go`: `CredentialUI` and `CredentialUIToken`, with
  their `String()` cases.
- `auth.UITokens(hooks)`: finds the `uiAuth` hook through `namedHook`. The
  token route uses it to make tokens and to read the mode. It is an
  exported path into the state of one hook.
- `validateAuthHooks`: the order rules.
- `internal/server/ui_token.go`: the token route.
- `internal/server/authgrants.go`: `canMintUIToken`.
- `internal/server/ui_auth.go`: the mode header, the 404 sign-in and
  `uiSessions.authRequests`.
- `internal/server/auth.go`: the token header removal in `runAuthChain`.
- `internal/server/server.go`: `routes()`.
- `internal/server/inflight.go`: the `client: llama-swap UI` label.
- `internal/swaputil`: `SameOriginUIRequest`.
- `ui/src/lib/uiAuth.ts`, `ui/src/lib/serverEvents.ts`,
  `ui/src/stores/modelLogs.ts`, `ui/src/lib/realtimeSocket.ts`,
  `ui/src/stores/api.ts`, `inflightUserAgent` in `ui/src/lib/inflight.ts`
  and the User Agent column of the in-flight table in
  `ui/src/components/ActivityTable.svelte`: the UI parts.

### Maintainer guidance

The maintainer wrote this on issue 1103 about the hook design in PR 1420:

```text
The new design reduces that risk and reduces maintainer review effort.
It's easier to approve a new auth hook when it only implements the
existing interfaces and users can choose to use them or not.
```

## Departures from upstream rules

| Upstream rule | Departure | Reason |
|---|---|---|
| Build everything in the constructor. | The token table changes at run time, and the token route writes to it. | A one-use token must exist only after the UI asks for it, and it must disappear after one use. `authFile` also keeps run-time state, because it reads its file again on the request path. A configuration reload builds a new table, so no state outlives its hook. |
| `anonymous` refuses an empty key header. | `uiAuth` ignores a key header that holds no readable key, for requests from the UI page only. | A login proxy can add such a header. A client that fakes the browser headers gets the same grants without the header. |

## Design decisions

| Decision | Reason |
|---|---|
| One hook on one port, in place of a second port | The maintainer prefers new auth logic as a hook. A second port adds a listener and a way to pick hook lists, which is not a hook. |
| The UI page part is upstream's `anonymous` code | The fork keeps no second copy of "allow a keyless request with these grants". `uiAuth` follows upstream changes to `anonymous`. |
| Upstream's constructor, not a struct literal | A change to the constructor breaks the fork build, so a rebase shows it. |
| Requests from the UI page get `operator` only | `operator` covers every UI page and no model route. |
| Tokens for model requests | A proxy route that skips the login by path does not open the model routes. See "Threat model". |
| One credential per request | The hook never chooses between two credentials. The key hooks judge every key. |
| A readable key that is not an open token gets `Deny` | A wrong key is an error, and the safe answer is a refusal. |
| An open Bearer token decides, and the hook ignores an `X-API-Key` beside it | The UI sends only the token. A header that a proxy or an extension adds does not stop the Playground. The key hooks read `Authorization` first too. |
| Any request that presents an open token uses it up | `take` deletes the token before the check. One rule covers every token, and a token never gets a second try. |
| Two places for a token: a Bearer value, or the cookie of a keyless `/v1/realtime` request | The UI sends a token only in these two ways. |
| `uiAuth` ignores headers with no readable key for requests from the UI page | A login proxy can add such a header. |
| `uiAuth` below every key hook | An ordered rulebase reads from the most specific rule to the broadest. The user's own key hooks judge the keys that the user defines. The rule changes no result. |
| `anonymous` below `uiAuth` | Above `uiAuth`, `anonymous` takes every keyless request. The UI then gets only its grants, and `uiAuth` never reads the realtime token cookie. Below `uiAuth`, `anonymous` gets only the requests that `uiAuth` passes on. |
| No `allow` with `uiAuth` | `allow` opens the model routes to keyless requests, which the tokens keep closed. |
| Token in `Authorization`, with no prefix | It travels as any API key does, and captures already redact the header. A prefix gives an attacker a way to tell tokens from keys. The cost: a proxy that logs users in with HTTP Basic does not work. |
| Only a token cookie with an open token is a credential | A spent cookie, or one that another site on the same domain planted, cannot lock the UI out. |
| The cookie lookup before the same-origin test | A cross-site request that presents an open token uses it up and gets a 401. The origin of the request makes no difference. |
| Exact path binding | A Load token cannot open other upstream paths. |
| No encryption of the token | The token holds no secret. It is a random value that the server looks up. Upstream's session cookie holds a real API key, so it needs encryption. |
| One use and 120 seconds | One use limits a stolen token to one request. The expiry covers a browser queue. The UI retries once. |
| Constant-time lookup | Upstream's rule for secret comparison. With 256 tokens at most, the loop is short. |
| 256 open tokens, 429 for a full table | A client in a loop cannot fill memory. |
| Not bound to a request ID | The token comes from an earlier request, so the ID does not exist yet. A one-use token opens exactly one request. |
| Not bound to a model | Model aliases and selectors resolve after auth. `models` limits what a token can use. |
| Empty subject for tokens | A `keyName(*)` rule must not give its grants to tokens. |
| No token names | The debug log line needs only the method and the path. The in-flight list shows `llama-swap UI`. |
| A short text for a refused token after a good session probe | The user sees a cause in place of a bare 401. The text names the proxy causes and holds no token details. |
| The refused-token text only for the challenge `Bearer realm="llama-swap"` | A 401 of a model server or a peer has another cause, and its own text names it. llama-swap sends this challenge with every 401 to a UI request. |
| Cookie only for the realtime WebSocket | Browsers cannot set headers on a WebSocket. One cookie name for all requests breaks parallel requests. The cookie also needs the same-origin test, because `SameSite=Strict` admits other origins on the same site. |
| Cookie path from the prefix in the token request | The `Referer` can be missing or cut by a referrer policy. The UI knows its prefix. A cookie at `/` goes with every request. |
| Session cookie off with the hook | A stale cookie from an earlier sign-in turns the hook off. |
| `uiAuth` refused with `tailcat.admin: true` | Tailcat clients do not go through the login proxy. Refusing the pair keeps one hook chain for every listener. |
| `canMintUIToken` in `authgrants.go` | Upstream asks each access question through a `can...` function in `authgrants.go`. |
| `models` parsed in `Validate` | Configuration load reports a bad pattern, as upstream asks for each error that needs no I/O. |
| Token logic in `apiFetch` | No call site changes, and no new call can miss the token. |
| Upstream app pages off by default | They give model access with no token. The admin turns them on with `upstreamApps`. |
| Script routes unchanged for non-browser clients | They keep upstream's behavior. |
| Grant hooks add grants to UI requests and tokens, and the documents say so | Grant hooks are the admin's own rules, and llama-swap runs them the same way for each allowed request. A special rule for `uiAuth` adds a second way to read a grant hook. The user guide shows the Tailcat example. |
| UI requests and tokens get `allowHeaderFlag: no-capture` | Without the grant, the middleware removes the Incognito header, and Incognito has no effect. The flag gives no access. |
| Reload on a failed session probe in `none` mode | The key sign-in is off, so the key form cannot help. A reload sends the browser through the proxy's login. The 30-second guard stops a loop. |
| Mode header on every session response with the hook | After a failed probe, the UI still needs the mode. Without it, the UI shows the key form. |
| A 401 or 403 without the header reloads after this page saw `none` mode | The login proxy answers with its own 401 or 403, and that answer has no mode header. The flag stays in memory only, so a removed hook leads to the key form after a reload. |
| A redirect or a thrown request from a UI route starts a session probe | A login proxy can redirect any request. A proxy on another subdomain makes a redirected request throw as a CORS error. Model routes are left out, because a used or late token also gets a 401. |
| No reload for a thrown session probe while offline | A reload while offline shows the error page of the browser, and the UI is lost. |
| One session probe per failure run | The streams connect again every 1 to 5 seconds. One probe per failure run finds an ended login without one request per retry. |
| The model log view keeps upstream's retry loop | The loop already retries with its own waits. The probe runs in the failure path of the loop. A flag marks the failure run, because the failure count of the loop does not reset for a stream that opens and then breaks. |
| No reload for a login page sent as 200 | A 200 answer looks like success. The token route is the exception, because its answer must hold a token. |

## Later modes

The `mode` key leaves room for other ways to know the user:

- `mode: headers`: the hook reads user and group headers, only from listed
  proxy addresses, and maps users or groups to grants. Keyless requests
  then get the mapped grants, and tokens carry the model limits of that
  user. All of it fits inside the hook.
- `mode: oidc`: the hook cannot redirect or set cookies. So the login route
  and the callback route live outside the hook. The hook accepts the
  session that the callback sets. Tokens work the same way.
- `mode: password` is not necessary. Without the hook, the UI uses
  upstream's key sign-in.

## What goes wrong

| Symptom | Cause |
|---|---|
| `auth[N] (apiKeys): must come before uiAuth` | A key hook is below `uiAuth`, also across `-config-dir` files. Move it above `uiAuth`. |
| `auth[N] (anonymous): must come after uiAuth` | An `anonymous` hook is above `uiAuth`. Move it below. |
| Anyone gets `operator` | llama-swap is reachable without the proxy. |
| The UI gets 401 on every request | The proxy adds a readable key, such as Basic, or the proxy changes `Host`. |
| The Playground shows `llama-swap refused this request. A proxy can cause this if it retries requests or adds key headers.` | llama-swap refused a token, and the login is good. One of the next two causes applies, or a peer that is itself llama-swap refused the request. |
| The Playground fails, and the proxy log shows a retry | The proxy sent the request again after llama-swap received it. The first copy used up the token, so the second copy got a 401. |
| Every Playground request fails | The proxy rewrites the path. A token works only for the path that the UI asked for. |
| The UI pages work, but the Playground fails | The proxy logs users in with HTTP Basic and removes the header after the login. The token replaces the Basic login in `Authorization`, so the proxy refuses the model requests. |
| An upstream app link returns 403 | `upstreamApps` is false. |
| A keyless request gets more than `operator` | A grant hook matches it. |
| Keyless clients reach a model | An `anonymous` hook below `uiAuth` gives `inference`, or a grant hook gives it. |
| The UI does not reload after the proxy login ends | The proxy sends its login page as a 200 answer. A 200 answer looks like success. |
| The stuck message appears | The UI reloaded less than 30 seconds ago and still gets a login page or a 401 from the session route. |

## Known limits

- The offline wait needs the browser to report that it is offline. After a
  wake from sleep, `navigator.onLine` can be true before the network works.
  A probe that throws then reloads onto the error page of the browser.
- Some login proxies send their login page as a 200 response, with no
  redirect. A UI route or the session probe then looks like a success, and
  the UI does not reload. `mintUIToken` treats such an answer as a failed
  session, because a token response must hold a token.
- No record links a request to the token that opened it. The in-flight
  list shows `llama-swap UI`, and the debug log line of the token route
  shows the method and the path.
- llama-swap sends the `X-Llama-Swap-UI` header on to peers. A peer that is
  itself llama-swap therefore answers a refused request with the same
  challenge, and its 401 also gets the refused-token text.
- A local model server gets the browser headers of a UI request. If the
  `proxy` of a local model is another llama-swap with `uiAuth`, that server
  treats the request as one from its own UI page. The request then gets
  `operator` there.
  The peer hop removes these headers, so a peer does not do this.
- An upstream change to `anonymous` changes `uiAuth` with no fork change.
  `TestAuth_UIAuthPageMatchesAnonymous` cannot show such a change, because
  both sides of the test run the same code. The fork must read upstream
  changes to `hook_anonymous.go` at each rebase.
- Upstream apps that need their own cookies do not work with the hook.
- A proxy that logs users in with HTTP Basic does not work with the hook.
- A proxy that sends a request again after llama-swap received it breaks
  that request, because the first copy uses up the token.
- llama-swap cannot enforce the proxy requirements.

## Tests

### Automated tests

`internal/auth`, `TestAuth_UIAuth...`:

- A request from the UI page is allowed with `operator` and
  `allowHeaderFlag: no-capture` only. A token gets
  `allowHeaderFlag: no-capture` too. Neither gets another header flag or
  `skipCapture`.
- `TestAuth_UIAuthPageMatchesAnonymous` sends the same requests to
  `uiAuth` and to an `anonymous` hook with the fixed grant list. For
  requests from the UI page with no key headers, the decisions and the
  grants are equal. The table covers `upstreamApps` on and off.
- A table for headers that hold no key: an empty `Authorization`, `Bearer`
  with no value, `Authorization: Negotiate abc`, a Basic login without a
  password and an empty `X-API-Key`. Each request from the UI page gets
  `Allow` with `CredentialUI`. The anonymous code gets a copy without key
  headers, and the real request keeps its header.
- A table for readable keys that are not open tokens: Basic, `X-API-Key`
  and a Bearer value that is not a token, from the UI page and from another
  site. Each gets `Deny` and does not reach the anonymous code. A good key
  then gets `Allow` from `apiKeys`.
- A token with an `X-API-Key` beside it, good or wrong, is allowed by the
  token.
- A keyless cross-site request and a keyless request with no browser
  headers get `Pass`, and the anonymous code does not run.
- A token is allowed once. A second use, an expired token, a token with the
  wrong method and a token on the wrong path get `Deny`.
- Any request that presents an open token spends it. A token on the wrong
  path and then on the right path gets `Deny` both times.
- A token cookie on a cross-site request gets `Deny`, and the token is
  gone.
- A token cookie on a route other than `/v1/realtime` is ignored, and the
  token stays open.
- A token cookie that holds no open token is ignored. A request from the UI
  page with it is allowed, and a token in `Authorization` with it is
  allowed.
- Two requests with one token at the same time: exactly one passes.
- An unknown Bearer value gets `Deny`, and the next hook runs.
- The constant-time lookup finds the first, a middle and the last of 256
  open tokens, and takes only that one. It refuses a spent token, an
  unknown value and part of a token.
- Expired tokens leave the table on the next mint or lookup.
- A token that expires after `take` finds it, and before `allowToken`
  reads it, gets `Deny`. The test steps the clock between the two.
- A token sent as the password in `Authorization: Basic` gets `Deny` and
  stays in the table.
- A token is 43 base64url characters. An allowed token request has an
  empty subject.
- A `keyName(*)` grant hook does not match a token request or a request
  from the UI page. It matches a request with a key name.
- `upstreamApps` adds `upstream` and the `models` patterns.
- An unknown mode fails the constructor.

`internal/config`:

- `settings` decode and errors. `Validate` refuses an empty mode, an
  unknown mode and `models: []`. It also refuses an empty or a blank
  pattern, which `grant.Parse` refuses.
- The order rules: `uiAuth` above `apiKeys`, above `authFile`, and above a
  key hook from a second `-config-dir` file are refused, each with the
  index of the first such hook. `apiKeys`, then `uiAuth`, then `anonymous`
  loads.
- Two `uiAuth` hooks, `uiAuth` with `allow`, and `anonymous` above `uiAuth`
  are refused, each also across `-config-dir` files.
- `uiAuth` above `apiKeys` and `allow` gets the `allow` error.
- `-validate` fails for `uiAuth` above a key hook
  (`TestRunValidate_UIAuthBeforeKeyHook`) and for `anonymous` above
  `uiAuth` (`TestRunValidate_UIAuthAfterAnonymous`). It passes for key
  hooks, then `uiAuth`, then `anonymous`.
- `uiAuth` with `tailcat.admin: true` is refused.
- Schema cases in `TestConfig_SchemaChecksAuthHooks`.

`internal/server`:

- A keyless same-origin `/api/version` gets 200. A keyless same-origin
  `/v1/models` gets 403.
- With `apiKeys` above `uiAuth`, a request from the UI page with a wrong key
  gets 401, in `Authorization` and in `X-API-Key`. A good key from the UI
  page gets 200. A header with no key from the UI page gets 200.
- A token with `X-API-Key: sk-x` beside it gets 200.
- A token on the wrong path gets 401, and the same token on the right path
  then gets 401 too.
- `canMintUIToken` is true for `CredentialUI` and false for every other
  credential kind and for a request without an identity.
- The token route refuses an API key with `operator`. It refuses a path
  without the `inference` grant, and an upstream path deeper than
  `/upstream/<model>/`, also one that ends in `/`, such as
  `/upstream/m1/v1/`. With a full token table, it answers 429.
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
  connection. A second handshake with the same cookie gets a 403.
- A cross-site handshake with a valid token cookie gets a 401, and the
  token is gone. A same-origin handshake with that cookie then gets a 403.
- With `upstreamApps: true`, a request from the UI page opens
  `/upstream/<model>/` for a model in `models`, and gets a 403 for another
  model. Model routes answer 403.
- A token for a model outside `models` gets a 403, also for a peer model
  and a Load token.
- After a configuration reload (a new chain), open tokens and the realtime
  cookie do not work.
- `GET /api/ui/session` sends `X-Llama-Swap-UI-Auth: none` with the hook,
  also on a 401. Without the hook it never sends the header, also not on a
  204 with a session cookie.
- A stale `llama-swap-ui-session` cookie with a valid key does not change
  the result of a keyless same-origin request.
- `POST /api/ui/session` returns 404 with the hook.
- A keyless same-origin request to a model route on a Tailcat listener
  without `admin` gets a 403.
- A token request and a keyless same-origin request to
  `/upstream/<model>/` keep `X-Llama-Swap-No-Capture` at the model server,
  and `canSkipCaptures` is true. Without the hook, an `anonymous` request
  with the same headers loses the header.
- The in-flight entry of a token request has the metadata
  `client: llama-swap UI` and nothing else. The entry of a key request has
  no `client` entry.
- `TestServer_RouteAccess` runs without the hook, where
  `POST /api/ui/token` is absent, and with the hook, where it lists it.
- A Load token for a model ID with a space opens `/upstream/<model>/`, and
  so does one for a model ID with `/`, such as `/upstream/org/m2/`.
- The token route logs each new token at debug level with the method and
  the path, and with no part of the token.
- Without the hook, every upstream auth test passes with no change.

Tests whose configuration puts `uiAuth` above a key hook list the key hook
first. Their expected results stay the same.

UI:

- `apiFetch` gets a token only in `none` mode and only for paths under
  `/v1/`, `/sdapi/` or `/upstream/`.
- `apiFetch` matches `v1/chat/completions` without a leading `/`, and a
  path with a query string.
- `apiFetch` retries once on 401 before `recheckSession`, and not for a
  body that the UI cannot send twice.
- After a token gets a 401 with the challenge of llama-swap twice, the
  session probe runs first. If the probe answers 204 with the mode header,
  `apiFetch` returns a 401 with the refused-token text as body and status
  text. The answer holds no token details. The Playground chat call throws
  `Chat API error: 401 - ` and that text. If the probe gets a 401, the
  page reloads and the server's answer stays. If the probe throws, gets a
  502 or has no mode header, the server's answer stays. A 403 from the
  model route and a 401 from the token route keep their answers.
- If the 401 has another challenge, `apiFetch` returns that 401 after a
  good probe, with its body unread. The cases are no challenge, another
  `realm` value, `Basic realm="llama-swap"` and a longer challenge. The
  Playground chat call throws `Chat API error: 401 - ` and the text of the
  model server.
- The User Agent text of an in-flight request with the metadata
  `client: llama-swap UI` is `llama-swap UI`. With another `client` value,
  with other metadata or with none, it is the `User-Agent` header.
- The realtime page makes a new token and connects once more after a socket
  closes before `open`.
- The token request carries the mount prefix, or an empty prefix.
- In `none` mode, a session probe that gets 401 or 403, fails as a network
  error, or gets an opaque or redirected response reloads the page once.
  The key form never opens (`loginRequired` stays false). A second failure
  within 30 seconds shows the message, and so does a page that cannot
  write to `sessionStorage`. Without the hook, none of this happens.
- After this page saw `none` mode, a 401 or 403 without the header from the
  session probe reloads the page. On a fresh page, the same answer shows
  the key form, also after an earlier module instance saw `none` mode.
- After `none` mode, a 401 from a UI route starts a session probe, and a
  401 from that probe reloads. An opaque or redirected response from a UI
  route also starts a probe. Without `none` mode, a redirect does not.
- A 401 from a model request with a token does not reload. A redirect from
  a model route does not start a probe.
- After `none` mode, a thrown request to a UI route starts one session
  probe and throws the original error. A failed probe reloads the page. A
  thrown model request, an `AbortError`, and a thrown request without
  `none` mode start no probe. Two thrown requests at the same time start
  one probe. The loop guard stops a second reload.
- After `none` mode, a thrown token request starts one session probe, and
  a failed probe reloads the page. This works through `apiFetch` and
  through `mintUIToken` for the realtime token. A thrown token request
  without `none` mode and an `AbortError` start no probe.
- After `none` mode, a session probe that throws while `navigator.onLine`
  is false does not reload and writes no reload stamp. It adds one `online`
  listener. After the `online` event, the probe runs again, and a failed
  probe reloads the page. Two offline failures add one listener. After the
  listener runs, a new offline failure adds a new one. A 401, a 403 or a
  redirect reloads while offline. A fresh page with a recent stamp shows
  the loop guard message. In `serverEvents.test.ts`, an offline stream
  failure does not reload, and the `online` event starts the probe again.
- In `serverEvents.test.ts`, after `none` mode, a failure run starts one
  session probe. The test covers a thrown `fetch`, a 502, a 401 and a
  redirect, each over several retries. A stream that opens and drops
  starts a new probe. Without `none` mode, a thrown `fetch` or a 502 starts
  no probe, and a 401 shows the key form.
- In `modelLogsSession.test.ts`, after `none` mode, a failure run of the
  model log starts one session probe. The test covers a thrown `fetch`, a
  502 and a redirect, each over several retries. After a stream opens, a
  new failure starts a new probe, also for a stream that opened after
  earlier failures and then breaks. A 401 starts one probe and stops the
  loop. A failed probe reloads once. Without `none` mode, a thrown `fetch`,
  a 502 or a redirect starts no probe, and a 401 shows the key form.
- The loop guard stops a second reload within 30 seconds, also on a fresh
  page that sees `none` mode again.
- A renewing session probe that runs past its own 10-second deadline does
  not reload, also on a page with a recent reload stamp.
- A token response that is HTML, JSON without a token, or redirected takes
  the reload path and returns a 401 without a throw.
- A 404 from the token route starts a session probe and leaves `none` mode,
  also for the realtime token. In the first case the probe gets a 401, so
  the page reloads once, and the fresh page then shows the key form. A 404
  from a model route does not start a probe.
- `loadModel` keeps `/` in a model ID and encodes a space as `%20`.

No test renders `SessionGate.svelte`. The one Playwright spec covers the
chat message only, so these tests use the stores in `uiAuth.ts`. Each test
loads a new instance of the `uiAuth.ts` module, which stands for a fresh
page.

`make test-dev` must pass.

### Manual tests with curl

Run a dev server with this `auth` list: `apiKeys` with `sk-good`, then
`uiAuth` with `mode: none`. Each row is one request. The headers column
lists only the headers that the request sends.

| Request | Headers | Expected |
|---|---|---|
| `GET /api/version` | none | 401 |
| `GET /api/version` | `Sec-Fetch-Site: same-origin` | 200 |
| `GET /api/version` | `Sec-Fetch-Site: same-origin`, `Authorization: Negotiate abc` | 200 |
| `GET /api/version` | `Sec-Fetch-Site: same-origin`, an empty `X-API-Key` | 200 |
| `GET /api/version` | `Sec-Fetch-Site: same-origin`, `Authorization: Bearer sk-wrong` | 401 |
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
| `POST /v1/chat/completions` | a new token and `X-API-Key: sk-x` | 200 |
| `POST /v1/completions`, then `POST /v1/chat/completions` | one new token made for `/v1/chat/completions` | 401, then 401 |
| `GET /v1/realtime` | a new realtime token cookie, `Sec-Fetch-Site: cross-site` | 401 |
| `GET /api/ui/session` | none | 401 with `X-Llama-Swap-UI-Auth: none` |
| `GET /api/ui/session` | `Sec-Fetch-Site: same-origin` | 204 with `X-Llama-Swap-UI-Auth: none` |
| `POST /api/ui/token` for `GET /v1/realtime`, `"prefix": "/llama-swap"` | `Sec-Fetch-Site: same-origin` | 200, cookie `Path=/llama-swap/v1/realtime` |
| `POST /api/ui/token` for `GET /v1/realtime`, no prefix | `Sec-Fetch-Site: same-origin` | 200, cookie `Path=/v1/realtime` |
| `POST /api/ui/token`, `"prefix": "/a/../b"` | `Sec-Fetch-Site: same-origin` | 400 |

Then remove the hook from the configuration and send the same requests.
Each request without a key gets a 401, and the token route returns 404. The
exception is the keyless `POST /api/ui/session`. Upstream's sign-in route
refuses a sign-in without a Bearer key with a 403 before the hook chain
runs. No response carries `X-Llama-Swap-UI-Auth`.

Then run `-validate` with these lists:

| `auth` list | Expected |
|---|---|
| `uiAuth`, then `apiKeys` | Fails with `must come before uiAuth` |
| `anonymous`, then `uiAuth` | Fails with `must come after uiAuth` |
| `uiAuth`, then `allow` | Fails with `cannot be used with allow` |
| `apiKeys`, then `uiAuth`, then `anonymous` | Passes |

### Manual tests in a browser

Run the same server behind a login proxy:

1. Open `/ui/`. The proxy asks for a login. Then the UI loads with no
   sign-in form.
2. Send a chat on the Playground. The reply streams.
3. Send several chats at once on the parallel test page. Each one works.
4. Ask a question on the Help page. The agent calls its tools and answers.
5. Use the speech, transcription, image and realtime pages. Each one works.
6. Push Load on the Models page. The model loads.
7. Open an upstream app link. It returns 403. Set `upstreamApps: true`, and
   the app opens.
8. Open the in-flight list during a chat. The User Agent column of the
   request shows `llama-swap UI`. Send a request with an API key. Its User
   Agent column shows the user agent of the client. With
   `logLevel: debug`, the llama-swap log shows
   `ui token made for POST /v1/chat/completions`.
9. Log out of the proxy in another tab, then use the UI. The page reloads
   and the proxy asks for a login. No key form appears.
10. Set the proxy to answer a request without a login with its own 401 or
    403, not a redirect. Do step 9 again. The page reloads, and no key form
    appears.
11. Set the proxy to redirect to a login page on the same origin. Log out
    in another tab, then open the Activity page. The UI sends a session
    probe and reloads.
12. Open the UI. Then set the proxy to let `/ui/` through, but to redirect
    `/api/` to a login page on the same origin. Open the Activity page. The
    page reloads once. Then it shows the message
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
    offline mode in the developer tools of the browser. Open the Models
    page and wait 10 seconds. The page does not reload, and no error page
    of the browser appears. Turn the network on. The page stays, and the
    live updates start again. Then turn off the network again, open the
    Activity page, and delete the proxy's login cookie in the developer
    tools. Turn the network on. The page reloads and the proxy shows its
    login page.

Then remove the hook while the UI is open, and send a chat. The page
reloads once and then shows the sign-in form. After a sign-in with a key
that has `operator`, `inference` and a `model` grant, steps 2 to 6 work as
before.

### Tests through the proxy

Run these from a network that no proxy rule lets through without a login.
While logged in, also send a Playground chat. It shows that the proxy
passes the token in `Authorization`.

| Request | Expected |
|---|---|
| Open `/ui/` with no login | The proxy's login page |
| `curl /v1/models` with no key | The proxy's login page |
| `curl /v1/models` with `Bearer sk-wrong` | 401 from llama-swap |
| `curl /v1/models` with `Bearer sk-good` | The model list |
