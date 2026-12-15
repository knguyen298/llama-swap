package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mostlygeek/llama-swap/internal/auth"
	"github.com/mostlygeek/llama-swap/internal/chain"
	"github.com/mostlygeek/llama-swap/internal/swaputil"
)

const uiSessionCookie = "llama-swap-ui-session"
const uiSessionPath = "/api/ui/session"
const uiRequestHeader = "X-Llama-Swap-UI"
const uiAuthModeHeader = "X-Llama-Swap-UI-Auth"

// Share the encryption key across config reloads. Each request still checks
// the key inside the cookie against the current auth hooks.
var uiSessionCipher = sync.OnceValue(func() cipher.AEAD {
	key := make([]byte, 32)
	rand.Read(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return aead
})

// newUISessionHandler serves the UI's session check and key sign-in. With a
// uiAuth hook (tokens not nil), the sign-in is off, and every check reports
// the hook's mode in uiAuthModeHeader. A failed check reports it too, so the
// UI sends the browser back through the login proxy and never shows the key
// form.
func newUISessionHandler(authMW chain.Middleware, tokens *auth.UITokenTable) http.Handler {
	var signIn http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		swaputil.SendResponse(w, r, http.StatusNotFound, "not found: the key sign-in is off while the uiAuth hook is set")
	})
	if tokens == nil {
		limits := newUISignInLimits()
		signIn = limitUISignIn(func(peer string) bool {
			return limits.allow(peer, time.Now())
		}, authMW(http.HandlerFunc(issueUISession)))
	}
	check := authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case http.MethodGet:
			// A probe verifies the browser session. Key submissions use POST.
			probe := r.Clone(r.Context())
			probe.Header.Del("Authorization")
			probe.Header.Del("X-API-Key")
			if tokens != nil {
				w.Header().Set(uiAuthModeHeader, tokens.Mode())
			}
			check.ServeHTTP(w, probe)
		case http.MethodPost:
			signIn.ServeHTTP(w, r)
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
}

func limitUISignIn(allow func(peer string) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, source := swaputil.ExtractAPIKeyWithSource(r)
		if !swaputil.SameOriginUIRequest(r) || source != swaputil.KeySourceBearer {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if !allow(r.RemoteAddr) {
			w.Header().Set("Retry-After", "1")
			swaputil.SendResponse(w, r, http.StatusTooManyRequests, "too many sign-in attempts")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func issueUISession(w http.ResponseWriter, r *http.Request) {
	key := swaputil.ExtractAPIKey(r)
	value := base64.RawURLEncoding.EncodeToString(uiSessionCipher().Seal(nil, nil, []byte(key), nil))
	if len(value) > 3800 {
		swaputil.SendResponse(w, r, http.StatusBadRequest, "API key is too long for a browser session")
		return
	}

	prefix, secure := uiCookieScope(r)
	http.SetCookie(w, &http.Cookie{
		Name:     uiSessionCookie,
		Value:    value,
		Path:     prefix + "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

// uiCookieScope returns the mount prefix of the UI page that sent r, read
// from its Referer, and whether a cookie for it must be Secure. The session
// cookie uses both. The realtime token cookie uses only secure; its prefix
// comes from the token request (see validUIPrefix).
func uiCookieScope(r *http.Request) (prefix string, secure bool) {
	ref, _ := url.Parse(r.Referer())
	if ref != nil {
		if p, ok := strings.CutSuffix(ref.EscapedPath(), "/ui/"); ok {
			prefix = p
		}
	}
	secure = r.TLS != nil || (ref != nil && ref.Scheme == "https") || strings.HasPrefix(r.Header.Get("Origin"), "https://")
	return prefix, secure
}

// Return separate requests for auth hooks and downstream handlers so neither
// the session cookie nor its decoded API key can reach an upstream or capture.
//
// With accept false, for a chain with a uiAuth hook, the session cookie is
// not read, so a cookie from an earlier sign-in cannot turn the hook off.
// The handler's copy then loses the whole Cookie header, so the login
// proxy's cookie never reaches a model server, a peer or an upstream app.
// The hooks' copy keeps the other cookies, such as the realtime token.
func uiSessionAuthRequests(r *http.Request, accept bool) (request, credentials *http.Request) {
	if !accept {
		if len(r.Header.Values("Cookie")) == 0 {
			return r, r
		}
		request = r.Clone(r.Context())
		request.Header.Del("Cookie")
		return request, withoutCookie(r, uiSessionCookie)
	}
	session, err := r.Cookie(uiSessionCookie)
	if err != nil {
		return r, r
	}
	clean := withoutCookie(r, uiSessionCookie)

	if r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" ||
		!swaputil.SameOriginUIRequest(r) {
		return clean, clean
	}
	value, err := base64.RawURLEncoding.DecodeString(session.Value)
	if err != nil {
		return clean, clean
	}
	key, err := uiSessionCipher().Open(nil, nil, value, nil)
	if err != nil {
		return clean, clean
	}
	check := clean.Clone(clean.Context())
	check.Header.Set("Authorization", "Bearer "+string(key))
	return clean, check
}

// withoutCookie returns a copy of r without the cookie name.
func withoutCookie(r *http.Request, name string) *http.Request {
	out := r.Clone(r.Context())
	out.Header.Del("Cookie")
	for _, cookie := range r.Cookies() {
		if cookie.Name != name {
			out.AddCookie(cookie)
		}
	}
	return out
}
