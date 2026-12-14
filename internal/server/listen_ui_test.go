package server

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mostlygeek/llama-swap/internal/auth"
	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/mostlygeek/llama-swap/internal/logmon"
	"github.com/mostlygeek/llama-swap/internal/store/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// uiListenerServer is a test server with -listen-ui set.
func uiListenerServer(t *testing.T, cfg config.Config) *Server {
	t.Helper()
	cfg.SetUIListenerEnabled(true)
	s := newTestServerWithConfig(cfg, newStubRouter([]string{"m1"}, "ok"), newStubRouter(nil, ""))
	t.Cleanup(func() { s.store.Close() })
	return s
}

var routeWildcard = regexp.MustCompile(`\{[^}]*\}`)

// routeRequests builds requests that the mux matches to pattern: one with
// the pattern's method, or one for each common method when it has none.
// GET requests come once more as a WebSocket upgrade.
func routeRequests(pattern string) []*http.Request {
	methods, path := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete}, pattern
	if m, p, ok := strings.Cut(pattern, " "); ok {
		methods, path = []string{m}, p
	}
	path = routeWildcard.ReplaceAllStringFunc(path, func(w string) string {
		switch {
		case w == "{$}":
			return ""
		case strings.HasSuffix(w, "...}"):
			return "sample/rest"
		default:
			return "sample"
		}
	})
	var out []*http.Request
	for _, method := range methods {
		out = append(out, httptest.NewRequest(method, path, nil))
		if method == http.MethodGet {
			upgrade := httptest.NewRequest(method, path, nil)
			upgrade.Header.Set("Connection", "Upgrade")
			upgrade.Header.Set("Upgrade", "websocket")
			out = append(out, upgrade)
		}
	}
	return out
}

// TestServer_ListenersUseTheirAuthChain sends a request for every registered
// route to the main and the UI listener. It reads the route table, so a new
// route is covered without editing this test. The hooks deny, so no handler
// runs.
func TestServer_ListenersUseTheirAuthChain(t *testing.T) {
	s := uiListenerServer(t, config.Config{})
	mainHook, uiHook := &stubHook{decision: auth.Deny}, &stubHook{decision: auth.Deny}
	s.authHooks = []auth.Hook{mainHook}
	s.uiAuthHooks = []auth.Hook{uiHook}
	s.routes()
	require.NotEmpty(t, s.routeAccess)

	listeners := []struct {
		name  string
		serve func(http.ResponseWriter, *http.Request)
		ran   *stubHook
		other *stubHook
	}{
		{"main", s.ServeHTTP, mainHook, uiHook},
		{"ui", s.ServeUIHTTP, uiHook, mainHook},
	}
	for pattern, need := range s.routeAccess {
		for _, req := range routeRequests(pattern) {
			if _, matched := s.mux.Handler(req); matched != pattern {
				t.Errorf("the sample %s request for %q matched %q; fix routeRequests", req.Method, pattern, matched)
				continue
			}
			for _, l := range listeners {
				mainHook.calls, uiHook.calls = 0, 0
				w := httptest.NewRecorder()
				l.serve(w, req.Clone(req.Context()))
				what := fmt.Sprintf("%s listener, %s %q (upgrade %t)", l.name, req.Method, pattern, req.Header.Get("Upgrade") != "")
				if need == "" {
					assert.Zero(t, mainHook.calls+uiHook.calls, "%s: a public route ran an auth hook", what)
					continue
				}
				if pattern == uiSessionPath && req.Method != http.MethodGet {
					// The session handler answers other methods with a 405,
					// and refuses a sign-in without a same-origin Bearer key,
					// or on the main listener, before any hook runs.
					assert.Zero(t, mainHook.calls+uiHook.calls, what)
					assert.Contains(t, []int{http.StatusNotFound, http.StatusForbidden, http.StatusMethodNotAllowed}, w.Code, what)
					continue
				}
				assert.Equal(t, http.StatusUnauthorized, w.Code, what)
				assert.Equal(t, 1, l.ran.calls, "%s: its own hooks must run", what)
				assert.Zero(t, l.other.calls, "%s: the other listener's hooks ran", what)
			}
		}
	}
}

// TestServer_TailcatIsNeverUIRequest checks that a Tailcat request runs the
// auth chain, even if its context already carries the UI mark.
func TestServer_TailcatIsNeverUIRequest(t *testing.T) {
	s := newTailcatPolicyServer(t, "")
	s.cfg.SetUIListenerEnabled(true)
	mainHook, uiHook := &stubHook{decision: auth.Deny}, &stubHook{decision: auth.Deny}
	s.authHooks = []auth.Hook{mainHook}
	s.uiAuthHooks = []auth.Hook{uiHook}
	s.routes()

	r := tailcatRequest(http.MethodGet, "/v1/models", "")
	r = r.WithContext(markUIRequest(r.Context()))
	w := httptest.NewRecorder()
	s.ServeTailcatHTTP(w, r)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, 1, mainHook.calls)
	assert.Zero(t, uiHook.calls)
}

