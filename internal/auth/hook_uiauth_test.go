package auth

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mostlygeek/llama-swap/internal/auth/grant"
	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// uiAuthChain builds an apiKeys hook with "sk-good" followed by a uiAuth
// hook. It returns the chain, the uiAuth hook as the chain runs it, and the
// hook's state.
func uiAuthChain(t *testing.T, settings *config.AuthUIAuthSettings) ([]Hook, Hook, *hookUIAuth) {
	t.Helper()
	hooks, err := NewHooks([]config.AuthHook{
		{Use: config.AuthHookAPIKeys, Settings: &config.AuthAPIKeysSettings{Keys: []string{"sk-good"}}},
		{Use: config.AuthHookUIAuth, Settings: settings},
	}, nil)
	require.NoError(t, err)
	return hooks, hooks[1], hooks[1].(namedHook).authorizer.(*hookUIAuth)
}

func noneMode() *config.AuthUIAuthSettings {
	return &config.AuthUIAuthSettings{Mode: config.UIAuthModeNone}
}

func uiRequest(method, path string, headers map[string]string) *http.Request {
	r := httptest.NewRequest(method, "http://swap.test"+path, nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func runHook(t *testing.T, h Hook, r *http.Request) (Decision, *Identity) {
	t.Helper()
	id := &Identity{}
	d, err := h.Auth(r, id)
	require.NoError(t, err)
	return d, id
}

// runChain returns the index of the hook that allowed r, or -1.
func runChain(t *testing.T, hooks []Hook, r *http.Request) int {
	t.Helper()
	for i, h := range hooks {
		if d, _ := runHook(t, h, r); d == Allow {
			return i
		}
	}
	return -1
}

func mustMint(t *testing.T, hooks []Hook, method, path string, access grant.Grant) string {
	t.Helper()
	tok, err := UITokens(hooks).Mint(method, path, access)
	require.NoError(t, err)
	return tok
}

// pageSpy wraps the hook's anonymous code and records each request that
// reaches it.
type pageSpy struct {
	next authorizer
	seen []*http.Request
}

func (s *pageSpy) Auth(r *http.Request, id *Identity) (Decision, error) {
	s.seen = append(s.seen, r)
	return s.next.Auth(r, id)
}

func spyOnPage(h *hookUIAuth) *pageSpy {
	s := &pageSpy{next: h.uiPage}
	h.uiPage = s
	return s
}

var sameOrigin = map[string]string{"Sec-Fetch-Site": "same-origin"}

const (
	apiKeysIndex = 0 // the index of apiKeys in uiAuthChain
	uiIndex      = 1 // the index of uiAuth in uiAuthChain
)

func TestAuth_UIAuthKeylessSameOrigin(t *testing.T) {
	_, ui, _ := uiAuthChain(t, noneMode())
	d, id := runHook(t, ui, uiRequest(http.MethodGet, "/api/version", sameOrigin))
	assert.Equal(t, Allow, d)
	assert.Equal(t, CredentialUI, id.Credential())
	assert.Empty(t, id.Subject())
	assert.True(t, id.Grants().Has(grant.Operator))
	assert.False(t, id.Grants().Has(grant.Inference))
	assert.False(t, id.Grants().Has(grant.Upstream))
	assert.False(t, id.Grants().Has(grant.Model("m1")))
	assert.True(t, id.Grants().Has(grant.AllowHeaderFlag(FlagNoCapture)))
	assert.False(t, id.Grants().Has(grant.AllowHeaderFlag("other")))
	assert.False(t, id.Grants().Has(grant.SkipCapture))
}

func TestAuth_UIAuthKeylessNotSameOrigin(t *testing.T) {
	_, ui, h := uiAuthChain(t, noneMode())
	spy := spyOnPage(h)
	for name, headers := range map[string]map[string]string{
		"cross-site":         {"Sec-Fetch-Site": "cross-site"},
		"same-site":          {"Sec-Fetch-Site": "same-site"},
		"other Origin":       {"Origin": "http://evil.test"},
		"no browser headers": nil,
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := runHook(t, ui, uiRequest(http.MethodGet, "/api/version", headers))
			assert.Equal(t, Pass, d)
		})
	}
	assert.Empty(t, spy.seen, "the anonymous code never runs")
}

