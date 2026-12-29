package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

type headerCase struct {
	name, path, key, value string
	status                 int
	body                   string
}

type headerClient struct {
	name, url string
	major     int
	transport http.RoundTripper
}

func TestResponseHeadersOverHTTP(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{}, 6)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Cache-Control", "private")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		switch r.URL.Path {
		case "/site/file", "/site/docs/index.html":
			w.Header().Set("ETag", `"v1"`)
			http.ServeContent(w, r, "file.txt", time.Time{}, strings.NewReader("abcdef"))
		case "/site/failure":
			http.Error(w, "private upstream error", http.StatusInternalServerError)
		case "/site/slow":
			started <- struct{}{}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	srv, _, tlsConfig := transferServerWithSite(t, upstream.URL, `hosts: [example.com, alias.test]
    bucket: site
    max_in_flight: 6
    lookup_timeout: 2s
    headers:
      strict-transport-security: max-age=120
      Content-Security-Policy: "default-src 'none'"
      X-Frame-Options: DENY
      Referrer-Policy: no-referrer
      Cache-Control: public, max-age=600`)
	h1 := &http.Transport{}
	h2 := &http.Transport{TLSClientConfig: tlsConfig, ForceAttemptHTTP2: true}
	h3 := &http3.Transport{TLSClientConfig: tlsConfig}
	t.Cleanup(h1.CloseIdleConnections)
	t.Cleanup(h2.CloseIdleConnections)
	t.Cleanup(func() { h3.Close() })
	clients := []headerClient{
		{"http1", "http://" + srv.HTTPAddr(), 1, h1},
		{"http2", "https://" + srv.HTTPSAddr(), 2, h2},
		{"http3", "https://" + srv.HTTP3Addr(), 3, h3},
	}
	reads := []string{http.MethodGet, http.MethodHead}
	for _, tc := range []headerCase{
		{"object", "/file", "", "", 200, "abcdef"},
		{"range", "/file", "Range", "bytes=1-2", 206, "bc"},
		{"cached", "/file", "If-None-Match", `"v1"`, 304, ""},
		{"precondition", "/file", "If-Match", `"other"`, 412, "Precondition Failed\n"},
		{"invalid range", "/file", "Range", "bytes=99-", 416, "Requested Range Not Satisfiable\n"},
		{"directory", "/docs", "", "", 301, "<a href=\"/docs/\">Moved Permanently</a>.\n\n"},
		{"missing", "/missing/", "", "", 404, "not found\n"},
		{"upstream failure", "/failure", "", "", 502, "bad gateway\n"},
		{"unknown host", "/file", "", "", 404, "not found\n"},
		{"method", "/file", "", "", 405, "method not allowed\n"},
	} {
		methods := reads
		if tc.status == http.StatusMethodNotAllowed {
			methods = []string{http.MethodPost, http.MethodDelete}
		}
		for _, c := range clients {
			for _, method := range methods {
				t.Run(c.name+"/"+method+"/"+tc.name, func(t *testing.T) {
					before := calls.Load()
					c.check(t, method, tc)
					if (tc.name == "unknown host" || tc.status == http.StatusMethodNotAllowed) && calls.Load() != before {
						t.Error("rejected request reached S3")
					}
				})
			}
		}
	}

	// Hold one lookup per protocol and method. All six must time out with 504;
	// requests arriving while they occupy the site's slots must get 503.
	t.Run("overload and timeout", func(t *testing.T) {
		var wg sync.WaitGroup
		defer wg.Wait()
		for _, c := range clients {
			for _, method := range reads {
				wg.Go(func() {
					c.check(t, method, headerCase{name: "timeout", path: "/slow", status: 504, body: "gateway timeout\n"})
				})
			}
		}
		deadline := time.After(5 * time.Second)
		for range len(clients) * len(reads) {
			select {
			case <-started:
			case <-deadline:
				t.Fatal("not all lookups reached S3")
			}
		}
		before := calls.Load()
		for _, c := range clients {
			for _, method := range reads {
				c.check(t, method, headerCase{name: "overload", path: "/file", status: 503, body: "service unavailable\n"})
			}
		}
		if calls.Load() != before {
			t.Error("overload reached S3")
		}
	})
}

func (c headerClient) check(t *testing.T, method string, tc headerCase) {
	t.Helper()
	label := c.name + "/" + method + "/" + tc.name
	client := &http.Client{Transport: c.transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), method, c.url+tc.path, nil)
	if err != nil {
		t.Errorf("%s: %v", label, err)
		return
	}
	req.Host = "alias.test"
	if tc.name == "unknown host" {
		req.Host = "unknown.test"
	}
	if tc.key != "" {
		req.Header.Set(tc.key, tc.value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Errorf("%s: %v", label, err)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if method == http.MethodHead {
		tc.body = ""
	}
	if err != nil || resp.ProtoMajor != c.major || resp.StatusCode != tc.status || string(body) != tc.body {
		t.Errorf("%s: got %s %d body=%q err=%v, want %d %q", label, resp.Proto, resp.StatusCode, body, err, tc.status, tc.body)
		return
	}
	check := func(key string, want ...string) {
		t.Helper()
		if got := resp.Header.Values(key); !slices.Equal(got, want) {
			t.Errorf("%s: %s = %q, want %q", label, key, got, want)
		}
	}
	check("X-Content-Type-Options", "nosniff")
	if tc.name == "unknown host" || tc.status == http.StatusMethodNotAllowed {
		for _, k := range []string{"Strict-Transport-Security", "Content-Security-Policy", "Referrer-Policy", "X-Frame-Options", "Cache-Control"} {
			check(k)
		}
		if tc.status == http.StatusMethodNotAllowed {
			check("Allow", "GET, HEAD")
		}
		return
	}
	check("Strict-Transport-Security", "max-age=120")
	check("Content-Security-Policy", "default-src 'none'")
	check("Referrer-Policy", "no-referrer")
	check("X-Frame-Options", "DENY")
	if tc.status >= 500 {
		check("Cache-Control", "no-store")
	} else {
		check("Cache-Control", "public, max-age=600")
	}
	if tc.status == http.StatusServiceUnavailable {
		check("Retry-After", "1")
	} else {
		check("Retry-After")
	}
	switch tc.status {
	case 200:
		check("Content-Length", "6")
		check("ETag", `"v1"`)
	case 206:
		check("Content-Length", "2")
		check("Content-Range", "bytes 1-2/6")
		check("ETag", `"v1"`)
	case 304:
		check("ETag", `"v1"`)
	case 301:
		check("Location", "/docs/")
	default:
		check("ETag")
		check("Content-Encoding")
	}
}
