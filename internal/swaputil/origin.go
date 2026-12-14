package swaputil

import (
	"net/http"
	"net/url"
	"strings"
)

// SameOriginUIRequest reports a request that a page on llama-swap's own
// origin started, or that the user started by hand (Sec-Fetch-Site: none).
// Browsers without fetch metadata are judged by the Origin or Referer host
// against Host. A request with none of these headers, such as one from a
// non-browser client, fails the test.
func SameOriginUIRequest(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "":
		source := r.Header.Get("Origin")
		if source == "" {
			source = r.Referer()
		}
		u, err := url.Parse(source)
		return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
	default:
		return false
	}
}
