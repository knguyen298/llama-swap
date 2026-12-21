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

// uiAuthChain builds a uiAuth hook followed by an apiKeys hook with "sk-good".
func uiAuthChain(t *testing.T, settings *config.AuthUIAuthSettings) ([]Hook, *hookUIAuth) {
	t.Helper()
	hooks, err := NewHooks([]config.AuthHook{
		{Use: config.AuthHookUIAuth, Settings: settings},
		{Use: config.AuthHookAPIKeys, Settings: &config.AuthAPIKeysSettings{Keys: []string{"sk-good"}}},
	}, nil)
	require.NoError(t, err)
	return hooks, hooks[0].(namedHook).authorizer.(*hookUIAuth)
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

func mustMint(t *testing.T, hooks []Hook, method, path string, access grant.Grant) UIToken {
	t.Helper()
	tok, err := UITokens(hooks).Mint(method, path, access)
	require.NoError(t, err)
	return tok
}

var sameOrigin = map[string]string{"Sec-Fetch-Site": "same-origin"}

func TestAuth_UIAuthKeylessSameOrigin(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
	d, id := runHook(t, hooks[0], uiRequest(http.MethodGet, "/api/version", sameOrigin))
	assert.Equal(t, Allow, d)
	assert.Equal(t, CredentialUI, id.Credential())
	assert.True(t, id.Grants().Has(grant.Operator))
	assert.False(t, id.Grants().Has(grant.Inference))
	assert.False(t, id.Grants().Has(grant.Upstream))
	assert.False(t, id.Grants().Has(grant.Model("m1")))
	assert.True(t, id.Grants().Has(grant.AllowHeaderFlag(FlagNoCapture)))
	assert.False(t, id.Grants().Has(grant.AllowHeaderFlag("other")))
	assert.False(t, id.Grants().Has(grant.SkipCapture))
}

func TestAuth_UIAuthKeylessNotSameOrigin(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
	for name, headers := range map[string]map[string]string{
		"cross-site":         {"Sec-Fetch-Site": "cross-site"},
		"same-site":          {"Sec-Fetch-Site": "same-site"},
		"other Origin":       {"Origin": "http://evil.test"},
		"no browser headers": nil,
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := runHook(t, hooks[0], uiRequest(http.MethodGet, "/api/version", headers))
			assert.Equal(t, Pass, d)
		})
	}
}

func TestAuth_UIAuthUpstreamApps(t *testing.T) {
	settings := noneMode()
	settings.UpstreamApps = true
	settings.Models = []string{"local/*"}
	hooks, _ := uiAuthChain(t, settings)
	d, id := runHook(t, hooks[0], uiRequest(http.MethodGet, "/upstream/local/m1/", sameOrigin))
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
	hooks, _ := uiAuthChain(t, settings)
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	assert.Regexp(t, `^ui-token-[0-9a-f]{16}$`, tok.Name)
	assert.NotContains(t, tok.Name, tok.Value)

	bearer := map[string]string{"Authorization": "Bearer " + tok.Value}
	d, id := runHook(t, hooks[0], uiRequest(http.MethodPost, "/v1/chat/completions", bearer))
	require.Equal(t, Allow, d)
	assert.Equal(t, CredentialUIToken, id.Credential())
	assert.Equal(t, tok.Name, id.Subject())
	assert.True(t, id.Grants().Has(grant.Inference))
	assert.True(t, id.Grants().Has(grant.Model("m1")))
	assert.False(t, id.Grants().Has(grant.Model("m2")))
	assert.False(t, id.Grants().Has(grant.Operator))
	assert.False(t, id.Grants().Has(grant.Upstream))
	assert.True(t, id.Grants().Has(grant.AllowHeaderFlag(FlagNoCapture)))
	assert.False(t, id.Grants().Has(grant.AllowHeaderFlag("other")))
	assert.False(t, id.Grants().Has(grant.SkipCapture))

	d, _ = runHook(t, hooks[0], uiRequest(http.MethodPost, "/v1/chat/completions", bearer))
	assert.Equal(t, Deny, d, "second use")
	assert.Equal(t, -1, runChain(t, hooks, uiRequest(http.MethodPost, "/v1/chat/completions", bearer)))
}

