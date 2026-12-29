package deploytest

import (
	"strings"
	"testing"
)

func TestAdminBoundaryFixtures(t *testing.T) {
	const base = `kind: Deployment
spec:
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
      - ports: [{name: admin, containerPort: 9090}, {name: http, containerPort: 8080}]
---
kind: Service
spec:
  selector: {app: web}
  ports: [{port: 80, targetPort: http}]
---
`
	const restricted = `kind: NetworkPolicy
spec:
  podSelector: {matchLabels: {app: web}}
  ingress:
  - ports: [{port: admin}]
    from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: monitoring}}, podSelector: {matchLabels: {app: scraper}}}]
  - ports: [{port: http}]
`
	const broad = `kind: NetworkPolicy
spec:
  podSelector: {}
  ingress: [{ports: [{port: 9090}]}]
`
	both := restricted + "---\n" + broad
	want := boundary{admin: 9090, https: 8443, sources: []peer{scraper()}}
	for _, tc := range []struct{ name, manifest, problem string }{
		{"restricted", base + restricted, ""},
		{"numeric target", strings.Replace(base, "targetPort: http", "targetPort: 8080", 1) + restricted, ""},
		{"duplicate", base + restricted + "---\n" + restricted, ""},
		{"other namespace", base + strings.Replace(both, "spec:\n  podSelector: {}", "metadata: {namespace: other}\nspec:\n  podSelector: {}", 1), ""},
		{"egress only", base + strings.Replace(both, "podSelector: {}", "podSelector: {}\n  policyTypes: [Egress]", 1), ""},
		{"wrong labels", base + strings.Replace(restricted, "app: web", "app: other", 1), "no ingress policy"},
		{"broad second", base + both, "any source"},
		{"broad first", base + broad + "---\n" + restricted, "any source"},
		{"empty from", base + strings.Replace(both, "port: 9090}]", "port: 9090}], from: []", 1), "any source"},
		{"all ports", base + strings.Replace(both, "ports: [{port: 9090}]", "ports: []", 1), "any source"},
		{"omitted ports", base + strings.Replace(both, "ports: [{port: 9090}]", "from: [{podSelector: {}}]", 1), "admin sources"},
		{"union not intersection", base + strings.Replace(restricted, ", podSelector:", "}, {podSelector:", 1), "admin sources"},
		{"wrong pod", base + strings.Replace(restricted, "app: scraper", "app: other", 1), "admin sources"},
		{"named admin", strings.Replace(base, "targetPort: http", "targetPort: admin", 1) + restricted, "targets admin"},
		{"numeric admin", strings.Replace(base, "targetPort: http", "targetPort: 9090", 1) + restricted, "targets admin"},
		{"another service", base + restricted + "---\nkind: Service\nspec: {selector: {app: web}, ports: [{port: 9090}]}", "targets admin"},
		{"unknown port", base + strings.Replace(restricted, "port: admin", "port: missing", 1), "unknown port"},
		{"unsupported selector", base + strings.Replace(both, "podSelector: {}", "podSelector: {matchExpressions: []}", 1), "unsupported"},
		{"unsupported range", base + strings.Replace(both, "port: 9090", "port: 9000, endPort: 9999", 1), "unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkRender(tc.manifest, want)
			if tc.problem == "" && err != nil || tc.problem != "" && (err == nil || !strings.Contains(err.Error(), tc.problem)) {
				t.Fatalf("expected %q, got %v", tc.problem, err)
			}
		})
	}
}
