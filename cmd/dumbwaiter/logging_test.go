package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jtprogru/dumbwaiter/internal/config"
	"github.com/jtprogru/dumbwaiter/internal/metrics"
	"github.com/jtprogru/dumbwaiter/internal/proxy"
	"github.com/jtprogru/dumbwaiter/internal/server"
)

func startLoggingServer(t *testing.T, cfg *config.Config, m *metrics.Metrics) (string, *http.Client, func() string) {
	t.Helper()
	var output bytes.Buffer
	log := newLogger(cfg.Log, &output)
	sites, err := proxy.New(cfg, m, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	srv, err := server.New(ctx, cfg, sites, m, log)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Timeout: 5 * time.Second, Transport: transport}
	// Shutdown waits for handlers and logging before reading the buffer.
	finish := sync.OnceValue(func() string {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
			return ""
		}
		return output.String()
	})
	t.Cleanup(func() { finish() })
	return srv.HTTPAddr(), client, finish
}

func TestSecretsStayPrivate(t *testing.T) {
	const (
		accessID = "syntheticAccessID"
		secret   = "syntheticSecretKey"
		cookie   = "syntheticCookie"
		auth     = "syntheticBearer"
		query    = "syntheticQuery"
		message  = "syntheticXMLMessage"
	)
	for _, format := range []string{"json", "text"} {
		t.Run(format, func(t *testing.T) {
			var mu sync.Mutex
			var signatures []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				header := r.Header.Get("Authorization")
				_, sig, _ := strings.Cut(header, "Signature=")
				if !strings.HasPrefix(header, "AWS4-HMAC-SHA256 Credential="+accessID+"/") || len(sig) != 64 {
					t.Error("expected signed S3 request")
				} else {
					mu.Lock()
					signatures = append(signatures, sig)
					mu.Unlock()
				}
				switch r.URL.Path {
				case "/site/ok":
					io.WriteString(w, "public")
				case "/site/denied":
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>"+message+"</Message></Error>")
				case "/site/transport":
					panic(http.ErrAbortHandler) // Close before sending headers.
				case "/site/broken":
					// Send enough bytes to flush the proxy's downstream headers.
					w.Header().Set("Content-Length", "65536")
					io.WriteString(w, strings.Repeat("x", 32768))
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				default:
					t.Error("unexpected S3 request")
				}
			}))
			t.Cleanup(upstream.Close)
			cfg, err := config.Parse(fmt.Appendf(nil, `
server:
  http: {addr: "127.0.0.1:0"}
  admin: {addr: "127.0.0.1:0"}
  shutdown_delay: 1ms
s3: {endpoint: %q, path_style: true, access_key_id: %s, secret_access_key: %s}
sites: [{hosts: [example.com], bucket: site, directory_redirect: false}]
log: {format: %s, access: true}
`, upstream.URL, accessID, secret, format))
			if err != nil {
				t.Fatal("could not parse test configuration")
			}
			m := metrics.New()
			addr, client, finish := startLoggingServer(t, cfg, m)
			var headers, bodies, stats strings.Builder
			for _, tc := range []struct {
				path   string
				status int
			}{
				{"ok", 200}, {"denied", 404}, {"transport", 502}, {"broken", 200},
			} {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/"+tc.path+"?token="+query, nil)
				if err != nil {
					t.Fatal("could not build request")
				}
				req.Host = "example.com"
				req.Header.Set("Cookie", "session="+cookie)
				req.Header.Set("Authorization", "Bearer "+auth)
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("%s: missing response", tc.path)
				}
				body, readErr := io.ReadAll(resp.Body)
				resp.Body.Close()
				resp.Header.Write(&headers)
				bodies.Write(body)
				if tc.path == "ok" && string(body) != "public" {
					t.Error("missing public object")
				}
				if resp.StatusCode != tc.status || (readErr != nil) != (tc.path == "broken") {
					t.Errorf("%s: unexpected status or transfer outcome", tc.path)
				}
			}
			logs := finish()
			upstream.Close()
			m.WritePrometheus(&stats)
			if len(signatures) < 4 {
				t.Error("missing signed S3 requests")
			}
			for channel, data := range map[string]string{"logs": logs, "metrics": stats.String(), "headers": headers.String(), "body": bodies.String()} {
				for category, marker := range map[string]string{
					"access ID": accessID, "secret key": secret, "cookie": cookie, "authorization": auth,
					"query string": query, "S3 error message": message,
				} {
					if strings.Contains(data, marker) {
						t.Errorf("%s leaked %s", channel, category)
					}
				}
				for _, sig := range signatures {
					if strings.Contains(data, sig) {
						t.Errorf("%s leaked S3 signature", channel)
					}
				}
			}
			if !strings.Contains(stats.String(), `dumbwaiter_s3_access_denied_masked_total{bucket="site"} 1`+"\n") {
				t.Error("missing masked AccessDenied counter")
			}
			for _, record := range []struct {
				level, msg string
				count      int
			}{
				{"INFO", "request", 4},
				{"WARN", "s3 denied access, serving not found", 1},
				{"ERROR", "s3 request failed", 1},
				{"WARN", "copy response body", 1},
			} {
				marker := `"level":"` + record.level + `","msg":"` + record.msg + `"`
				if format == "text" {
					msg := record.msg
					if strings.Contains(msg, " ") {
						msg = strconv.Quote(msg)
					}
					marker = " level=" + record.level + " msg=" + msg + " "
				}
				if strings.Count(logs, marker) != record.count {
					t.Errorf("expected %d %s %q records", record.count, record.level, record.msg)
				}
			}
		})
	}
}

