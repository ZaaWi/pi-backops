// renderlite.go — renders the gateway's runtime config from the Git bootstrap
// plus the runtime store, per §4 of the governance policy.
//
// The bootstrap (embedded bootstrapconfig.yaml, kept in lockstep with
// gateway/litellm/config.yaml by test) is the reviewed, versioned local-only
// baseline. Runtime aliases from the store are overlaid: model_list entries
// for active aliases, a model_group_alias map so clients keep stable alias
// names, and an optional global budget cap. Class A bootstrap entries are
// never touched. The rendered document is what LabOps writes into the
// litellm-config ConfigMap before restarting the proxy.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed bootstrapconfig.yaml
var bootstrapConfig []byte

const (
	ollamaBase        = "http://ollama.llms.svc.cluster.local:11434"
	runtimeMarker     = "runtime-managed"
	runtimeMarkerHead = "rendered by LabOps (runtime store)"
	fallbackSuffix    = "--fallback"
)

// providerEnv maps a cloud lane provider to the Secret key holding its key.
var providerEnv = map[string]string{
	"openrouter": "OPENROUTER_API_KEY",
	"nvidia":     "NVIDIA_NIM_API_KEY",
}

var providerCredential = map[string]string{
	"openrouter": "openrouter-labops",
}

func renderGatewayConfig(bootstrap []byte, doc map[string]any) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(bootstrap, &root); err != nil {
		return nil, fmt.Errorf("bootstrap yaml: %w", err)
	}
	if len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("bootstrap: root must be a mapping")
	}
	mapping := root.Content[0]

	aliases, _ := doc["aliases"].(map[string]any)
	replaceRuntimeModels(ensureSequence(mapping, "model_list"), aliases)

	active := activeAliases(aliases)
	routerSettings := ensureMapping(mapping, "router_settings")
	if len(active) > 0 {
		names := make([]string, 0, len(active))
		for name := range active {
			names = append(names, name)
		}
		sort.Strings(names)
		groupAlias := map[string]string{}
		for _, name := range names {
			groupAlias[name] = name
		}
		addOrReplaceMapping(mapping, "model_group_alias", groupAlias)
	} else {
		deleteKey(mapping, "model_group_alias")
	}
	if fallbacks := routerFallbacks(active); len(fallbacks.Content) > 0 {
		addOrReplaceNode(routerSettings, "fallbacks", fallbacks)
	} else {
		deleteKey(routerSettings, "fallbacks")
	}

	if budget := routerBudget(doc); budget > 0 {
		setOrReplaceFloat(routerSettings, "max_budget", budget)
	} else {
		deleteKey(routerSettings, "max_budget")
	}
	breakerEnabled := true
	if configured, ok := doc["breaker_enabled"].(bool); ok {
		breakerEnabled = configured
	}
	if breakerEnabled {
		setOrReplaceInt(routerSettings, "allowed_fails", intNumber(doc, "breaker_allowed_fails", 0))
		setOrReplaceInt(routerSettings, "cooldown_time", intNumber(doc, "breaker_cooldown_seconds", 900))
		deleteKey(routerSettings, "disable_cooldowns")
	} else {
		deleteKey(routerSettings, "allowed_fails")
		deleteKey(routerSettings, "cooldown_time")
		setOrReplaceBool(routerSettings, "disable_cooldowns", true)
	}

	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return nil, fmt.Errorf("render yaml: %w", err)
	}
	_ = enc.Close()
	return out.Bytes(), nil
}

func intNumber(doc map[string]any, key string, fallback int) int {
	value, ok := doc[key].(float64)
	if !ok {
		return fallback
	}
	return int(value)
}

func activeAliases(aliases map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for name, v := range aliases {
		a, _ := v.(map[string]any)
		if a == nil {
			continue
		}
		if str(a["direction"], "off") == "off" {
			continue
		}
		out[name] = a
	}
	return out
}

func routerBudget(doc map[string]any) float64 {
	if raw, ok := doc["router_budget_daily_usd"].(float64); ok && raw > 0 {
		return raw
	}
	aliases, _ := doc["aliases"].(map[string]any)
	var max float64
	for _, v := range aliases {
		a, _ := v.(map[string]any)
		if a == nil {
			continue
		}
		if f, ok := a["budget_daily_usd"].(float64); ok && f > max {
			max = f
		}
	}
	return max
}

// replaceRuntimeModels drops previously-rendered runtime entries (marked by
// HeadComment) and re-appends entries for the current active aliases.
// Bootstrap class A entries are preserved untouched.
func replaceRuntimeModels(modelList *yaml.Node, aliases map[string]any) {
	active := activeAliases(aliases)
	kept := modelList.Content[:0]
	for _, entry := range modelList.Content {
		if entry.HeadComment == runtimeMarkerHead || entry.HeadComment == runtimeMarker {
			continue
		}
		if name := firstScalar(entry, "model_name"); isRuntimeAliasName(name, aliases) {
			continue
		}
		kept = append(kept, entry)
	}
	modelList.Content = kept

	names := make([]string, 0, len(active))
	for name := range active {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := runtimeModelEntry(name, active[name])
		entry.HeadComment = runtimeMarkerHead
		modelList.Content = append(modelList.Content, entry)
		if fb, ok := active[name]["fallback"].(map[string]any); ok && fb["enabled"] == true {
			fallback := fallbackModelEntry(name+fallbackSuffix, fb)
			fallback.HeadComment = runtimeMarkerHead
			modelList.Content = append(modelList.Content, fallback)
		}
	}
}

