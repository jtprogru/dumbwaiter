package metrics

import (
	"strings"
	"testing"
)

func FuzzSeriesLabel(f *testing.F) {
	for _, value := range []string{"", "plain", "\"},other=\"value", "x\ny\\n", "\\\"", "пример"} {
		f.Add(value)
	}
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	f.Fuzz(func(t *testing.T, value string) {
		if len(value) > 2048 {
			return
		}
		want := `sample{site="` + escape.Replace(value) + `",method="GET"}`
		if got := series("sample", "site", value, "method", "GET"); got != want {
			t.Fatal("label changed the structure of the metric")
		}
	})
}