// TestServer_NewBuildsUIAuthHooks checks the hooks New builds, which startup
// and config reloads use.
func TestServer_NewBuildsUIAuthHooks(t *testing.T) {
	newServer := func(cfg config.Config) *Server {
		cfg.HealthCheckTimeout = 15
		cfg.SetUIListenerEnabled(true)
		st, err := sqlite.New("", "")
		require.NoError(t, err)
		t.Cleanup(func() { st.Close() })
		s, err := New(cfg, logmon.NewGroup(io.Discard, true, true, true), nil, st, BuildInfo{}, nil, nil, nil, nil)
		require.NoError(t, err)
		t.Cleanup(func() { s.Shutdown(time.Second) })
		return s
	}
	version := func(serve func(http.ResponseWriter, *http.Request), key string) int {
		r := httptest.NewRequest(http.MethodGet, "/api/version", nil)
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		serve(w, r)
		return w.Code
	}

	open := newServer(config.Config{
		RequiredAPIKeys: []string{"k1"},
		UIAuth:          []config.AuthHook{{Use: config.AuthHookAllow}},
	})
	assert.Equal(t, http.StatusOK, version(open.ServeUIHTTP, ""), "uiAuth allow, UI listener")
	assert.Equal(t, http.StatusUnauthorized, version(open.ServeHTTP, ""), "uiAuth allow, main listener")

	same := newServer(config.Config{RequiredAPIKeys: []string{"k1"}})
	assert.Equal(t, http.StatusUnauthorized, version(same.ServeUIHTTP, ""), "uiAuth unset, UI listener without a key")
	assert.Equal(t, http.StatusOK, version(same.ServeUIHTTP, "k1"), "uiAuth unset, UI listener with a key")

	// A uiAuth hook that can't be built stops New only with -listen-ui.
	broken := config.Config{UIAuth: []config.AuthHook{{Use: config.AuthHookAuthFile, Settings: &config.AuthAuthFileSettings{Path: "/does/not/exist.yaml"}}}}
	st, err := sqlite.New("", "")
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })
	unused, err := New(broken, logmon.NewGroup(io.Discard, true, true, true), nil, st, BuildInfo{}, nil, nil, nil, nil)
	require.NoError(t, err, "uiAuth without -listen-ui")
	unused.Shutdown(time.Second)
	broken.SetUIListenerEnabled(true)
	_, err = New(broken, logmon.NewGroup(io.Discard, true, true, true), nil, st, BuildInfo{}, nil, nil, nil, nil)
	assert.ErrorContains(t, err, "uiAuth[0] (authFile)")
}

func TestServer_UIListenerOffWithoutFlag(t *testing.T) {
	s := newTestServerWithConfig(config.Config{}, newStubRouter(nil, ""), newStubRouter(nil, ""))
	t.Cleanup(func() { s.store.Close() })
	w := httptest.NewRecorder()
	s.ServeUIHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func uiChatRequest(key string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m1"}`))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	return r
}

func TestServer_UIAuthAllowOpensOnlyUIListener(t *testing.T) {
	s := uiListenerServer(t, config.Config{
		RequiredAPIKeys: []string{"k1"},
		UIAuth:          []config.AuthHook{{Use: config.AuthHookAllow}},
	})
	serve := func(handler func(http.ResponseWriter, *http.Request), r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	sessionProbe := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, uiSessionPath, nil)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		return r
	}

	assert.Equal(t, http.StatusOK, serve(s.ServeUIHTTP, uiChatRequest("")).Code, "Playground request on the UI listener")
	assert.Equal(t, http.StatusNoContent, serve(s.ServeUIHTTP, sessionProbe()).Code, "session probe on the UI listener")

	assert.Equal(t, http.StatusUnauthorized, serve(s.ServeHTTP, uiChatRequest("")).Code, "chat without a key on the main listener")
	assert.Equal(t, http.StatusUnauthorized, serve(s.ServeHTTP, sessionProbe()).Code, "session probe on the main listener")
	assert.Equal(t, http.StatusOK, serve(s.ServeHTTP, uiChatRequest("k1")).Code, "chat with a key on the main listener")
}

