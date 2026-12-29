//go:build integration

package proxy

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jtprogru/dumbwaiter/internal/config"
	"github.com/jtprogru/dumbwaiter/internal/metrics"
	"github.com/jtprogru/dumbwaiter/internal/s3"
)

func TestRustFS(t *testing.T) {
	port, err := strconv.ParseUint(os.Getenv("TEST_RUSTFS_PORT"), 10, 16)
	if err != nil || port == 0 {
		t.Fatal("run make test-integration-s3 to create the isolated fixture")
	}
	cfg, err := config.Parse(fmt.Appendf(nil, `
s3: {endpoint: "http://127.0.0.1:%d", path_style: true, access_key_id: "${TEST_A_ID}", secret_access_key: "${TEST_A_KEY}"}
sites:
- hosts: [a.test, alias.test]
  bucket: site-a
- hosts: [b.test]
  bucket: site-b
  s3: {endpoint: "http://127.0.0.1:%d", path_style: true, access_key_id: "${TEST_B_ID}", secret_access_key: "${TEST_B_KEY}"}
`, port, port))
	if err != nil {
		t.Fatal("invalid fixture configuration")
	}
	m := metrics.New()
	h, err := New(cfg, m, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal("proxy initialization failed")
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 5 * time.Second
	const key = "public/файл 1.txt"
	for i, site := range cfg.Sites {
		storage := site.Storage(cfg.S3)
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			for _, tc := range []struct {
				name, bucket, path string
				status             int
			}{
				{"signed", site.Bucket, key, 200},
				{"missing", site.Bucket, "public/missing.txt", 403}, // No ListBucket permission.
				{"denied", site.Bucket, "private.txt", 403},
				{"other site", cfg.Sites[1-i].Bucket, key, 403},
				{"invalid signature", site.Bucket, key, 403},
			} {
				c := storage
				if tc.name == "invalid signature" {
					c.SecretAccessKey += "x"
				}
				backend, err := s3.New(c, m)
				if err != nil {
					t.Fatal("cannot initialize backend")
				}
				resp, err := backend.Do(t.Context(), method, tc.bucket, tc.path, nil)
				if err != nil {
					t.Fatal("backend request failed")
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				t.Logf("RustFS %s %s: %d body=%t", method, tc.name, resp.StatusCode, len(body) != 0)
				if err != nil || resp.StatusCode != tc.status || (len(body) != 0) != (method == http.MethodGet) {
					t.Errorf("unexpected backend response for %s %s", method, tc.name)
				}
			}
		}
		for _, host := range site.Hosts {
			check := func(method, path string, headers http.Header, status int, want string) http.Header {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+(&url.URL{Path: "/" + path}).EscapedPath(), nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host, req.Header = host, headers
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal("public request failed")
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != status || string(body) != want {
					t.Errorf("proxy %s %s %s: %d body=%t, want %d with expected content", host, method, path, resp.StatusCode, len(body) != 0, status)
				}
				return resp.Header
			}
			tag := check(http.MethodGet, key, nil, 200, site.Bucket).Get("ETag")
			if tag == "" || check(http.MethodHead, key, nil, 200, "").Get("ETag") != tag {
				t.Fatal("GET and HEAD need matching ETags")
			}
			check(http.MethodGet, key, http.Header{"Range": {"bytes=4-5"}}, 206, site.Bucket[4:])
			check(http.MethodGet, key, http.Header{"If-None-Match": {tag}}, 304, "")
			for _, path := range []string{"public/missing.txt", "private.txt"} {
				check(http.MethodGet, path, nil, 404, "not found\n")
				check(http.MethodHead, path, nil, 404, "")
			}
		}
	}
}
