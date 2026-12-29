package tlsstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/dumbwaiter/internal/config"
	"github.com/jtprogru/dumbwaiter/internal/metrics"
	"github.com/jtprogru/dumbwaiter/internal/testcert"
)

func hello(host string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName: host, SupportedVersions: []uint16{tls.VersionTLS13},
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:  []tls.CurveID{tls.CurveP256},
		CipherSuites:     []uint16{tls.TLS_AES_128_GCM_SHA256},
	}
}

func TestWatchRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		a, ak, oldA := testcert.Write(t, dir, "a", "a.test")
		b, bk, oldB := testcert.Write(t, dir, "b", "b.test")
		m := metrics.New()
		s, err := Load([]config.Certificate{{Cert: a, Key: ak}, {Cert: b, Key: bk}}, m, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.Watch(ctx, time.Second)
		}()
		// Read concurrently with the watcher, including during publication.
		go func() {
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					for _, host := range []string{"a.test", "b.test"} {
						c, err := s.GetCertificate(hello(host))
						if err != nil || c.Leaf.VerifyHostname(host) != nil {
							t.Errorf("invalid certificate for %s", host)
						}
					}
					m.WritePrometheus(&strings.Builder{})
				}
			}
		}()
		synctest.Wait()
		checkTick := func(certA, certB *x509.Certificate, successes, failures int) {
			t.Helper()
			time.Sleep(time.Second) // Virtual time: exactly one watcher tick.
			synctest.Wait()
			var out strings.Builder
			m.WritePrometheus(&out)
			for _, want := range []string{
				fmt.Sprintf("dumbwaiter_tls_certificate_reloads_total %d\n", successes),
				fmt.Sprintf("dumbwaiter_tls_certificate_reload_errors_total %d\n", failures),
				fmt.Sprintf("dumbwaiter_tls_certificate_expiration_timestamp_seconds{cert=%q} %d\n", a, certA.NotAfter.Unix()),
				fmt.Sprintf("dumbwaiter_tls_certificate_expiration_timestamp_seconds{cert=%q} %d\n", b, certB.NotAfter.Unix()),
			} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %s", want, out.String())
				}
			}
			for host, want := range map[string]*x509.Certificate{"a.test": certA, "b.test": certB} {
				got, err := s.GetCertificate(hello(host))
				if err != nil || !got.Leaf.Equal(want) {
					t.Errorf("wrong generation for %s", host)
				}
			}
		}
		checkTick(oldA, oldB, 0, 0)
		_, _, newA := testcert.Write(t, dir, "a", "a.test")
		if err := os.WriteFile(bk, []byte("not a key"), 0o600); err != nil {
			t.Fatal(err)
		}
		checkTick(oldA, oldB, 0, 1)
		_, _, newB := testcert.Write(t, dir, "b", "b.test")
		checkTick(newA, newB, 1, 1)
		checkTick(newA, newB, 1, 1)
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("watcher ignored cancellation")
		}
	})
}

func TestSNIAndReload(t *testing.T) {
	dir := t.TempDir()
	aCrt, aKey, aCert := testcert.Write(t, dir, "a", "a.test", "www.a.test")
	bCrt, bKey, bCert := testcert.Write(t, dir, "b", "b.test")

	s, err := Load([]config.Certificate{{Cert: aCrt, Key: aKey}, {Cert: bCrt, Key: bKey}}, metrics.New(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	pick := func(sni string) string {
		c, err := s.GetCertificate(hello(sni))
		if err != nil {
			t.Fatal(err)
		}
		return string(c.Leaf.Raw)
	}

	if pick("www.a.test") != string(aCert.Raw) {
		t.Error("www.a.test did not get certificate a")
	}
	if pick("b.test") != string(bCert.Raw) {
		t.Error("b.test did not get certificate b")
	}
	if pick("") != string(aCert.Raw) {
		t.Error("no SNI must fall back to the first certificate")
	}

	if changed, err := s.reload(); err != nil || changed {
		t.Errorf("reload of unchanged files: changed=%v err=%v", changed, err)
	}

	// cert-manager renewed b.test.
	_, _, newB := testcert.Write(t, dir, "b", "b.test")
	if changed, err := s.reload(); err != nil || !changed {
		t.Fatalf("reload after renewal: changed=%v err=%v", changed, err)
	}
	if pick("b.test") != string(newB.Raw) {
		t.Error("b.test still gets the old certificate")
	}
}

func TestBrokenReloadKeepsOldCertificates(t *testing.T) {
	dir := t.TempDir()
	crt, key, cert := testcert.Write(t, dir, "a", "a.test")
	s, err := Load([]config.Certificate{{Cert: crt, Key: key}}, metrics.New(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	// The key no longer matches the certificate.
	_, otherKey, _ := testcert.Write(t, dir, "other", "a.test")
	s.pairs[0].Key = otherKey
	if _, err := s.reload(); err == nil {
		t.Fatal("expected error for mismatched key")
	}

	c, _ := s.GetCertificate(&tls.ClientHelloInfo{ServerName: "a.test"})
	if string(c.Leaf.Raw) != string(cert.Raw) {
		t.Error("old certificate was replaced by a broken one")
	}
}
