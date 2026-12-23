# Authentication scenarios with the uiAuth hook

llama-swap sends every request on a guarded route through one chain of auth
hooks. The `uiAuth` hook adds two credentials to that chain: a request from
the UI page, and a one-use token for one model request.

## What each user sees

These diagrams show llama-swap with key hooks, `uiAuth` in `mode: none` and
a login proxy in front of it. Green means that the request works. Red means
that llama-swap or the proxy refuses it. Yellow means that the user must do
something first.

### The web UI under each configuration

```mermaid
flowchart LR
    U(["A person opens the web UI"]) --> C{"What does the auth configuration hold?"}
    C -->|nothing| N["The UI opens. Anyone can use it."]:::ok
    C -->|only API keys| K["The UI asks for an API key"]:::act
    K --> K2["The UI opens and remembers the sign-in"]:::ok
    C -->|"API keys and uiAuth"| P["The login proxy shows its login page"]:::act
    P --> P2["The UI opens and asks for no key"]:::ok
    classDef ok fill:#d3f2d9,stroke:#2e7d32,color:#111
    classDef act fill:#fff3c4,stroke:#b28704,color:#111
```

### A person uses the web UI

```mermaid
flowchart LR
    A(["A person opens the web UI"]) --> L{"Logged in at the proxy?"}
    L -->|no| LP["The proxy shows its login page"]:::act
    LP -->|logs in| UI
    L -->|yes| UI["The UI opens"]:::ok
    UI --> V["Views models, logs and activity"] --> VR["Works with no key"]:::ok
    UI --> LD["Loads or unloads a model"] --> LR2["Works with no key"]:::ok
    UI --> CH["Chats in the Playground or asks Help"] --> CR["Works for the models in the models setting. The UI gets a one-use token for each request by itself."]:::ok
    UI --> UP["Opens the web page of a model server"] --> US{"upstreamApps is true?"}
    US -->|yes| UY["The page opens"]:::ok
    US -->|no| UN["Refused with 403"]:::no
    classDef ok fill:#d3f2d9,stroke:#2e7d32,color:#111
    classDef no fill:#f9d6d5,stroke:#b3261e,color:#111
    classDef act fill:#fff3c4,stroke:#b28704,color:#111
```

### The proxy login ends while the UI is open

```mermaid
flowchart LR
    A(["The login ends. The UI is still open."]) --> B["The person clicks or sends a chat, or a background request fails"]
    B --> R["The UI reloads the page by itself"]
    R --> L["The proxy shows its login page"]:::act
    L -->|logs in| U["The UI opens again"]:::ok
    classDef ok fill:#d3f2d9,stroke:#2e7d32,color:#111
    classDef act fill:#fff3c4,stroke:#b28704,color:#111
```

### An app uses the API

```mermaid
flowchart LR
    A(["An app sends a chat request to llama-swap"]) --> K{"Which key does it send?"}
    K -->|a good key| M{"Do the grants of the key allow the model?"}
    M -->|yes| OK["The model answers"]:::ok
    M -->|no| F["Refused with 403"]:::no
    K -->|a wrong key| W["Refused with 401"]:::no
    K -->|no key| H{"Is an anonymous hook below uiAuth?"}
    H -->|no| N["Refused with 401"]:::no
    H -->|"yes, and it allows the model"| AN["The model answers"]:::ok
    H -->|"yes, but not for this model"| AF["Refused with 403"]:::no
    classDef ok fill:#d3f2d9,stroke:#2e7d32,color:#111
    classDef no fill:#f9d6d5,stroke:#b3261e,color:#111
```

The proxy must let API requests through without its login. If it does not,
the app gets the login page of the proxy.

### Someone tries to get in without a login

```mermaid
flowchart LR
    A(["Someone with no login and no key"]) --> W{"How do they try?"}
    W -->|through the proxy| P["The proxy shows its login page"]:::no
    W -->|"from another website, in the browser of a logged-in person"| X["llama-swap refuses the request with 401"]:::no
    W -->|with a used or old token| T["llama-swap refuses the request with 401"]:::no
    W -->|"straight to the llama-swap port, past the proxy"| D{"What do they use?"}
    D -->|a plain API call| D1["llama-swap refuses the request with 401"]:::no
    D -->|"a browser, or faked browser headers"| D2["They get the full UI and the models in the models setting"]:::bad
    classDef no fill:#f9d6d5,stroke:#b3261e,color:#111
    classDef bad fill:#b3261e,stroke:#5f1410,color:#fff
```

In this diagram, light red means that the attempt fails. The dark red box
is the one attempt that works. For this reason, only the login proxy can
have access to the llama-swap port.

### A model that runs on a peer

```mermaid
flowchart LR
    A(["A person in the Playground, or an app with a good key"]) --> S["This llama-swap allows the request"]
    S --> Q{"Does the peer need a key?"}
    Q -->|no| O1["The model answers"]:::ok
    Q -->|yes| C{"How is the peer configured here?"}
    C -->|with an apiKey| O2["The model answers, for the person and the app"]:::ok
    C -->|"with enablePassthroughAuth and no apiKey"| E{"Who asks?"}
    E -->|"an app, with a key that the peer also accepts"| O3["The model answers"]:::ok
    E -->|"an app, with a key that only this llama-swap accepts"| N3["The peer refuses with 401"]:::no
    E -->|a person in the Playground| N1["The peer refuses with 401"]:::no
    C -->|with neither| N2["The peer refuses with 401"]:::no
    classDef ok fill:#d3f2d9,stroke:#2e7d32,color:#111
    classDef no fill:#f9d6d5,stroke:#b3261e,color:#111
```

## Request path

Every request takes the same path. The path has three gates: the hook
chain, the route grant and the model grant.

```mermaid
flowchart TD
    C[Client request] --> MW["CORS and request log middleware"]
    MW -->|OPTIONS| P204["204 from the CORS middleware"]
    MW --> MUX{"Route in the mux"}
    MUX -->|public route| PUB["Handler with no auth"]
    MUX -->|guarded route| AR["authRequests: make two copies"]
    AR --> HK{"Hooks in order: first Allow wins"}
    HK -->|no hook allows| E401["401 with a challenge"]
    HK -->|Allow| GH["Grant hooks add grants"]
    GH --> ST["Remove the token header, seal the Identity"]
    ST --> RG{"requireGrant: route grant"}
    RG -->|missing| E403a["403: grant not granted"]
    RG -->|present| H{"Kind of route"}
    H -->|UI or API route| API["Handler answers"]
    H -->|model route| MG{"canUseModel: model grant"}
    MG -->|missing| E403b["403: model not allowed"]
    MG -->|local model| LOC["Local model server"]
    MG -->|peer model| PEER["Peer hop"]
```

