package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/mostlygeek/llama-swap/internal/auth"
	"github.com/mostlygeek/llama-swap/internal/auth/grant"
	"github.com/mostlygeek/llama-swap/internal/swaputil"
)

const uiTokenPath = "/api/ui/token"

// uiTokenRequest names the request that the UI sends next with the token.
type uiTokenRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// newUITokenHandler serves POST /api/ui/token for a chain with a uiAuth
// hook. It makes a one-use token for one model request from the Playground,
// the Help page or the Load button. mux and access are the routes that
// routes() builds, read at request time.
func (s *Server) newUITokenHandler(tokens *auth.UITokenTable, mux *http.ServeMux, access map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// An API key with only operator must not turn into inference.
		if id := auth.FromRequest(r); id == nil || id.Credential() != auth.CredentialUI {
			swaputil.SendResponse(w, r, http.StatusForbidden, "forbidden: only the web UI can make tokens")
			return
		}

		var body uiTokenRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil || body.Method == "" {
			swaputil.SendResponse(w, r, http.StatusBadRequest, "bad request: expected {\"method\": ..., \"path\": ...}")
			return
		}
		u, err := url.ParseRequestURI(body.Path)
		if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery ||
			!strings.HasPrefix(u.Path, "/") {
			swaputil.SendResponse(w, r, http.StatusBadRequest, "bad request: path must be a path without a query")
			return
		}

		need, ok := s.uiTokenGrant(mux, access, body.Method, u)
		if !ok {
			swaputil.SendResponse(w, r, http.StatusForbidden, "forbidden: no UI token for this request")
			return
		}
		escaped := u.EscapedPath()
		tok, err := tokens.Mint(body.Method, escaped, need)
		if errors.Is(err, auth.ErrUITokensFull) {
			w.Header().Set("Retry-After", "1")
			swaputil.SendResponse(w, r, http.StatusTooManyRequests, "too many open UI tokens")
			return
		}
		if err != nil {
			swaputil.SendResponse(w, r, http.StatusInternalServerError, "internal error: "+err.Error())
			return
		}
		s.logs.ProxyLogs.Infof("ui token %s made for %s %s from %s", tok.Name, body.Method, escaped, clientIP(r))

		ttl := int(auth.UITokenTTL.Seconds())
		if body.Method == http.MethodGet && escaped == "/v1/realtime" {
			// The session cookie's scope gives the UI's prefix and Secure.
			scope := uiSessionCookieFor(r)
			http.SetCookie(w, &http.Cookie{
				Name:     auth.UITokenCookie,
				Value:    tok.Value,
				Path:     strings.TrimSuffix(scope.Path, "/") + "/v1/realtime",
				MaxAge:   ttl,
				HttpOnly: true,
				Secure:   scope.Secure,
				SameSite: http.SameSiteStrictMode,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Token     string `json:"token"`
			ExpiresIn int    `json:"expiresIn"`
		}{tok.Value, ttl})
	}
}

// uiTokenGrant returns the access grant of the route that method and u
// reach. It accepts routes that need inference, and GET /upstream/<model>/
// for the Load button.
func (s *Server) uiTokenGrant(mux *http.ServeMux, access map[string]string, method string, u *url.URL) (grant.Grant, bool) {
	// For a path that is not clean, the mux returns the pattern of the path
	// it redirects to, which is not the path the token would be bound to.
	clean := path.Clean(u.Path)
	if strings.HasSuffix(u.Path, "/") && clean != "/" {
		clean += "/"
	}
	if clean != u.Path {
		return grant.Grant{}, false
	}
	_, pattern := mux.Handler(&http.Request{Method: method, URL: u, Header: http.Header{}})
	switch access[pattern] {
	case grant.Inference.Name():
		return grant.Inference, true
	case grant.Upstream.Name():
		rest, isUpstream := strings.CutPrefix(u.Path, "/upstream/")
		if method != http.MethodGet || !isUpstream || !strings.HasSuffix(rest, "/") {
			return grant.Grant{}, false
		}
		_, _, remaining, found := swaputil.FindModelInPath(s.cfg, "/"+rest)
		return grant.Upstream, found && remaining == "/"
	}
	return grant.Grant{}, false
}