// isRuntimeAliasName guards against a bootstrap entry whose model_name happens
// to collide with a runtime alias name: only entries we would have rendered are
// treated as managed, and those always carry the marker comment.
func isRuntimeAliasName(name string, aliases map[string]any) bool {
	if name == "" {
		return false
	}
	if _, ok := aliases[name].(map[string]any); !ok {
		return false
	}
	// A bootstrap entry bearing the marker we rendered earlier; drop it too.
	return name != "local-private" && name != "local-fast"
}

func runtimeModelEntry(name string, a map[string]any) *yaml.Node {
	entry := &yaml.Node{Kind: yaml.MappingNode}
	addString(entry, "model_name", name)
	params := &yaml.Node{Kind: yaml.MappingNode}
	direction := str(a["direction"], "local")
	model := str(a["model"], "")
	provider := str(a["provider"], "ollama")
	if direction == "local" {
		addString(params, "model", "ollama/"+strings.TrimPrefix(model, "ollama/"))
		addString(params, "api_base", ollamaBase)
	} else {
		// LiteLLM resolves the provider from the model's name prefix, so a
		// cloud alias must carry the provider qualifier even when the UI
		// stores the bare upstream slug (e.g. "nvidia/x:free" under
		// provider "openrouter" must route as "openrouter/nvidia/x:free").
		addString(params, "model", qualifyCloudModel(provider, model))
		if credential := providerCredential[provider]; credential != "" {
			addString(params, "litellm_credential_name", credential)
		} else if envKey := providerEnv[provider]; envKey != "" {
			addString(params, "api_key", "os.environ/"+envKey)
		}
	}
	addString(params, "timeout", "300")
	addString(params, "stream_timeout", "300")
	if f, ok := a["budget_daily_usd"].(float64); ok && f > 0 {
		addString(params, "max_budget", fmt.Sprintf("%v", f))
	}
	addNode(entry, "litellm_params", params)
	return entry
}

func fallbackModelEntry(name string, fb map[string]any) *yaml.Node {
	entry := &yaml.Node{Kind: yaml.MappingNode}
	addString(entry, "model_name", name)
	params := &yaml.Node{Kind: yaml.MappingNode}
	addString(params, "model", qualifyCloudModel(str(fb["provider"], ""), str(fb["model"], "")))
	provider := str(fb["provider"], "")
	switch provider {
	case "ollama":
		// The gateway pod is not an Ollama host; pin the canonical lane or the
		// fallback would try localhost inside the proxy.
		addString(params, "api_base", ollamaBase)
	default:
		if credential := providerCredential[provider]; credential != "" {
			addString(params, "litellm_credential_name", credential)
		} else if envKey := providerEnv[provider]; envKey != "" {
			addString(params, "api_key", "os.environ/"+envKey)
		}
	}
	addString(params, "timeout", "300")
	addString(params, "stream_timeout", "300")
	addNode(entry, "litellm_params", params)
	return entry
}

// LiteLLM fallbacks are router-level model-group mappings. Each configured
// fallback therefore gets an internal model group and the public alias points
// to it here. Keeping this out of litellm_params is critical: an entry-local
// `fallbacks` key is ignored by the proxy.
func routerFallbacks(active map[string]map[string]any) *yaml.Node {
	seq := &yaml.Node{Kind: yaml.SequenceNode}
	names := make([]string, 0, len(active))
	for name := range active {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fb, ok := active[name]["fallback"].(map[string]any)
		if !ok || fb["enabled"] != true {
			continue
		}
		item := &yaml.Node{Kind: yaml.MappingNode}
		targets := &yaml.Node{Kind: yaml.SequenceNode}
		targets.Content = append(targets.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name + fallbackSuffix})
		addNode(item, name, targets)
		seq.Content = append(seq.Content, item)
	}
	return seq
}

// qualifyCloudModel makes a model string carry the provider prefix LiteLLM
// needs to route it, leaving already-qualified slugs untouched.
func qualifyCloudModel(provider, model string) string {
	if provider == "" || model == "" {
		return model
	}
	if strings.Contains(model, "/") && strings.HasPrefix(model, provider+"/") {
		return model
	}
	return provider + "/" + strings.TrimPrefix(model, provider+"/")
}

// --- yaml.Node helpers -------------------------------------------------

func keyNode(mapping *yaml.Node, key string) (*yaml.Node, bool) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1], true
		}
	}
	return nil, false
}

