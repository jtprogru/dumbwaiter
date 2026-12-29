// Package deploytest checks rendered deployment security boundaries.
package deploytest

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func render(t *testing.T, tool string, args ...string) string {
	t.Helper()
	path, err := exec.LookPath(tool)
	if err != nil {
		if os.Getenv("REQUIRE_DEPLOY_TOOLS") == "1" {
			t.Fatal(err)
		}
		t.Skipf("%s is not installed; make check-network-policies requires it", tool)
	}
	cmd := exec.CommandContext(t.Context(), path, args...)
	cmd.Dir = "../.."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", tool, args, err, out)
	}
	return string(out)
}

// Only the Kubernetes subset used by this chart and the overlays is supported.
//
//nolint:tagliatelle // Kubernetes API field names.
type selector struct {
	Labels map[string]string `yaml:"matchLabels"`
	Other  map[string]any    `yaml:",inline"`
}

func (s selector) matches(labels map[string]string) bool {
	for k, v := range s.Labels {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

//nolint:tagliatelle // Kubernetes API field names.
type peer struct {
	Namespace *selector      `yaml:"namespaceSelector"`
	Pod       *selector      `yaml:"podSelector"`
	Other     map[string]any `yaml:",inline"`
}

func monitoring() peer {
	return peer{Namespace: &selector{Labels: map[string]string{"kubernetes.io/metadata.name": "monitoring"}}}
}

func scraper() peer {
	p := monitoring()
	p.Pod = &selector{Labels: map[string]string{"app": "scraper"}}
	return p
}

//nolint:tagliatelle // Kubernetes API field names.
type resource struct {
	Kind     string
	Metadata struct{ Namespace string }
	Spec     struct {
		Template struct {
			Metadata struct{ Labels map[string]string }
			Spec     struct {
				Containers []struct {
					Ports []struct {
						Name, Protocol string
						Number         int `yaml:"containerPort"`
					}
				}
			}
		}
		Selector yaml.Node
		Ports    []struct {
			Port     int
			Protocol string
			Target   any `yaml:"targetPort"`
		}
		PodSelector selector `yaml:"podSelector"`
		PolicyTypes []string `yaml:"policyTypes"`
		Ingress     []struct {
			From  []peer
			Ports []struct {
				Port     any
				Protocol string
				Other    map[string]any `yaml:",inline"`
			}
		}
	}
}

type boundary struct {
	admin, https int
	sources      []peer
	udp, split   bool
	disabled     bool
}

func checkRender(manifest string, want boundary) error {
	dec := yaml.NewDecoder(strings.NewReader(manifest))
	var deployment *resource
	var policies, services []resource
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		var header struct{ Kind string }
		if err := doc.Decode(&header); err != nil {
			return err
		}
		if header.Kind != "Deployment" && header.Kind != "NetworkPolicy" && header.Kind != "Service" {
			continue
		}
		var r resource
		if err := doc.Decode(&r); err != nil {
			return err
		}
		switch r.Kind {
		case "Deployment":
			if deployment != nil {
				return errors.New("unsupported multiple deployments")
			}
			deployment = &r
		case "Service":
			services = append(services, r)
		case "NetworkPolicy":
			policies = append(policies, r)
		}
	}
	if deployment == nil || len(deployment.Spec.Template.Metadata.Labels) == 0 {
		return errors.New("missing workload labels")
	}
	labels := deployment.Spec.Template.Metadata.Labels
	names := map[string]int{}
	for _, c := range deployment.Spec.Template.Spec.Containers {
		for _, p := range c.Ports {
			if p.Name != "" {
				key := p.Name + "/" + cmp.Or(p.Protocol, "TCP")
				if names[key] != 0 {
					return fmt.Errorf("ambiguous port %s", key)
				}
				names[key] = p.Number
			}
		}
	}
	if names["admin/TCP"] != want.admin || names["https/TCP"] == want.admin || names["http/TCP"] == want.admin {
		return errors.New("unexpected admin port or public port collision")
	}
	resolve := func(port any, protocol string) (int, error) {
		switch v := port.(type) {
		case int:
			return v, nil
		case string:
			if n := names[v+"/"+protocol]; n != 0 {
				return n, nil
			}
		}
		return 0, fmt.Errorf("unknown port %v/%s", port, protocol)
	}
	var public, udpService, split bool
	for _, svc := range services {
		var sel selector
		if err := svc.Spec.Selector.Decode(&sel.Labels); err != nil {
			return err
		}
		if svc.Metadata.Namespace != deployment.Metadata.Namespace || len(sel.Labels) == 0 || !sel.matches(labels) {
			continue
		}
		for _, p := range svc.Spec.Ports {
			protocol := cmp.Or(p.Protocol, "TCP")
			if p.Target == nil {
				p.Target = p.Port
			}
			n, err := resolve(p.Target, protocol)
			if err != nil {
				return err
			}
			if n == want.admin && protocol == "TCP" {
				return errors.New("public service targets admin")
			}
			public = true
			if protocol == "UDP" {
				if n != want.https {
					return errors.New("wrong UDP target")
				}
				udpService, split = true, len(svc.Spec.Ports) == 1
			}
		}
	}
	if !public || udpService != want.udp || split != want.split {
		return errors.New("unexpected public services or HTTP/3 targets")
	}
	if want.disabled {
		if len(policies) > 0 {
			return errors.New("disabled policy was rendered")
		}
		return nil
	}
	var selected, udp bool
	seen := make([]bool, len(want.sources))
	for _, policy := range policies {
		p := policy.Spec
		if policy.Metadata.Namespace != deployment.Metadata.Namespace || len(p.PolicyTypes) != 0 && !slices.Contains(p.PolicyTypes, "Ingress") || !p.PodSelector.matches(labels) {
			continue
		}
		if len(p.PodSelector.Other) != 0 {
			return errors.New("unsupported pod selector")
		}
		selected = true
		for _, rule := range p.Ingress {
			admin, h3 := len(rule.Ports) == 0, len(rule.Ports) == 0
			for _, port := range rule.Ports {
				if len(port.Other) > 0 {
					return errors.New("unsupported policy port")
				}
				proto := cmp.Or(port.Protocol, "TCP")
				var n int
				if port.Port != nil {
					var err error
					n, err = resolve(port.Port, proto)
					if err != nil {
						return err
					}
				}
				admin = admin || proto == "TCP" && (port.Port == nil || n == want.admin)
				h3 = h3 || proto == "UDP" && (port.Port == nil || n == want.https)
			}
			if admin {
				if len(rule.From) == 0 {
					return errors.New("admin reachable from any source")
				}
				for _, src := range rule.From {
					idx := slices.IndexFunc(want.sources, func(p peer) bool { return reflect.DeepEqual(p, src) })
					if idx < 0 {
						return errors.New("unexpected or unsupported admin sources")
					}
					seen[idx] = true
				}
			}
			if h3 && (len(rule.From) == 0 || !want.udp) {
				udp = true
			}
		}
	}
	if !selected {
		return errors.New("no ingress policy selects the deployment")
	}
	if slices.Contains(seen, false) || udp != want.udp {
		return errors.New("missing admin sources or unexpected HTTP/3 policy")
	}
	return nil
}

func TestHelmNetworkPolicy(t *testing.T) {
	const chart = "deploy/helm/dumbwaiter"
	for _, tc := range []struct {
		name string
		args []string
		want boundary
	}{
		{"default denies admin", nil, boundary{}},
		{"http3 enabled", []string{"--set", "tls.enabled=true"}, boundary{udp: true}},
		{"split UDP", []string{"--set", "tls.enabled=true,tls.service.separateUDP=true"}, boundary{udp: true, split: true}},
		{"http3 disabled", []string{"--set", "tls.enabled=true,tls.http3=false"}, boundary{}},
		{"monitoring", []string{"-f", chart + "/ci/networkpolicy-values.yaml"}, boundary{sources: []peer{monitoring()}, udp: true}},
		{"scraper", []string{"--set-json", `networkPolicy.metricsFrom=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}},"podSelector":{"matchLabels":{"app":"scraper"}}}]`}, boundary{sources: []peer{scraper()}}},
		{"custom ports", []string{"--set", "tls.enabled=true,containerPorts.admin=9191,containerPorts.https=9443"}, boundary{admin: 9191, https: 9443, udp: true}},
		{"explicit opt out", []string{"--set", "networkPolicy.enabled=false"}, boundary{disabled: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"template", "security-test", chart}, tc.args...)
			want := tc.want
			want.admin, want.https = cmp.Or(want.admin, 9090), cmp.Or(want.https, 8443)
			if err := checkRender(render(t, "helm", args...), want); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestKustomizeNetworkPolicy(t *testing.T) {
	for _, overlay := range []string{"ingress", "gateway", "tls"} {
		t.Run(overlay, func(t *testing.T) {
			want := boundary{admin: 9090, https: 8443, sources: []peer{monitoring()}, udp: overlay == "tls"}
			if err := checkRender(render(t, "kubectl", "kustomize", "deploy/kubernetes/overlays/"+overlay), want); err != nil {
				t.Fatal(err)
			}
		})
	}
}