| Step | Code | What it does |
|---|---|---|
| Middleware | `routes()` in `internal/server/server.go`, `CreateCORSMiddleware` | Wraps the mux. The CORS middleware answers every `OPTIONS` request with 204. |
| Public routes | `routeTable.publicFunc` | `/health`, `/wol-health`, `/`, `/ui`, `/ui/`, `/favicon.ico` and `GET /upstream` run with no auth. |
| Guarded routes | `routeTable.handle`, `routeTable.handleGuarded` | Puts `runAuthChain` and then `requireGrant` in front of the handler. |
| Request copies | `uiSessions.authRequests` in `internal/server/ui_auth.go` | Makes one copy for the hooks and one for the handler. |
| Hook chain | `runAuthChain` in `internal/server/auth.go` | Gives each hook a fresh `auth.Identity`. The first `Allow` ends the chain. `Deny` and `Pass` go to the next hook. |
| Refusal | `runAuthChain` | If no hook allows, it answers 401 with a `WWW-Authenticate` challenge. A hook error gives 500. |
| Grant hooks | `grantHook.Grants` in `internal/auth/granthooks.go` | Add grants to a request that a hook allowed. They never let a refused request in. |
| Seal | `auth.NewContext`, `auth.StripUngrantedHeaderFlags` | Freezes the identity. Removes each `x-llama-swap-<flag>` header that has no `allowHeaderFlag` grant. |
| Route grant | `requireGrant` in `internal/server/route_table.go`, `canAccessRoute` | If the request does not hold the grant of the route, it answers 403. |
| Model grant | `Server.routeVia`, `canUseModel` | If no `model` grant matches the final model ID, it answers 403. |
| Dispatch | `Server.serveLocal`, `Peer.ServeHTTP` in `internal/router/peer.go` | Sends the request to the local model server or to the peer. |

Each guarded route needs one access grant:

| Grant | Routes |
|---|---|
| `inference` | The model routes, such as `/v1/chat/completions` and `/v1/realtime`, and the model lists `/v1/models` and `/models` |
| `upstream` | `/upstream/<model>/...`, `/comfyui/...` and `/audiocpp/...` |
| `operator` | `/api/...`, `/logs`, `/logs/stream`, `/metrics`, `/running` and `/unload` |

### The 401 challenge

`runAuthChain` sends one of two challenges with a 401.

| Request | Challenge |
|---|---|
| `X-Llama-Swap-UI: 1`, the path `/api/ui/session`, any `Sec-Fetch-Mode`, or `Origin` on a WebSocket upgrade | `Bearer realm="llama-swap"` |
| Any other request | `Basic realm="llama-swap"` |

A 401 from a model server or a peer passes through with the challenge that
the server sent.

## Hooks, credentials and grants

`config.Config.EffectiveAuth` chooses the chain. llama-swap uses the `auth`
list as written. A top-level `apiKeys` list becomes one `apiKeys` hook. With
neither key, the chain is one `allow` hook.

| Hook | Allows | Credential kind | Subject | Grants |
|---|---|---|---|---|
| `allow` | Every request | `none` | Empty | `grant.FullAccess` |
| `apiKeys` | A key in its list | `bearer`, `basic` or `x-api-key` | Empty | `grant.FullAccess` |
| `authFile` | A key in its file | `bearer`, `basic` or `x-api-key` | The name of the key | The grants of the key and its roles |
| `anonymous` | A request with no `Authorization` and no `X-API-Key` header | `none` | Empty | `settings.grants` |
| `uiAuth`, UI page | A keyless request that passes the same-origin test | `ui` | Empty | `operator`, `allowHeaderFlag: no-capture`. With `upstreamApps: true`, also `upstream` and the `models` patterns. |
| `uiAuth`, token | An open token for this method and path | `ui-token` | Empty | `inference` or `upstream`, the `models` patterns, `allowHeaderFlag: no-capture` |

`grant.FullAccess` is `inference`, `operator`, `upstream`, `model: "**"`
and `allowHeaderFlag: "*"`.

All key hooks read the key with `swaputil.ExtractAPIKeyWithSource`. That
function reads the Basic password first, then the Bearer value, then
`X-API-Key`. A key hook returns `Pass` for a request with no key and `Deny`
for a key that it does not know.

## Requests with no auth configuration

With no `auth` key and no `apiKeys` key, `hookAllow.Auth` allows every
request with full access.

| Request | Path through the code | Result | Sent to the model server |
|---|---|---|---|
| `GET /v1/models`, no key | `hookAllow.Auth`, `requireGrant` | 200, credential `none`, full access | Nothing |
| `GET /api/version`, no key | `hookAllow.Auth`, `requireGrant` | 200 | Nothing |
| `POST /v1/chat/completions`, no key | `hookAllow.Auth`, `routeVia`, `serveLocal` | 200 | The request with no `Authorization` |
| `POST /v1/chat/completions`, `Authorization: Bearer sk-any` | The same path | 200. No hook reads the key. | The request with `Authorization: Bearer sk-any` |
| `GET /api/ui/session` from the UI page | `uiSessions.handler`, `hookAllow.Auth` | 204 with no mode header. The UI opens with no sign-in form. | Nothing |
| `POST /api/ui/token` | The mux | 404. The route does not exist. | Nothing |

## Requests with key hooks only

These scenarios use this chain. A top-level `apiKeys` list gives the same
results.

```yaml
auth:
  - use: apiKeys
    settings:
      keys: [sk-example-key]
```

### API keys

| Request | Path through the code | Result | Sent to the model server |
|---|---|---|---|
| No key | `keySet.check` returns `Pass` | 401, `Basic` challenge | Nothing |
| No key, `X-Llama-Swap-UI: 1` | The same path | 401, `Bearer` challenge | Nothing |
| `Authorization: Bearer sk-example-key` | `keySet.check` returns `Allow` | 200, credential `bearer`, full access | `Authorization: Bearer sk-example-key` |
| `Authorization: Basic` with the key as the password | `keySet.check`, then `isCrossSiteBasicAuth` | 200, credential `basic` | The `Authorization` header |
| `X-API-Key: sk-example-key` | `keySet.check` | 200, credential `x-api-key` | The `X-API-Key` header |
| `Authorization: Bearer sk-wrong` | `keySet.check` returns `Deny` | 401 | Nothing |
| Basic key on `GET /unload` with `Sec-Fetch-Site: cross-site` | `isCrossSiteBasicAuth` | 403, `forbidden: cross-site request with browser credentials` | Nothing |
| Basic key on a cross-site navigation to `GET /ui/` | `isCrossSiteBasicAuth` makes an exception | 200 | Nothing |
| Good key to a model with `disablePassthroughAuth: true` | `keySet.check`, then `swaputil.StripAuthHeaders` in `internal/process/process_command.go` | 200 | No `Authorization` and no `X-API-Key` |

### UI sign-in session

The UI loads its files from the public route `/ui/`. It then calls
`checkSession` in `ui/src/lib/uiAuth.ts`, which sends
`GET /api/ui/session`.

```mermaid
sequenceDiagram
    participant B as Browser UI
    participant S as llama-swap
    B->>S: GET /api/ui/session
    S-->>B: 401, Bearer challenge
    Note over B: SessionGate shows the key form
    B->>S: POST /api/ui/session, Bearer key
    Note over S: limitUISignIn, hook chain, operator grant, issue
    S-->>B: 204, Set-Cookie llama-swap-ui-session
    B->>S: GET /api/version with the cookie
    Note over S: authRequests opens the cookie and gives the hooks a Bearer key
    S-->>B: 200
```

