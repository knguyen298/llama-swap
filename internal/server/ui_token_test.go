package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mostlygeek/llama-swap/internal/auth"
	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/mostlygeek/llama-swap/internal/logmon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const uiAuthTestConfig = `
models:
  m1:
    cmd: llama-server
    proxy: http://localhost:1
  "my model":
    cmd: llama-server
    proxy: http://localhost:2
peers:
  gpu:
    proxy: http://gpu.example
    models: [qwen]
auth:
  - use: apiKeys
    settings:
      keys: [sk-good]
  - use: uiAuth
    settings:
      mode: none
`

// withConfig returns uiAuthTestConfig with old replaced by new, and fails
// the test when uiAuthTestConfig does not hold old.
func withConfig(t *testing.T, old, new string) string {
	t.Helper()
	require.Contains(t, uiAuthTestConfig, old)
	return strings.Replace(uiAuthTestConfig, old, new, 1)
}

// uiAuthServer is a test server with an apiKeys hook with sk-good and a
// uiAuth hook. local serves m1 and "my model", peer serves gpu/qwen.
func uiAuthServer(t *testing.T, yaml string) (s *Server, local, peer *stubRouter) {
	t.Helper()
	cfg, err := config.LoadConfigFromReader(strings.NewReader(yaml))
	require.NoError(t, err)
	local = newStubRouter([]string{"m1", "my model"}, "local")
	peer = newStubRouter([]string{"qwen", "gpu/qwen"}, "peer")
	s = newTestServer(local, peer)
	t.Cleanup(func() { s.store.Close() })
	s.cfg = cfg
	s.authHooks = mustAuthHooks(cfg)
	s.routes()
	return s, local, peer
}

type uiReq struct {
	method, path, body string
	headers            map[string]string
	cookies            []*http.Cookie
}

