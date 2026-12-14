package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/mostlygeek/llama-swap/internal/logmon"
	"github.com/mostlygeek/llama-swap/internal/swaputil"
)

// configureUIListener records whether -listen-ui is set and returns warnings
// about the UI auth chain for main to log.
func configureUIListener(cfg *config.Config, addr string) []string {
	enabled := addr != ""
	cfg.SetUIListenerEnabled(enabled)
	if !enabled {
		if cfg.UIAuth != nil {
			return []string{"uiAuth is set but -listen-ui is not: uiAuth has no effect"}
		}
		return nil
	}
	if !slices.ContainsFunc(cfg.EffectiveUIAuth(), func(h config.AuthHook) bool { return h.Use == config.AuthHookAllow }) {
		return nil
	}
	var reach string
	switch {
	case strings.HasPrefix(addr, "unix://"):
		reach = "a Unix socket"
	case swaputil.IsLoopbackAddr(addr):
		reach = "loopback only"
	default:
		reach = "NOT loopback, other hosts can reach it"
	}
	return []string{fmt.Sprintf("-listen-ui %s (%s) lets every request in without auth, because uiAuth (or auth) ends with allow: only a reverse proxy that logs users in may reach it", addr, reach)}
}

// reloadConfig loads the config for a reload and applies the startup-only
// listener flags to it, as startup does.
func reloadConfig(configPath, configDir, tailcatKeyPath, uiAddr string) (config.Config, []string, error) {
	cfg, err := config.LoadConfigSources(configPath, configDir)
	if err != nil {
		return config.Config{}, nil, err
	}
	if err := configureTailcatListener(&cfg, tailcatKeyPath); err != nil {
		return config.Config{}, nil, err
	}
	return cfg, configureUIListener(&cfg, uiAddr), nil
}

type uiHandler interface {
	ServeUIHTTP(http.ResponseWriter, *http.Request)
}

// newUIServer returns the server for -listen-ui, or nil when addr is empty.
// active returns the current server, which a reload replaces.
func newUIServer(addr string, active func() uiHandler) *http.Server {
	if addr == "" {
		return nil
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			active().ServeUIHTTP(w, r)
		}),
	}
	if !strings.HasPrefix(addr, "unix://") {
		srv.Addr = addr
	}
	return srv
}

// serveUIListener serves srv on addr like main serves -listen: a Unix socket
// for unix:///absolute/path, otherwise TCP, with TLS when the files are set.
func serveUIListener(srv *http.Server, addr, certFile, keyFile string, log *logmon.Monitor) error {
	useTLS := certFile != "" || keyFile != ""
	if socketPath, ok := strings.CutPrefix(addr, "unix://"); ok {
		log.Infof("llama-swap web UI listening on Unix socket %s (TLS=%t)", socketPath, useTLS)
		return serveUnixHTTP(srv, socketPath, certFile, keyFile)
	}
	if useTLS {
		log.Infof("llama-swap web UI listening with TLS on %s", listenURL("https", addr))
		return srv.ListenAndServeTLS(certFile, keyFile)
	}
	log.Infof("llama-swap web UI listening on %s", listenURL("http", addr))
	return srv.ListenAndServe()
}

// shutdownInBackground shuts srv down while the caller shuts down the main
// listener, so both get the whole deadline. The channel closes when it is
// done. A nil srv is done at once.
func shutdownInBackground(ctx context.Context, srv *http.Server, log *logmon.Monitor) <-chan struct{} {
	done := make(chan struct{})
	if srv == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		if err := srv.Shutdown(ctx); err != nil {
			log.Warnf("-listen-ui server shutdown error: %v", err)
		}
	}()
	return done
}
