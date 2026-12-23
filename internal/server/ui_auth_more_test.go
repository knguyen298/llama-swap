package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mostlygeek/llama-swap/internal/auth"
	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/mostlygeek/llama-swap/internal/logmon"
	"github.com/mostlygeek/llama-swap/internal/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_UITokenAsBasicPassword(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("llama-swap:"+token))
	for name, headers := range map[string]map[string]string{
		"no browser headers": {"Authorization": basic},
		"same-origin":        {"Authorization": basic, "Sec-Fetch-Site": "same-origin"},
	} {
		w := uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: headers}.serve(s)
		assert.Equal(t, http.StatusUnauthorized, w.Code, name)
	}
}

func TestServer_UIAuthUpstreamApps(t *testing.T) {
	yaml := withConfig(t, "      mode: none\n", "      mode: none\n      upstreamApps: true\n      models: [m1]\n")
	s, local, _ := uiAuthServer(t, yaml)
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Values("Cookie"))
		w.WriteHeader(http.StatusOK)
	}
	proxyCookie := []*http.Cookie{{Name: "authelia_session", Value: "proxy-login"}}
	cases := []struct {
		name string
		req  uiReq
		want int
	}{
		{"app page of a listed model", uiReq{method: http.MethodGet, path: "/upstream/m1/", headers: uiPage, cookies: proxyCookie}, http.StatusOK},
		{"deeper app path", uiReq{method: http.MethodGet, path: "/upstream/m1/v1/models", headers: uiPage}, http.StatusOK},
		{"model outside models", uiReq{method: http.MethodGet, path: "/upstream/my%20model/", headers: uiPage}, http.StatusForbidden},
		{"still no inference", uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: uiPage}, http.StatusForbidden},
		{"still operator", uiReq{method: http.MethodGet, path: "/api/version", headers: uiPage}, http.StatusOK},
		{"cross-site app page", uiReq{method: http.MethodGet, path: "/upstream/m1/", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}}, http.StatusUnauthorized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := c.req.serve(s)
			assert.Equal(t, c.want, w.Code, w.Body.String())
		})
	}
}

func TestServer_UITokenModelsLimit(t *testing.T) {
	yaml := withConfig(t, "      mode: none\n", "      mode: none\n      models: [m1]\n")
	s, _, _ := uiAuthServer(t, yaml)

	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	w := uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: `{"model":"my model"}`, headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "model not allowed")

	token = mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	w = uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: `{"model":"gpu/qwen"}`, headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusForbidden, w.Code, "a peer model outside models")

	token = mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	w = uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())

	token = mintToken(t, s, http.MethodGet, "/upstream/my%20model/")
	w = uiReq{method: http.MethodGet, path: "/upstream/my%20model/", headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusForbidden, w.Code, "a Load token for a model outside models")
}

// A config reload builds a new hook chain, so open tokens stop working.
func TestServer_UITokenConfigReload(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	realtime := requestToken(s, http.MethodGet, "/v1/realtime").Result().Cookies()[0]

	s.authHooks = mustAuthHooks(s.cfg)
	s.routes()

	w := uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	w = uiReq{method: http.MethodGet, path: "/v1/realtime?model=m1", headers: map[string]string{"Origin": "http://swap.test"}, cookies: []*http.Cookie{realtime}}.serve(s)
	assert.Equal(t, http.StatusForbidden, w.Code, "the old cookie is not a credential, so the request is a keyless UI request")

	token = mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	w = uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusOK, w.Code, "a token from the new chain works")
}