// For a request from the UI page without key headers, uiAuth decides as
// upstream's anonymous hook with the fixed grant list does.
func TestAuth_UIAuthPageMatchesAnonymous(t *testing.T) {
	probes := []grant.Grant{
		grant.Operator, grant.Inference, grant.Upstream, grant.SkipCapture,
		grant.Model("m1"), grant.Model("local/m1"), grant.Model("peer/m1"),
		grant.AllowHeaderFlag(FlagNoCapture), grant.AllowHeaderFlag("other"),
	}
	cases := []struct {
		name     string
		settings *config.AuthUIAuthSettings
		grants   grant.List
	}{
		{"upstreamApps off", noneMode(), grant.List{grant.Operator, grant.AllowHeaderFlag(FlagNoCapture)}},
		{
			"upstreamApps on",
			&config.AuthUIAuthSettings{Mode: config.UIAuthModeNone, UpstreamApps: true, Models: []string{"local/*", "m1"}},
			grant.List{grant.Operator, grant.AllowHeaderFlag(FlagNoCapture), grant.Upstream, grant.Model("local/*"), grant.Model("m1")},
		},
	}
	requests := map[string]map[string]string{
		"Sec-Fetch-Site":       sameOrigin,
		"Origin":               {"Origin": "http://swap.test"},
		"Referer":              {"Referer": "http://swap.test/ui/"},
		"Sec-Fetch-Site: none": {"Sec-Fetch-Site": "none"},
	}
	for _, c := range cases {
		anonymous, err := newHookAnonymous(&config.AuthAnonymousSettings{Grants: c.grants}, nil)
		require.NoError(t, err)
		_, ui, _ := uiAuthChain(t, c.settings)
		for name, headers := range requests {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				r := uiRequest(http.MethodGet, "/upstream/local/m1/", headers)
				want := &Identity{}
				wantDecision, err := anonymous.Auth(r, want)
				require.NoError(t, err)
				gotDecision, got := runHook(t, ui, r)

				assert.Equal(t, wantDecision, gotDecision)
				assert.Equal(t, want.Grants().String(), got.Grants().String())
				for _, g := range probes {
					assert.Equal(t, want.Grants().Has(g), got.Grants().Has(g), "%s", g.Name())
				}
				assert.Equal(t, CredentialUI, got.Credential())
			})
		}
	}
}

// A header that holds no readable key does not stop a request from the UI
// page. The real request keeps the header.
func TestAuth_UIAuthHeadersWithNoKey(t *testing.T) {
	cases := map[string]map[string]string{
		"empty Authorization":     {"Authorization": ""},
		"Bearer without a value":  {"Authorization": "Bearer"},
		"Bearer and a space":      {"Authorization": "Bearer "},
		"another scheme":          {"Authorization": "Negotiate abc"},
		"Basic without password":  {"Authorization": "Basic dXNlcjo="},
		"empty X-API-Key":         {"X-API-Key": ""},
		"empty X-API-Key, Bearer": {"X-API-Key": "", "Authorization": "Bearer"},
	}
	for name, headers := range cases {
		t.Run(name, func(t *testing.T) {
			hooks, ui, h := uiAuthChain(t, noneMode())
			spy := spyOnPage(h)
			r := uiRequest(http.MethodGet, "/api/version", sameOrigin)
			for k, v := range headers {
				r.Header[http.CanonicalHeaderKey(k)] = []string{v}
			}
			d, id := runHook(t, ui, r)
			assert.Equal(t, Allow, d)
			assert.Equal(t, CredentialUI, id.Credential())
			assert.True(t, id.Grants().Has(grant.Operator))
			for k, v := range headers {
				assert.Equal(t, []string{v}, r.Header.Values(k), "the real request keeps %s", k)
			}
			require.Len(t, spy.seen, 1)
			assert.Empty(t, spy.seen[0].Header.Values("Authorization"))
			assert.Empty(t, spy.seen[0].Header.Values("X-Api-Key"))
			assert.Equal(t, "same-origin", spy.seen[0].Header.Get("Sec-Fetch-Site"))
			assert.Equal(t, uiIndex, runChain(t, hooks, r))
		})
	}
}