| Request | Path through the code | Result |
|---|---|---|
| `GET /api/ui/session`, no cookie | `uiSessions.handler` removes `Authorization` and `X-API-Key` from a copy, then runs the chain | 401, `Bearer` challenge. The UI shows the key form. |
| `POST /api/ui/session` with no Bearer key, or not from the UI page | `limitUISignIn` | 403 before the chain runs |
| `POST /api/ui/session`, too many attempts | `uiSignInLimits.allow` | 429 with `Retry-After: 1` |
| `POST /api/ui/session`, wrong key, from the UI page | `limitUISignIn`, `keySet.check` | 401 |
| `POST /api/ui/session`, good key, from the UI page | `limitUISignIn`, `keySet.check`, `requireGrant` for `operator`, `uiSessions.issue` | 204. The cookie `llama-swap-ui-session` holds the key, sealed with AES-GCM. It is `HttpOnly` and `SameSite=Strict`. |
| Any route with the cookie, from the UI page | `authRequests` opens the cookie. The hook copy gets `Authorization: Bearer <key>`. | The result of the key, credential `bearer` |
| Any route with the cookie, with no browser headers or cross-site | `authRequests` removes the cookie and does not open it | 401 |
| The cookie and a key header together | `authRequests` removes the cookie. The key header decides. | The result of the key header |
| `GET /api/ui/session` with the cookie | `uiSessions.probe` | 204 with `X-Llama-Swap-Session: 1`. The UI shows the sign-out button. |
| The same probe with `X-Llama-Swap-Renew: 1` | `uiSessions.probe` seals the session again | 204 with a new cookie and a new `Max-Age` |
| `DELETE /api/ui/session` from the UI page | `uiSessions.signOut`. The chain does not run. | 204. The cookie gets `Max-Age=0`. |
| `DELETE /api/ui/session`, cross-site | `uiSessions.signOut` | 403 |

The handler copy never holds the session cookie. A model request that the
cookie opened reaches the model server with no `Authorization` header and
no session cookie. Other cookies stay on the request.

A session ends at the first of three times: the expiry in the cookie,
`ui.session.ttl` after the last renewal, and `ui.session.maxLifetime` after
the sign-in. `uiSessionStreamContext` ends a stream at that time. The UI
sends a renewing probe on page load, and at most one each minute while the
user clicks or types.

## Requests with uiAuth in mode none

These scenarios use this chain. A login proxy at `llm.example.com` logs
users in and sends their requests to llama-swap.

```yaml
auth:
  - use: apiKeys
    settings:
      keys: [sk-example-key]
  - use: uiAuth
    settings:
      mode: none
```

`routes()` calls `auth.UITokens(s.authHooks)`. With a `uiAuth` hook in the
chain, `routes()` makes three changes. It runs `runAuthChain` with
`acceptSession` false. It adds `POST /api/ui/token`. It gives the token
table to the session route.

### Decision order in the hook

`hookUIAuth.Auth` in `internal/auth/hook_uiauth.go` judges one credential
for each request.

```mermaid
flowchart TD
    A["hookUIAuth.Auth"] --> K{"readableKey: key present?"}
    K -->|Bearer value| T{"take: open token?"}
    K -->|Basic password or X-API-Key| D1[Deny]
    T -->|no| D1
    T -->|yes, token removed| AT{"allowToken: not expired, same method and path?"}
    AT -->|yes| OK1["Allow, credential ui-token"]
    AT -->|no| D2[Deny]
    K -->|no key| CK{"Path /v1/realtime, and cookie llama-swap-ui-token holds an open token?"}
    CK -->|yes, token removed| SO1{"SameOriginUIRequest?"}
    SO1 -->|no| D3[Deny]
    SO1 -->|yes| AT
    CK -->|no| SO2{"SameOriginUIRequest?"}
    SO2 -->|no| PA[Pass]
    SO2 -->|yes| AN["hookAnonymous.Auth on a copy without key headers"]
    AN --> OK2["Allow, credential ui"]
```

### The same-origin test

`swaputil.SameOriginUIRequest` in `internal/swaputil/origin.go` decides
whether a request comes from the UI page.

| Request headers | Result |
|---|---|
| `Sec-Fetch-Site: same-origin` | Pass |
| `Sec-Fetch-Site: none`, which a browser sends for a typed address or a bookmark | Pass |
| `Sec-Fetch-Site: same-site` or `cross-site` | Fail |
| No `Sec-Fetch-Site`, and the host of `Origin` is equal to `Host` | Pass |
| No `Sec-Fetch-Site`, no `Origin`, and the host of `Referer` is equal to `Host` | Pass |
| No `Sec-Fetch-Site`, and the host of `Origin` is different from `Host` | Fail |
| None of these headers, as from `curl` | Fail |

The test does not read the path, so a mount prefix makes no difference to
the result. Without `Sec-Fetch-Site`, it compares the host of `Origin` or
`Referer` with the `Host` header of the same request. It uses no configured
host name.

### Page load and UI routes

```mermaid
sequenceDiagram
    participant B as Browser UI
    participant P as Login proxy
    participant S as llama-swap
    B->>P: GET /ui/
    P->>S: GET /ui/ after the login
    S-->>B: UI files from the public route
    B->>S: GET /api/ui/session
    Note over S: apiKeys Pass, uiAuth Allow with credential ui
    S-->>B: 204, X-Llama-Swap-UI-Auth none
    Note over B: The UI turns on its token logic and shows no key form
    B->>S: GET /api/events, GET /api/version
    S-->>B: 200, operator grant
```

| Request from the UI page | Path through the code | Result |
|---|---|---|
| `GET /ui/` | `handleUI`, a public route | 200 with any headers |
| `GET /api/ui/session` | `uiSessions.handler`, `hookUIAuth.Auth`, `hookAnonymous.Auth` | 204 with `X-Llama-Swap-UI-Auth: none`. No `X-Llama-Swap-Session` header. |
| `GET /api/version`, `POST /api/models/unload`, `POST /api/mcp`, `GET /api/peers` | `hookUIAuth.Auth`, `requireGrant` for `operator` | 200, credential `ui` |
| `GET /api/events`, `GET /api/events/logs` | The same path | 200, an event stream. No session deadline ends the stream. |
| `GET /logs/stream/<model>`, `GET /metrics`, `GET /unload` | The same path | 200 |
| `GET /v1/models` or `POST /v1/chat/completions` with no token | `hookUIAuth.Auth`, then `requireGrant` for `inference` | 403, `forbidden: inference not granted` |
| `GET /upstream/<model>/` with no token | `requireGrant` for `upstream` | 403, `forbidden: upstream not granted` |

### Requests by key state

| Request | Decision of `apiKeys` | Decision of `uiAuth` | Result |
|---|---|---|---|
| No key, from the UI page | `Pass` | `Allow` | 200 on `operator` routes, 403 on model routes |
| No key, no browser headers | `Pass` | `Pass` | 401 |
| No key, `Sec-Fetch-Site: cross-site` or `same-site` | `Pass` | `Pass` | 401 |
| Empty `Authorization`, from the UI page | `Pass` | `Allow`. `withoutKeyHeaders` hides the header from the anonymous code. | 200 |
| `Authorization: Bearer` with no value, from the UI page | `Pass` | `Allow` | 200 |
| `Authorization: Negotiate abc`, from the UI page | `Pass` | `Allow` | 200 |
| Empty `X-API-Key`, from the UI page | `Pass` | `Allow` | 200 |
| Basic with a user name and no password, from the UI page | `Pass` | `Allow` | 200 |
| Empty `Authorization`, no browser headers | `Pass` | `Pass` | 401 |
| `Authorization: Bearer sk-example-key`, with or without browser headers | `Allow` | Does not run | 200, credential `bearer`, full access |
| The good key as a Basic password or in `X-API-Key` | `Allow` | Does not run | 200 |
| `Authorization: Bearer sk-wrong`, from the UI page | `Deny` | `Deny` | 401 |
| `X-API-Key: sk-wrong` or a wrong Basic password, from the UI page | `Deny` | `Deny` | 401 |

