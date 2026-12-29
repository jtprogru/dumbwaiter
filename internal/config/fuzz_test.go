package config

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func FuzzNormalizeHost(f *testing.F) {
	for _, host := range []string{"Example.COM", "a-b.test", "localhost", "127.0.0.1", "", "bad:port:123", "[::1]:443", "\xff"} {
		f.Add(host)
	}
	f.Fuzz(func(t *testing.T, host string) {
		if len(host) > 253 {
			return
		}
		got := NormalizeHost(host) // Even arbitrary input must not panic.
		for _, label := range strings.Split(host, ".") {
			if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
				return
			}
			for _, c := range label {
				if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-", c) {
					return
				}
			}
		}
		if got != strings.ToLower(host) || NormalizeHost(got) != got || NormalizeHost(" "+strings.ToUpper(host)+".:8443 ") != got {
			t.Fatal("inconsistent DNS host normalization")
		}
	})
}

func FuzzParseConfig(f *testing.F) {
	f.Setenv("DUMBWAITER_FUZZ_BUCKET", "synthetic")
	f.Add("s3: {endpoint: 'http://storage'}\nsites: [{hosts: [A.test], bucket: '${DUMBWAITER_FUZZ_BUCKET}'}]")
	f.Add("sites: &sites [*sites]")
	f.Add("sites: [{unknown: true}]")
	f.Add("")
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 4096 {
			return
		}
		// Check decoded scalars including escaped dollar signs before Parse can read the environment.
		var root yaml.Node
		if yaml.Unmarshal([]byte(raw), &root) == nil {
			stack := []*yaml.Node{&root}
			for len(stack) > 0 {
				n := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if strings.Contains(n.Value, "${") && n.Value != "${DUMBWAITER_FUZZ_BUCKET}" {
					return
				}
				stack = append(stack, n.Content...)
			}
		}
		cfg, err := Parse([]byte(raw))
		if err != nil {
			return
		}
		if len(cfg.Sites) == 0 || cfg.Server.MaxInFlight < 1 {
			t.Fatal("accepted empty sites or invalid server limit")
		}
		seen := map[string]bool{}
		for _, site := range cfg.Sites {
			s := site.Storage(cfg.S3)
			if site.Bucket == "" || len(site.Hosts) == 0 || (s.AccessKeyID == "") != (s.SecretAccessKey == "") {
				t.Fatal("accepted incomplete site")
			}
			for _, host := range site.Hosts {
				if seen[host] || host == "" {
					t.Fatal("accepted duplicate or empty host")
				}
				seen[host] = true
			}
		}
	})
}
