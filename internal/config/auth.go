package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mostlygeek/llama-swap/internal/auth/grant"
	"gopkg.in/yaml.v3"
)

// AuthHookName is the value of an auth hook's `use` key.
type AuthHookName string

const (
	AuthHookAllow     AuthHookName = "allow"
	AuthHookAnonymous AuthHookName = "anonymous"
	AuthHookAPIKeys   AuthHookName = "apiKeys"
	AuthHookAuthFile  AuthHookName = "authFile"
	AuthHookUIAuth    AuthHookName = "uiAuth"
)

// AuthHookSettings is one auth hook's settings. The concrete type depends on
// the hook's Use; see authHookSettings.
type AuthHookSettings interface {
	Validate() error
}

// AuthHook is one entry of the auth chain. Settings is nil for hooks that
// take no settings.
type AuthHook struct {
	Use      AuthHookName     `yaml:"use"`
	Settings AuthHookSettings `yaml:"settings,omitempty"`
}

// authHookSettings maps each auth hook to a constructor for its settings.
// A nil constructor means the hook takes no settings. Adding a hook type
// means adding a line here and a matching constructor in internal/auth.
var authHookSettings = map[AuthHookName]func() AuthHookSettings{
	AuthHookAllow:     nil,
	AuthHookAnonymous: func() AuthHookSettings { return &AuthAnonymousSettings{} },
	AuthHookAPIKeys:   func() AuthHookSettings { return &AuthAPIKeysSettings{} },
	AuthHookAuthFile:  func() AuthHookSettings { return &AuthAuthFileSettings{} },
	AuthHookUIAuth:    func() AuthHookSettings { return &AuthUIAuthSettings{} },
}

// AuthHookNames lists the known auth hooks, sorted.
func AuthHookNames() []AuthHookName {
	names := make([]AuthHookName, 0, len(authHookSettings))
	for name := range authHookSettings {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// AuthAnonymousSettings are the settings of the anonymous hook, which lets
// in requests that send no credential. Grants is what they may do; with none,
// only grant hooks can give them anything.
type AuthAnonymousSettings struct {
	Grants grant.List `yaml:"grants,omitempty"`
}

func (s *AuthAnonymousSettings) Validate() error { return nil }

// AuthAPIKeysSettings are the settings of the apiKeys hook.
type AuthAPIKeysSettings struct {
	Keys []string `yaml:"keys"`
}

func (s *AuthAPIKeysSettings) Validate() error {
	if len(s.Keys) == 0 {
		return fmt.Errorf("settings.keys: at least one key is required")
	}
	for i, key := range s.Keys {
		if err := ValidateAPIKey(key); err != nil {
			return fmt.Errorf("settings.keys[%d]: %w", i, err)
		}
	}
	return nil
}

// AuthAuthFileSettings are the settings of the authFile hook.
type AuthAuthFileSettings struct {
	// Path is the YAML file of roles and keys. It is read at startup and
	// re-read when it changes, without a config reload.
	Path string `yaml:"path"`
}

func (s *AuthAuthFileSettings) Validate() error {
	if s.Path == "" {
		return fmt.Errorf("settings.path: a path to the auth file is required")
	}
	if !filepath.IsAbs(s.Path) {
		return fmt.Errorf("settings.path: %q must be an absolute path", s.Path)
	}
	return nil
}

// UIAuthModeNone means that a reverse proxy in front of llama-swap logs users
// in, so the uiAuth hook trusts every request from the UI's own page.
const UIAuthModeNone = "none"

// AuthUIAuthSettings are the settings of the uiAuth hook.
type AuthUIAuthSettings struct {
	// Mode says how the hook knows the user.
	Mode string `yaml:"mode"`
	// UpstreamApps also gives keyless UI requests the upstream grant, which
	// opens the upstream app pages.
	UpstreamApps bool `yaml:"upstreamApps"`
	// Models are the model patterns that UI tokens and the upstream app
	// pages may use. nil means every model.
	Models []string `yaml:"models"`
}

func (s *AuthUIAuthSettings) Validate() error {
	switch s.Mode {
	case UIAuthModeNone:
	case "":
		return fmt.Errorf("settings.mode: required; the only mode is %q", UIAuthModeNone)
	default:
		return fmt.Errorf("settings.mode: unknown mode %q; the only mode is %q", s.Mode, UIAuthModeNone)
	}
	// An empty list would read as "no models" to some and "every model" to
	// others, so it is refused.
	if s.Models != nil && len(s.Models) == 0 {
		return fmt.Errorf("settings.models: list at least one pattern, or leave models out for every model")
	}
	for i, p := range s.Models {
		if _, err := grant.Parse("model", &p); err != nil {
			return fmt.Errorf("settings.models[%d]: %w", i, err)
		}
	}
	return nil
}

// ValidateAPIKey checks one API key. The authFile hook uses it for the plain
// keys in its file, so both hooks accept the same keys from clients.
func ValidateAPIKey(key string) error {
	if key == "" {
		return fmt.Errorf("api key cannot be empty")
	}
	if strings.Contains(key, " ") {
		return fmt.Errorf("api key cannot contain spaces")
	}
	return nil
}

// UnmarshalYAML decodes `use` first, then decodes `settings` into the struct
// registered for that hook. Unknown hooks, keys other than `use` and
// `settings`, and settings keys the hook does not have are errors. It
// follows MonitorConfig.UnmarshalYAML.
func (h *AuthHook) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: an auth hook must be a mapping with a `use` key", node.Line)
	}

	var use AuthHookName
	var settingsNode *yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		switch key.Value {
		case "use":
			if err := value.Decode(&use); err != nil {
				return err
			}
		case "settings":
			settingsNode = value
		default:
			return fmt.Errorf("line %d: unknown auth hook key %q, expected `use` or `settings`", key.Line, key.Value)
		}
	}

	if use == "" {
		return fmt.Errorf("line %d: auth hook is missing `use`", node.Line)
	}
	newSettings, known := authHookSettings[use]
	if !known {
		return fmt.Errorf("line %d: unknown auth hook %q, valid hooks are: %s", node.Line, use, joinAuthHookNames())
	}

	hasSettings := settingsNode != nil && !(settingsNode.Kind == yaml.ScalarNode && settingsNode.Tag == "!!null")
	h.Use = use
	h.Settings = nil
	if newSettings == nil {
		if hasSettings {
			return fmt.Errorf("line %d: auth hook %q takes no settings", settingsNode.Line, use)
		}
		return nil
	}

	settings := newSettings()
	if hasSettings {
		if err := decodeStrict(settingsNode, settings); err != nil {
			return fmt.Errorf("line %d: invalid settings for auth hook %q: %w", settingsNode.Line, use, err)
		}
	}
	h.Settings = settings
	return nil
}