func (q uiReq) serve(s *Server) *httptest.ResponseRecorder {
	r := httptest.NewRequest(q.method, "http://swap.test"+q.path, strings.NewReader(q.body))
	if q.body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	for _, c := range q.cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

var uiPage = map[string]string{"Sec-Fetch-Site": "same-origin", "Referer": "http://swap.test/prefix/ui/"}

func requestToken(s *Server, method, path string) *httptest.ResponseRecorder {
	return requestTokenWithPrefix(s, method, path, "")
}

func requestTokenWithPrefix(s *Server, method, path, prefix string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(uiTokenRequest{Method: method, Path: path, Prefix: prefix})
	return uiReq{method: http.MethodPost, path: uiTokenPath, body: string(body), headers: uiPage}.serve(s)
}

func mintToken(t *testing.T, s *Server, method, path string) string {
	t.Helper()
	w := requestToken(s, method, path)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var out struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expiresIn"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.NotEmpty(t, out.Token)
	assert.Equal(t, 120, out.ExpiresIn)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	return out.Token
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

const chatBody = `{"model":"m1"}`

func TestServer_UIAuthKeyless(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	cases := []struct {
		name    string
		req     uiReq
		want    int
		headers map[string]string
	}{
		{"same-origin operator page", uiReq{method: http.MethodGet, path: "/api/version", headers: uiPage}, http.StatusOK, nil},
		{"same-origin model list", uiReq{method: http.MethodGet, path: "/v1/models", headers: uiPage}, http.StatusForbidden, nil},
		{"same-origin chat", uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: uiPage}, http.StatusForbidden, nil},
		{"same-origin upstream app", uiReq{method: http.MethodGet, path: "/upstream/m1/", headers: uiPage}, http.StatusForbidden, nil},
		{"no browser headers", uiReq{method: http.MethodGet, path: "/api/version"}, http.StatusUnauthorized, nil},
		{"cross-site", uiReq{method: http.MethodGet, path: "/api/version", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}}, http.StatusUnauthorized, nil},
		{"key", uiReq{method: http.MethodGet, path: "/v1/models", headers: bearer("sk-good")}, http.StatusOK, nil},
		{"wrong key", uiReq{method: http.MethodGet, path: "/v1/models", headers: bearer("sk-wrong")}, http.StatusUnauthorized, nil},
		{"wrong key from the UI page", uiReq{method: http.MethodGet, path: "/api/version", headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Authorization": "Bearer sk-wrong"}}, http.StatusUnauthorized, nil},
		{"wrong x-api-key from the UI page", uiReq{method: http.MethodGet, path: "/api/version", headers: map[string]string{"Sec-Fetch-Site": "same-origin", "X-API-Key": "sk-wrong"}}, http.StatusUnauthorized, nil},
		{"key from the UI page", uiReq{method: http.MethodGet, path: "/v1/models", headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Authorization": "Bearer sk-good"}}, http.StatusOK, nil},
		{"header with no key from the UI page", uiReq{method: http.MethodGet, path: "/api/version", headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Authorization": "Negotiate abc"}}, http.StatusOK, nil},
		{"script route without a key", uiReq{method: http.MethodGet, path: "/running"}, http.StatusUnauthorized, nil},
		{"script route with a key", uiReq{method: http.MethodGet, path: "/running", headers: bearer("sk-good")}, http.StatusOK, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := c.req.serve(s)
			assert.Equal(t, c.want, w.Code, w.Body.String())
		})
	}
}

func TestServer_UIAuthSessionRoute(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)

	w := uiReq{method: http.MethodGet, path: uiSessionPath, headers: uiPage}.serve(s)
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, "none", w.Header().Get(uiAuthModeHeader))

	// A failed check still names the mode, so the UI goes back through the
	// login proxy and does not show the key form.
	for name, headers := range map[string]map[string]string{
		"no browser headers": nil,
		"cross-site":         {"Sec-Fetch-Site": "cross-site"},
		"key only":           bearer("sk-good"),
	} {
		w = uiReq{method: http.MethodGet, path: uiSessionPath, headers: headers}.serve(s)
		assert.Equal(t, http.StatusUnauthorized, w.Code, name)
		assert.Equal(t, "none", w.Header().Get(uiAuthModeHeader), name)
	}

	w = uiReq{method: http.MethodPost, path: uiSessionPath, headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Authorization": "Bearer sk-good"}}.serve(s)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Empty(t, w.Result().Cookies())

	w = uiReq{method: http.MethodPost, path: uiSessionPath, headers: uiPage}.serve(s)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestServer_UIAuthSessionRouteWithoutTheHook(t *testing.T) {
	for name, cfg := range map[string]config.Config{
		"apiKeys":   {RequiredAPIKeys: []string{"sk-good"}},
		"no auth":   {},
		"allow":     {Auth: []config.AuthHook{{Use: config.AuthHookAllow}}},
		"auth list": {Auth: []config.AuthHook{{Use: config.AuthHookAPIKeys, Settings: &config.AuthAPIKeysSettings{Keys: []string{"sk-good"}}}}},
	} {
		t.Run(name, func(t *testing.T) {
			plain := newTestServerWithConfig(cfg, newStubRouter(nil, ""), newStubRouter(nil, ""))
			t.Cleanup(func() { plain.store.Close() })
			w := uiReq{method: http.MethodGet, path: uiSessionPath, headers: uiPage}.serve(plain)
			assert.Empty(t, w.Header().Values(uiAuthModeHeader), "status %d", w.Code)
		})
	}

	plain := newTestServerWithConfig(config.Config{RequiredAPIKeys: []string{"sk-good"}}, newStubRouter(nil, ""), newStubRouter(nil, ""))
	t.Cleanup(func() { plain.store.Close() })
	w := uiReq{method: http.MethodGet, path: uiSessionPath, headers: uiPage}.serve(plain)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, w.Header().Values(uiAuthModeHeader))

	w = uiReq{method: http.MethodPost, path: uiSessionPath, headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Authorization": "Bearer sk-good"}}.serve(plain)
	require.Equal(t, http.StatusNoContent, w.Code)
	w = uiReq{method: http.MethodGet, path: uiSessionPath, headers: uiPage, cookies: w.Result().Cookies()}.serve(plain)
	require.Equal(t, http.StatusNoContent, w.Code, "signed in with the session cookie")
	assert.Empty(t, w.Header().Values(uiAuthModeHeader))
}

func TestServer_UIAuthStaleSessionCookie(t *testing.T) {
	plain := newTestServerWithConfig(config.Config{RequiredAPIKeys: []string{"sk-good"}}, newStubRouter(nil, ""), newStubRouter(nil, ""))
	t.Cleanup(func() { plain.store.Close() })
	w := uiReq{method: http.MethodPost, path: uiSessionPath, headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Authorization": "Bearer sk-good"}}.serve(plain)
	require.Equal(t, http.StatusNoContent, w.Code)
	session := w.Result().Cookies()[0]

	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	for _, c := range []struct {
		path string
		want int
	}{{"/api/version", http.StatusOK}, {"/v1/models", http.StatusForbidden}} {
		w := uiReq{method: http.MethodGet, path: c.path, headers: uiPage, cookies: []*http.Cookie{session}}.serve(s)
		assert.Equal(t, c.want, w.Code, "%s with a session cookie", c.path)
	}

	// Without the hook the cookie is a live session that a probe renews. With
	// the hook the probe neither reports nor renews it, so the UI shows no
	// sign-out button.
	renew := map[string]string{"Sec-Fetch-Site": "same-origin", "Referer": "http://swap.test/prefix/ui/", uiSessionRenewHeader: "1"}
	w = uiReq{method: http.MethodGet, path: uiSessionPath, headers: renew, cookies: []*http.Cookie{session}}.serve(plain)
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Equal(t, "1", w.Header().Get(uiSessionActiveHeader))
	require.NotEmpty(t, w.Result().Cookies())

	w = uiReq{method: http.MethodGet, path: uiSessionPath, headers: renew, cookies: []*http.Cookie{session}}.serve(s)
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, "none", w.Header().Get(uiAuthModeHeader))
	assert.Empty(t, w.Header().Values(uiSessionActiveHeader))
	assert.Empty(t, w.Result().Cookies())
}

func TestServer_UIAuthCookiesNeverReachHandlers(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	r := httptest.NewRequest(http.MethodGet, "http://swap.test/api/version", nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: "authelia_session", Value: "proxy-login"})
	r.AddCookie(&http.Cookie{Name: auth.UITokenCookie, Value: "stale"})
	w := httptest.NewRecorder()
	runAuthChain(s.authHooks, s.grantHooks, s.uiSessions, false, logmon.NewWriter(io.Discard))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Values("Cookie"))
		assert.Equal(t, auth.CredentialUI, auth.FromRequest(r).Credential())
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(w, r)
	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestServer_UITokenRoute(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)

	accepted := []struct{ method, path string }{
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodPost, "/v1/messages"},
		{http.MethodPost, "/v1/audio/speech"},
		{http.MethodGet, "/v1/audio/voices"},
		{http.MethodPost, "/sdapi/v1/txt2img"},
		{http.MethodGet, "/sdapi/v1/loras"},
		{http.MethodGet, "/v1/models"},
		{http.MethodGet, "/v1/realtime"},
		{http.MethodPost, "/v1/videos"},
		{http.MethodGet, "/v1/videos/job-1"},
		{http.MethodGet, "/v1/videos/job-1/content"},
		{http.MethodDelete, "/v1/videos/job-1"},
		{http.MethodGet, "/upstream/m1/"},
		{http.MethodGet, "/upstream/my%20model/"},
	}
	for _, c := range accepted {
		w := requestToken(s, c.method, c.path)
		assert.Equal(t, http.StatusOK, w.Code, "%s %s: %s", c.method, c.path, w.Body.String())
	}

	refused := []struct {
		name, method, path string
		want               int
	}{
		{"operator route", http.MethodGet, "/api/version", http.StatusForbidden},
		{"script route", http.MethodGet, "/metrics", http.StatusForbidden},
		{"the token route", http.MethodPost, uiTokenPath, http.StatusForbidden},
		{"public route", http.MethodGet, "/health", http.StatusForbidden},
		{"unknown route", http.MethodGet, "/nothing", http.StatusForbidden},
		{"wrong method for the route", http.MethodGet, "/v1/chat/completions", http.StatusForbidden},
		{"deeper upstream path", http.MethodGet, "/upstream/m1/v1/chat/completions", http.StatusForbidden},
		{"deeper upstream path with a slash", http.MethodGet, "/upstream/m1/v1/", http.StatusForbidden},
		{"deeper upstream path of a model with a space", http.MethodGet, "/upstream/my%20model/v1/models/", http.StatusForbidden},
		{"deep upstream path with a slash", http.MethodGet, "/upstream/m1/a/b/", http.StatusForbidden},
		{"upstream without the slash", http.MethodGet, "/upstream/m1", http.StatusForbidden},
		{"upstream POST", http.MethodPost, "/upstream/m1/", http.StatusForbidden},
		{"unknown upstream model", http.MethodGet, "/upstream/nope/", http.StatusForbidden},
		{"comfyui", http.MethodGet, "/comfyui/", http.StatusForbidden},
		{"path that needs cleaning", http.MethodPost, "/v1/../v1/chat/completions", http.StatusForbidden},
		{"query string", http.MethodGet, "/v1/models?x=1", http.StatusBadRequest},
		{"absolute URL", http.MethodGet, "http://swap.test/v1/models", http.StatusBadRequest},
		{"relative path", http.MethodGet, "v1/models", http.StatusBadRequest},
		{"empty path", http.MethodGet, "", http.StatusBadRequest},
		{"no method", "", "/v1/models", http.StatusBadRequest},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			w := requestToken(s, c.method, c.path)
			assert.Equal(t, c.want, w.Code, w.Body.String())
		})
	}

	w := uiReq{method: http.MethodPost, path: uiTokenPath, body: "{", headers: uiPage}.serve(s)
	assert.Equal(t, http.StatusBadRequest, w.Code, "malformed body")

	keyed := map[string]string{"Authorization": "Bearer sk-good", "Sec-Fetch-Site": "same-origin"}
	w = uiReq{method: http.MethodPost, path: uiTokenPath, body: `{"method":"GET","path":"/v1/models"}`, headers: keyed}.serve(s)
	assert.Equal(t, http.StatusForbidden, w.Code, "an API key cannot make tokens")

	w = uiReq{method: http.MethodPost, path: uiTokenPath, body: `{"method":"GET","path":"/v1/models"}`}.serve(s)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "no browser headers")
}

