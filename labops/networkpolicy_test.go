package main

import (
	"errors"
	"io"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

type networkPolicySelector struct {
	MatchLabels map[string]string `yaml:"matchLabels"`
}
type networkPolicyPeer struct {
	NamespaceSelector *networkPolicySelector `yaml:"namespaceSelector"`
	PodSelector       *networkPolicySelector `yaml:"podSelector"`
}

func TestLabOpsAndIntegrationsPolicyPeers(t *testing.T) {
	type rule struct {
		From  []networkPolicyPeer `yaml:"from"`
		To    []networkPolicyPeer `yaml:"to"`
		Ports []struct {
			Protocol string `yaml:"protocol"`
			Port     int    `yaml:"port"`
		} `yaml:"ports"`
	}
	for _, check := range []struct {
		path, policy, direction, namespace, label, name string
		port                                            int
	}{
		{"networkpolicy.yaml", "labops", "egress", "iot", "app", "api-server", 8080},
		{"networkpolicy.yaml", "labops", "ingress", "integrations", "app.kubernetes.io/name", "signal-bot", 8080},
		{"../deploy/integrations/signal-bot.yaml", "signal-bot-egress", "egress", "labops", "app.kubernetes.io/name", "labops", 8080},
		{"../deploy/integrations/trello.yaml", "integrations-receiver-egress", "egress", "database", "app", "redis", 6379},
	} {
		t.Run(check.policy+"/"+check.direction+"/"+check.name, func(t *testing.T) {
			file, err := os.Open(check.path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			decoder := yaml.NewDecoder(file)
			for {
				var policy struct {
					Kind     string
					Metadata struct{ Name string }
					Spec     struct{ Ingress, Egress []rule }
				}
				err := decoder.Decode(&policy)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if policy.Kind != "NetworkPolicy" || policy.Metadata.Name != check.policy {
					continue
				}
				rules := policy.Spec.Egress
				if check.direction == "ingress" {
					rules = policy.Spec.Ingress
				}
				for _, candidate := range rules {
					peers := candidate.To
					if check.direction == "ingress" {
						peers = candidate.From
					}
					for _, port := range candidate.Ports {
						if port.Protocol != "TCP" || port.Port != check.port {
							continue
						}
						for _, p := range peers {
							if p.NamespaceSelector != nil && p.PodSelector != nil &&
								p.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == check.namespace &&
								p.PodSelector.MatchLabels[check.label] == check.name {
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
