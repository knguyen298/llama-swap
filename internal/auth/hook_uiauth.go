package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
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

	uiTokenLimit = 256
)

// uiNoCapture lets the UI's Incognito setting keep its requests out of the
// capture store. It is the only header flag that the hook gives.
var uiNoCapture = grant.AllowHeaderFlag(FlagNoCapture)

// ErrUITokensFull means that the table holds uiTokenLimit open tokens.
var ErrUITokensFull = errors.New("too many open UI tokens")

// hookUIAuth trusts a reverse proxy in front of llama-swap to log users in.
// A keyless request from the UI's own page gets operator. The Playground and
// the Help page get a one-use token for each model request; see Mint.
//
// The hook judges one credential per request and leaves every other key to
// the next hooks, so a wrong API key still gets a 401.
type hookUIAuth struct {
	mode         string
	upstreamApps bool
	models       []grant.Grant
	now          func() time.Time

	mu     sync.Mutex
	tokens map[[sha256.Size]byte]uiToken
}

// uiToken is one open token. The table is keyed by the token's SHA-256, so
// the token itself is never stored.
type uiToken struct {
	method, path string
	access       grant.Grant
	name         string
	expires      time.Time
}

func newHookUIAuth(s config.AuthHookSettings, _ Logger) (authorizer, error) {
	settings := s.(*config.AuthUIAuthSettings)
	if settings.Mode != config.UIAuthModeNone {
		return nil, fmt.Errorf("settings.mode: unknown mode %q", settings.Mode)
	}
	patterns := settings.Models
	if patterns == nil {
		patterns = []string{"**"}
	}
	h := &hookUIAuth{
		mode:         settings.Mode,
		upstreamApps: settings.UpstreamApps,
		now:          time.Now,
		tokens:       map[[sha256.Size]byte]uiToken{},
	}
	for i, p := range patterns {
		g, err := grant.Parse("model", &p)
		if err != nil {
			return nil, fmt.Errorf("settings.models[%d]: %w", i, err)
		}
		h.models = append(h.models, g)
	}
	return h, nil
}

func (h *hookUIAuth) Auth(r *http.Request, id *Identity) (Decision, error) {
	// Only the Authorization header, so that X-API-Key is judged apart.
	authKey, authSource := swaputil.ExtractAPIKeyWithSource(&http.Request{Header: http.Header{"Authorization": r.Header.Values("Authorization")}})
	headerKey := r.Header.Get("X-API-Key")

	switch {
	case authKey != "" && headerKey != "":
		return Pass, nil
	case authSource == swaputil.KeySourceBearer:
		if tok, ok := h.take(authKey); ok {
			return h.allowToken(r, id, tok), nil
		}
		return Deny, nil
	case authKey != "" || headerKey != "":
		return Deny, nil
	}

	// A cookie that holds no open token, such as a spent one or one that
	// another site on the same domain planted, is not a credential.
	for _, c := range r.CookiesNamed(UITokenCookie) {
		if tok, ok := h.take(c.Value); ok {
			if !swaputil.SameOriginUIRequest(r) {
				return Deny, nil
			}
			return h.allowToken(r, id, tok), nil
		}
	}

	if !swaputil.SameOriginUIRequest(r) {
		return Pass, nil
	}
	id.SetCredential(CredentialUI)
	id.Grants().Set(grant.Operator)
	id.Grants().Set(uiNoCapture)
	if h.upstreamApps {
		id.Grants().Set(grant.Upstream)
		h.setModels(id)
	}
	return Allow, nil
}

// allowToken allows a request with a token that take removed, if the token
// is still open and was made for this request's method and path.
func (h *hookUIAuth) allowToken(r *http.Request, id *Identity, tok uiToken) Decision {
	if !h.now().Before(tok.expires) || tok.method != r.Method || tok.path != r.URL.EscapedPath() {
		return Deny
	}
	id.SetCredential(CredentialUIToken)
	id.SetSubject(tok.name)
	id.Grants().Set(tok.access)
	id.Grants().Set(uiNoCapture)
	h.setModels(id)
	return Allow
}

func (h *hookUIAuth) setModels(id *Identity) {
	for _, g := range h.models {
		id.Grants().Set(g)
	}
}

// take removes the open token value and returns it. Finding and removing
// happen under one lock, so a token opens one request at most.
func (h *hookUIAuth) take(value string) (uiToken, bool) {
	digest := sha256.Sum256([]byte(value))
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	tok, ok := h.tokens[digest]
	if ok {
		delete(h.tokens, digest)
	}
	return tok, ok
}

func (h *hookUIAuth) pruneLocked() {
	now := h.now()
	for digest, tok := range h.tokens {
		if !now.Before(tok.expires) {
			delete(h.tokens, digest)
		}
	}
}

// mint makes a token for one request with method and the escaped path, and
// the access grant that the request's route needs.
func (h *hookUIAuth) mint(method, path string, access grant.Grant) (UIToken, error) {
	if access != grant.Inference && access != grant.Upstream {
		return UIToken{}, fmt.Errorf("a UI token cannot carry the %s grant", access.Name())
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	value := base64.RawURLEncoding.EncodeToString(raw)
	// The name has its own random bytes, so a log line tells nothing about
	// the token or how many tokens came before it.
	nameBytes := make([]byte, 8)
	rand.Read(nameBytes)
	name := "ui-token-" + hex.EncodeToString(nameBytes)

	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	if len(h.tokens) >= uiTokenLimit {
		return UIToken{}, ErrUITokensFull
	}
	h.tokens[sha256.Sum256([]byte(value))] = uiToken{
		method:  method,
		path:    path,
		access:  access,
		name:    name,
		expires: h.now().Add(UITokenTTL),
	}
	return UIToken{Value: value, Name: name}, nil
}

// UIToken is a token that UITokenTable.Mint made. Name is safe to log;
// Value is not.
type UIToken struct {
	Value string
	Name  string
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
func (t *UITokenTable) Mint(method, path string, access grant.Grant) (UIToken, error) {
	return t.h.mint(method, path, access)
}
