package config

import (
	"crypto/rand"
	"testing"
)

func TestConfiguration(t *testing.T) {
	for _, k := range []string{"PG_HOST", "PG_DB", "PG_USER", "REDIS_USERNAME", "WATCHDOG_NAMESPACES", "GATEWAY_NAMESPACE", "INTEGRATIONS_NAMESPACE", "OPENCODE_NAMESPACE", "DATABASE_NAMESPACE"} {
		t.Setenv(k, "test")
	}
	for _, k := range []string{"PG_PASSWORD", "REDIS_PASSWORD"} {
		t.Setenv(k, rand.Text())
	}
	for _, k := range []string{"PG_PORT", "TZ", "DEFAULT_TIMEZONE", "LISTEN_INGRESS_ADDR", "LISTEN_INTERNAL_ADDR"} {
		t.Setenv(k, "")
	}
	t.Setenv("REDIS_ADDR", "cache:6379")
	for _, k := range []string{"PROMETHEUS_URL", "IOT_API_URL", "SIGNAL_API_URL", "LITELLM_URL", "OLLAMA_URL", "INTEGRATIONS_URL", "DIMORA_OPS_URL"} {
		t.Setenv(k, "https://test.invalid")
	}
	for _, flag := range []string{"1", "true", "0", "false"} {
		t.Setenv("LABOPS_MUTATIONS", flag)
		c, e := Load(false)
		if e != nil || c.Mutations != (flag == "1" || flag == "true") || c.Internal != ":8080" || c.Ingress != ":8081" || c.Timezone != "Africa/Tripoli" {
			t.Fatal("invalid configuration defaults")
		}
	}
	t.Setenv("TZ", "UTC")
	if Timezone() != "UTC" {
		t.Fatal("TZ ignored")
	}
	t.Setenv("DEFAULT_TIMEZONE", "invalid")
	if _, e := Load(false); e == nil {
		t.Fatal("invalid timezone accepted")
	}
	t.Setenv("DEFAULT_TIMEZONE", "UTC")
	t.Setenv("REDIS_PASSWORD", "")
	if _, e := Load(false); e == nil {
		t.Fatal("missing secret accepted")
	}
	if _, e := Load(true); e != nil {
		t.Fatal("worker requires unrelated settings")
	}
}