func TestServer_UITokenRouteOnlyWithTheHook(t *testing.T) {
	s := newTestServerWithConfig(config.Config{RequiredAPIKeys: []string{"sk-good"}}, newStubRouter(nil, ""), newStubRouter(nil, ""))
	t.Cleanup(func() { s.store.Close() })
	assert.NotContains(t, s.routeAccess, "POST "+uiTokenPath)
	w := uiReq{method: http.MethodPost, path: uiTokenPath, body: `{"method":"GET","path":"/v1/models"}`, headers: bearer("sk-good")}.serve(s)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestServer_UITokenTableFull(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	for range 256 {
		require.Equal(t, http.StatusOK, requestToken(s, http.MethodGet, "/v1/models").Code)
	}
	w := requestToken(s, http.MethodGet, "/v1/models")
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

func TestServer_UITokenLogged(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	s.logs.ProxyLogs.SetLogLevel(logmon.LevelDebug)
	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	logs := string(s.logs.ProxyLogs.GetHistory())
	assert.Contains(t, logs, "[DEBUG] ui token made for POST /v1/chat/completions\n")
	assert.NotContains(t, logs, token)
}

func TestServer_UITokenRequest(t *testing.T) {
	s, local, peer := uiAuthServer(t, uiAuthTestConfig)
	var got http.Header
	capture := func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}
	local.serveHTTP, peer.serveHTTP = capture, capture
	proxyCookie := &http.Cookie{Name: "authelia_session", Value: "proxy-login"}

	for _, model := range []string{"m1", "gpu/qwen"} {
		t.Run(model, func(t *testing.T) {
			got = nil
			token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
			headers := bearer(token)
			headers["Remote-User"] = "alice"
			headers["Cf-Access-Jwt-Assertion"] = "jwt"
			req := uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: `{"model":"` + model + `"}`, headers: headers, cookies: []*http.Cookie{proxyCookie}}
			w := req.serve(s)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.NotNil(t, got)
			assert.Empty(t, got.Values("Authorization"))
			assert.Empty(t, got.Values("Cookie"))
			// As in upstream, identity headers from the login proxy pass.
			assert.Equal(t, "alice", got.Get("Remote-User"))
			assert.Equal(t, "jwt", got.Get("Cf-Access-Jwt-Assertion"))

			w = req.serve(s)
			assert.Equal(t, http.StatusUnauthorized, w.Code, "second use")
		})
	}

	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	w := uiReq{method: http.MethodGet, path: "/v1/models", headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "a token for another path")
}

