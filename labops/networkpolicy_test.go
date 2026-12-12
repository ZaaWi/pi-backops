package main

import (
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func readManifest[T any](t *testing.T, path string) []T {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	var docs []T
	decoder := yaml.NewDecoder(file)
	for {
		var doc T
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs
		}
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, doc)
	}
}

type networkPolicySelector struct {
	MatchLabels      map[string]string `yaml:"matchLabels"`
	MatchExpressions []struct {
		Key, Operator string
		Values        []string
	} `yaml:"matchExpressions"`
}

type networkPolicyPeer struct {
	NamespaceSelector *networkPolicySelector `yaml:"namespaceSelector"`
	PodSelector       *networkPolicySelector `yaml:"podSelector"`
}

func (p networkPolicyPeer) matches(namespace, label, name string) bool {
	// An omitted namespace selector limits a pod selector to the policy namespace.
	if namespace == "backops" && p.NamespaceSelector != nil ||
		namespace != "backops" && (p.NamespaceSelector == nil ||
			p.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != namespace) {
		return false
	}
	if p.PodSelector == nil {
		return false
	}
	if p.PodSelector.MatchLabels[label] == name {
		return true
	}
	for _, expression := range p.PodSelector.MatchExpressions {
		if expression.Key == label && expression.Operator == "In" && slices.Contains(expression.Values, name) {
			return true
		}
	}
	return false
}

func TestLabOpsAndIntegrationsPolicyPeers(t *testing.T) {
	type rule struct {
		From, To []networkPolicyPeer
		Ports    []struct {
			Protocol string
			Port     int
		}
	}
	type policy struct {
		Kind     string
		Metadata struct{ Name, Namespace string }
		Spec     struct{ Ingress, Egress []rule }
	}
	policies := readManifest[policy](t, "../k8s/networkpolicies.yaml")
	for _, check := range []struct {
		policy, direction, namespace, label, name string
		port                                      int
	}{
		{"backops-platform-apis", "egress", "pi-mix", "app", "api-server", 8080},
		{"labops", "ingress", "backops", "app.kubernetes.io/name", "signal-bot", 8080},
		{"signal-bot", "egress", "backops", "app.kubernetes.io/name", "labops", 8080},
		{"backops-redis", "egress", "database", "app", "redis", 6379},
	} {
		t.Run(check.policy+"/"+check.direction+"/"+check.name, func(t *testing.T) {
			for _, policy := range policies {
				if policy.Kind != "NetworkPolicy" || policy.Metadata.Name != check.policy || policy.Metadata.Namespace != "backops" {
					continue
				}
				rules := policy.Spec.Egress
				if check.direction == "ingress" {
					rules = policy.Spec.Ingress
				}
				for _, rule := range rules {
					peers := rule.To
					if check.direction == "ingress" {
						peers = rule.From
					}
					for _, port := range rule.Ports {
						if port.Protocol != "TCP" || port.Port != check.port {
							continue
						}
						for _, peer := range peers {
							if peer.matches(check.namespace, check.label, check.name) {
								return
							}
						}
					}
				}
			}
			t.Fatalf("missing scoped peer for %s/%s on TCP/%d", check.namespace, check.name, check.port)
		})
	}
}