func TestAuth_UIAuthTokenUpstream(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodGet, "/upstream/m%201/", grant.Upstream)
	d, id := runHook(t, hooks[0], uiRequest(http.MethodGet, "/upstream/m%201/", map[string]string{"Authorization": "Bearer " + tok.Value}))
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
			hooks, h := uiAuthChain(t, noneMode())
			now := time.Now()
			h.now = func() time.Time { return now }
			tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
			now = now.Add(c.age)

			r := uiRequest(c.method, c.path, map[string]string{"Authorization": "Bearer " + tok.Value})
			d, id := runHook(t, hooks[0], r)
			assert.Equal(t, Deny, d)
			assert.Equal(t, CredentialNone, id.Credential())
			assert.Empty(t, h.tokens, "a refused token is gone")
			assert.Equal(t, -1, runChain(t, hooks, r))
		})
	}
}

func TestAuth_UIAuthTwoKeysPass(t *testing.T) {
	hooks, h := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	r := uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{
		"Authorization": "Bearer " + tok.Value,
		"X-API-Key":     "sk-good",
	})
	d, _ := runHook(t, hooks[0], r)
	assert.Equal(t, Pass, d)
	assert.Len(t, h.tokens, 1, "the token stays open")
}

func TestAuth_UIAuthOtherKeys(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
	cases := []struct {
		name    string
		headers map[string]string
		allowed int
	}{
		{"good bearer key", map[string]string{"Authorization": "Bearer sk-good"}, 1},
		{"good x-api-key", map[string]string{"X-API-Key": "sk-good"}, 1},
		{"unknown bearer value", map[string]string{"Authorization": "Bearer sk-wrong"}, -1},
		{"unknown bearer value, same-origin", map[string]string{"Authorization": "Bearer sk-wrong", "Sec-Fetch-Site": "same-origin"}, -1},
		{"unknown x-api-key", map[string]string{"X-API-Key": "sk-wrong"}, -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := uiRequest(http.MethodGet, "/v1/models", c.headers)
			d, _ := runHook(t, hooks[0], r)
			assert.Equal(t, Deny, d)
			assert.Equal(t, c.allowed, runChain(t, hooks, r), "the next hook still runs")
		})
	}
}

func TestAuth_UIAuthMalformedAuthorizationHoldsNoKey(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
	headers := map[string]string{"Authorization": "Bearer", "Sec-Fetch-Site": "same-origin"}
	d, id := runHook(t, hooks[0], uiRequest(http.MethodGet, "/api/version", headers))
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
		hooks, _ := uiAuthChain(t, noneMode())
		tok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		d, id := runHook(t, hooks[0], realtime(tok.Value, map[string]string{"Origin": "http://swap.test"}))
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUIToken, id.Credential())
		assert.True(t, id.Grants().Has(grant.Inference))

		d, id = runHook(t, hooks[0], realtime(tok.Value, map[string]string{"Origin": "http://swap.test"}))
		assert.Equal(t, Allow, d, "a spent cookie is ignored")
		assert.Equal(t, CredentialUI, id.Credential())
		assert.False(t, id.Grants().Has(grant.Inference))
	})

	t.Run("cross-origin", func(t *testing.T) {
		hooks, h := uiAuthChain(t, noneMode())
		tok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		d, _ := runHook(t, hooks[0], realtime(tok.Value, map[string]string{"Origin": "http://evil.test"}))
		assert.Equal(t, Deny, d)
		assert.Empty(t, h.tokens)
	})

	t.Run("an open token after a planted cookie", func(t *testing.T) {
		hooks, _ := uiAuthChain(t, noneMode())
		tok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		r := realtime("planted", sameOrigin)
		r.AddCookie(&http.Cookie{Name: UITokenCookie, Value: tok.Value})
		d, id := runHook(t, hooks[0], r)
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUIToken, id.Credential())
	})

	t.Run("a cookie without an open token is ignored", func(t *testing.T) {
		hooks, _ := uiAuthChain(t, noneMode())
		d, id := runHook(t, hooks[0], realtime("stale", sameOrigin))
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUI, id.Credential())

		tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
		r := uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + tok.Value})
		r.AddCookie(&http.Cookie{Name: UITokenCookie, Value: "stale"})
		d, id = runHook(t, hooks[0], r)
		assert.Equal(t, Allow, d)
		assert.Equal(t, CredentialUIToken, id.Credential())
	})

	t.Run("the cookie is ignored next to a token in Authorization", func(t *testing.T) {
		hooks, h := uiAuthChain(t, noneMode())
		cookieTok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		headerTok := mustMint(t, hooks, http.MethodGet, "/v1/realtime", grant.Inference)
		d, _ := runHook(t, hooks[0], realtime(cookieTok.Value, map[string]string{"Authorization": "Bearer " + headerTok.Value}))
		assert.Equal(t, Allow, d)
		assert.Len(t, h.tokens, 1, "the cookie token stays open")
	})
}