func TestServer_UIListenerWithoutUIAuthFollowsAuth(t *testing.T) {
	s := uiListenerServer(t, config.Config{RequiredAPIKeys: []string{"k1"}})
	for _, c := range []struct {
		key  string
		want int
	}{{"", http.StatusUnauthorized}, {"wrong", http.StatusUnauthorized}, {"k1", http.StatusOK}} {
		w := httptest.NewRecorder()
		s.ServeUIHTTP(w, uiChatRequest(c.key))
		assert.Equal(t, c.want, w.Code, "key %q", c.key)
	}
}

// TestServer_UISessionCookieByListener checks that the main listener ignores
// the UI session cookie while -listen-ui is set, and uses it when it is not.
func TestServer_UISessionCookieByListener(t *testing.T) {
	cfg := config.Config{RequiredAPIKeys: []string{"k1"}}
	withUI := uiListenerServer(t, cfg)
	withoutUI := newTestServerWithConfig(cfg, newStubRouter([]string{"m1"}, "ok"), newStubRouter(nil, ""))
	t.Cleanup(func() { withoutUI.store.Close() })

	browser := func(method, path, key string, cookie *http.Cookie) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Sec-Fetch-Mode", "cors")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		return r
	}

	w := httptest.NewRecorder()
	withUI.ServeUIHTTP(w, browser(http.MethodPost, uiSessionPath, "k1", nil))
	require.Equal(t, http.StatusNoContent, w.Code, "sign-in on the UI listener")
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	cookie := cookies[0]

	for _, c := range []struct {
		name  string
		serve func(http.ResponseWriter, *http.Request)
		want  int
	}{
		{"UI listener", withUI.ServeUIHTTP, http.StatusOK},
		{"main listener with -listen-ui", withUI.ServeHTTP, http.StatusUnauthorized},
		{"main listener without -listen-ui", withoutUI.ServeHTTP, http.StatusOK},
	} {
		w := httptest.NewRecorder()
		c.serve(w, browser(http.MethodGet, "/api/version", "", cookie))
		assert.Equal(t, c.want, w.Code, c.name)
	}

	// The main listener still removes the cookie before the handler.
	local := newStubRouter([]string{"m1"}, "ok")
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie(uiSessionCookie); err == nil {
			t.Error("the UI session cookie reached the upstream")
		}
		w.WriteHeader(http.StatusOK)
	}
	withUI.local = local
	r := uiChatRequest("k1")
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	withUI.ServeHTTP(w, r)
	assert.Equal(t, http.StatusOK, w.Code)
}

// TestServer_UIOnMainListenerWithListenUI checks what a browser gets when it
// opens the web UI on the main listener while -listen-ui is set.
func TestServer_UIOnMainListenerWithListenUI(t *testing.T) {
	withUI := uiListenerServer(t, config.Config{RequiredAPIKeys: []string{"k1"}})
	withoutUI := newTestServerWithConfig(config.Config{RequiredAPIKeys: []string{"k1"}}, newStubRouter(nil, ""), newStubRouter(nil, ""))
	t.Cleanup(func() { withoutUI.store.Close() })

	page := func(serve func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		serve(w, httptest.NewRequest(http.MethodGet, "/ui/", nil))
		return w
	}
	w := page(withUI.ServeHTTP)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), "-listen-ui")
	assert.NotContains(t, page(withUI.ServeUIHTTP).Body.String(), "-listen-ui")
	assert.NotContains(t, page(withoutUI.ServeHTTP).Body.String(), "-listen-ui")

	signIn := httptest.NewRequest(http.MethodPost, uiSessionPath, nil)
	signIn.Header.Set("Sec-Fetch-Site", "same-origin")
	signIn.Header.Set("Authorization", "Bearer k1")
	w = httptest.NewRecorder()
	withUI.ServeHTTP(w, signIn)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Empty(t, w.Result().Cookies(), "sign-in on the main listener must not set a cookie")
}

// TestServer_RoutesOnlyRegisteredInRouteTable keeps every route behind the
// routeTable: a route registered on a mux elsewhere would skip the auth chain
// and TestServer_ListenersUseTheirAuthChain.
func TestServer_RoutesOnlyRegisteredInRouteTable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	found := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		f, err := parser.ParseFile(fset, name, src, 0)
		require.NoError(t, err)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return true
			}
			if name == "route_table.go" {
				found++
				return true
			}
			t.Errorf("%s: %s registers a route outside route_table.go; use the routeTable in routes()", fset.Position(call.Pos()), sel.Sel.Name)
			return true
		})
	}
	// route_table.go's own calls must still be found, or this test matches nothing.
	assert.NotZero(t, found, "found no Handle calls in route_table.go")
}