func TestServer_UITokenLoadModelWithSpace(t *testing.T) {
	s, local, _ := uiAuthServer(t, uiAuthTestConfig)
	var gotPath string
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}
	token := mintToken(t, s, http.MethodGet, "/upstream/my%20model/")
	w := uiReq{method: http.MethodGet, path: "/upstream/my%20model/?_=123", headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "/", gotPath)

	token = mintToken(t, s, http.MethodGet, "/upstream/my%20model/")
	w = uiReq{method: http.MethodGet, path: "/upstream/my%20model/v1/models", headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "a Load token opens no other upstream path")
}

func TestServer_UITokenRealtimeCookie(t *testing.T) {
	s, local, _ := uiAuthServer(t, uiAuthTestConfig)
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Values("Cookie"))
		w.WriteHeader(http.StatusOK)
	}

	w := requestTokenWithPrefix(s, http.MethodGet, "/v1/realtime", "/prefix")
	require.Equal(t, http.StatusOK, w.Code)
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	c := cookies[0]
	assert.Equal(t, auth.UITokenCookie, c.Name)
	assert.Equal(t, "/prefix/v1/realtime", c.Path)
	assert.Equal(t, 120, c.MaxAge)
	assert.True(t, c.HttpOnly)
	assert.False(t, c.Secure)
	assert.Equal(t, http.SameSiteStrictMode, c.SameSite)

	socket := func(origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
		return uiReq{method: http.MethodGet, path: "/v1/realtime?model=m1", headers: map[string]string{
			"Origin": origin, "Connection": "Upgrade", "Upgrade": "websocket",
		}, cookies: []*http.Cookie{cookie}}.serve(s)
	}
	assert.Equal(t, http.StatusOK, socket("http://swap.test", c).Code, "first socket")
	assert.Equal(t, http.StatusForbidden, socket("http://swap.test", c).Code, "a spent cookie gives no inference")

	w = requestToken(s, http.MethodGet, "/v1/realtime")
	c = w.Result().Cookies()[0]
	assert.Equal(t, http.StatusUnauthorized, socket("http://evil.test", c).Code, "cross-origin socket")
	assert.Equal(t, http.StatusForbidden, socket("http://swap.test", c).Code, "the refused token is gone")

	secure := uiReq{method: http.MethodPost, path: uiTokenPath, body: `{"method":"GET","path":"/v1/realtime","prefix":"/a/b"}`, headers: map[string]string{
		"Sec-Fetch-Site": "same-origin", "Referer": "https://swap.test/a/b/ui/",
	}}.serve(s)
	require.Equal(t, http.StatusOK, secure.Code)
	assert.True(t, secure.Result().Cookies()[0].Secure)
	assert.Equal(t, "/a/b/v1/realtime", secure.Result().Cookies()[0].Path)

	w = requestToken(s, http.MethodPost, "/v1/chat/completions")
	assert.Empty(t, w.Result().Cookies(), "only the realtime token is a cookie")
}