// A token request that goes on to a real peer arrives there without the
// token and without cookies. Identity headers from the login proxy pass, as
// in upstream. A peer with enablePassthroughAuth gets the client's
// Authorization, so only the auth middleware keeps the token from it.
func TestServer_UITokenThroughPeer(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("enablePassthroughAuth %v", passthrough), func(t *testing.T) {
			got := make(chan http.Header, 1)
			peerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got <- r.Header.Clone()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[]}`)
			}))
			t.Cleanup(peerServer.Close)

			peerConfig := "proxy: " + peerServer.URL
			if passthrough {
				peerConfig += "\n    enablePassthroughAuth: true"
			}
			yaml := withConfig(t, "proxy: http://gpu.example", peerConfig)
			cfg, err := config.LoadConfigFromReader(strings.NewReader(yaml))
			require.NoError(t, err)
			require.Equal(t, passthrough, cfg.Peers["gpu"].EnablePassthroughAuth)
			peer, err := router.NewPeer(cfg, logmon.NewWriter(io.Discard))
			require.NoError(t, err)
			s := newTestServerWithConfig(cfg, newStubRouter([]string{"m1"}, "local"), peer)
			t.Cleanup(func() { s.store.Close() })

			token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
			w := uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: `{"model":"gpu/qwen"}`,
				headers: map[string]string{"Authorization": "Bearer " + token, "Remote-User": "alice", "Origin": "http://swap.test"},
				cookies: []*http.Cookie{{Name: "authelia_session", Value: "proxy-login"}, {Name: auth.UITokenCookie, Value: "x"}},
			}.serve(s)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())

			var h http.Header
			select {
			case h = <-got:
			case <-time.After(5 * time.Second):
				t.Fatal("the peer got no request")
			}
			assert.Empty(t, h.Values("Authorization"))
			assert.Empty(t, h.Values("X-Api-Key"))
			assert.Empty(t, h.Values("Cookie"))
			assert.Empty(t, h.Values("Origin"), "the peer hop removes browser headers")
			assert.Equal(t, "alice", h.Get("Remote-User"))
		})
	}
}

// The realtime token cookie over a real WebSocket handshake: one cookie opens
// one connection, and a cross-origin handshake with the cookie is refused.
func TestServer_UITokenRealtimeWebSocket(t *testing.T) {
	s, local, _ := uiAuthServer(t, uiAuthTestConfig)
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Values("Cookie"))
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		typ, msg, err := conn.Read(ctx)
		if err != nil {
			return
		}
		_ = conn.Write(ctx, typ, []byte(strings.ToUpper(string(msg))))
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/realtime?model=m1"

	mint := func() *http.Cookie {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+uiTokenPath, strings.NewReader(`{"method":"GET","path":"/v1/realtime"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var body struct{ Token string }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		require.Len(t, resp.Cookies(), 1)
		c := resp.Cookies()[0]
		require.Equal(t, auth.UITokenCookie, c.Name)
		require.Equal(t, body.Token, c.Value)
		return c
	}
	dial := func(origin string, c *http.Cookie) (*websocket.Conn, int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{
			"Origin": {origin},
			"Cookie": {c.Name + "=" + c.Value},
		}})
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return conn, status, err
	}

	cookie := mint()
	conn, status, err := dial(srv.URL, cookie)
	require.NoError(t, err)
	assert.Equal(t, http.StatusSwitchingProtocols, status)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte("hello")))
	_, msg, err := conn.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, "HELLO", string(msg))
	conn.CloseNow()

	_, status, err = dial(srv.URL, cookie)
	assert.Error(t, err)
	assert.Equal(t, http.StatusForbidden, status, "a spent cookie opens no second connection")

	cookie = mint()
	_, status, err = dial("http://evil.test", cookie)
	assert.Error(t, err)
	assert.Equal(t, http.StatusUnauthorized, status, "cross-origin handshake")
	_, status, err = dial(srv.URL, cookie)
	assert.Error(t, err)
	assert.Equal(t, http.StatusForbidden, status, "the refused cookie is spent")
}

// loadModel keeps "/" in a model ID as a path separator, so a Load token for
// such a model must open /upstream/<part>/<part>/.
func TestServer_UITokenLoadModelWithSlash(t *testing.T) {
	yaml := withConfig(t, "  m1:\n", "  org/m2:\n    cmd: llama-server\n    proxy: http://localhost:3\n  m1:\n")
	cfg, err := config.LoadConfigFromReader(strings.NewReader(yaml))
	require.NoError(t, err)
	local := newStubRouter([]string{"m1", "my model", "org/m2"}, "local")
	var gotPath string
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}
	s := newTestServerWithConfig(cfg, local, newStubRouter(nil, ""))
	t.Cleanup(func() { s.store.Close() })

	token := mintToken(t, s, http.MethodGet, "/upstream/org/m2/")
	w := uiReq{method: http.MethodGet, path: "/upstream/org/m2/?_=1", headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "/", gotPath)

	w = requestToken(s, http.MethodGet, "/upstream/org/m2/v1/")
	assert.Equal(t, http.StatusForbidden, w.Code, "a deeper path of a model with a slash")
}