// Every readable key that is not an open token gets Deny, from the UI page
// too, and never reaches the anonymous code.
func TestAuth_UIAuthReadableKeysDeny(t *testing.T) {
	basic := func(user, password string) string {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.SetBasicAuth(user, password)
		return r.Header.Get("Authorization")
	}
	cases := []struct {
		name    string
		headers map[string]string
		allowed int
	}{
		{"good bearer key", map[string]string{"Authorization": "Bearer sk-good"}, apiKeysIndex},
		{"good x-api-key", map[string]string{"X-API-Key": "sk-good"}, apiKeysIndex},
		{"good basic password", map[string]string{"Authorization": basic("u", "sk-good")}, apiKeysIndex},
		{"unknown bearer value", map[string]string{"Authorization": "Bearer sk-wrong"}, -1},
		{"unknown x-api-key", map[string]string{"X-API-Key": "sk-wrong"}, -1},
		{"unknown basic password", map[string]string{"Authorization": basic("u", "sk-wrong")}, -1},
		{"unknown x-api-key beside a scheme with no key", map[string]string{"X-API-Key": "sk-wrong", "Authorization": "Negotiate abc"}, -1},
		{"unknown bearer value beside a good x-api-key", map[string]string{"Authorization": "Bearer sk-wrong", "X-API-Key": "sk-good"}, -1},
	}
	for _, c := range cases {
		for _, origin := range []string{"same-origin", "cross-site"} {
			t.Run(c.name+"/"+origin, func(t *testing.T) {
				hooks, ui, h := uiAuthChain(t, noneMode())
				spy := spyOnPage(h)
				r := uiRequest(http.MethodGet, "/api/version", c.headers)
				r.Header.Set("Sec-Fetch-Site", origin)
				d, id := runHook(t, ui, r)
				assert.Equal(t, Deny, d)
				assert.Equal(t, CredentialNone, id.Credential())
				assert.Empty(t, spy.seen, "a key never reaches the anonymous code")
				assert.Equal(t, c.allowed, runChain(t, hooks, r), "the key hooks decide")
			})
		}
	}
}

func TestAuth_UIAuthUpstreamApps(t *testing.T) {
	settings := noneMode()
	settings.UpstreamApps = true
	settings.Models = []string{"local/*"}
	_, ui, _ := uiAuthChain(t, settings)
	d, id := runHook(t, ui, uiRequest(http.MethodGet, "/upstream/local/m1/", sameOrigin))
	assert.Equal(t, Allow, d)
	assert.True(t, id.Grants().Has(grant.Operator))
	assert.True(t, id.Grants().Has(grant.Upstream))
	assert.True(t, id.Grants().Has(grant.Model("local/m1")))
	assert.False(t, id.Grants().Has(grant.Model("peer/m1")))
	assert.False(t, id.Grants().Has(grant.Inference))
}

func TestAuth_UIAuthTokenOnce(t *testing.T) {
	settings := noneMode()
	settings.Models = []string{"m1"}
	hooks, ui, _ := uiAuthChain(t, settings)
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	assert.Regexp(t, `^[A-Za-z0-9_-]{43}$`, tok, "32 bytes, base64url without padding")

	bearer := map[string]string{"Authorization": "Bearer " + tok}
	d, id := runHook(t, ui, uiRequest(http.MethodPost, "/v1/chat/completions", bearer))
	require.Equal(t, Allow, d)
	assert.Equal(t, CredentialUIToken, id.Credential())
	assert.Empty(t, id.Subject(), "a token request has no subject")
	assert.True(t, id.Grants().Has(grant.Inference))
	assert.True(t, id.Grants().Has(grant.Model("m1")))
	assert.False(t, id.Grants().Has(grant.Model("m2")))
	assert.False(t, id.Grants().Has(grant.Operator))
	assert.False(t, id.Grants().Has(grant.Upstream))
	assert.True(t, id.Grants().Has(grant.AllowHeaderFlag(FlagNoCapture)))
	assert.False(t, id.Grants().Has(grant.AllowHeaderFlag("other")))
	assert.False(t, id.Grants().Has(grant.SkipCapture))

	d, _ = runHook(t, ui, uiRequest(http.MethodPost, "/v1/chat/completions", bearer))
	assert.Equal(t, Deny, d, "second use")
	assert.Equal(t, -1, runChain(t, hooks, uiRequest(http.MethodPost, "/v1/chat/completions", bearer)))
}

func TestAuth_UIAuthTokenUpstream(t *testing.T) {
	hooks, ui, _ := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodGet, "/upstream/m%201/", grant.Upstream)
	d, id := runHook(t, ui, uiRequest(http.MethodGet, "/upstream/m%201/", map[string]string{"Authorization": "Bearer " + tok}))
	require.Equal(t, Allow, d)
	assert.True(t, id.Grants().Has(grant.Upstream))
	assert.True(t, id.Grants().Has(grant.Model("m 1")))
	assert.False(t, id.Grants().Has(grant.Inference))
}