// TestServer_UIListenerRefusesCrossSite checks the UI listener's checks for
// requests that another site starts, with uiAuth allow.
func TestServer_UIListenerRefusesCrossSite(t *testing.T) {
	s := uiListenerServer(t, config.Config{
		RequiredAPIKeys: []string{"k1"},
		UIAuth:          []config.AuthHook{{Use: config.AuthHookAllow}},
	})
	request := func(method, path, site string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(`{"model":"m1"}`))
		r.Host = "llm.example.com"
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
			r.Header.Set("Sec-Fetch-Mode", "no-cors")
		}
		if site != "same-origin" && site != "" {
			r.Header.Set("Origin", "https://other.example.com")
		} else if site == "same-origin" {
			r.Header.Set("Origin", "https://llm.example.com")
		}
		r.Header.Set("Cookie", "authelia_session=login")
		return r
	}
	cases := []struct {
		method, path, contentType string
		upgrade                   bool
	}{
		{http.MethodPost, "/api/models/unload", "", false},
		{http.MethodPost, "/api/models/pause", "", false},
		{http.MethodPost, "/v1/chat/completions", "text/plain", false},
		{http.MethodGet, "/unload", "", false},
		{http.MethodGet, "/v1/realtime?model=m1", "", true},
	}
	for _, c := range cases {
		for _, site := range []string{"same-site", "cross-site", "same-origin"} {
			r := request(c.method, c.path, site)
			if c.contentType != "" {
				r.Header.Set("Content-Type", c.contentType)
			}
			if c.upgrade {
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "websocket")
			}
			w := httptest.NewRecorder()
			s.ServeUIHTTP(w, r)
			if site == "same-origin" {
				assert.NotEqual(t, http.StatusForbidden, w.Code, "%s %s %s", site, c.method, c.path)
			} else {
				assert.Equal(t, http.StatusForbidden, w.Code, "%s %s %s", site, c.method, c.path)
			}
		}
	}

	// No fetch metadata: Origin is compared with Host on requests that
	// change state.
	r := request(http.MethodPost, "/api/models/pause", "")
	r.Header.Set("Origin", "https://other.example.com")
	w := httptest.NewRecorder()
	s.ServeUIHTTP(w, r)
	assert.Equal(t, http.StatusForbidden, w.Code, "POST with a foreign Origin and no fetch metadata")

	// A link from another site to the web UI still opens it.
	r = request(http.MethodGet, "/ui/", "cross-site")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	w = httptest.NewRecorder()
	s.ServeUIHTTP(w, r)
	assert.NotEqual(t, http.StatusForbidden, w.Code, "cross-site navigation to /ui/")
	r = request(http.MethodGet, "/running", "cross-site")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	w = httptest.NewRecorder()
	s.ServeUIHTTP(w, r)
	assert.Equal(t, http.StatusForbidden, w.Code, "cross-site navigation to an API page")

	// Clients that send neither fetch metadata nor Origin, such as a script
	// through the proxy, are not browsers on another site.
	r = httptest.NewRequest(http.MethodPost, "/api/models/pause", nil)
	w = httptest.NewRecorder()
	s.ServeUIHTTP(w, r)
	assert.Equal(t, http.StatusOK, w.Code, "client without fetch metadata or Origin")

	// A WebSocket from another origin gets a 403 whatever the credential.
	keyed := uiListenerServer(t, config.Config{RequiredAPIKeys: []string{"k1"}})
	r = httptest.NewRequest(http.MethodGet, "/v1/realtime?model=m1", nil)
	r.Host = "llm.example.com"
	r.Header.Set("Origin", "https://other.example.com")
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Authorization", "Bearer k1")
	w = httptest.NewRecorder()
	keyed.ServeUIHTTP(w, r)
	assert.Equal(t, http.StatusForbidden, w.Code, "cross-origin WebSocket with a key")
}

// TestServer_UIListenerDropsCookies checks that no cookie from the UI
// listener, such as the proxy's login, reaches a local model or a peer.
func TestServer_UIListenerDropsCookies(t *testing.T) {
	s := uiListenerServer(t, config.Config{
		RequiredAPIKeys: []string{"k1"},
		UIAuth:          []config.AuthHook{{Use: config.AuthHookAllow}},
	})
	var reached []string
	record := func(name string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			reached = append(reached, name)
			assert.Empty(t, r.Header.Get("Cookie"), "%s got a cookie", name)
			w.WriteHeader(http.StatusOK)
		}
	}
	local, peer := newStubRouter([]string{"m1"}, ""), newStubRouter([]string{"p1"}, "")
	local.serveHTTP, peer.serveHTTP = record("local"), record("peer")
	s.local, s.peer = local, peer

	for _, model := range []string{"m1", "p1"} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Cookie", "authelia_session=login; other=1")
		w := httptest.NewRecorder()
		s.ServeUIHTTP(w, r)
		assert.Equal(t, http.StatusOK, w.Code, model)
	}
	assert.Equal(t, []string{"local", "peer"}, reached)
}
