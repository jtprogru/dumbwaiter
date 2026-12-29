package proxy

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/dumbwaiter/internal/config"
)

func TestCustomNotFoundMetadata(t *testing.T) {
	for _, source := range []string{"object", "site", "both"} {
		t.Run(source, func(t *testing.T) {
			metadata := map[string]string{
				"ETag": `"object"`, "Last-Modified": modTime.Format(http.TimeFormat),
				"Accept-Ranges": "bytes", "Content-Range": "bytes 0-1/6",
			}
			site := config.Site{NotFound: "404.html", Headers: map[string]string{
				"X-Frame-Options": "DENY", "Cache-Control": "no-cache",
			}}
			if source != "object" {
				for k, v := range metadata {
					site.Headers[strings.ToLower(k)] = v
				}
			}
			backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/site/404.html" {
					s3Error(w, http.StatusNotFound, "NoSuchKey")
					return
				}
				if r.Header.Get("If-None-Match") != "" || r.Header.Get("Range") != "" {
					t.Error("custom page inherited object request conditions")
				}
				if source != "site" {
					for k, v := range metadata {
						w.Header().Set(k, v)
					}
				}
				w.Header().Set("Content-Length", "6")
				w.Header().Set("Content-Encoding", "br")
				w.Header().Set("Cache-Control", "public")
				w.Write([]byte("custom"))
			})
			h := newBackendHandler(t, backend, nil, site)
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run(method, func(t *testing.T) {
					rec := do(h, method, "http://example.com/missing/", map[string]string{"If-None-Match": `"object"`, "Range": "bytes=0-1"})
					resp := rec.Result()
					defer resp.Body.Close()
					wantBody := "custom"
					if method == http.MethodHead {
						wantBody = ""
					}
					if resp.StatusCode != http.StatusNotFound || rec.Body.String() != wantBody {
						t.Fatalf("expected custom 404, got %d %q", resp.StatusCode, rec.Body.String())
					}
					for key := range metadata {
						if resp.Header.Values(key) != nil {
							t.Errorf("unexpected %s on custom 404", key)
						}
					}
					for key, want := range map[string]string{"Content-Length": "6", "Content-Encoding": "br", "Cache-Control": "no-cache", "X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff"} {
						if got := resp.Header.Get(key); got != want {
							t.Errorf("%s = %q, want %q", key, got, want)
						}
					}
				})
			}
		})
	}
}

// Use mixed casing to exercise normalization independently of the proxy's lists.
var securityPolicy = []struct{ name, value string }{
	{"strict-transport-security", "max-age=31536000; includeSubDomains"},
	{"Content-Security-Policy", "default-src 'self'"},
	{"X-FRAME-OPTIONS", "SAMEORIGIN"},
	{"Referrer-Policy", "same-origin"},
}

func testSecurityPolicies(t *testing.T, run func(*testing.T, map[string]string)) {
	t.Helper()
	for mask := range 1 << len(securityPolicy) {
		t.Run(fmt.Sprintf("policy-%04b", mask), func(t *testing.T) {
			headers := map[string]string{}
			for i, p := range securityPolicy {
				if mask&(1<<i) != 0 {
					headers[p.name] = p.value
				}
			}
			run(t, headers)
		})
	}
}

func checkSecurityHeaders(t *testing.T, got http.Header, configured map[string]string) {
	t.Helper()
	for _, p := range securityPolicy {
		var want []string
		if v, ok := configured[p.name]; ok {
			want = []string{v}
		}
		if values := got.Values(p.name); !slices.Equal(values, want) {
			t.Errorf("%s = %q, want %q", p.name, values, want)
		}
	}
	if !slices.Equal(got.Values("X-Content-Type-Options"), []string{"nosniff"}) {
		t.Error("expected exactly one nosniff header")
	}
}

func TestGeneratedResponseHeaders(t *testing.T) {
	const cache = "public, max-age=3600"
	testSecurityPolicies(t, func(t *testing.T, headers map[string]string) {
		t.Helper()
		for k, v := range map[string]string{
			"Cache-Control": cache, "Content-Type": "application/zip", "content-encoding": "gzip",
			"Content-Disposition": "attachment", "Content-Language": "en", "Content-Range": "bytes 0-1/6",
			"ETag": `"object"`, "Last-Modified": modTime.Format(http.TimeFormat), "Accept-Ranges": "bytes",
		} {
			headers[k] = v
		}
		backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/site/docs/index.html":
				w.WriteHeader(http.StatusOK)
			case "/site/denied/index.html":
				s3Error(w, http.StatusForbidden, "AccessDenied")
			case "/site/signature/index.html":
				s3Error(w, http.StatusForbidden, "SignatureDoesNotMatch")
			case "/site/condition/index.html":
				s3Error(w, http.StatusPreconditionFailed, "PreconditionFailed")
			case "/site/range/index.html":
				s3Error(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange")
			default:
				s3Error(w, http.StatusNotFound, "NoSuchKey")
			}
		})
		h := newBackendHandler(t, backend, nil, config.Site{Headers: headers})
		for _, tc := range []struct {
			path      string
			get, head int
		}{
			{"/docs?q=1", 301, 301}, {"/missing/", 404, 404}, {"/condition/", 412, 412},
			{"/range/", 416, 416}, {"/denied/", 404, 404},
			// HEAD 403 carries no XML code and is masked, unlike a signed GET failure.
			{"/signature/", 502, 404},
		} {
			for method, status := range map[string]int{http.MethodGet: tc.get, http.MethodHead: tc.head} {
				t.Run(method+tc.path, func(t *testing.T) {
					rec := do(h, method, "http://example.com"+tc.path, nil)
					resp := rec.Result()
					defer resp.Body.Close()
					if resp.StatusCode != status || strings.Contains(rec.Body.String(), "<Error>") {
						t.Fatalf("expected %d without S3 XML, got %d", status, resp.StatusCode)
					}
					checkSecurityHeaders(t, resp.Header, headers)
					wantCache := cache
					if status == http.StatusBadGateway {
						wantCache = "no-store"
					}
					if resp.Header.Get("Cache-Control") != wantCache {
						t.Error("wrong cache policy")
					}
					if status == http.StatusMovedPermanently && resp.Header.Get("Location") != "/docs/?q=1" {
						t.Error("wrong directory redirect")
					}
					for _, key := range []string{"Content-Encoding", "Content-Length", "Content-Disposition", "Content-Language", "Content-Range", "ETag", "Last-Modified", "Accept-Ranges"} {
						if resp.Header.Values(key) != nil {
							t.Errorf("generated response inherited %s", key)
						}
					}
					if resp.Header.Get("Content-Type") == "application/zip" {
						t.Error("generated response inherited object type")
					}
				})
			}
		}
	})
}
