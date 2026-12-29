package s3

import (
	"net/url"
	"testing"
	"unicode/utf8"

	"github.com/jtprogru/dumbwaiter/internal/config"
	"github.com/jtprogru/dumbwaiter/internal/metrics"
)

func FuzzObjectURL(f *testing.F) {
	for _, key := range []string{"index.html", "a b/ü+?/#%", "a//b", "./../x", "%2F", "объект"} {
		f.Add(key)
	}
	f.Fuzz(func(t *testing.T, key string) {
		if key == "" || len(key) > 1024 || !utf8.ValidString(key) {
			return
		}
		for _, pathStyle := range []bool{false, true} {
			c, err := New(config.S3{Endpoint: "https://store.test/base", PathStyle: pathStyle}, metrics.New())
			if err != nil {
				t.Fatal(err)
			}
			host, prefix := "site.store.test", "/base/"
			if pathStyle {
				host, prefix = "store.test", "/base/site/"
			}
			u, err := url.Parse(c.objectURL("site", key))
			if err != nil || u.Host != host || u.Scheme != "https" || u.Path != prefix+key || u.RawQuery != "" || u.Fragment != "" {
				t.Fatal("object URL did not preserve the bucket and key")
			}
		}
	})
}