func joinAuthHookNames() string {
	names := AuthHookNames()
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = string(name)
	}
	return strings.Join(parts, ", ")
}

// EffectiveAuth returns the auth chain to run: auth as configured, apiKeys as
// a single apiKeys hook, or a single allow hook when neither is set.
func (c Config) EffectiveAuth() []AuthHook {
	switch {
	case c.Auth != nil:
		return c.Auth
	case len(c.RequiredAPIKeys) > 0:
		return []AuthHook{{
			Use:      AuthHookAPIKeys,
			Settings: &AuthAPIKeysSettings{Keys: c.RequiredAPIKeys},
		}}
	default:
		return []AuthHook{{Use: AuthHookAllow}}
	}
}

// validateAuth checks the auth chain as a whole: its relation to apiKeys,
// hook order, and each hook's settings.
func validateAuth(c Config) error {
	if c.Auth == nil {
		return nil
	}
	if len(c.RequiredAPIKeys) > 0 {
		return fmt.Errorf("apiKeys and auth cannot both be set; move the keys into an apiKeys hook under auth")
	}
	return validateAuthHooks(c.Auth, c.Tailcat)
}

// validateAuthHooks checks each hook of a non-nil auth list.
func validateAuthHooks(hooks []AuthHook, tailcat *TailcatConfig) error {
	if len(hooks) == 0 {
		return fmt.Errorf("auth: must list at least one hook")
	}
	uiAuth, anonymousFirst := -1, -1
	for i, h := range hooks {
		newSettings, known := authHookSettings[h.Use]
		if !known {
			return fmt.Errorf("auth[%d]: unknown hook %q (valid: %s)", i, h.Use, joinAuthHookNames())
		}
		if (newSettings == nil) != (h.Settings == nil) {
			if h.Settings == nil {
				return fmt.Errorf("auth[%d] (%s): settings are required", i, h.Use)
			}
			return fmt.Errorf("auth[%d] (%s): takes no settings", i, h.Use)
		}
		if h.Settings != nil {
			if err := h.Settings.Validate(); err != nil {
				return fmt.Errorf("auth[%d] (%s): %w", i, h.Use, err)
			}
		}
		if h.Use == AuthHookAllow && i != len(hooks)-1 {
			return fmt.Errorf("auth[%d] (allow): must be the last hook; the hooks after it would never run", i)
		}
		if h.Use == AuthHookUIAuth {
			if uiAuth >= 0 {
				return fmt.Errorf("auth[%d] (uiAuth): only one uiAuth hook is allowed, auth[%d] is one already", i, uiAuth)
			}
			uiAuth = i
		}
		if h.Use == AuthHookAnonymous && uiAuth < 0 && anonymousFirst < 0 {
			anonymousFirst = i
		}
	}
	// anonymous allows every keyless request, so before uiAuth it takes the
	// UI's requests and the realtime token cookie is never read.
	if uiAuth >= 0 && anonymousFirst >= 0 {
		return fmt.Errorf("auth[%d] (anonymous): must come after uiAuth; before it, anonymous takes every keyless request, the web UI's too", anonymousFirst)
	}
	// allow would let keyless model requests in, which the uiAuth tokens
	// exist to keep out.
	if uiAuth >= 0 && hooks[len(hooks)-1].Use == AuthHookAllow {
		return fmt.Errorf("auth[%d] (uiAuth): cannot be used with allow; allow lets every request in without a key", uiAuth)
	}
	// An ordered list reads from the most specific hook to the broadest, so
	// every key hook judges its own keys before uiAuth runs.
	if uiAuth >= 0 {
		for i := uiAuth + 1; i < len(hooks); i++ {
			if hooks[i].Use != AuthHookAnonymous {
				return fmt.Errorf("auth[%d] (%s): must come before uiAuth; put every key hook above uiAuth", i, hooks[i].Use)
			}
		}
	}
	// Tailcat clients do not pass through the login proxy, so they must not
	// get operator from browser headers they can fake.
	if uiAuth >= 0 && tailcat != nil && tailcat.Admin {
		return fmt.Errorf("auth[%d] (uiAuth): cannot be used with tailcat.admin: true", uiAuth)
	}
	return nil
}