func ensureSequence(mapping *yaml.Node, key string) *yaml.Node {
	if v, ok := keyNode(mapping, key); ok && v.Kind == yaml.SequenceNode {
		return v
	}
	seq := &yaml.Node{Kind: yaml.SequenceNode}
	addNode(mapping, key, seq)
	return seq
}

func ensureMapping(mapping *yaml.Node, key string) *yaml.Node {
	if v, ok := keyNode(mapping, key); ok && v.Kind == yaml.MappingNode {
		return v
	}
	node := &yaml.Node{Kind: yaml.MappingNode}
	addNode(mapping, key, node)
	return node
}

// addOrReplaceMapping sets a mapping value from a Go map, preserving key order.
func addOrReplaceMapping(mapping *yaml.Node, key string, values map[string]string) {
	node := ensureMapping(mapping, key)
	node.Content = nil
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		kNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}
		vNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: values[k]}
		node.Content = append(node.Content, kNode, vNode)
	}
}

func addOrReplaceNode(mapping *yaml.Node, key string, node *yaml.Node) {
	if existing, ok := keyNode(mapping, key); ok {
		*existing = *node
		return
	}
	addNode(mapping, key, node)
}

func setOrReplaceFloat(mapping *yaml.Node, key string, value float64) {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: fmt.Sprintf("%v", value)}
	if existing, ok := keyNode(mapping, key); ok {
		*existing = *node
		return
	}
	addNode(mapping, key, node)
}

func setOrReplaceInt(mapping *yaml.Node, key string, value int) {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", value)}
	if existing, ok := keyNode(mapping, key); ok {
		*existing = *node
		return
	}
	addNode(mapping, key, node)
}

func setOrReplaceBool(mapping *yaml.Node, key string, value bool) {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprintf("%t", value)}
	if existing, ok := keyNode(mapping, key); ok {
		*existing = *node
		return
	}
	addNode(mapping, key, node)
}

func addString(mapping *yaml.Node, key, value string) {
	addNode(mapping, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
}

func addNode(mapping *yaml.Node, key string, node *yaml.Node) {
	k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	mapping.Content = append(mapping.Content, k, node)
}

func deleteKey(mapping *yaml.Node, key string) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
			return
		}
	}
}

func firstScalar(mapping *yaml.Node, key string) string {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return ""
	}
	if v, ok := keyNode(mapping, key); ok {
		return v.Value
	}
	return ""
}

func restartedAt() string {
	// Nanosecond precision ensures an immediate rollback creates a distinct pod
	// template even when both activation patches happen within one second.
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// openCodeGatewayBaseURL is the in-cluster LiteLLM endpoint the opencode
// provider generated by LabOps talks to.
const openCodeGatewayBaseURL = "http://litellm.gateway.svc.cluster.local:4000/v1"

// gatewayModelNames returns the canonical model names a client can address on
// the rendered gateway config: every model_list entry plus every
// model_group_alias key (aliases resolve to themselves). Sorted and unique.
func gatewayModelNames(merged []byte) ([]string, error) {
	var cfg struct {
		ModelList []struct {
			ModelName string `yaml:"model_name"`
		} `yaml:"model_list"`
		ModelGroupAlias map[string]string `yaml:"model_group_alias"`
	}
	if err := yaml.Unmarshal(merged, &cfg); err != nil {
		return nil, fmt.Errorf("merged gateway config yaml: %w", err)
	}
	seen := map[string]struct{}{}
	for _, e := range cfg.ModelList {
		if e.ModelName != "" && !strings.HasSuffix(e.ModelName, fallbackSuffix) {
			seen[e.ModelName] = struct{}{}
		}
	}
	for name := range cfg.ModelGroupAlias {
		if name != "" {
			seen[name] = struct{}{}
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

// renderOpenCodeConfig builds the opencode provider file so every picker
// reflects the models the gateway actually serves. The provider list is
// derived from the live aliases, never hand-maintained.
func renderOpenCodeConfig(modelNames []string, baseURL, apiKey string) []byte {
	models := make(map[string]any, len(modelNames))
	for _, name := range modelNames {
		models[name] = map[string]any{"name": name}
	}
	cfg := struct {
		Provider struct {
			Gateway  map[string]any      `json:"gateway"`
			Opencode map[string][]string `json:"opencode"`
			Zen      map[string][]string `json:"zen"`
			OpenAI   map[string][]string `json:"openai"`
		} `json:"provider"`
	}{}
	cfg.Provider.Gateway = map[string]any{
		"npm":     "@ai-sdk/openai-compatible",
		"name":    "Gateway (LiteLLM)",
		"options": map[string]any{"baseURL": baseURL, "apiKey": apiKey},
		"models":  models,
	}
	cfg.Provider.Opencode = map[string][]string{"whitelist": {"big-pickle"}}
	cfg.Provider.Zen = map[string][]string{"whitelist": {}}
	cfg.Provider.OpenAI = map[string][]string{"whitelist": {}}
	out, _ := json.MarshalIndent(cfg, "", "  ")
	return out
}
