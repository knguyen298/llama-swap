package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/mostlygeek/llama-swap/internal/auth/grant"
	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/mostlygeek/llama-swap/internal/swaputil"
)

const (
	// UITokenTTL is how long a UI token stays open after it is made.
	UITokenTTL = 120 * time.Second
	// UITokenCookie carries a token on the realtime WebSocket, where a
	// browser cannot set a header.
	UITokenCookie = "llama-swap-ui-token"
	// UIRealtimePath is the only route where that cookie is a credential.
	UIRealtimePath = "/v1/realtime"

	uiTokenLimit = 256
)

// uiNoCapture lets the UI's Incognito setting keep its requests out of the
// capture store. It is the only header flag that the hook gives.
var uiNoCapture = grant.AllowHeaderFlag(FlagNoCapture)

// ErrUITokensFull means that the table holds uiTokenLimit open tokens.
var ErrUITokensFull = errors.New("too many open UI tokens")

// hookUIAuth trusts a reverse proxy in front of llama-swap to log users in.
// A keyless request from the UI's own page goes to upstream's anonymous
// code with a fixed grant list, operator first. The Playground and the Help
// page get a one-use token for each model request; see Mint.
//
// The hook judges one credential per request. Every readable key that is
// not an open token gets Deny, so a wrong API key still gets a 401.
type hookUIAuth struct {
	mode   string
	models []grant.Grant
	// uiPage is upstream's anonymous hook with the grants of a request from
	// the UI page.
	uiPage authorizer
	now    func() time.Time

	mu     sync.Mutex
	tokens []uiToken
}

// uiToken is one open token. The table keeps the token's SHA-256, never the
// token itself.
type uiToken struct {
	digest       [sha256.Size]byte
	method, path string
	access       grant.Grant
	expires      time.Time
}

func newHookUIAuth(s config.AuthHookSettings, log Logger) (authorizer, error) {
	settings := s.(*config.AuthUIAuthSettings)
	if settings.Mode != config.UIAuthModeNone {
		return nil, fmt.Errorf("settings.mode: unknown mode %q", settings.Mode)
	}
	patterns := settings.Models
	if patterns == nil {
		patterns = []string{"**"}
	}
	h := &hookUIAuth{mode: settings.Mode, now: time.Now}
	for i, p := range patterns {
		g, err := grant.Parse("model", &p)
		if err != nil {
			return nil, fmt.Errorf("settings.models[%d]: %w", i, err)
		}
		h.models = append(h.models, g)
	}
	pageGrants := grant.List{grant.Operator, uiNoCapture}
	if settings.UpstreamApps {
		pageGrants = append(pageGrants, grant.Upstream)
		pageGrants = append(pageGrants, h.models...)
	}
	page, err := newHookAnonymous(&config.AuthAnonymousSettings{Grants: pageGrants}, log)
	if err != nil {
		return nil, err
	}
	h.uiPage = page
	return h, nil
}

func (h *hookUIAuth) Auth(r *http.Request, id *Identity) (Decision, error) {
	if key, bearer := readableKey(r); key != "" {
		if bearer {
			if tok, ok := h.take(key); ok {
				return h.allowToken(r, id, tok), nil
			}
		}
		return Deny, nil
	}

	// A cookie that holds no open token, such as a spent one or one that
	// another site on the same domain planted, is not a credential. An open
	// token is spent before the origin check, so a cross-site request
	// cannot leave it for a second try.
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
	d, err := h.uiPage.Auth(withoutKeyHeaders(r), id)
	if d == Allow {
		id.SetCredential(CredentialUI)
	}
	return d, err
}

// readableKey returns the key that the key hooks read from r, and whether
// it came from Authorization: Bearer. A Bearer value wins over X-API-Key.
func readableKey(r *http.Request) (string, bool) {
	key, source := swaputil.ExtractAPIKeyWithSource(r)
	return key, source == swaputil.KeySourceBearer
}

// withoutKeyHeaders returns a shallow copy of r without Authorization and
// X-API-Key, for the anonymous code. Only headers that hold no readable key
// get here; a login proxy can add one to every request.
func withoutKeyHeaders(r *http.Request) *http.Request {
	c := *r
	c.Header = r.Header.Clone()
	c.Header.Del("Authorization")
	c.Header.Del("X-Api-Key")
	return &c
}

// allowToken allows a request with a token that take removed, if the token
// is still open and was made for this request's method and path. The
// subject stays empty, so keyName grant conditions never match a token.
func (h *hookUIAuth) allowToken(r *http.Request, id *Identity, tok uiToken) Decision {
	if !h.now().Before(tok.expires) || tok.method != r.Method || tok.path != r.URL.EscapedPath() {
		return Deny
	}
	id.SetCredential(CredentialUIToken)
	id.Grants().Set(tok.access)
	id.Grants().Set(uiNoCapture)
	for _, g := range h.models {
		id.Grants().Set(g)
	}
	return Allow
}

// take removes the open token value and returns it. Finding and removing
// happen under one lock, so a token opens one request at most.
func (h *hookUIAuth) take(value string) (uiToken, bool) {
	digest := sha256.Sum256([]byte(value))
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	match := -1
	for i := range h.tokens {
		// Compare against every token so the time taken does not reveal
		// which one, or how much of one, matched.
		if subtle.ConstantTimeCompare(digest[:], h.tokens[i].digest[:]) == 1 {
			match = i
		}
	}
	if match < 0 {
		return uiToken{}, false
	}
	tok := h.tokens[match]
	h.tokens = slices.Delete(h.tokens, match, match+1)
	return tok, true
}

func (h *hookUIAuth) pruneLocked() {
	now := h.now()
	h.tokens = slices.DeleteFunc(h.tokens, func(tok uiToken) bool {
		return !now.Before(tok.expires)
	})
}

// mint makes a token for one request with method and the escaped path, and
// the access grant that the request's route needs.
func (h *hookUIAuth) mint(method, path string, access grant.Grant) (string, error) {
	if access != grant.Inference && access != grant.Upstream {
		return "", fmt.Errorf("a UI token cannot carry the %s grant", access.Name())
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	value := base64.RawURLEncoding.EncodeToString(raw)

	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	if len(h.tokens) >= uiTokenLimit {
		return "", ErrUITokensFull
	}
	h.tokens = append(h.tokens, uiToken{
		digest:  sha256.Sum256([]byte(value)),
		method:  method,
		path:    path,
		access:  access,
		expires: h.now().Add(UITokenTTL),
	})
	return value, nil
}

// UITokenTable makes tokens for the uiAuth hook of one built chain.
type UITokenTable struct {
	h *hookUIAuth
}

// UITokens returns the token table of the uiAuth hook in hooks, or nil when
// the chain has none.
func UITokens(hooks []Hook) *UITokenTable {
	for _, hook := range hooks {
		if nh, ok := hook.(namedHook); ok {
			if h, ok := nh.authorizer.(*hookUIAuth); ok {
				return &UITokenTable{h: h}
			}
		}
	}
	return nil
}

// Mode is the hook's mode setting, such as "none".
func (t *UITokenTable) Mode() string { return t.h.mode }

// Mint makes a one-use token for a request with method and path, where path
// is the request's escaped path. access is the grant that the request's
// route needs: grant.Inference or grant.Upstream. The token also carries the
// hook's model patterns. It fails with ErrUITokensFull when the table is
// full.
func (t *UITokenTable) Mint(method, path string, access grant.Grant) (string, error) {
	return t.h.mint(method, path, access)
}
