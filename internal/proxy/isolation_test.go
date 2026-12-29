package proxy

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/jtprogru/dumbwaiter/internal/config"
	"github.com/jtprogru/dumbwaiter/internal/metrics"
)

type isolationRequest struct {
	method, path string
	status       int
	body         string
	calls        []string
}

func isolationRequests(id string) []isolationRequest {
	onlyB := isolationRequest{"GET", "/only-b.js", 404, "a-missing", []string{"GET only-b.js", "HEAD only-b.js/index.html", "GET 404.html"}}
	if id == "b" {
		onlyB = isolationRequest{"GET", "/only-b.js", 200, "b-only", []string{"GET only-b.js"}}
	}
	return []isolationRequest{
		{"GET", "/file.js", 200, id + "-file", []string{"GET file.js"}},
		{"HEAD", "/file.js", 200, "", []string{"HEAD file.js"}},
		{"GET", "/file.js", 206, id + "-", []string{"GET file.js"}},
		{"GET", "/x/%2e%2e/../../file.js", 200, id + "-file", []string{"GET file.js"}},
		{"GET", "/docs", 301, "<a href=\"/docs/\">Moved Permanently</a>.\n\n", []string{"GET docs", "HEAD docs/index.html"}},
		{"GET", "/docs/", 200, id + "-docs", []string{"GET docs/index.html"}},
		{"GET", "/../route", 200, id + "-spa", []string{"GET route", "HEAD route/index.html", "GET index.html"}},
		{"GET", "/../missing.js", 404, id + "-missing", []string{"GET missing.js", "HEAD missing.js/index.html", "GET 404.html"}},
		onlyB,
	}
}

func (req isolationRequest) check(t *testing.T, h *Handler, host, id string) {
	t.Helper()
	var headers map[string]string
	if req.status == http.StatusPartialContent {
		headers = map[string]string{"Range": "bytes=0-1"}
	}
	target := "http://" + host + req.path
	rec := do(h, req.method, target, headers)
	resp := rec.Result()
	defer resp.Body.Close()
	if resp.StatusCode != req.status || rec.Body.String() != req.body || resp.Header.Get("X-Site") != id {
		t.Errorf("%s %s: got %d %q site=%q, want %d %q site=%q", req.method, target,
			resp.StatusCode, rec.Body.String(), resp.Header.Get("X-Site"), req.status, req.body, id)
	}
	if req.status == http.StatusMovedPermanently && resp.Header.Get("Location") != "/docs/" {
		t.Errorf("%s: wrong redirect location", target)
	}
	if req.status == http.StatusPartialContent && resp.Header.Get("Content-Range") != "bytes 0-1/6" {
		t.Errorf("%s: wrong content range", target)
	}
}

func TestSiteIsolation(t *testing.T) {
	for _, tc := range []struct {
		name, bucketB, prefixB string
		separate               bool
	}{
		{"different endpoints", "shared", "one", true},
		{"different buckets", "other", "one", false},
		{"different prefixes", "shared", "two", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each server verifies the identity and signature of every request.
			var backends []*fakeS3
			start := func(id string) (*fakeS3, string) {
				creds := &aws.Credentials{AccessKeyID: "test-" + id, SecretAccessKey: "secret-" + id}
				f := &fakeS3{t: t, creds: creds, objects: map[string]object{}}
				backends = append(backends, f)
				srv := httptest.NewServer(f)
				t.Cleanup(srv.Close)
				return f, fmt.Sprintf(`s3: {endpoint: %q, region: test-region, path_style: true, access_key_id: %s, secret_access_key: %s}`,
					srv.URL, creds.AccessKeyID, creds.SecretAccessKey)
			}
			a, storage := start("a")
			b, override := a, ""
			if tc.separate {
				b, override = start("b")
			}
			cfg, err := config.Parse(fmt.Appendf(nil, `
%s
sites:
  - hosts: [a.test, alias-a.test]
    bucket: shared
    prefix: /one/
    headers: {X-Site: a}
    spa: true
    not_found: 404.html
  - hosts: [b.test, alias-b.test]
    bucket: %s
    prefix: %s
    headers: {X-Site: b}
    spa: true
    not_found: 404.html
    %s
`, storage, tc.bucketB, tc.prefixB, override))
			if err != nil {
				t.Fatal(err)
			}
			h, err := New(cfg, metrics.New(), slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			if shared := h.sites["a.test"].store == h.sites["b.test"].store; shared == tc.separate {
				t.Fatalf("shared S3 client = %t, want %t", shared, !tc.separate)
			}
			sites := []struct {
				id, root string
				backend  *fakeS3
			}{
				{"a", "/shared/one/", a},
				{"b", "/" + tc.bucketB + "/" + tc.prefixB + "/", b},
			}
			for _, s := range sites {
				objects := s.backend.objects
				objects[s.root+"file.js"] = object{body: s.id + "-file"}
				objects[s.root+"docs/index.html"] = object{body: s.id + "-docs"}
				objects[s.root+"index.html"] = object{body: s.id + "-spa"}
				objects[s.root+"404.html"] = object{body: s.id + "-missing"}
			}
			b.objects[sites[1].root+"only-b.js"] = object{body: "b-only"}

			if do(h, "GET", "http://unknown.test/file.js", nil).Code != 404 || do(h, "POST", "http://a.test/file.js", nil).Code != 405 {
				t.Fatal("unexpected response to unknown host or unsupported method")
			}
			for _, f := range backends {
				if len(f.requested()) != 0 {
					t.Fatal("rejected request reached S3")
				}
			}

			// Check each request in isolation first, including the idle backend.
			var checks []func()
			batch := map[*fakeS3][]string{}
			for _, s := range sites {
				for _, host := range []string{s.id + ".test", "ALIAS-" + s.id + ".TEST.:8080"} {
					for _, req := range isolationRequests(s.id) {
						check := func() { req.check(t, h, host, s.id) }
						check()
						checks = append(checks, check)
						for _, call := range req.calls {
							method, key, _ := strings.Cut(call, " ")
							batch[s.backend] = append(batch[s.backend], method+" "+s.root+key)
						}
						for i, f := range backends {
							if got := f.requested(); !slices.Equal(got, batch[f]) {
								t.Fatalf("%s %s%s: backend %d calls = %v, want %v", req.method, host, req.path, i, got, batch[f])
							}
						}
					}
				}
			}

			// Replay concurrently. Only the order between requests may change.
			var wg sync.WaitGroup
			for _, check := range checks {
				wg.Go(check)
			}
			wg.Wait()
			for i, f := range backends {
				want := batch[f]
				got := f.requested()[len(want):]
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("parallel backend %d calls = %v, want %v", i, got, want)
				}
			}
		})
	}
}
