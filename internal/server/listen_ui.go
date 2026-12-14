package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mostlygeek/llama-swap/internal/auth"
	"github.com/mostlygeek/llama-swap/internal/chain"
	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/mostlygeek/llama-swap/internal/logmon"
	"github.com/mostlygeek/llama-swap/internal/swaputil"
)

// The -listen-ui listener serves the same handler as the main listener. Its
// requests carry a context mark, and createAuthMiddleware uses the mark to
// run the uiAuth chain in place of auth.

type uiRequestContextKey struct{}

func markUIRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, uiRequestContextKey{}, true)
}

// listener names the listener a request came in on.
type listener int

const (
	listenerMain listener = iota
	listenerUI
	listenerTailcat
)

// requestListener reports the listener a request came in on. Only
// ServeUIHTTP and ServeTailcatHTTP mark a request, so a client can't choose.
// The Tailcat mark wins, so a Tailcat request is never a UI request.
func requestListener(ctx context.Context) listener {
	if isTailcatRequest(ctx) {
		return listenerTailcat
	}
	if marked, _ := ctx.Value(uiRequestContextKey{}).(bool); marked {
		return listenerUI
	}
	return listenerMain
}

// newUIAuthHooks builds the chain for the -listen-ui listener: uiAuth, or
// authHooks itself when uiAuth is not set. Without -listen-ui it builds
// nothing, so an unused uiAuth can't stop startup or a reload.
func newUIAuthHooks(cfg config.Config, authHooks []auth.Hook, log auth.Logger) ([]auth.Hook, error) {
	if !cfg.UIListenerEnabled() {
		return nil, nil
	}
	if cfg.UIAuth == nil {
		return authHooks, nil
	}
	hooks, err := auth.NewHooksFor("uiAuth", cfg.UIAuth, log)
	if err != nil {
		return nil, fmt.Errorf("building uiAuth hooks: %w", err)
	}
	return hooks, nil
}

// ServeUIHTTP serves a request from the -listen-ui listener. It runs the same
// handler as ServeHTTP, but the auth middleware uses the uiAuth chain.
func (s *Server) ServeUIHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.UIListenerEnabled() {
		http.NotFound(w, r)
		return
	}
	s.handler.ServeHTTP(w, r.WithContext(markUIRequest(r.Context())))
}

// createAuthMiddleware returns the auth middleware of every route that needs
// a grant. It is the one place that picks a hook list: uiAuthHooks for the
// -listen-ui listener, authHooks for the main and Tailcat listeners. While
// -listen-ui is set, the main listener ignores the UI session cookie, so it
// accepts only credentials the client sends itself.
func (s *Server) createAuthMiddleware() chain.Middleware {
	logger := s.logs.ProxyLogs
	main := runAuthChain(s.authHooks, !s.cfg.UIListenerEnabled(), logger)
	tailcat := runAuthChain(s.authHooks, true, logger)
	ui := runAuthChain(s.uiAuthHooks, true, logger)
	return func(next http.Handler) http.Handler {
		mainNext, tailcatNext := main(next), tailcat(next)
		uiNext := refuseCrossOriginWebSocket(logger, ui(uiListenerAllowed(logger, next)))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch requestListener(r.Context()) {
			case listenerUI:
				uiNext.ServeHTTP(w, r)
			case listenerTailcat:
				tailcatNext.ServeHTTP(w, r)
			default:
				mainNext.ServeHTTP(w, r)
			}
		})
	}
}

// refuseCrossOriginWebSocket refuses a WebSocket upgrade on the UI listener
// whose Origin is another host, whatever credential it carries. Browsers
// don't run CORS checks on WebSockets, and the proxy's login cookie goes
// with the upgrade.
func refuseCrossOriginWebSocket(logger *logmon.Monitor, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && swaputil.IsWebSocketUpgrade(r) {
			if u, err := url.Parse(origin); err != nil || !strings.EqualFold(u.Host, r.Host) {
				logger.Infof("forbidden: cross-origin WebSocket %s %s from %q", r.Method, r.URL.Path, origin)
				swaputil.SendResponse(w, r, http.StatusForbidden, "forbidden: cross-origin WebSocket")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// uiListenerAllowed runs after the UI listener's chain allows a request.
//
// A request allowed with no credential of its own (the allow hook) relies
// on the proxy's login, which the browser sends with requests other sites
// start too. Those get a 403, with the rule isCrossSiteBasicAuth uses.
//
// Then it removes the Cookie header. The session cookie was already used,
// and the proxy's login cookie must not reach model servers or peers.
func uiListenerAllowed(logger *logmon.Monitor, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := auth.FromRequest(r); id != nil && id.Credential() == auth.CredentialNone && isCrossSiteRequest(r) {
			logger.Infof("forbidden: cross-site %s %s on the UI listener", r.Method, r.URL.Path)
			swaputil.SendResponse(w, r, http.StatusForbidden, "forbidden: cross-site request")
			return
		}
		if r.Header.Get("Cookie") != "" {
			r = r.Clone(r.Context())
			r.Header.Del("Cookie")
		}
		next.ServeHTTP(w, r)
	})
}

const uiOnOtherListenerMessage = "not found: the web UI is served on the -listen-ui address"

// uiOnOtherListener reports a request to the main listener while -listen-ui
// is set. The main listener ignores the UI session cookie then, so the web
// UI could not sign in there.
func (s *Server) uiOnOtherListener(r *http.Request) bool {
	return s.cfg.UIListenerEnabled() && requestListener(r.Context()) == listenerMain
}

// uiListenerPage answers the web UI's pages with a 404 on the main listener
// while -listen-ui is set.
func (s *Server) uiListenerPage(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.uiOnOtherListener(r) {
			swaputil.SendResponse(w, r, http.StatusNotFound, uiOnOtherListenerMessage)
			return
		}
		next(w, r)
	}
}

// uiListenerSignIn refuses a sign-in on the main listener while -listen-ui is
// set, so no session cookie is issued where it would be ignored. The GET
// probe still goes through the auth chain.
func (s *Server) uiListenerSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && s.uiOnOtherListener(r) {
			w.Header().Set("Cache-Control", "no-store")
			swaputil.SendResponse(w, r, http.StatusNotFound, uiOnOtherListenerMessage)
			return
		}
		next.ServeHTTP(w, r)
	})
}
