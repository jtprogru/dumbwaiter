package config

import (
	"fmt"
	"strings"
	"testing"
)

func parseSiteHeaders(headers string) (*Config, error) {
	return Parse([]byte(`
s3: {endpoint: "http://storage"}
sites:
  - hosts: [a.test]
    bucket: first
    headers: {X-Policy: first}
  - hosts: [b.test]
    bucket: second
    headers: {` + headers + `}
`))
}

func TestTransportHeadersReserved(t *testing.T) {
	for _, key := range []string{"Content-Length", "Transfer-Encoding", "Connection"} {
		for _, name := range []string{key, strings.ToLower(key), strings.ToUpper(key)} {
			t.Run(name, func(t *testing.T) {
				_, err := parseSiteHeaders(name + ": syntheticMarker")
				if err == nil || !strings.Contains(err.Error(), "sites[1].headers") || !strings.Contains(err.Error(), key) {
					t.Fatalf("expected reserved header error for %s", key)
				}
				if strings.Contains(err.Error(), "syntheticMarker") {
					t.Error("header value exposed in diagnostic")
				}
			})
		}
	}
	t.Setenv("TEST_HEADER", "cOnNeCtIoN")
	if _, err := parseSiteHeaders(`"${TEST_HEADER}": keep-alive`); err == nil {
		t.Fatal("accepted reserved header from environment")
	}
}

func TestHeaderSyntax(t *testing.T) {
	// Exercise every ASCII byte against the HTTP token and field-value rules.
	const token = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz!#$%&'*+-.^_`|~"
	for b := range 128 {
		t.Run(fmt.Sprintf("byte-%02x", b), func(t *testing.T) {
			ch := string(rune(b))
			_, err := parseSiteHeaders(fmt.Sprintf(`%q: ok`, "X-"+ch+"-Name"))
			if (err == nil) != strings.Contains(token, ch) {
				t.Errorf("unexpected name validation for byte %02x", b)
			} else if err != nil && !strings.Contains(err.Error(), "sites[1].headers") {
				t.Error("name diagnostic missing site path")
			}
			_, err = parseSiteHeaders(fmt.Sprintf(`X-Policy: %q`, "syntheticMarker"+ch+"end"))
			valid := b == '\t' || b >= 32 && b < 127
			if (err == nil) != valid {
				t.Errorf("unexpected value validation for byte %02x", b)
			} else if err != nil && (!strings.Contains(err.Error(), "sites[1].headers.X-Policy") || strings.Contains(err.Error(), "syntheticMarker")) {
				t.Error("unsafe or incomplete value diagnostic")
			}
		})
	}
	for _, name := range []string{"", "X-Имя", "X-🙂"} {
		if _, err := parseSiteHeaders(fmt.Sprintf(`%q: value`, name)); err == nil {
			t.Errorf("accepted invalid header name %q", name)
		}
	}
}

func TestHeaderValueFromEnv(t *testing.T) {
	for _, style := range []string{`${TEST_HEADER_VALUE}`, `'${TEST_HEADER_VALUE}'`, `"${TEST_HEADER_VALUE}"`} {
		for _, value := range []string{"\r", "\n", "\r\n", "\x7f", "\r\nX-Extra: data"} {
			t.Setenv("TEST_HEADER_VALUE", "syntheticMarker"+value)
			_, err := Parse([]byte("s3: {endpoint: 'http://storage'}\nsites:\n  - hosts: [a.test]\n    bucket: site\n    headers:\n      X-Policy: " + style + "\n"))
			if err == nil || !strings.Contains(err.Error(), "sites[0].headers.X-Policy") || strings.Contains(err.Error(), "syntheticMarker") {
				t.Errorf("expected safe configuration error for %q from %s", value, style)
			}
		}
	}
}

func TestHeaderNameConflicts(t *testing.T) {
	t.Setenv("TEST_HEADER", "x-pOLicY")
	for _, headers := range []string{
		`X-Policy: first, x-policy: second`,
		`x-policy: first, X-Policy: first`,
		`X-Policy: first, "${TEST_HEADER}": second`,
		`<<: {X-Policy: first}, X-POLICY: second`,
	} {
		_, err := parseSiteHeaders(headers)
		if err == nil || !strings.Contains(err.Error(), "sites[1].headers.X-Policy: duplicate") {
			t.Errorf("expected case-insensitive duplicate error for %s", headers)
		}
	}
}

func TestAllowedSiteHeaders(t *testing.T) {
	for name, value := range map[string]string{
		"Strict-Transport-Security": "max-age=31536000; includeSubDomains",
		"Content-Security-Policy":   "default-src 'self'; object-src 'none'",
		"Cache-Control":             "public, max-age=3600", "Content-Encoding": "gzip",
		"X-Policy": "another site", "X-Connection": "custom", "Connection-Info": "custom",
		"X-Empty": "", "X-Text": "one\ttwo — три", "X-Token!#$%&'*+-.^_`|~": "ok",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := parseSiteHeaders(fmt.Sprintf("%q: %q", name, value))
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := cfg.Sites[1].Headers[name]; !ok || got != value {
				t.Errorf("valid header not preserved: %q", name)
			}
		})
	}
}