A header that holds no readable key reaches the model server unchanged,
because `withoutKeyHeaders` changes only the copy for the anonymous code.

### The session route with the hook

| Request | Path through the code | Result |
|---|---|---|
| `GET /api/ui/session` from the UI page | `uiSessions.handler`. `uiSessions.probe` does not run. | 204 with `X-Llama-Swap-UI-Auth: none` |
| `GET /api/ui/session` with no browser headers, or cross-site | The chain refuses | 401 with `X-Llama-Swap-UI-Auth: none` |
| The probe with `X-Llama-Swap-Renew: 1` and an old session cookie | `authRequests` removes the cookie and does not open it | 204. No new cookie and no `X-Llama-Swap-Session`. |
| An old session cookie with no browser headers | `authRequests` with `accept` false | 401. The cookie gives no access. |
| `POST /api/ui/session` | The 404 handler in `uiSessions.handler` | 404, `not found: the key sign-in is off while the uiAuth hook is set` |
| `DELETE /api/ui/session` from the UI page | `uiSessions.signOut` | 204. It expires a cookie that the server does not read. |

### Cookies with the hook

`authRequests` with `accept` false removes the whole `Cookie` header from
the handler copy. The hook copy keeps every cookie except
`llama-swap-ui-session`. This applies to every request, also to a request
with an API key. No cookie reaches a model server, a peer or an upstream
app.

## Tokens

A token opens one request to one model route. The table of open tokens
lives in the `hookUIAuth` value of the running chain.

```mermaid
sequenceDiagram
    participant B as Browser UI
    participant S as llama-swap
    participant M as Model server
    B->>S: POST /api/ui/token with method and path
    Note over S: uiAuth Allow with credential ui, canMintUIToken, uiTokenGrant, Mint
    S-->>B: 200 with token and expiresIn 120
    B->>S: POST /v1/chat/completions, Bearer token
    Note over S: take removes the token, allowToken compares method and path
    Note over S: runAuthChain removes Authorization
    S->>M: POST /v1/chat/completions with no Authorization and no Cookie
    M-->>B: 200
```

### Making a token

`Server.newUITokenHandler` in `internal/server/ui_token.go` serves
`POST /api/ui/token`. The body names the next request, for example
`{"method": "POST", "path": "/v1/chat/completions", "prefix": ""}`.

| Request | Path through the code | Result |
|---|---|---|
| From the UI page, for `POST /v1/chat/completions` | `canMintUIToken`, `uiTokenGrant`, `UITokenTable.Mint` | 200, `{"token": "...", "expiresIn": 120}` |
| From the UI page, for `GET /v1/models` | The same path | 200 |
| From the UI page, for `GET /upstream/<model>/`, local or peer model | `uiTokenGrant` with `swaputil.FindModelInPath` | 200, a token with the `upstream` grant |
| With an API key, also a key with full access | `canMintUIToken` is false for every credential except `ui` | 403, `forbidden: only the web UI can make tokens` |
| No browser headers, or cross-site | The chain refuses | 401 |
| For `GET /api/version`, a route that needs `operator` | `uiTokenGrant` | 403, `forbidden: no UI token for this request` |
| For `GET /upstream/<model>/v1/models`, `POST /upstream/<model>/` or `/comfyui/...` | `uiTokenGrant` | 403 |
| For `/upstream/<unknown model>/` | `uiTokenGrant` | 403 |
| A method in lowercase, such as `post` | `mux.Handler` finds no route | 403 |
| A path that is not clean, such as `/v1/../v1/models` | `uiTokenGrant` | 403 |
| A path with a query string, a scheme or a host | `url.ParseRequestURI` and the tests after it | 400 |
| A body that is not JSON, or with no method | The JSON decoder | 400 |
| A prefix that is not a clean rooted path, such as `/a/../b` | `validUIPrefix` | 400 |
| A table with 256 open tokens | `hookUIAuth.mint` returns `ErrUITokensFull` | 429 with `Retry-After: 1` |

`hookUIAuth.mint` makes 32 random bytes and returns them in base64url. The
table keeps the SHA-256 digest, the method, the escaped path, the access
grant and the expiry. It does not keep the token.

### Using a token

`hookUIAuth.take` removes the token from the table before
`hookUIAuth.allowToken` judges the request. A request that presents an open
token therefore spends it. A request that fails spends it too.

| Request | Path through the code | Result | Token after the request |
|---|---|---|---|
| The bound request with `Authorization: Bearer <token>` | `apiKeys` returns `Deny`. `take`, `allowToken`. | 200, credential `ui-token` | Spent |
| The same token again | `take` finds nothing | 401 | Spent |
| The token with no browser headers | The token step does not run the same-origin test | 200 | Spent |
| The token on another path, such as `/v1/completions` | `take`, then `allowToken` returns `Deny` | 401. The bound request then also gets 401. | Spent |
| The token with another method | The same path | 401 | Spent |
| The token more than 120 seconds after the server made it | `pruneLocked` removes it | 401 | Removed |
| The token as a Basic password | `readableKey` reports no Bearer value | 401 | Open |
| The token in `X-API-Key` | The same path | 401 | Open |
| The token in the cookie beside a wrong Bearer key | The Bearer key decides | 401 | Open |
| The token and `X-API-Key: sk-other` | The token decides. The hook does not read `X-API-Key`. | 200. `X-API-Key` goes on to the model server. | Spent |
| The token on `GET /api/version` | `allowToken` returns `Deny` | 401 | Spent |
| The token for a model outside `models` | `allowToken` allows, `canUseModel` refuses | 403, `forbidden: model not allowed` | Spent |
| A token for `GET /v1/models` | `handleListModels` | 200. The list holds only the models that `models` matches. | Spent |
| A token for `GET /upstream/<model>/`, sent with a query string | `allowToken` compares the path with no query | 200. The model loads. | Spent |

The server binds a token to a method and a path. It does not bind a token
to a model, a browser or an address.

After `Allow` with the credential `ui-token`, `runAuthChain` removes
`Authorization` from the handler copy. The model server gets the request
with no `Authorization` and no `Cookie`. Headers from the login proxy, such
as `Remote-User`, stay on the request.

`inflightTracker.Add` in `internal/server/inflight.go` adds the metadata
entry `client: llama-swap UI` to a token request. `inflightUserAgent` in
`ui/src/lib/inflight.ts` then shows `llama-swap UI` in the User Agent
column of the in-flight table. The token route writes one debug log line
for each token, such as `ui token made for POST /v1/chat/completions`.

### Video jobs

The Videos tab of the Playground sends several requests for one video. Each
request gets its own token through `apiFetch`.

| Request from the Videos tab | Code | Token |
|---|---|---|
| `POST /v1/videos` | `handleVideoCreate` in `internal/server/videos.go` | One for the create request |
| `GET /v1/videos/<id>`, every 2 seconds | `handleVideoJob` | A new one for each status request |
| `GET /v1/videos/<id>/content` | `handleVideoJob` | One for the download |
| `DELETE /v1/videos/<id>` | `handleVideoJob` | One for the delete request |