func TestAuth_UIAuthTokenRefused(t *testing.T) {
	cases := []struct {
		name         string
		method, path string
		age          time.Duration
	}{
		{"expired", http.MethodPost, "/v1/chat/completions", UITokenTTL},
		{"wrong method", http.MethodGet, "/v1/chat/completions", 0},
		{"wrong path", http.MethodPost, "/v1/completions", 0},
		{"path with a different encoding", http.MethodPost, "/v1/chat%2Fcompletions", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hooks, ui, h := uiAuthChain(t, noneMode())
			now := time.Now()
			h.now = func() time.Time { return now }
			tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
			now = now.Add(c.age)

			r := uiRequest(c.method, c.path, map[string]string{"Authorization": "Bearer " + tok})
			d, id := runHook(t, ui, r)
			assert.Equal(t, Deny, d)
			assert.Equal(t, CredentialNone, id.Credential())
			assert.Empty(t, h.tokens, "a refused token is gone")
			assert.Equal(t, -1, runChain(t, hooks, r))
		})
	}
}

// A request that presents an open token spends it, also when the token
// check then refuses the request.
func TestAuth_UIAuthAnyUseSpendsTheToken(t *testing.T) {
	hooks, ui, _ := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	bearer := map[string]string{"Authorization": "Bearer " + tok}

	d, _ := runHook(t, ui, uiRequest(http.MethodPost, "/v1/completions", bearer))
	assert.Equal(t, Deny, d, "wrong path")
	d, _ = runHook(t, ui, uiRequest(http.MethodPost, "/v1/chat/completions", bearer))
	assert.Equal(t, Deny, d, "then the right path")
}

// With an open token in Authorization: Bearer, the token decides. An
// X-API-Key beside it is ignored.
func TestAuth_UIAuthTokenWithXAPIKey(t *testing.T) {
	for _, key := range []string{"sk-good", "sk-wrong"} {
		t.Run(key, func(t *testing.T) {
			hooks, ui, h := uiAuthChain(t, noneMode())
			spy := spyOnPage(h)
			tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
			r := uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{
				"Authorization": "Bearer " + tok,
				"X-API-Key":     key,
			})
			d, id := runHook(t, ui, r)
			assert.Equal(t, Allow, d)
			assert.Equal(t, CredentialUIToken, id.Credential())
			assert.True(t, id.Grants().Has(grant.Inference))
			assert.Empty(t, h.tokens)
			assert.Empty(t, spy.seen)
		})
	}
}

func TestAuth_UIAuthMalformedAuthorizationHoldsNoKey(t *testing.T) {
	_, ui, _ := uiAuthChain(t, noneMode())
	headers := map[string]string{"Authorization": "Bearer", "Sec-Fetch-Site": "same-origin"}
	d, id := runHook(t, ui, uiRequest(http.MethodGet, "/api/version", headers))
	assert.Equal(t, Allow, d)
	assert.Equal(t, CredentialUI, id.Credential())
}