// Exercise the logger selected by the binary through actual HTTP requests,
// including both S3 error paths reported by CodeQL go/log-injection.
func TestRequestValuesCannotForgeLogRecords(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		t.Run(format, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/site/broken") {
					w.Header().Set("Content-Length", "6")
					io.WriteString(w, "hello")
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, "<Error><Code>InternalError</Code></Error>")
			}))
			t.Cleanup(upstream.Close)
			cfg, err := config.Parse([]byte(`
server:
  http: {addr: "127.0.0.1:0"}
  admin: {addr: "127.0.0.1:0"}
  shutdown_delay: 1ms
s3: {endpoint: "` + upstream.URL + `", path_style: true}
sites: [{hosts: [example.com], bucket: site}]
log: {format: ` + format + `, access: true}
`))
			if err != nil {
				t.Fatal(err)
			}
			addr, client, finish := startLoggingServer(t, cfg, metrics.New())
			// CR/LF are accepted in an escaped URL path. HTTP rejects them in
			// header values; tab, quotes and Unicode separators remain valid.
			payload := "\r\nlevel=ERROR msg=forged\t\x1b[31m\"\\\u2028\u2029"
			userAgent := "agent\tlevel=ERROR msg=\"forged\"\\\u2028\u2029"
			for _, name := range []string{"broken", "unexpected"} {
				u := url.URL{Scheme: "http", Host: addr, Path: "/" + name + payload}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u.String(), nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "example.com"
				req.Header.Set("User-Agent", userAgent)
				resp, err := client.Do(req)
				if name == "unexpected" && (err != nil || resp.StatusCode != http.StatusBadGateway) {
					t.Fatalf("expected unexpected S3 response, got resp=%v err=%v", resp, err)
				}
				if err == nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
			}
			output := finish()
			counts := map[string]int{}
			for _, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
				if strings.ContainsAny(line, "\r\t\x00\x1b\u2028\u2029") {
					t.Fatalf("unescaped control character in log: %q", line)
				}
				var fields map[string]any
				if format == "json" {
					if err := json.Unmarshal([]byte(line), &fields); err != nil {
						t.Fatalf("invalid JSON record: %v: %q", err, line)
					}
				}
				checkField := func(key, value string) {
					t.Helper()
					if format == "json" {
						if fields[key] != value {
							t.Errorf("%s=%q, want %q", key, fields[key], value)
						}
					} else if !strings.Contains(line, key+"="+strconv.Quote(value)) {
						t.Errorf("missing quoted %s=%q in %q", key, value, line)
					}
				}
				for msg, name := range map[string]string{"copy response body": "broken", "unexpected s3 response": "unexpected", "request": ""} {
					textMsg := strconv.Quote(msg)
					if msg == "request" {
						textMsg = msg
					}
					if (format == "json" && fields["msg"] == msg) || (format == "text" && strings.Contains(line, " msg="+textMsg+" ")) {
						counts[msg]++
						if msg == "request" {
							checkField("user_agent", userAgent)
							name = "unexpected"
							if strings.Contains(line, "broken") {
								name = "broken"
							}
							checkField("path", "/"+name+payload)
						} else {
							checkField("key", name+payload)
						}
					}
				}
			}
			if counts["request"] != 2 || counts["copy response body"] != 1 || counts["unexpected s3 response"] != 1 {
				t.Fatalf("expected exactly two access and two error records, got %v\n%s", counts, output)
			}
		})
	}
}