`handleVideoJob` finds the model of the job and compares it with the
`models` patterns, as for every model request. llama-swap also asks the
model server for the status of the job itself. It uses the key headers of
the create request for this. A create request with a token has no
`Authorization` at that point, so the token does not reach the model server.
`/v1/videos` does not support peer models and answers 404 for them.

### Header flags

A UI page request and a token request hold `allowHeaderFlag: no-capture`
and no other header flag.

| Request | Headers at the model server |
|---|---|
| Token request with `X-Llama-Swap-No-Capture: true` and `X-Llama-Swap-Other: 1` | `X-Llama-Swap-No-Capture` stays. The server removes `X-Llama-Swap-Other`. |
| `apiKeys` request with the same two headers | Both stay, because the key holds `allowHeaderFlag: "*"`. |

`X-Llama-Swap-UI` is not a header flag. `auth.StripUngrantedHeaderFlags`
leaves it on every request.

### The realtime cookie

A browser cannot set a header on a WebSocket. For `GET /v1/realtime`, the
token route also sets the token as the cookie `llama-swap-ui-token`. The
cookie is `HttpOnly` and `SameSite=Strict` with `Max-Age=120`. Its path is
the prefix from the request body plus `/v1/realtime`. If `uiSessionCookieFor` sees HTTPS, the cookie is also `Secure`.

```mermaid
sequenceDiagram
    participant B as Browser UI
    participant S as llama-swap
    B->>S: POST /api/ui/token for GET /v1/realtime
    S-->>B: 200, Set-Cookie llama-swap-ui-token
    B->>S: WebSocket handshake GET /v1/realtime with the cookie
    Note over S: take removes the token, then SameOriginUIRequest, then allowToken
    S-->>B: 101, the connection opens
```

| Handshake | Path through the code | Result | Token after the request |
|---|---|---|---|
| Cookie with an open token, `Sec-Fetch-Site: same-origin` | `take`, `SameOriginUIRequest`, `allowToken` | The handshake goes to the model server with no `Cookie` | Spent |
| Cookie with an open token, no `Sec-Fetch-Site`, `Origin` equal to `Host` | The same path | The handshake goes to the model server | Spent |
| Cookie with an open token, `Sec-Fetch-Site: cross-site` or `same-site` | `take`, then the same-origin test fails | 401 | Spent |
| Cookie with an open token, no browser headers | The same path | 401 | Spent |
| The same cookie a second time, from the UI page | `take` finds nothing. The request is then a UI page request. | 403, `forbidden: inference not granted` | Spent |
| No cookie, from the UI page | The UI page part | 403 | Not applicable |
| Cookie with an open token on another route, such as `POST /v1/chat/completions` | The hook does not look up the cookie | The result of the request with no cookie | Open |
| A cookie with any other value, on any route | The hook does not treat it as a credential | The result of the request with no cookie | Not applicable |
| An API key in `Authorization` | `apiKeys` allows | The handshake goes to the model server | Not applicable |

The hook looks up the cookie only on the path `/v1/realtime`
(`UIRealtimePath`), and only for a keyless request. On every other route,
the cookie has no effect and its token stays open. The token route sets the
cookie only for `GET /v1/realtime`.

### Expiry, limit and reload

| Event | Code | Effect |
|---|---|---|
| 120 seconds pass | `UITokenTTL`, `pruneLocked` | The next mint or lookup removes the token. The request gets 401. |
| 256 tokens are open | `uiTokenLimit` | The token route answers 429 until a token is spent or expires. |
| Two requests present one token at the same time | `take` holds one lock | One request passes. |
| A configuration reload | `auth.NewHooks` builds a new `hookUIAuth` | Every open token stops working. A Bearer token gets 401. A realtime cookie from the UI page gets 403. |

## UI behavior on failure

The token logic lives in `fetchAndCheck` in `ui/src/lib/uiAuth.ts`.
`apiFetch` and `streamFetch` call it. In `none` mode, a path under `/v1/`,
`/sdapi/` or `/upstream/` is a model route and gets a token.

```mermaid
flowchart TD
    A["apiFetch on a model route"] --> M["mintUIToken"]
    M -->|token| R["Send with Bearer token"]
    M -->|redirect, or no token in a 2xx| RL["Reload for the proxy login, return 401"]
    M -->|other failure| X["Answer of the token route"]
    X -->|401 or 403| PR
    X -->|other answer| OUT
    R -->|401| R2["New token, send once more"]
    R -->|403| PR
    R -->|other answer| OUT["Return the answer"]
    R2 -->|401 or 403| PR["Session probe"]
    R2 -->|other answer| OUT
    PR -->|probe fails with 401 or 403| RL2["Reload for the proxy login"]
    PR -->|probe ok| CH{"Token request, and challenge is Bearer realm llama-swap?"}
    CH -->|yes, on a 401| TXT["Return 401 with the refused-token text"]
    CH -->|no| OUT
```

### Mode and the none-mode flag

`checkSession` reads `X-Llama-Swap-UI-Auth` from each session probe. The
value `none` turns on the token logic and sets the flag `noneModeSeen`. The
flag stays in memory until the page reloads.

### Failures and results

| Failure | Code | What the UI does |
|---|---|---|
| The proxy login ended, and the session probe gets 401 or 403 | `checkSession`, `reloadForProxyLogin` | Reloads the page, so the browser goes through the proxy login. It does not show the key form. |
| The proxy redirects the probe to its own origin | `redirectedByProxy` | Reloads the page. |
| The proxy redirects the probe to another origin, and `fetch` throws | The `catch` branch of `checkSession` | If the browser is online, it reloads the page. |
| The probe throws while `navigator.onLine` is false | `checkWhenOnline` | Does not reload. It waits for the `online` event and sends the probe again. |
| A second reload is necessary within 30 seconds | `reloadedRecently`, `proxyLogin` store | Does not reload. `SessionGate.svelte` shows `Could not reach the UI after logging in. Your proxy may be misconfigured.` |
| `sessionStorage` refuses the reload stamp | `reloadForProxyLogin` | Shows the same message and does not reload. |
| A UI route answers 401 or 403 | `fetchAndCheck`, `recheckSession` | Sends one session probe. The probe result decides as in the rows above. |
| A UI route throws or gets a redirect, with the flag set | `checkProxyLogin` | Sends one session probe. The caller gets the original error or answer. |
| The token route throws | `mintUIToken` | Sends one session probe, then throws the original error. |
| The token route answers with a redirect, HTML or JSON with no token | `proxyLoginFailure` | Reloads the page and returns a 401 response to the caller. |
| The token route answers 404 | `mintUIToken` | Sends a session probe. A probe that passes has no mode header, so the UI leaves `none` mode. |
| The token route answers 403 or 429 | `mintUIToken`, `fetchAndCheck` | Returns that answer. The page shows it as a failed request. A 403 also starts one session probe. |
| A token request answers 401 | `fetchAndCheck` | If the browser can send the body twice, it gets a new token and sends the request once more. |
| The second attempt answers 401 with `WWW-Authenticate: Bearer realm="llama-swap"`, and the probe is good | `tokenRefused` | Returns a 401 with the text `llama-swap refused this request. A proxy can cause this if it retries requests or adds key headers.` |
| A model server answers 401 with its own challenge, or with none | `fetchAndCheck` | Sends the request once more with a new token. It then returns the second answer with the text of the model server. |
| A model route answers 403 | `fetchAndCheck` | Sends a session probe and returns the 403. |
| A model route throws or gets a redirect | `fetchAndCheck` | Sends no session probe. |
| An event stream or a model log stream fails again and again | `startServerEvents`, `streamModelLog`, `streamFetch` | Sends one session probe for each failure run, not one for each retry. |
| The realtime socket closes before it opens | `openRealtimeSocket` in `ui/src/lib/realtimeSocket.ts` | Gets a new token and connects once more. After a second failure it shows the error and sends a session probe. |
| A caller aborts a request | `isAbort` | Sends no session probe. |