func TestAuth_UIAuthTokenCookie(t *testing.T) {
	realtime := func(tok string, headers map[string]string) *http.Request {
		r := uiRequest(http.MethodGet, "/v1/realtime", headers)
		r.AddCookie(&http.Cookie{Name: UITokenCookie, Value: tok})
		return r
	}

	t.Run("same-origin", func(t *testing.T) {
		hooks, ui, _ := uiAuthChain(t, noneMode())
		tok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		d, id := runHook(t, ui, realtime(tok, map[string]string{"Origin": "http://swap.test"}))
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUIToken, id.Credential())
		assert.True(t, id.Grants().Has(grant.Inference))

		d, id = runHook(t, ui, realtime(tok, map[string]string{"Origin": "http://swap.test"}))
		assert.Equal(t, Allow, d, "a spent cookie is ignored")
		assert.Equal(t, CredentialUI, id.Credential())
		assert.False(t, id.Grants().Has(grant.Inference))
	})

	t.Run("cross-site spends the token", func(t *testing.T) {
		hooks, ui, h := uiAuthChain(t, noneMode())
		spy := spyOnPage(h)
		tok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		r := realtime(tok, map[string]string{"Origin": "http://evil.test"})
		d, _ := runHook(t, ui, r)
		assert.Equal(t, Deny, d)
		assert.Empty(t, h.tokens)
		assert.Empty(t, spy.seen)
		assert.Equal(t, -1, runChain(t, hooks, r))

		d, id := runHook(t, ui, realtime(tok, map[string]string{"Origin": "http://swap.test"}))
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUI, id.Credential(), "the token is gone")
	})

	t.Run("an open token after a planted cookie", func(t *testing.T) {
		hooks, ui, _ := uiAuthChain(t, noneMode())
		tok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		r := realtime("planted", sameOrigin)
		r.AddCookie(&http.Cookie{Name: UITokenCookie, Value: tok})
		d, id := runHook(t, ui, r)
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUIToken, id.Credential())
	})

	t.Run("a cookie without an open token is ignored", func(t *testing.T) {
		hooks, ui, _ := uiAuthChain(t, noneMode())
		d, id := runHook(t, ui, realtime("stale", sameOrigin))
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUI, id.Credential())

		tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
		r := uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + tok})
		r.AddCookie(&http.Cookie{Name: UITokenCookie, Value: "stale"})
		d, id = runHook(t, ui, r)
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUIToken, id.Credential())
	})

	t.Run("the cookie is ignored on every other route", func(t *testing.T) {
		hooks, ui, h := uiAuthChain(t, noneMode())
		tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
		r := uiRequest(http.MethodPost, "/v1/chat/completions", sameOrigin)
		r.AddCookie(&http.Cookie{Name: UITokenCookie, Value: tok})
		d, id := runHook(t, ui, r)
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUI, id.Credential())
		assert.False(t, id.Grants().Has(grant.Inference))
		assert.Len(t, h.tokens, 1, "the token stays open")
	})

	t.Run("the cookie is ignored next to a token in Authorization", func(t *testing.T) {
		hooks, ui, h := uiAuthChain(t, noneMode())
		cookieTok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		headerTok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		d, _ := runHook(t, ui, realtime(cookieTok, map[string]string{"Authorization": "Bearer " + headerTok}))
		assert.Equal(t, Allow, d)
		assert.Len(t, h.tokens, 1, "the cookie token stays open")
	})
}

func TestAuth_UIAuthTokenConcurrentUse(t *testing.T) {
	hooks, ui, _ := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			id := &Identity{}
			d, _ := ui.Auth(uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + tok}), id)
			if d == Allow {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	assert.Equal(t, int32(1), allowed.Load())
}

// take compares against every open token. It finds any one of them, takes
// only that one, and refuses a spent or unknown value.
func TestAuth_UIAuthTokenLookup(t *testing.T) {
	hooks, _, h := uiAuthChain(t, noneMode())
	var tokens []string
	for range uiTokenLimit {
		tokens = append(tokens, mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference))
	}
	for _, i := range []int{0, 100, uiTokenLimit - 1} {
		_, ok := h.take(tokens[i])
		assert.True(t, ok, "token %d", i)
		_, ok = h.take(tokens[i])
		assert.False(t, ok, "token %d is spent", i)
	}
	assert.Len(t, h.tokens, uiTokenLimit-3)
	_, ok := h.take("unknown")
	assert.False(t, ok)
	_, ok = h.take(tokens[1][:len(tokens[1])-1])
	assert.False(t, ok, "part of a token")
	assert.Len(t, h.tokens, uiTokenLimit-3)
}

func TestAuth_UIAuthTableLimitAndExpiry(t *testing.T) {
	hooks, ui, h := uiAuthChain(t, noneMode())
	now := time.Now()
	h.now = func() time.Time { return now }
	for range uiTokenLimit {
		mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	}
	_, err := UITokens(hooks).Mint(http.MethodPost, "/v1/chat/completions", grant.Inference)
	assert.ErrorIs(t, err, ErrUITokensFull)

	now = now.Add(UITokenTTL)
	runHook(t, ui, uiRequest(http.MethodGet, "/v1/models", map[string]string{"Authorization": "Bearer sk-other"}))
	assert.Empty(t, h.tokens, "a lookup removes expired tokens")

	for range uiTokenLimit {
		mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	}
	now = now.Add(UITokenTTL)
	mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	assert.Len(t, h.tokens, 1, "a mint removes expired tokens")
}

// The token can expire after take finds it and before allowToken checks it.
// take prunes with the same clock, so only allowToken's own check catches it.
func TestAuth_UIAuthTokenExpiresAfterTake(t *testing.T) {
	hooks, ui, h := uiAuthChain(t, noneMode())
	start := time.Now()
	h.now = func() time.Time { return start }
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)

	calls := 0
	h.now = func() time.Time {
		calls++
		if calls == 1 {
			return start // the prune in take
		}
		return start.Add(UITokenTTL)
	}
	d, id := runHook(t, ui, uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + tok}))
	assert.Equal(t, 2, calls, "take and allowToken each read the clock once")
	assert.Equal(t, Deny, d)
	assert.Equal(t, CredentialNone, id.Credential())
	assert.Empty(t, h.tokens)
}

