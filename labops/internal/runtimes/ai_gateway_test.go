package runtimes

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBootstrapGatewayContract(t *testing.T) {
	var config struct {
		Models []struct {
			Name   string `yaml:"model_name"`
			Params struct {
				Model string `yaml:"model"`
				Base  string `yaml:"api_base"`
			} `yaml:"litellm_params"`
		} `yaml:"model_list"`
		Gateway struct {
			MasterKey         string `yaml:"master_key"`
			StoreModels       bool   `yaml:"store_model_in_db"`
			ClientCredentials bool   `yaml:"allow_client_side_credentials"`
		} `yaml:"general_settings"`
	}
	if err := yaml.Unmarshal(BootstrapConfig, &config); err != nil {
		t.Fatal(err)
	}
	if config.Gateway.MasterKey != "os.environ/LITELLM_MASTER_KEY" || !config.Gateway.StoreModels || config.Gateway.ClientCredentials {
		t.Fatal("bootstrap must use the gateway environment key and server-managed credentials")
	}
	names := map[string]bool{}
	for _, model := range config.Models {
		if !strings.HasPrefix(model.Params.Model, "ollama/") || model.Params.Base != OllamaEnvRef {
			t.Fatalf("bootstrap alias %q must use the internal Ollama Service", model.Name)
		}
		names[model.Name] = true
	}
	if !names["local-private"] || !names["local-fast"] {
		t.Fatal("missing required local bootstrap aliases")
	}
}

func TestRenderEmptyDocStillValidYAML(t *testing.T) {
	out, err := RenderGatewayConfig(BootstrapConfig, map[string]any{})
	if err != nil {
		t.Fatalf("render empty doc: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("rendered config is empty")
	}
	if !bytes.Contains(out, []byte("model_list:")) {
		t.Error("rendered config must still have model_list from bootstrap")
	}
}

func TestRenderActiveLocalAliasProducesModelGroupAlias(t *testing.T) {
	t.Setenv("OLLAMA_URL", "http://ollama:11434")

	doc := map[string]any{
		"aliases": map[string]any{
			"engineering": map[string]any{
				"direction":        "local",
				"provider":         "ollama",
				"model":            "llama3.1:8b",
				"data_class":       "A",
				"budget_daily_usd": float64(5),
				"fallback":         map[string]any{"enabled": false},
			},
		},
	}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "model_group_alias:") {
		t.Error("model_group_alias missing")
	}
	if !strings.Contains(s, "engineering: engineering") {
		t.Error("model_group_alias entry missing")
	}
	if !bytes.Contains(out, []byte(RuntimeMarkerHead)) {
		t.Error("runtime model_list entry should have marker comment")
	}
	if !strings.Contains(s, "http://ollama:11434") {
		t.Error("local alias should point to ollama api_base")
	}
}