A page that never saw `none` mode works as the UI does with no hook. A 401
or 403 from the session probe then shows the key form.

## Hook order and configuration

### Configuration errors

`validateAuthHooks` in `internal/config/auth.go` applies these rules at
startup, at reload and with `-validate`.

| `auth` list | Result |
|---|---|
| `apiKeys`, `uiAuth` | Valid |
| `uiAuth` alone | Valid |
| `uiAuth`, `anonymous` | Valid |
| `apiKeys`, `uiAuth`, `anonymous`, `anonymous` | Valid |
| `uiAuth`, `apiKeys` | `auth[1] (apiKeys): must come before uiAuth; put every key hook above uiAuth` |
| `uiAuth`, `anonymous`, `apiKeys` | `auth[2] (apiKeys): must come before uiAuth; put every key hook above uiAuth` |
| `anonymous`, `uiAuth` | `auth[0] (anonymous): must come after uiAuth; before it, anonymous takes every keyless request, the web UI's too` |
| `uiAuth`, `allow` | `auth[0] (uiAuth): cannot be used with allow; allow lets every request in without a key` |
| `uiAuth`, `apiKeys`, `allow` | The same `allow` error |
| `uiAuth`, `uiAuth` | `auth[1] (uiAuth): only one uiAuth hook is allowed, auth[0] is one already` |
| `uiAuth` with no `mode` | `auth[0] (uiAuth): settings.mode: required; the only mode is "none"` |
| `uiAuth` with `mode: headers` | `auth[0] (uiAuth): settings.mode: unknown mode "headers"; the only mode is "none"` |
| `uiAuth` with `models: []` | `auth[0] (uiAuth): settings.models: list at least one pattern, or leave models out for every model` |
| `uiAuth` with an empty entry in `models` | `auth[0] (uiAuth): settings.models[1]: grant "model": model pattern cannot be empty` |
| `uiAuth` with an unknown setting | The YAML decoder refuses the field |
| `uiAuth` with `tailcat.admin: true` | `auth[0] (uiAuth): cannot be used with tailcat.admin: true` |
| `uiAuth` with `tailcat` and no `admin` | Valid |
| `auth` together with a top-level `apiKeys` list | `apiKeys and auth cannot both be set; move the keys into an apiKeys hook under auth` |
| `auth: []` | `auth: must list at least one hook` |

A valid list with `uiAuth` therefore has this form: key hooks, then
`uiAuth`, then zero or more `anonymous` hooks.

### An anonymous hook below uiAuth

`uiAuth` returns `Pass` for a keyless request that fails the same-origin
test. An `anonymous` hook below it then judges the request. This example
adds one hook to the chain:

```yaml
  - use: anonymous
    settings:
      grants: [inference, {model: small-model}]
```

| Request | Deciding hook | Result |
|---|---|---|
| Keyless, no browser headers, chat with `small-model` | `anonymous` | 200, credential `none` |
| Keyless, `Sec-Fetch-Site: cross-site`, chat with `small-model` | `anonymous` | 200 |
| Keyless, no browser headers, chat with another model | `anonymous` | 403, `forbidden: model not allowed` |
| Keyless, no browser headers, `GET /v1/models` | `anonymous` | 200. The list holds only `small-model`. |
| Keyless, no browser headers, `GET /api/version` | `anonymous` | 403, `forbidden: operator not granted` |
| Keyless, no browser headers, `POST /api/ui/token` | `anonymous` | 403, `forbidden: operator not granted` |
| Keyless, from the UI page, chat with `small-model`, no token | `uiAuth` | 403, `forbidden: inference not granted`. `anonymous` does not run. |
| Empty `Authorization`, no browser headers | None. `anonymous` returns `Pass` for a key header. | 401 |
| Wrong key | None | 401 |

### Grant hooks

Grant hooks run for every allowed request, also for the credentials `ui`
and `ui-token`. They add grants on top of the grants of the hook.

| Grant hook | UI page request | Token request |
|---|---|---|
| `keyName` with `names: ["*"]` | No match. The subject is empty. | No match. A token for a model outside `models` stays at 403. |
| `header`, `sourceIP` or `tailcatNode` that adds `inference` and a `model` grant | A match gives model access with no token, for the models in that grant. | A match adds the `model` grant, so the token also opens that model. |
| Any grant hook | Does not run for a request that the chain refused. That request stays at 401. | The same |

A `keyName` rule matches a request with an `authFile` key, because
`hookAuthFile.Auth` sets the subject.

### The upstreamApps setting

With `upstreamApps: true`, a UI page request also holds `upstream` and one
`model` grant for each `models` pattern.

| Request from the UI page, no token | Result |
|---|---|
| `GET /upstream/<model>/v1/models`, model in `models` | 200. The model server gets the request with no `Cookie`. |
| `POST /upstream/<model>/v1/chat/completions`, model in `models` | 200 |
| `GET /upstream/<peer>/<model>/v1/models`, peer model in `models` | 200 through the peer hop |
| `GET /upstream/<model>/...`, model outside `models` | 403, `forbidden: model not allowed` |
| `POST /v1/chat/completions` | 403, `forbidden: inference not granted`. The model routes still need a token. |
| The same upstream paths with no browser headers | 401, or the result of an `anonymous` hook below `uiAuth` |

### The models patterns

`models` uses the pattern rules of the `model` grant in
`internal/auth/grant/grant_model.go`. `*` matches inside one part between
`/` characters. `**` matches across parts. With no `models` key, the hook
uses `**`.

| Pattern | Matches | Does not match |
|---|---|---|
| `**` | Every local and peer model | Nothing |
| `local-*` | `local-a`, `local-b` | `peer-a/model-a`, because `*` stops at `/` |
| `peer-a/*` | `peer-a/model-a`, also for a client that asks for `model-a` | `peer-b/model-b` |

`Server.routeVia` first resolves aliases, selectors and profiles. It then
compares the pattern with the final model ID. For a peer model, it uses the
full name `<peer ID>/<model ID>`.

### Tailcat

The Tailcat listener uses the same hook chain. `Server.ServeTailcatHTTP`
first limits the routes. Without `tailcat.admin`, it passes only the model
routes, `/health` and the model lists. A keyless Tailcat request with
browser headers gets the credential `ui` with `operator`. The model routes
then answer 403, and the listener does not pass the token route. Configuration load
refuses `uiAuth` with `tailcat.admin: true`.

## Direct access to the llama-swap port

A caller that connects to the llama-swap port goes through the same hook
chain as a request from the login proxy. llama-swap does not read the
source of the connection in the `uiAuth` hook. These rows use the chain
`apiKeys`, `uiAuth`.