func TestAuth_UIAuthTokenAsBasicPassword(t *testing.T) {
	hooks, ui, h := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	r := uiRequest(http.MethodPost, "/v1/chat/completions", sameOrigin)
	r.SetBasicAuth("llama-swap", tok)
	d, _ := runHook(t, ui, r)
	assert.Equal(t, Deny, d)
	assert.Equal(t, -1, runChain(t, hooks, r))
	assert.Len(t, h.tokens, 1, "a Basic password is not looked up as a token")
}

// keyName(*) means "a request that used a key". A token request has no
// subject, so such a rule gives it nothing.
func TestAuth_UIAuthKeyNameRuleSkipsTokens(t *testing.T) {
	grantHooks := mustGrantHooks(t, `
grants:
  - use: keyName
    settings: {names: ["*"]}
    grants: [{model: secret}]
`)
	hooks, ui, _ := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	r := uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + tok})
	d, id := runHook(t, ui, r)
	require.Equal(t, Allow, d)
	bag, err := grantHooks[0].Grants(r, id)
	require.NoError(t, err)
	assert.False(t, bag != nil && bag.Has(grant.Model("secret")), "no grants for a token")

	d, id = runHook(t, ui, uiRequest(http.MethodGet, "/api/version", sameOrigin))
	require.Equal(t, Allow, d)
	bag, err = grantHooks[0].Grants(r, id)
	require.NoError(t, err)
	assert.False(t, bag != nil && bag.Has(grant.Model("secret")), "no grants for a request from the UI page")

	keyed := &Identity{}
	keyed.SetSubject("ci")
	bag, err = grantHooks[0].Grants(r, keyed)
	require.NoError(t, err)
	require.NotNil(t, bag)
	assert.True(t, bag.Has(grant.Model("secret")), "the rule matches a request with a key name")
}

func TestAuth_UIAuthMintRefusesOtherGrants(t *testing.T) {
	hooks, _, _ := uiAuthChain(t, noneMode())
	for _, g := range []grant.Grant{grant.Operator, grant.SkipCapture} {
		_, err := UITokens(hooks).Mint(http.MethodGet, "/api/version", g)
		assert.Error(t, err)
	}
}

func TestAuth_UIAuthTokensLookup(t *testing.T) {
	assert.Nil(t, UITokens(nil))
	hooks, err := NewHooks([]config.AuthHook{{Use: config.AuthHookAllow}}, nil)
	require.NoError(t, err)
	assert.Nil(t, UITokens(hooks))

	hooks, _, _ = uiAuthChain(t, noneMode())
	require.NotNil(t, UITokens(hooks))
	assert.Equal(t, "none", UITokens(hooks).Mode())
}

func TestAuth_UIAuthSettingsErrors(t *testing.T) {
	cases := []struct {
		name     string
		settings config.AuthUIAuthSettings
		wantErr  string
	}{
		{"no mode", config.AuthUIAuthSettings{}, "settings.mode: required"},
		{"unknown mode", config.AuthUIAuthSettings{Mode: "headers"}, `settings.mode: unknown mode "headers"`},
		{"empty models", config.AuthUIAuthSettings{Mode: "none", Models: []string{}}, "settings.models: list at least one pattern"},
		{"empty pattern", config.AuthUIAuthSettings{Mode: "none", Models: []string{"m1", ""}}, `settings.models[1]: grant "model": model pattern cannot be empty`},
		{"blank pattern", config.AuthUIAuthSettings{Mode: "none", Models: []string{" "}}, `settings.models[0]: grant "model": model pattern cannot be empty`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.ErrorContains(t, c.settings.Validate(), c.wantErr)
		})
	}

	_, err := NewHooks([]config.AuthHook{{Use: config.AuthHookUIAuth, Settings: &config.AuthUIAuthSettings{Mode: "headers"}}}, nil)
	assert.ErrorContains(t, err, `auth[0] (uiAuth): settings.mode: unknown mode "headers"`)
	_, err = NewHooks([]config.AuthHook{{Use: config.AuthHookUIAuth, Settings: &config.AuthUIAuthSettings{Mode: "none", Models: []string{"  "}}}}, nil)
	assert.ErrorContains(t, err, `auth[0] (uiAuth): settings.models[0]: grant "model": model pattern cannot be empty`)
}