func TestServer_UIAuthIncognito(t *testing.T) {
	type seen struct {
		header      string
		skipCapture bool
	}
	serve := func(t *testing.T, yaml string, req func(s *Server) uiReq) seen {
		t.Helper()
		s, local, _ := uiAuthServer(t, yaml)
		var got *seen
		local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
			got = &seen{r.Header.Get("X-Llama-Swap-No-Capture"), canSkipCaptures(r)}
			w.WriteHeader(http.StatusOK)
		}
		q := req(s)
		q.headers["X-Llama-Swap-No-Capture"] = "true"
		w := q.serve(s)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotNil(t, got)
		return *got
	}
	sameOrigin := func() map[string]string {
		return map[string]string{"Sec-Fetch-Site": "same-origin", "Referer": "http://swap.test/ui/"}
	}

	t.Run("token request", func(t *testing.T) {
		got := serve(t, uiAuthTestConfig, func(s *Server) uiReq {
			token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
			return uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: bearer(token)}
		})
		assert.Equal(t, seen{"true", true}, got)
	})

	t.Run("keyless UI request", func(t *testing.T) {
		yaml := withConfig(t, "      mode: none\n", "      mode: none\n      upstreamApps: true\n")
		got := serve(t, yaml, func(*Server) uiReq {
			return uiReq{method: http.MethodGet, path: "/upstream/m1/", headers: sameOrigin()}
		})
		assert.Equal(t, seen{"true", true}, got)
	})

	t.Run("without the hook", func(t *testing.T) {
		yaml := withConfig(t, "  - use: uiAuth\n    settings:\n      mode: none\n",
			"  - use: anonymous\n    settings:\n      grants: [inference, {model: \"**\"}]\n")
		got := serve(t, yaml, func(*Server) uiReq {
			return uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: sameOrigin()}
		})
		assert.Equal(t, seen{"", false}, got)
	})
}

// A request that presents a token spends it, so the right path after a
// wrong one gets a 401 too.
func TestServer_UITokenAnyUseSpends(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	w := uiReq{method: http.MethodPost, path: "/v1/completions", body: chatBody, headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "wrong path")
	w = uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: bearer(token)}.serve(s)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "then the right path")
}

// With a token in Authorization, the token decides, and an X-API-Key
// beside it changes nothing.
func TestServer_UITokenWithXAPIKey(t *testing.T) {
	s, _, _ := uiAuthServer(t, uiAuthTestConfig)
	token := mintToken(t, s, http.MethodPost, "/v1/chat/completions")
	headers := bearer(token)
	headers["X-API-Key"] = "sk-x"
	w := uiReq{method: http.MethodPost, path: "/v1/chat/completions", body: chatBody, headers: headers}.serve(s)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestServer_CanMintUIToken(t *testing.T) {
	withCredential := func(c auth.Credential) *http.Request {
		id := &auth.Identity{}
		id.SetCredential(c)
		r := httptest.NewRequest(http.MethodPost, uiTokenPath, nil)
		return r.WithContext(auth.NewContext(r.Context(), id))
	}
	assert.True(t, canMintUIToken(withCredential(auth.CredentialUI)))
	for _, c := range []auth.Credential{auth.CredentialNone, auth.CredentialBasic, auth.CredentialBearer, auth.CredentialHeader, auth.CredentialUIToken} {
		assert.False(t, canMintUIToken(withCredential(c)), c.String())
	}
	assert.False(t, canMintUIToken(httptest.NewRequest(http.MethodPost, uiTokenPath, nil)), "no identity")
}
