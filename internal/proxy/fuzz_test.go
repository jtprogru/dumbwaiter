package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/jtprogru/dumbwaiter/internal/metrics"
)

func FuzzSitePath(f *testing.F) {
	for _, raw := range []string{"/", "../../other/index.html", "//путь/../", "/a b/./c", "/%2e%2e/a", "/missing.js", "/route"} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 2048 {
			return
		}
		const prefix = "tenant/assets/"
		calls := 0
		store := storeFunc(func(_ context.Context, method, bucket, key string, _ http.Header) (*http.Response, error) {
			calls++
			if bucket != "site" || !strings.HasPrefix(key, prefix) || !strings.HasPrefix(path.Clean(key), prefix) || (method != http.MethodGet && method != http.MethodHead) {
				t.Fatal("object lookup escaped site boundary")
			}
			return testResponse(http.StatusNotFound, http.NoBody), nil
		})
		h := limitedHandler(store, metrics.New(), 2, 1)
		s := &h.sites["a.test"].cfg
		s.Prefix, s.SPA, s.NotFound = prefix, true, "404.html"
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://alias.test/", nil)
		req.URL.Path = raw // net/http has already decoded URL.Path at this boundary.
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound || calls < 1 || calls > 4 {
			t.Fatalf("unexpected fallback chain: status=%d calls=%d", w.Code, calls)
		}
	})
}
