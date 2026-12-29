package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"github.com/jtprogru/dumbwaiter/internal/config"
	"github.com/jtprogru/dumbwaiter/internal/metrics"
	"github.com/jtprogru/dumbwaiter/internal/proxy"
	"github.com/jtprogru/dumbwaiter/internal/testcert"
)

type listeners struct{ HTTP, HTTPS, HTTP3, Admin string }

func TestShutdownDuringTransfer(t *testing.T) {
	for _, scenario := range []string{"drain", "process deadline"} {
		t.Run(scenario, func(t *testing.T) {
			const chunk = 32 << 10
			prefix := strings.Repeat("a", chunk)
			release := make(chan struct{})
			started := make(chan struct{}, 3)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "32772")
				io.WriteString(w, prefix)
				w.(http.Flusher).Flush()
				started <- struct{}{}
				select {
				case <-release:
					io.WriteString(w, "done")
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(upstream.Close)
			dir := t.TempDir()
			crt, key, cert := testcert.Write(t, dir, "tls", "example.com")
			pool := x509.NewCertPool()
			pool.AddCert(cert)
			tlsConf := &tls.Config{RootCAs: pool, ServerName: "example.com"}
			const delay = 500 * time.Millisecond
			timeout := 5 * time.Second
			if scenario == "process deadline" {
				timeout = 500 * time.Millisecond
			}
			raw := fmt.Appendf(nil, `server:
  http: {addr: "127.0.0.1:0"}
  admin: {addr: "127.0.0.1:0"}
  https:
    addr: "127.0.0.1:0"
    http3: true
    certificates: [{cert: %q, key: %q}]
  shutdown_delay: %s
  shutdown_timeout: %s
s3: {endpoint: %q, path_style: true}
sites: [{hosts: [example.com], bucket: site}]
`, crt, key, delay, timeout, upstream.URL)
			m := metrics.New()
			var addr listeners
			var stop func()
			var done <-chan error
			if scenario == "process deadline" {
				addr, stop, done = shutdownProcess(t, dir, raw)
			} else {
				cfg, err := config.Parse(raw)
				if err != nil {
					t.Fatal(err)
				}
				log := slog.New(slog.DiscardHandler)
				h, err := proxy.New(cfg, m, log)
				if err != nil {
					t.Fatal(err)
				}
				srv, err := New(t.Context(), cfg, h, m, log)
				if err != nil {
					t.Fatal(err)
				}
				addr = listeners{srv.HTTPAddr(), srv.HTTPSAddr(), srv.HTTP3Addr(), srv.AdminAddr()}
				ctx, cancel := context.WithCancel(t.Context())
				stop = cancel
				ch := make(chan error, 1)
				done = ch
				go func() { defer close(ch); ch <- srv.Run(ctx) }()
				t.Cleanup(func() { cancel(); <-ch })
			}
			admin := "http://" + addr.Admin
			waitReady(t, admin+"/readyz")
			h1 := &http.Transport{}
			h2 := &http.Transport{TLSClientConfig: tlsConf, ForceAttemptHTTP2: true}
			h3 := &http3.Transport{TLSClientConfig: tlsConf}
			t.Cleanup(h1.CloseIdleConnections)
			t.Cleanup(h2.CloseIdleConnections)
			t.Cleanup(func() { h3.Close() })
			var readers sync.WaitGroup
			t.Cleanup(readers.Wait)
			for i, c := range []struct {
				url string
				tr  http.RoundTripper
			}{{"http://" + addr.HTTP, h1}, {"https://" + addr.HTTPS, h2}, {"https://" + addr.HTTP3, h3}} {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.url+"/file", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "example.com"
				resp, err := (&http.Client{Transport: c.tr, Timeout: 8 * time.Second}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				if resp.ProtoMajor != i+1 || resp.StatusCode != http.StatusOK {
					resp.Body.Close()
					t.Fatalf("unexpected response %s %d", resp.Proto, resp.StatusCode)
				}
				var first [1]byte
				if _, err := io.ReadFull(resp.Body, first[:]); err != nil || first[0] != 'a' {
					resp.Body.Close()
					t.Fatalf("missing start of transfer: %v", err)
				}
				// Consume the stream while Shutdown waits for clients to finish.
				readers.Go(func() {
					defer resp.Body.Close()
					body, err := io.ReadAll(resp.Body)
					if scenario == "drain" {
						if err != nil || string(body) != prefix[1:]+"done" {
							t.Errorf("%s truncated on drain: %d bytes, %v", resp.Proto, len(body), err)
						}
					} else if err == nil || len(body) >= len(prefix)+3 {
						t.Errorf("%s incomplete download looked successful", resp.Proto)
					}
				})
			}
			for range 3 {
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("not all upstream transfers started")
				}
			}
			start := time.Now()
			stop()
			probe := &http.Client{Timeout: time.Second}
			for do(t, probe, http.MethodGet, admin+"/readyz").status != http.StatusServiceUnavailable {
				if time.Since(start) > delay {
					t.Fatal("readiness did not fail during drain delay")
				}
				time.Sleep(time.Millisecond)
			}
			if do(t, probe, http.MethodGet, admin+"/healthz").status != http.StatusOK || time.Since(start) >= delay {
				t.Fatal("health probe unavailable during drain delay")
			}
			if scenario == "drain" {
				// Release only once Shutdown has stopped accepting new requests.
				for {
					req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr.HTTP, nil)
					if err != nil {
						t.Fatal(err)
					}
					res, err := probe.Do(req) // Unknown Host never contacts storage.
					if err != nil {
						break
					}
					res.Body.Close()
					if time.Since(start) > delay+timeout {
						t.Fatal("public listener still accepting requests")
					}
					time.Sleep(10 * time.Millisecond)
				}
				close(release)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(timeout + 2*time.Second):
				t.Fatal("shutdown exceeded budget")
			}
			if scenario == "process deadline" && time.Since(start) < delay+timeout {
				t.Fatal("process exited before the deadline")
			}
			readers.Wait()
			if scenario == "drain" {
				var stats strings.Builder
				m.WritePrometheus(&stats)
				for _, listener := range []string{"http", "https", "http3"} {
					if !strings.Contains(stats.String(), `dumbwaiter_http_requests_in_flight{listener="`+listener+`"} 0`+"\n") {
						t.Errorf("%s did not drain", listener)
					}
				}
			}
		})
	}
}

func shutdownProcess(t *testing.T, dir string, raw []byte) (listeners, func(), <-chan error) {
	t.Helper()
	binary, path := filepath.Join(dir, "dumbwaiter"), filepath.Join(dir, "config.yaml")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../../cmd/dumbwaiter").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "-config", path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan listeners, 1)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			var record struct {
				Msg string
				listeners
			}
			if json.Unmarshal(scanner.Bytes(), &record) == nil && record.Msg == "listening" {
				ready <- record.listeners
			}
		}
		done <- cmd.Wait()
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case addr := <-ready:
		return addr, func() {
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
		}, done
	case err := <-done:
		t.Fatalf("premature exit: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("startup timed out")
	}
	return listeners{}, nil, nil
}