| Request from a client on the port | Result |
|---|---|
| `GET /api/version`, no headers | 401 |
| `GET /v1/models`, no headers | 401 |
| `GET /api/version` with `Sec-Fetch-Site: same-origin` set by the client | 200, credential `ui` |
| `POST /api/models/unload` with that header | 200 |
| `GET /v1/models` with that header and no token | 403 |
| `POST /api/ui/token` with that header, then the model request with the token | 200 |
| `GET /upstream/<model>/` with that header, `upstreamApps` off | 403 |
| That header and a wrong key | 401 |
| `Origin` and `Host` set to the same foreign host name | 200, credential `ui` |
| A good API key | The result of the key |

A client that sets the browser headers itself gets what a UI page request
gets: `operator`, and tokens for the models in `models`. A client that does
not set them gets 401 without a key.

## Peers with uiAuth on this server

A peer is another server that this llama-swap sends model requests to. The
`uiAuth` hook on this server decides who can ask for a peer model. The peer
configuration decides which credential the peer gets.

```mermaid
sequenceDiagram
    participant B as Browser UI
    participant A as llama-swap A with uiAuth
    participant P as Peer
    B->>A: POST /v1/chat/completions, Bearer token, model peer-a/model-a
    Note over A: uiAuth Allow, runAuthChain removes Authorization and Cookie
    Note over A: routeVia compares models with peer-a/model-a
    Note over A: Peer.ServeHTTP removes key headers, adds apiKey, removes browser headers
    A->>P: POST /v1/chat/completions with the peer key or with no key
    P-->>B: Answer of the peer, passed through
```

### What the peer hop does to each header

`Peer.ServeHTTP` and the `Rewrite` function of the peer proxy change the
request after auth.

| Header | Change | Code |
|---|---|---|
| `Authorization` with a UI token | Removed before the peer hop | `runAuthChain` |
| `Cookie` | Removed before the peer hop, for every request with the hook | `uiSessions.authRequests` |
| `Authorization` and `X-API-Key` of the client | Removed, except with `enablePassthroughAuth: true` | `swaputil.StripAuthHeaders` |
| `Authorization` and `X-API-Key` | If the peer has an `apiKey`, the hop sets both to it. This replaces forwarded values. | `Peer.ServeHTTP` |
| `Origin`, `Referer`, `Sec-Fetch-*` and the CORS preflight headers | Removed | `swaputil.StripBrowserRequestHeaders` |
| `Host` | Set to the host of the peer | The `Rewrite` function |
| `X-Llama-Swap-UI` | Stays | `notHeaderFlags` in `internal/auth/headerflag.go` |
| `X-Llama-Swap-No-Capture` | Stays for a request that holds the grant for it | `auth.StripUngrantedHeaderFlags` |
| Headers from the login proxy, such as `Remote-User` | Stay | None |
| The `model` field of the body | Changed to the model ID of the peer | `swaputil.ReplaceRequestModel` |

### Peer configuration variants

The rows compare an API client and a UI token request for the same peer
model. The API client sends `Authorization: Bearer sk-example-key`. The UI
request sends a token and, in the last column, also an `X-API-Key` header.

| Peer configuration | Peer gets from the API client | Peer gets from the UI token request |
|---|---|---|
| `apiKey` set | `Authorization: Bearer <apiKey>` and `X-API-Key: <apiKey>` | The same two headers |
| No `apiKey` | No key header | No key header |
| `enablePassthroughAuth: true`, no `apiKey` | `Authorization: Bearer sk-example-key`, the key of the client | No `Authorization`. An `X-API-Key` header that the request holds beside the token goes on. |
| `enablePassthroughAuth: true` and `apiKey` | The peer `apiKey` in both headers | The peer `apiKey` in both headers |

The token never reaches a peer. With `enablePassthroughAuth: true` and no
`apiKey`, a UI token request reaches the peer with no credential of its
own. A peer that needs a key then answers 401.

### A peer that is llama-swap

A request from this server reaches the peer with no `Origin`, no `Referer`
and no `Sec-Fetch-*` header. `SameOriginUIRequest` on the peer therefore
fails, whatever headers the first client sent. The peer does not treat the
request as a request from its own UI page.

| Peer chain | Peer configuration on this server | API client with a key that both servers accept | API client with a key that only this server accepts | UI token request |
|---|---|---|---|---|
| Key hooks only | `apiKey` set | 200 | 200 | 200 |
| Key hooks only | No `apiKey` | 401 from the peer | 401 from the peer | 401 from the peer |
| Key hooks only | `enablePassthroughAuth: true` | 200 | 401 from the peer | 401 from the peer |
| `apiKeys`, `uiAuth` | `apiKey` set | 200. The key hook of the peer allows. | 200 | 200 |
| `apiKeys`, `uiAuth` | No `apiKey` | 401 from the peer. Its `uiAuth` returns `Pass`. | 401 from the peer | 401 from the peer |
| `apiKeys`, `uiAuth` | `enablePassthroughAuth: true` | 200 | 401 from the peer | 401 from the peer |

A token of this server does not work on the peer, and a token of the peer
does not pass this server. A Bearer value that is not a key or an open
token of this server gets 401 here.

An `anonymous` hook on the peer changes the rows with no key. The peer then
gives the request the grants of that hook.

### A 401 from a peer

The 401 of a peer passes through this server with the body and the
challenge of the peer.

| Peer | Challenge that the client sees | What the UI shows |
|---|---|---|
| A server with its own challenge, or with none | That challenge | The error text of the peer |
| llama-swap, for a request with `X-Llama-Swap-UI: 1` | `Bearer realm="llama-swap"` | The refused-token text, after a good session probe |
| llama-swap, for a request without that header | `Basic realm="llama-swap"` | Not applicable. The UI sets the header on each request. |

### The peer model catalog

`Peer.fetchCatalog` in `internal/router/peer_catalog.go` reads the model
list of each peer in the background. The fetch does not belong to a client
request.

| Topic | Behavior |
|---|---|
| Credential of the fetch | With an `apiKey`, that key in `Authorization` and `X-API-Key`. With no `apiKey`, no key header, also with `enablePassthroughAuth: true`. |
| A peer that answers the fetch with 401 | The catalog stays empty and the status shows the error. Models that the configuration lists by name still route. |
| `GET /api/peers`, `POST /api/peers/<peer>/refresh` | Need `operator`. A UI page request can call them. |
| `GET /v1/models` | Lists a peer model only for a request with a `model` grant that matches its full name. |
| Peer models in `models` | The default `**` includes them. A pattern such as `peer-a/*` limits tokens to one peer. |
| Short names | A request for `model-a` that resolves to `peer-a/model-a` needs a grant that matches `peer-a/model-a`. |
| Load button | A token for `GET /upstream/<peer>/<model>/` works as for a local model. |

## Local model servers

A local model server gets more of the original request than a peer does.
`internal/process/process_command.go` builds the proxy for a local model.

| Header | Local model server | Peer |
|---|---|---|
| `Authorization` with a UI token | Removed | Removed |
| `Cookie`, with the hook | Removed | Removed |
| `Authorization` and `X-API-Key` of an API client | Stay, except with `disablePassthroughAuth: true` | Removed, except with `enablePassthroughAuth: true` |
| `X-API-Key` beside a UI token | Stays, except with `disablePassthroughAuth: true` | Removed, except with `enablePassthroughAuth: true` |
| `Origin`, `Referer`, `Sec-Fetch-*` | Stay | Removed |
| `X-Llama-Swap-UI` | Stays | Stays |
| `Remote-User` and other proxy headers | Stay | Stay |
| `Host` | The host that the client used | The host of the peer |