// The cookie path comes from the prefix in the token request, not from the
// Referer, and an empty prefix gives /v1/realtime, never /.
func TestServer_UITokenRealtimeCookiePrefix(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	cookiePath := func(prefix string) string {
		w := requestTokenWithPrefix(s, http.MethodGet, "/v1/realtime", prefix)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Len(t, w.Result().Cookies(), 1)
		return w.Result().Cookies()[0].Path
	}
	assert.Equal(t, "/v1/realtime", cookiePath(""), "the Referer has /prefix, the body has none")
	assert.Equal(t, "/prefix/v1/realtime", cookiePath("/prefix"))
	assert.Equal(t, "/a/llama-swap/v1/realtime", cookiePath("/a/llama-swap"))
	assert.Equal(t, "/my%20swap/v1/realtime", cookiePath("/my%20swap"))

	for _, prefix := range []string{
		"/", "prefix", "/prefix/", "//prefix", "/a//b", "/a/./b", "/a/../b", "/a..b",
		"/a?b", "/a#b", "/a;b", "/a b", "/a\tb", "/a\x00b", "/a\x7fb", "/\u00e4",
		"http://evil.test/x", "//evil.test/x", "/a\\b",
	} {
		w := requestTokenWithPrefix(s, http.MethodGet, "/v1/realtime", prefix)
		assert.Equal(t, http.StatusBadRequest, w.Code, "prefix %q", prefix)
		assert.Empty(t, w.Result().Cookies(), "prefix %q", prefix)
	}
	w := requestTokenWithPrefix(s, http.MethodPost, "/v1/chat/completions", "/a/../b")
	assert.Equal(t, http.StatusBadRequest, w.Code, "every token request checks the prefix")
}

func TestServer_UITokenInflightLabel(t *testing.T) {
	s, local, _ := uiAuthServer(t, uiAuthTestConfig)
	var metadata map[string]string
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		entries := s.inflight.Current().Requests
		require.Len(t, entries, 1)
		metadata = entries[0].Metadata
		w.WriteHeader(http.StatusOK)
	}

	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	w := uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: bearer(token)}.serve(s)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, map[string]string{"client": "llama-swap UI"}, metadata)

	w = uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: bearer("sk-good")}.serve(s)
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, metadata, "client")
}

func TestServer_UIAuthTailcatWithoutAdmin(t *testing.T) {
	s := newTailcatPolicyServer(t, "auth:\n  - use: uiAuth\n    settings: {mode: none}\n")
	r := tailcatRequest(http.MethodPost, "/v1/chat/completions", `{"model":"public"}`)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	s.ServeTailcatHTTP(w, r)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	r = tailcatRequest(http.MethodPost, uiTokenPath, `{"method":"POST","path":"/v1/chat/completions"}`)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w = httptest.NewRecorder()
	s.ServeTailcatHTTP(w, r)
	assert.Equal(t, http.StatusNotFound, w.Code, "no token route on Tailcat")
}