func TestRenderLocalAliasModelPrefixStripped(t *testing.T) {
	doc := map[string]any{"aliases": map[string]any{"eng": map[string]any{
		"direction": "local", "provider": "ollama", "model": "ollama/llama3",
	}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "ollama/ollama/llama3") {
		t.Error("double ollama/ prefix")
	}
	if !strings.Contains(string(out), "ollama/llama3") {
		t.Error("model field should be ollama/llama3")
	}
}

func TestRenderCloudAliasUsesHotCredential(t *testing.T) {
	doc := map[string]any{"aliases": map[string]any{"cloudy": map[string]any{
		"direction":  "cloud",
		"provider":   "openrouter",
		"model":      "openrouter/gpt-4o",
		"data_class": "C",
	}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "litellm_credential_name: openrouter-labops") {
		t.Error("cloud alias should reference the hot reusable credential")
	}
	if strings.Contains(string(out), "os.environ/OPENROUTER_API_KEY") {
		t.Error("cloud alias must not capture the process environment key")
	}
	var config struct {
		Models []struct {
			Name   string         `yaml:"model_name"`
			Params map[string]any `yaml:"litellm_params"`
		} `yaml:"model_list"`
	}
	if err := yaml.Unmarshal(out, &config); err != nil {
		t.Fatal(err)
	}
	for _, model := range config.Models {
		if model.Name == "cloudy" {
			if _, ok := model.Params["api_base"]; ok {
				t.Fatal("cloud alias should not set api_base")
			}
			return
		}
	}
	t.Fatal("cloud alias missing from rendered model list")
}

func TestRenderFallbackBlock(t *testing.T) {
	doc := map[string]any{"aliases": map[string]any{"main": map[string]any{
		"direction":  "local",
		"provider":   "ollama",
		"model":      "llama3",
		"data_class": "B",
		"fallback":   map[string]any{"enabled": true, "provider": "openrouter", "model": "openrouter/llama3"},
	}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !bytes.Contains(out, []byte("fallbacks:")) || !strings.Contains(s, "openrouter/llama3") {
		t.Error("fallbacks block missing or wrong model")
	}
	if !strings.Contains(s, "model_name: main--fallback") || !strings.Contains(s, "main--fallback") {
		t.Error("fallback must be rendered as an internal model group")
	}
	var cfg struct {
		RouterSettings struct {
			Fallbacks []map[string][]string `yaml:"fallbacks"`
		} `yaml:"router_settings"`
	}
	if err := yaml.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.RouterSettings.Fallbacks) != 1 || strings.Join(cfg.RouterSettings.Fallbacks[0]["main"], ",") != "main--fallback" {
		t.Fatalf("router fallback mapping = %#v", cfg.RouterSettings.Fallbacks)
	}
}

func TestRenderOllamaFallbackGetsAPIBase(t *testing.T) {
	t.Setenv("OLLAMA_URL", "http://ollama.inference:11434/")
	doc := map[string]any{"aliases": map[string]any{"main": map[string]any{
		"direction":  "cloud",
		"provider":   "openrouter",
		"model":      "openrouter/llama3",
		"data_class": "B",
		"fallback":   map[string]any{"enabled": true, "provider": "ollama", "model": "ollama/llama3"},
	}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "fallbacks:") || !strings.Contains(s, "ollama/llama3") {
		t.Error("fallbacks block missing or wrong model")
	}
	// Both bootstrap aliases and the local fallback use the override.
	if strings.Count(s, "api_base: http://ollama.inference:11434\n") != 3 {
		t.Error("bootstrap and fallback Ollama aliases must use OLLAMA_URL")
	}
}

func TestRenderOffAliasExcluded(t *testing.T) {
	doc := map[string]any{"aliases": map[string]any{"noped": map[string]any{
		"direction": "off",
	}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "noped") {
		t.Error("off aliases must not appear in rendered config")
	}
	if strings.Contains(string(out), "model_group_alias:") {
		t.Error("no model_group_alias when all aliases are off")
	}
}

func TestRenderBudget(t *testing.T) {
	doc := map[string]any{"router_budget_daily_usd": float64(3),
		"aliases": map[string]any{"eng": map[string]any{
			"direction": "local", "provider": "ollama", "model": "llama3",
		}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "max_budget: !!float 3") {
		t.Error("global budget should be rendered into router_settings.max_budget")
	}
}

func TestRenderCircuitBreakerSettings(t *testing.T) {
	doc := map[string]any{
		"aliases":                  map[string]any{},
		"breaker_enabled":          true,
		"breaker_allowed_fails":    float64(0),
		"breaker_cooldown_seconds": float64(900),
	}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "allowed_fails: 0") || !strings.Contains(text, "cooldown_time: 900") {
		t.Fatalf("breaker settings missing from router config:\n%s", text)
	}
	if strings.Contains(text, "disable_cooldowns") {
		t.Error("enabled breaker must not render disable_cooldowns")
	}

	doc["breaker_enabled"] = false
	out, err = RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "disable_cooldowns: true") {
		t.Error("disabled breaker must explicitly disable LiteLLM cooldowns")
	}
}

func TestActiveAliasesSkipsOff(t *testing.T) {
	active := ActiveAliases(map[string]any{
		"a": map[string]any{"direction": "local"},
		"b": map[string]any{"direction": "off"},
		"c": nil,
	})
	if len(active) != 1 {
		t.Fatalf("expected 1 active alias, got %d", len(active))
	}
	if _, ok := active["a"]; !ok {
		t.Error("local alias should be active")
	}
}

func TestRouterBudgetPrefersGlobal(t *testing.T) {
	doc := map[string]any{
		"router_budget_daily_usd": float64(10),
		"aliases":                 map[string]any{"a": map[string]any{"budget_daily_usd": float64(5)}},
	}
	if got := RouterBudget(doc); got != 10 {
		t.Errorf("global budget %v, want 10", got)
	}
	doc2 := map[string]any{
		"aliases": map[string]any{
			"a": map[string]any{"budget_daily_usd": float64(3)},
			"b": map[string]any{"budget_daily_usd": float64(5)},
		},
	}
	if got := RouterBudget(doc2); got != 5 {
		t.Errorf("max alias budget %v, want 5", got)
	}
}

func TestRenderStaleRuntimeEntriesStripped(t *testing.T) {
	first := map[string]any{"aliases": map[string]any{"eng": map[string]any{
		"direction": "local", "provider": "ollama", "model": "llama3",
	}}}
	out1, _ := RenderGatewayConfig(BootstrapConfig, first)
	if strings.Count(string(out1), RuntimeMarkerHead) != 1 {
		t.Fatalf("first render should have 1 marker, got %d", strings.Count(string(out1), RuntimeMarkerHead))
	}
	second := map[string]any{"aliases": map[string]any{"eng2": map[string]any{
		"direction": "local", "provider": "ollama", "model": "mistral",
	}}}
	out2, _ := RenderGatewayConfig(BootstrapConfig, second)
	s2 := string(out2)
	if strings.Contains(s2, "llama3") {
		t.Error("old alias model must not persist in second render")
	}
	if strings.Count(s2, RuntimeMarkerHead) != 1 {
		t.Error("stale marker not cleaned: only one runtime entry expected")
	}
	if !strings.Contains(s2, "eng2") {
		t.Error("new alias missing from render")
	}
}

func TestGatewayModelNamesUnion(t *testing.T) {
	merged := []byte(`model_list:
  - model_name: local-private
    litellm_params:
      model: ollama/qwen3:2b
  - model_name: local-fast
    litellm_params:
      model: ollama/qwen2.5-coder:1.5b
  - model_name: test-1
    litellm_params:
      model: nvidia/nemotron-3.5-lightning:free
  - model_name: test-1--fallback
    litellm_params:
      model: ollama/qwen2.5-coder:1.5b
model_group_alias:
  local-handler: local-handler
  local-stress: local-stress
`)
	names, err := GatewayModelNames(merged)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"local-fast", "local-handler", "local-private", "local-stress", "test-1"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("gatewayModelNames = %v, want %v", names, want)
	}
}

func TestGatewayModelNamesRejectsBadYAML(t *testing.T) {
	if _, err := GatewayModelNames([]byte("model_list: [")); err == nil {
		t.Error("malformed yaml should error")
	}
}

func TestRenderOpenCodeConfigPicker(t *testing.T) {
	names := []string{"test-1", "local-fast", "hybrid-general"} // deliberately unsorted
	out := RenderOpenCodeConfig(names, "http://litellm:4000/v1", "sk-test-key")
	if !bytes.Contains(out, []byte("http://litellm:4000/v1")) {
		t.Error("baseURL missing")
	}
	if !bytes.Contains(out, []byte("sk-test-key")) {
		t.Error("apiKey missing")
	}
	var cfg struct {
		Provider struct {
			Gateway struct {
				Models map[string]struct {
					Name string `json:"name"`
				} `json:"models"`
			} `json:"gateway"`
			Opencode map[string][]string `json:"opencode"`
			Zen      map[string][]string `json:"zen"`
			OpenAI   map[string][]string `json:"openai"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("renderOpenCodeConfig is not valid JSON: %v", err)
	}
	want := []string{"hybrid-general", "local-fast", "test-1"}
	if len(cfg.Provider.Gateway.Models) != len(want) {
		t.Fatalf("models = %v, want %v", cfg.Provider.Gateway.Models, want)
	}
	for _, w := range want {
		if _, ok := cfg.Provider.Gateway.Models[w]; !ok {
			t.Errorf("missing model %q in picker", w)
		}
		if got := cfg.Provider.Gateway.Models[w].Name; got != w {
			t.Errorf("model %q name id = %q", w, got)
		}
	}
	if got := first(cfg.Provider.Opencode["whitelist"]); got != "big-pickle" {
		t.Errorf("opencode whitelist = %v, want [big-pickle]", cfg.Provider.Opencode["whitelist"])
	}
	if len(cfg.Provider.Zen["whitelist"]) != 0 || len(cfg.Provider.OpenAI["whitelist"]) != 0 {
		t.Error("zen and openai catalogs must stay hidden (empty whitelists)")
	}
}

func TestQualifyCloudModel(t *testing.T) {
	cases := []struct{ provider, model, want string }{
		{"openrouter", "nvidia/nemotron-3.5-lightning:free", "openrouter/nvidia/nemotron-3.5-lightning:free"},
		{"openrouter", "openrouter/qwen/qwen3.8-flash", "openrouter/qwen/qwen3.8-flash"},
		{"nvidia", "nvidia/nemotron", "nvidia/nemotron"},
		{"nvidia", "nemotron", "nvidia/nemotron"},
		{"openrouter", "", ""},
		{"", "anything", "anything"},
	}
	for _, c := range cases {
		if got := QualifyCloudModel(c.provider, c.model); got != c.want {
			t.Errorf("qualifyCloudModel(%q, %q) = %q, want %q", c.provider, c.model, got, c.want)
		}
	}
}

func TestRenderCloudAliasQualifiesBareModel(t *testing.T) {
	doc := map[string]any{"aliases": map[string]any{"test-1": map[string]any{
		"direction":  "cloud",
		"provider":   "openrouter",
		"model":      "nvidia/nemotron-3.5-lightning:free",
		"data_class": "C",
	}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "model: openrouter/nvidia/nemotron-3.5-lightning:free") {
		t.Errorf("bare upstream slug must be provider-qualified in rendered config:\n%s", s)
	}
	if strings.Contains(s, "model: nvidia/nemotron-3.5-lightning:free\n") {
		t.Error("unqualified nvidia slug must not reach the gateway config")
	}
}

func TestRenderFallbackQualifiesBareModel(t *testing.T) {
	doc := map[string]any{"aliases": map[string]any{"main": map[string]any{
		"direction":  "local",
		"provider":   "ollama",
		"model":      "llama3",
		"data_class": "B",
		"fallback":   map[string]any{"enabled": true, "provider": "openrouter", "model": "nvidia/nemo:free"},
	}}}
	out, err := RenderGatewayConfig(BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "model: openrouter/nvidia/nemo:free") {
		t.Error("fallback slug must be provider-qualified in rendered config")
	}
}

func first(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return items[0]
}
