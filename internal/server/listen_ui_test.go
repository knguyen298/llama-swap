package server

import (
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

// routeRequest builds a request that the mux matches to pattern.
func routeRequest(pattern string) *http.Request {
	method, path := http.MethodGet, pattern
	if m, p, ok := strings.Cut(pattern, " "); ok {
		method, path = m, p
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
	return httptest.NewRequest(method, path, nil)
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
		if _, matched := s.mux.Handler(routeRequest(pattern)); matched != pattern {
			t.Errorf("the sample request for %q matched %q; fix routeRequest", pattern, matched)
			continue
		}
		for _, l := range listeners {
			mainHook.calls, uiHook.calls = 0, 0
			w := httptest.NewRecorder()
			l.serve(w, routeRequest(pattern))
			if need == "" {
				assert.Zero(t, mainHook.calls+uiHook.calls, "%s listener, public route %q ran an auth hook", l.name, pattern)
				continue
			}
			assert.Equal(t, http.StatusUnauthorized, w.Code, "%s listener, route %q", l.name, pattern)
			assert.Equal(t, 1, l.ran.calls, "%s listener, route %q: its own hooks must run", l.name, pattern)
			assert.Zero(t, l.other.calls, "%s listener, route %q: the other listener's hooks ran", l.name, pattern)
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

	_, err := New(config.Config{UIAuth: []config.AuthHook{{Use: config.AuthHookAuthFile, Settings: &config.AuthAuthFileSettings{Path: "/does/not/exist.yaml"}}}},
		logmon.NewGroup(io.Discard, true, true, true), nil, nil, BuildInfo{}, nil, nil, nil, nil)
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
