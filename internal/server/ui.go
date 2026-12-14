package server

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/mostlygeek/llama-swap/internal/swaputil"
)

// uiFS holds the UI build served under /ui/. Its value depends on build tags:
// embed.go embeds the real ui_dist build when compiled with `-tags embed_ui`,
// while embed_notag.go provides an empty filesystem for plain builds and tests.
// See those files for details.

// acceptsBrotli reports whether the client accepts brotli. Brotli is the only
// encoding the UI build pre-compresses; clients without it get the original
// file uncompressed.
func acceptsBrotli(acceptEncoding string) bool {
	for _, part := range strings.Split(acceptEncoding, ",") {
		if strings.TrimSpace(strings.SplitN(part, ";", 2)[0]) == "br" {
			return true
		}
	}
	return false
}

// serveCompressedFile serves name from fsys, preferring a pre-compressed
// sibling (name+".br") when the client accepts brotli. It returns an error
// without writing a response when name cannot be served, so callers can fall
// back (e.g. SPA routing).
func serveCompressedFile(fsys http.FileSystem, w http.ResponseWriter, r *http.Request, name string) error {
	if acceptsBrotli(r.Header.Get("Accept-Encoding")) {
		if cf, err := fsys.Open(name + ".br"); err == nil {
			defer cf.Close()
			if stat, err := cf.Stat(); err == nil && !stat.IsDir() {
				w.Header().Set("Content-Encoding", "br")
				w.Header().Add("Vary", "Accept-Encoding")
				http.ServeContent(w, r, name, stat.ModTime(), cf)
				return nil
			}
		}
	}

	file, err := fsys.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return err
	}
	if stat.IsDir() {
		return fs.ErrNotExist
	}

	http.ServeContent(w, r, name, stat.ModTime(), file)
	return nil
}

// handleUI serves the embedded SPA under /ui/.
func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	if s.uiOnOtherListener(r) {
		swaputil.SendResponse(w, r, http.StatusNotFound, uiOnOtherListenerMessage)
		return
	}
	serveUI(uiFS, w, r)
}

const uiOnOtherListenerMessage = "not found: the web UI is served on the -listen-ui address"

// uiOnOtherListener reports a request to the main listener while -listen-ui
// is set. The main listener ignores the UI session cookie then, so the web
// UI could not sign in there.
func (s *Server) uiOnOtherListener(r *http.Request) bool {
	return s.cfg.UIListenerEnabled() && requestListener(r.Context()) == listenerMain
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

// serveUI serves the SPA from fsys. Real files are served with compression
// support; unknown paths without a file extension fall back to index.html so
// client-side routing works.
func serveUI(fsys http.FileSystem, w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/ui/")
	if name == "" {
		name = "index.html"
	}

	if err := serveCompressedFile(fsys, w, r, name); err != nil {
		if strings.Contains(path.Base(name), ".") {
			http.NotFound(w, r)
			return
		}
		if err := serveCompressedFile(fsys, w, r, "index.html"); err != nil {
			http.NotFound(w, r)
		}
	}
}

// handleFavicon serves /favicon.ico from the embedded UI build.
func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	if err := serveCompressedFile(uiFS, w, r, "favicon.ico"); err != nil {
		http.NotFound(w, r)
	}
}
