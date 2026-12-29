package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLIStartup(t *testing.T) {
	binary := buildBinary(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("startup checks contacted storage")
	}))
	defer upstream.Close()
	listen := func(addr string) net.Listener {
		t.Helper()
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		return ln
	}
	busy := listen("127.0.0.1:0").Addr().String()
	admin := listen("127.0.0.1:0")
	adminAddr := admin.Addr().String()
	config := fmt.Sprintf(`server:
  http: {addr: %q}
  admin: {addr: %q}
s3:
  endpoint: %q
  access_key_id: "${TEST_ID}"
  secret_access_key: "${TEST_SECRET}"
sites: [{hosts: [example.com], bucket: site}]
`, busy, adminAddr, upstream.URL)
	run := func(t *testing.T, wantOut, wantErr string, flags ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, append([]string{"-config", path}, flags...)...)
		cmd.Dir = dir
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if stdout.String() != wantOut || strings.Contains(stderr.String(), "syntheticMarker") {
			t.Fatal("unexpected stdout or unsafe diagnostic")
		}
		if wantErr == "" {
			if err != nil || stderr.Len() != 0 {
				t.Fatalf("expected successful exit with no diagnostic: %v", err)
			}
			return
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), wantErr) {
			t.Fatalf("expected exit 1 and diagnostic containing %q", wantErr)
		}
	}
	t.Setenv("TEST_ID", "syntheticMarkerID")
	t.Setenv("TEST_SECRET", "syntheticMarkerSecret")
	run(t, "dev\n", "", "-version")
	for _, tc := range []struct{ name, raw, want string }{
		{"missing", "", "config.yaml"},
		{"unknown field", config + "unexpected: true\n", "field unexpected"},
		{"empty credential", config, "s3.secret_access_key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.raw != "" {
				if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "empty credential" {
				t.Setenv("TEST_SECRET", "")
			}
			run(t, "", tc.want, "-check")
			run(t, "", tc.want)
		})
	}
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	// Both ports are occupied. Only a normal startup may try to bind them.
	run(t, "config ok\n", "", "-check")
	run(t, "", "admin listener")
	if err := admin.Close(); err != nil {
		t.Fatal(err)
	}
	run(t, "", "http listener")
	listen(adminAddr) // Partial startup must release the admin listener.
}
