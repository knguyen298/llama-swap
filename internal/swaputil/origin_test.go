package swaputil

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSameOriginUIRequest(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
		want    bool
	}{
		{"fetch metadata same-origin", map[string]string{"Sec-Fetch-Site": "same-origin"}, true},
		{"fetch metadata none", map[string]string{"Sec-Fetch-Site": "none"}, true},
		{"fetch metadata same-site", map[string]string{"Sec-Fetch-Site": "same-site"}, false},
		{"fetch metadata cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		{"cross-site wins over a matching Origin", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://swap.test"}, false},
		{"Origin matches Host", map[string]string{"Origin": "http://SWAP.test"}, true},
		{"Origin is another host", map[string]string{"Origin": "http://evil.test"}, false},
		{"Referer matches Host", map[string]string{"Referer": "http://swap.test/ui/"}, true},
		{"Referer is another host", map[string]string{"Referer": "http://evil.test/ui/"}, false},
		{"Origin null", map[string]string{"Origin": "null"}, false},
		{"no browser headers", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://swap.test/api/version", nil)
			for k, v := range tt.headers {
				r.Header.Set(k, v)
			}
			assert.Equal(t, tt.want, SameOriginUIRequest(r))
		})
	}
}
