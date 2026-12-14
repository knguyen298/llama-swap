package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mostlygeek/llama-swap/internal/config"
)

func TestConfigureUIListener_RecordsFlag(t *testing.T) {
	cfg := config.Config{RequiredAPIKeys: []string{"k1"}}
	assert.Empty(t, configureUIListener(&cfg, "127.0.0.1:8081"))
	assert.True(t, cfg.UIListenerEnabled())

	assert.Empty(t, configureUIListener(&cfg, ""))
	assert.False(t, cfg.UIListenerEnabled())
}

func TestConfigureUIListener_WarnsUIAuthWithoutFlag(t *testing.T) {
	cfg := config.Config{UIAuth: []config.AuthHook{{Use: config.AuthHookAllow}}}
	warnings := configureUIListener(&cfg, "")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "no effect")
}

func TestConfigureUIListener_WarnsOpenUIListener(t *testing.T) {
	open := config.Config{RequiredAPIKeys: []string{"k1"}, UIAuth: []config.AuthHook{{Use: config.AuthHookAllow}}}
	for _, c := range []struct {
		cfg  config.Config
		addr string
		want string
	}{
		{open, "127.0.0.1:8081", "(loopback only)"},
		{open, "0.0.0.0:8081", "NOT loopback"},
		{open, ":8081", "NOT loopback"},
		{open, "unix:///run/llama-swap/ui.sock", "(a Unix socket)"},
		{config.Config{}, "127.0.0.1:8081", "without auth"},
	} {
		cfg := c.cfg
		warnings := configureUIListener(&cfg, c.addr)
		require.Len(t, warnings, 1, c.addr)
		assert.Contains(t, warnings[0], c.addr)
		assert.Contains(t, warnings[0], c.want, c.addr)
	}
}

func TestReloadConfig_ConfiguresUIListener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("apiKeys: [k1]\nuiAuth:\n  - use: allow\nmodels: {}\n"), 0600))

	cfg, warnings, err := reloadConfig(path, "", "", "127.0.0.1:8081")
	require.NoError(t, err)
	assert.True(t, cfg.UIListenerEnabled())
	require.Len(t, warnings, 1)

	cfg, warnings, err = reloadConfig(path, "", "", "")
	require.NoError(t, err)
	assert.False(t, cfg.UIListenerEnabled())
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "no effect")
}

type recordingUIHandler struct{ calls int }

func (h *recordingUIHandler) ServeUIHTTP(w http.ResponseWriter, _ *http.Request) {
	h.calls++
	w.WriteHeader(http.StatusTeapot)
}

func TestNewUIServer_ServesUIHTTP(t *testing.T) {
	assert.Nil(t, newUIServer("", nil))

	h := &recordingUIHandler{}
	srv := newUIServer("127.0.0.1:8081", func() uiHandler { return h })
	require.NotNil(t, srv)
	assert.Equal(t, "127.0.0.1:8081", srv.Addr)
	w := httptest.NewRecorder()
	srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	assert.Equal(t, http.StatusTeapot, w.Code)
	assert.Equal(t, 1, h.calls)

	assert.Empty(t, newUIServer("unix:///run/ui.sock", func() uiHandler { return h }).Addr)
}

func TestShutdownInBackground_ClosesServer(t *testing.T) {
	<-shutdownInBackground(t.Context(), nil, nil)

	srv := &http.Server{Addr: "127.0.0.1:0"}
	<-shutdownInBackground(t.Context(), srv, nil)
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	select {
	case err := <-served:
		assert.ErrorIs(t, err, http.ErrServerClosed)
	case <-time.After(5 * time.Second):
		srv.Close()
		t.Fatal("the server was not shut down")
	}
}
