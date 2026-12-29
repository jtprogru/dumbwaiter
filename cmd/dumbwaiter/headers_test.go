package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func buildBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "dumbwaiter")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	return binary
}

func TestHeaderValidationBeforeListen(t *testing.T) {
	dir := t.TempDir()
	binary := buildBinary(t)
	// The deliberately invalid listener catches any attempt to bind before validation.
	const config = `server: {admin: {addr: "invalid-listener"}}
s3: {endpoint: "http://127.0.0.1:1"}
sites:
  - hosts: [example.com]
    bucket: site
    headers: `
	for _, tc := range []struct{ name, headers, want string }{
		{"valid", `{Cache-Control: no-cache, X-Frame-Options: DENY}`, ""},
		{"length", `{CONTENT-LENGTH: "12"}`, "Content-Length"},
		{"encoding", `{Transfer-Encoding: chunked}`, "Transfer-Encoding"},
		{"connection", `{connection: close}`, "Connection"},
		{"duplicate", `{X-Test: first, x-test: second}`, "duplicate"},
		{"invalid name", `{"X@Test": value}`, "invalid header name"},
		{"environment", `{X-Test: "${TEST_VALUE}"}`, "X-Test: invalid header value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(config+tc.headers+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_VALUE", "syntheticMarker\r\nX-Extra: data")
			for _, mode := range []string{"-check", "startup"} {
				args := []string{"-config", path}
				if mode == "-check" {
					args = append(args, mode)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				cmd := exec.CommandContext(ctx, binary, args...)
				stdout, err := cmd.Output()
				cancel()
				if tc.want == "" && mode == "-check" {
					if err != nil || string(stdout) != "config ok\n" {
						t.Error("-check should accept valid headers without binding")
					}
					continue
				}
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(stdout) != 0 {
					t.Fatalf("%s: expected exit 1 and empty stdout", mode)
				}
				stderr := string(exit.Stderr)
				if tc.want == "" {
					if !strings.Contains(stderr, "admin listener") {
						t.Error("valid config did not reach listener setup")
					}
				} else if !strings.Contains(stderr, "sites[0].headers") || !strings.Contains(stderr, tc.want) || strings.Contains(stderr, "syntheticMarker") {
					t.Errorf("%s: missing or unsafe header diagnostic", mode)
				}
			}
		})
	}
}