A local model server therefore sees the browser headers of a UI request. If
the `proxy` of a local model is another llama-swap with `uiAuth`, that
server treats the request as one from its own UI page. The request gets
`operator` there, and a model route answers 403. A llama-swap server under
`peers` does not do this, because the peer hop removes these headers.

## Reused and new code

| Component | Status | What it does | Why the new code is necessary |
|---|---|---|---|
| Hook loop in `runAuthChain` (`CreateAuthMiddleware` in upstream) | Reused | Runs the hooks, the Basic cross-site test and the grant hooks. | Not applicable |
| `acceptSession` parameter of `runAuthChain` | New | Turns the session cookie off for a chain with `uiAuth`. | A cookie from an earlier sign-in must not turn the hook off. |
| Token header removal in `runAuthChain` | New | Removes `Authorization` for the credential `ui-token`. | A spent token must not reach a model server or a peer as a key. The peer strip does not cover a local model or a peer with `enablePassthroughAuth`. |
| `hookAllow`, `hookAPIKeys`, `hookAuthFile`, `keySet.check` | Reused | Judge keys. | Not applicable |
| `hookAnonymous`, `newHookAnonymous` | Reused | The UI page part of `uiAuth` calls this code with a fixed grant list. | Not applicable |
| `AuthHookUIAuth`, one line in `authHookSettings`, one line in `constructors`, the `uiAuth` branch in `docs/config-schema.json` | New | Make `uiAuth` a hook name and build the hook. | The hook follows "Adding a hook" in `auth-system.md`. |
| `hookUIAuth` in `hook_uiauth.go` | New | Allows UI page requests and token requests. | A login proxy logs users in, and llama-swap cannot see that login. |
| `readableKey` | New, calls `swaputil.ExtractAPIKeyWithSource` | Sends an open Bearer token to the token step and refuses every other readable key. | A wrong key must get a 401 and not the grants of the UI page. |
| `withoutKeyHeaders` | New | Hides key headers with no readable key from the anonymous code. | A login proxy can add such a header to every request, and the anonymous code passes on every request with a key header. |
| Token table: `mint`, `take`, `pruneLocked`, `allowToken` | New | Makes, finds, spends and expires tokens. | The Playground sends its requests to the same model routes as API clients. A grant for the UI page opens those routes to any client that sets the browser headers. |
| `UITokens`, `UITokenTable` | New | Gives the server a way into the token table of one hook. | A hook cannot add a route or write a response. |
| `CredentialUI`, `CredentialUIToken` in `identity.go` | New | Mark a UI page request and a token request. | Other code must tell these requests from key requests. |
| `SameOriginUIRequest` in `internal/swaputil/origin.go` | Moved from `sameOriginUIRequest` in `internal/server/ui_auth.go` | Tells a request from the UI page from other requests. | The hook uses the test of the upstream session cookie. Another web page in a browser cannot fake `Sec-Fetch-Site`. |
| `isCrossSiteBasicAuth` | Reused | Refuses a cross-site request with Basic credentials. | Not applicable |
| `uiSessions`: `seal`, `open`, `issue`, `probe`, `signOut`, `uiSessionCookieFor` | Reused | The key sign-in and its cookie. `uiSessionCookieFor` also gives the `Secure` flag of the realtime cookie. | Not applicable |
| `accept` parameter of `uiSessions.authRequests`, `withoutCookie` | New | Does not read the session cookie and removes `Cookie` from the handler copy. | The cookie of the login proxy must not reach a model server, a peer or an upstream app. |
| `tokens` parameter of `uiSessions.handler` | New | Sends the mode header, turns off the probe renewal and answers the sign-in with 404. | The proxy owns the login. The UI needs the mode after a failed probe, so that it reloads and does not show the key form. |
| `newUITokenHandler`, `uiTokenGrant`, `validUIPrefix` in `ui_token.go` | New | Serve `POST /api/ui/token`. | A hook cannot add a route or write a response. |
| `routeTable`, `requireGrant`, `canAccessRoute`, `canUseModel` | Reused | The route grant and the model grant. `uiTokenGrant` reads the route table. | Not applicable |
| `canMintUIToken` in `authgrants.go` | New | Allows the token route only for the credential `ui`. | An API key with only `operator` must not turn into `inference`. |
| Order rules in `validateAuthHooks`, `AuthUIAuthSettings.Validate` | New, inside the upstream function | Refuse the lists in "Configuration errors". | Above `uiAuth`, `anonymous` takes the UI requests. `allow` opens the model routes that the tokens keep closed. Tailcat clients do not pass through the login proxy. |
| `keyNameMatcher`, grant hooks | Reused | Add grants. An empty subject never matches `keyName`. | Not applicable |
| `Peer.ServeHTTP`, `StripAuthHeaders`, `StripBrowserRequestHeaders`, peer catalog | Reused | The peer hop and the model catalog. | Not applicable |
| `auth.StripUngrantedHeaderFlags` | Reused | Removes header flags with no grant. | Not applicable |
| `client` label in `inflightTracker.Add`, `inflightUserAgent` | New | Shows `llama-swap UI` for a token request in the in-flight table. | A token request has no subject, so the list names the client. |
| `apiFetch`, `checkSession`, `recheckSession`, sign-in and sign-out in `uiAuth.ts` | Reused, with new branches | The request wrapper and the session probe of the UI. | Not applicable |
| `mintUIToken`, `fetchWithToken`, `needsToken`, the one retry | New | Get a token before each model request and try once more after a 401. | The model routes need a token with the hook. A token can expire in the request queue of the browser, and a reload drops open tokens. |
| `tokenRefused`, `ownChallenge` | New | Replace the 401 of llama-swap for a token with a short text. | The user sees a cause in place of a bare 401. A 401 of a model server has another cause. |
| `reloadForProxyLogin`, `proxyLogin` store, the stuck message in `SessionGate.svelte` | New | Reload the page after the proxy login ends, with a guard of 30 seconds. | The key sign-in is off, so the key form cannot help. The guard stops a reload loop. |
| `noneModeSeen`, `checkProxyLogin`, `loginProxyAnswered` | New | Start a session probe after a failure that the login proxy can cause. | The login proxy answers with its own 401, 403 or redirect, and that answer has no mode header. |
| `checkWhenOnline` | New | Waits for the network before a new session probe. | A reload while offline shows the error page of the browser. |
| `streamFetch`, one probe for each failure run in `serverEvents.ts` and `modelLogs.ts` | New, inside the upstream retry loops | Limits the session probes of the streams. | The streams connect again every 1 to 5 seconds. |
| `openRealtimeSocket` in `realtimeSocket.ts` | New | Gets the realtime cookie and opens the WebSocket, with one retry. | A browser cannot set a header on a WebSocket, and script cannot read the status of a failed handshake. |
| `mountPrefix` in `apiPath.ts` | New, next to the upstream `apiUrl` | Gives the token route the mount prefix for the cookie path. | The `Referer` can be missing, and a cookie at `/` goes with every request. |
| Path encoding in `loadModel` in `ui/src/stores/api.ts` | New | Encodes each part of the model ID. | A `/` in a model ID stays a path separator. |