func TestAuth_UIAuthTokenConcurrentUse(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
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
			d, _ := hooks[0].Auth(uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + tok.Value}), id)
			if d == Allow {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	assert.Equal(t, int32(1), allowed.Load())
}

func TestAuth_UIAuthTableLimitAndExpiry(t *testing.T) {
	hooks, h := uiAuthChain(t, noneMode())
	now := time.Now()
	h.now = func() time.Time { return now }
	for range uiTokenLimit {
		mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	}
	_, err := UITokens(hooks).Mint(http.MethodPost, "/v1/chat/completions", grant.Inference)
	assert.ErrorIs(t, err, ErrUITokensFull)

	now = now.Add(UITokenTTL)
	runHook(t, hooks[0], uiRequest(http.MethodGet, "/v1/models", map[string]string{"Authorization": "Bearer sk-good"}))
	assert.Empty(t, h.tokens, "a lookup removes expired tokens")

	for range uiTokenLimit {
		mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	}
	now = now.Add(UITokenTTL)
	mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	assert.Len(t, h.tokens, 1, "a mint removes expired tokens")
}

func TestAuth_UIAuthTokenNames(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
	seen := map[string]bool{}
	for range 64 {
		tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
		assert.Regexp(t, `^ui-token-[0-9a-f]{16}$`, tok.Name)
		assert.False(t, seen[tok.Name], "names do not repeat")
		seen[tok.Name] = true
	}
}

// The token can expire after take finds it and before allowToken checks it.
// take prunes with the same clock, so only allowToken's own check catches it.
func TestAuth_UIAuthTokenExpiresAfterTake(t *testing.T) {
	hooks, h := uiAuthChain(t, noneMode())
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
	d, id := runHook(t, hooks[0], uiRequest(http.MethodPost, "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + tok.Value}))
	assert.Equal(t, 2, calls, "take and allowToken each read the clock once")
	assert.Equal(t, Deny, d)
	assert.Equal(t, CredentialNone, id.Credential())
	assert.Empty(t, h.tokens)
}

func TestAuth_UIAuthTokenAsBasicPassword(t *testing.T) {
	hooks, h := uiAuthChain(t, noneMode())
	tok := mustMint(t, hooks, http.MethodPost, "/v1/chat/completions", grant.Inference)
	r := uiRequest(http.MethodPost, "/v1/chat/completions", sameOrigin)
	r.SetBasicAuth("llama-swap", tok.Value)
	d, _ := runHook(t, hooks[0], r)
	assert.Equal(t, Deny, d)
	assert.Equal(t, -1, runChain(t, hooks, r))
	assert.Len(t, h.tokens, 1, "a Basic password is not looked up as a token")
}

func TestAuth_UIAuthMintRefusesOtherGrants(t *testing.T) {
	hooks, _ := uiAuthChain(t, noneMode())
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

	hooks, _ = uiAuthChain(t, noneMode())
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
		{"empty pattern", config.AuthUIAuthSettings{Mode: "none", Models: []string{"m1", ""}}, "settings.models[1]: model pattern cannot be empty"},
		{"blank pattern", config.AuthUIAuthSettings{Mode: "none", Models: []string{" "}}, "settings.models[0]: model pattern cannot be empty"},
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
