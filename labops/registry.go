// registry.go — catalog of runtime "scopes" LabOps can read and change.
//
// The catalog is the policy (§8) made executable: it names the editable fields,
// their conservative defaults, and the validation rules (class A lock, no
// automatic fallback, fail-closed budgets). A scope.destiny that requires a
// Secret exists is applied only if that Secret is present (preflight, §5).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// FieldType drives the UI control rendered for a field.
type FieldType string

const (
	FieldEnum     FieldType = "enum"
	FieldText     FieldType = "text"
	FieldLongText FieldType = "longtext"
	FieldNumber   FieldType = "number"
	FieldBool     FieldType = "bool"
)

// FieldSpec describes one editable field for the form renderer and the
// validator. For the `litellm` scope these describe a single alias descriptor;
// the UI repeats them per alias row.
type FieldSpec struct {
	Name     string    `json:"name"`
	Label    string    `json:"label"`
	Help     string    `json:"help,omitempty"`
	Type     FieldType `json:"type"`
	Options  []string  `json:"options,omitempty"`
	Unit     string    `json:"unit,omitempty"`
	Class    string    `json:"class,omitempty"`
	Default  any       `json:"default,omitempty"`
	Required bool      `json:"required,omitempty"`
	Min      *float64  `json:"min,omitempty"`
	Max      *float64  `json:"max,omitempty"`
}

// SecretRef pins a credential to one Secret key inside a consuming namespace —
// never a cluster-wide secret reader (§5).
type SecretRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Key       string `json:"key"`
}

// ConfigMapRef identifies a narrowly-scoped live settings document. LabOps
// merges only catalogued fields into this object and preserves every other key.
type ConfigMapRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// scopeDefinition is one catalog entry.
type scopeDefinition struct {
	Name        string                `json:"name"`
	Title       string                `json:"title"`
	Help        string                `json:"help"`
	Section     string                `json:"section,omitempty"`
	ApplyMode   string                `json:"applyMode,omitempty"`
	Fields      []FieldSpec           `json:"fields"`
	AliasSchema bool                  `json:"aliasSchema,omitempty"` // litellm-style per-alias rows
	Masked      bool                  `json:"masked"`
	Secret      *SecretRef            `json:"secret,omitempty"`
	ConfigMap   *ConfigMapRef         `json:"configMap,omitempty"`
	DefaultDoc  func() map[string]any // doc used when no store row exists
	Validate    func(map[string]any) error
	ApplyCheck  func(context.Context, kubeWriter, map[string]any) error // live preflight, nil means none
}

type registry struct {
	scopes map[string]scopeDefinition
	order  []string
}

func newRegistry() *registry {
	r := &registry{scopes: map[string]scopeDefinition{}}
	r.add(signalBotScope())
	r.add(keysScope("signal.allowed-numbers", "Allowed Signal numbers",
		"Phone numbers permitted to use the bot. Stored write-only in integrations/signal-bot-runtime and picked up by the bot without a restart.",
		SecretRef{Namespace: "integrations", Name: "signal-bot-runtime", Key: "allowed-numbers"}, "signal"))
	r.add(litellmScope())
	r.add(keysScope("keys.openrouter", "OpenRouter API key",
		"Keystone route for class B/C cloud traffic. Stored masked in gateway/litellm-keys.",
		SecretRef{Namespace: "gateway", Name: "litellm-keys", Key: "OPENROUTER_API_KEY"}, "gateway"))
	r.add(keysScope("keys.nvidia", "NVIDIA NIM API key",
		"Optional class B/C cloud lane. Stored masked in gateway/litellm-keys.",
		SecretRef{Namespace: "gateway", Name: "litellm-keys", Key: "NVIDIA_NIM_API_KEY"}, "gateway"))
	return r
}

func (r *registry) add(d scopeDefinition) {
	if d.Name == "" {
		panic("registry scope without a name")
	}
	if _, exists := r.scopes[d.Name]; exists {
		panic("duplicate registry scope: " + d.Name)
	}
	r.scopes[d.Name] = d
	r.order = append(r.order, d.Name)
}

func (r *registry) get(name string) (scopeDefinition, bool) {
	d, ok := r.scopes[name]
	return d, ok
}

func (r *registry) list() []scopeDefinition {
	out := make([]scopeDefinition, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.scopes[name])
	}
	return out
}

func litellmScope() scopeDefinition {
	return scopeDefinition{
		Name:        "litellm",
		Title:       "Gateway aliases & routing",
		Help:        "Runtime alias map for the LiteLLM proxy. Local-only by default; class A aliases can never leave the lab (§3).",
		AliasSchema: true,
		Section:     "gateway",
		ApplyMode:   "rolling-restart",
		Fields: []FieldSpec{
			{Name: "direction", Label: "Direction", Type: FieldEnum, Options: []string{"local", "cloud", "off"},
				Class: "all", Default: "local", Required: true,
				Help: "local = Ollama lane only · cloud = approved provider · off = unavailable"},
			{Name: "provider", Label: "Provider", Type: FieldEnum, Options: []string{"ollama", "openrouter", "nvidia"},
				Class: "B/C", Default: "ollama", Required: true},
			{Name: "model", Label: "Model", Type: FieldText, Required: true,
				Help: "ollama/<model> for local; provider-qualified model for cloud lanes"},
			{Name: "data_class", Label: "Data class", Type: FieldEnum, Options: []string{"A", "B", "C"},
				Class: "all", Default: "A", Required: true,
				Help: "A = private, never leaves · B = internal, opt-in cloud · C = public"},
			{Name: "fallback", Label: "Fallback", Type: FieldBool, Class: "B/C", Default: false,
				Help: "off by default; requires explicit confirmation and class B/C (§3)"},
			{Name: "budget_daily_usd", Label: "Daily budget (USD)", Type: FieldNumber, Unit: "USD", Default: float64(0),
				Help: "0 = no cap; exceeding fails closed (§6)"},
		},
		DefaultDoc: func() map[string]any {
			return map[string]any{"aliases": map[string]any{}}
		},
		Validate:   validateLitellmDoc,
		ApplyCheck: checkCloudKeys,
	}
}

func keysScope(name, title, help string, ref SecretRef, section string) scopeDefinition {
	applyMode := "hot-reload"
	if ref.Namespace == "gateway" {
		applyMode = "rolling-restart"
	}
	return scopeDefinition{
		Name:      name,
		Title:     title,
		Help:      help,
		Section:   section,
		ApplyMode: applyMode,
		Masked:    true,
		Secret:    &ref,
		Validate: func(map[string]any) error {
			return nil // key write is validated by the masked-write handler
		},
	}
}

const signalBotPrompt = "You are a concise, helpful assistant running on the user's homelab cluster. Answer simply and directly; keep replies short unless the question needs more detail."

func floatPtr(v float64) *float64 { return &v }

func signalBotScope() scopeDefinition {
	return scopeDefinition{
		Name:      "signal-bot",
		Title:     "Signal Bot",
		Help:      "Live assistant behavior and routing. Changes are validated and observed by the bot within about 10 seconds; no pod restart or YAML edit is required.",
		Section:   "signal",
		ApplyMode: "hot-reload",
		ConfigMap: &ConfigMapRef{Namespace: "integrations", Name: "signal-bot-config"},
		Fields: []FieldSpec{
			{Name: "mode", Label: "Conversation mode", Help: "single shares one conversation; multi keeps a separate session per sender.", Type: FieldEnum, Options: []string{"single", "multi"}, Default: "single", Required: true},
			{Name: "backend", Label: "LLM backend", Help: "OpenCode uses the governed gateway route; Ollama is an explicit local-only choice.", Type: FieldEnum, Options: []string{"opencode", "ollama"}, Default: "opencode", Required: true},
			{Name: "gateway-model", Label: "Gateway model alias", Help: "Gateway alias used for newly-created OpenCode sessions.", Type: FieldText, Default: "hybrid-general"},
			{Name: "system-prompt", Label: "System prompt", Help: "Assistant behavior instructions. Signal message content is not inserted here.", Type: FieldLongText, Default: signalBotPrompt, Required: true},
			{Name: "max-context", Label: "Context messages", Help: "Maximum recent messages retained in the prompt context.", Type: FieldNumber, Default: float64(8), Min: floatPtr(1), Max: floatPtr(100), Required: true},
			{Name: "idle-nap-seconds", Label: "Idle timeout", Help: "Conversation inactivity before the bot releases its session.", Type: FieldNumber, Unit: "seconds", Default: float64(300), Min: floatPtr(30), Max: floatPtr(86400), Required: true},
			{Name: "self-talk", Label: "Allow messages from the bot account", Help: "Useful for personal note-to-self chats; loop protection remains enabled.", Type: FieldBool, Default: true},
			{Name: "audit-content", Label: "Store message content in audit events", Help: "Privacy-sensitive. Leave disabled unless raw Signal content is explicitly needed for debugging.", Type: FieldBool, Default: false},
		},
		DefaultDoc: func() map[string]any {
			return map[string]any{
				"mode": "single", "backend": "opencode", "gateway-model": "hybrid-general",
				"system-prompt": signalBotPrompt, "max-context": float64(8),
				"idle-nap-seconds": float64(300), "self-talk": true, "audit-content": false,
			}
		},
		Validate: validateSignalBotDoc,
	}
}

func validateSignalBotDoc(doc map[string]any) error {
	if doc == nil {
		return fmt.Errorf("empty document")
	}
	if v := str(doc["mode"], ""); v != "single" && v != "multi" {
		return fmt.Errorf("mode must be single or multi")
	}
	backend := str(doc["backend"], "")
	if backend != "opencode" && backend != "ollama" {
		return fmt.Errorf("backend must be opencode or ollama")
	}
	if backend == "opencode" && strings.TrimSpace(str(doc["gateway-model"], "")) == "" {
		return fmt.Errorf("gateway-model is required for the opencode backend")
	}
	prompt := strings.TrimSpace(str(doc["system-prompt"], ""))
	if prompt == "" || len(prompt) > 4000 {
		return fmt.Errorf("system-prompt must contain 1 to 4000 characters")
	}
	if err := numberInRange(doc, "max-context", 1, 100); err != nil {
		return err
	}
	if err := numberInRange(doc, "idle-nap-seconds", 30, 86400); err != nil {
		return err
	}
	for _, key := range []string{"self-talk", "audit-content"} {
		if _, ok := doc[key].(bool); !ok {
			return fmt.Errorf("%s must be true or false", key)
		}
	}
	return nil
}

func numberInRange(doc map[string]any, key string, min, max float64) error {
	v, ok := doc[key].(float64)
	if !ok || v != float64(int(v)) || v < min || v > max {
		return fmt.Errorf("%s must be a whole number from %v to %v", key, min, max)
	}
	return nil
}

var aliasNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

func validateLitellmDoc(doc map[string]any) error {
	if doc == nil {
		return fmt.Errorf("empty document")
	}
	aliases, ok := doc["aliases"].(map[string]any)
	if !ok {
		return fmt.Errorf("aliases must be an object")
	}
	for name, v := range aliases {
		if !aliasNameRE.MatchString(name) {
			return fmt.Errorf("alias %q: must match %s", name, aliasNameRE.String())
		}
		alias, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("alias %q: descriptor must be an object", name)
		}
		if err := validateAlias(name, alias); err != nil {
			return err
		}
	}
	if raw, ok := doc["router_budget_daily_usd"]; ok {
		if _, bad := raw.(float64); !bad {
			return fmt.Errorf("router_budget_daily_usd must be a number")
		}
	}
	return nil
}

func validateAlias(name string, a map[string]any) error {
	direction := str(a["direction"], "")
	if direction != "local" && direction != "cloud" && direction != "off" {
		return fmt.Errorf("alias %q: direction must be local, cloud, or off", name)
	}
	if direction == "off" {
		return nil
	}
	provider := str(a["provider"], "")
	if _, ok := map[string]bool{"ollama": true, "openrouter": true, "nvidia": true}[provider]; !ok {
		return fmt.Errorf("alias %q: unknown provider %q", name, provider)
	}
	model := str(a["model"], "")
	if model == "" {
		return fmt.Errorf("alias %q: model is required", name)
	}
	class := str(a["data_class"], "A")
	if class != "A" && class != "B" && class != "C" {
		return fmt.Errorf("alias %q: data_class must be A, B, or C", name)
	}

	if fallback, ok := a["fallback"].(map[string]any); ok {
		if fallback["enabled"] == true {
			if class == "A" {
				return fmt.Errorf("alias %q: class A aliases cannot enable fallback (§3)", name)
			}
			fp := str(fallback["provider"], "")
			fm := str(fallback["model"], "")
			if fp == "" || fm == "" {
				return fmt.Errorf("alias %q: fallback needs provider and model", name)
			}
		}
	}

	// Provider consistency.
	localLane := provider == "ollama"
	if class == "A" {
		if !localLane {
			return fmt.Errorf("alias %q: class A aliases are local-only (§2)", name)
		}
		if fallbackEnabled(a) {
			return fmt.Errorf("alias %q: class A aliases have fallback locked to none (§3)", name)
		}
	} else if !localLane && !strings.Contains(model, "/") {
		return fmt.Errorf("alias %q: cloud lanes need a provider-qualified model (e.g. %s/model)", name, provider)
	}
	return nil
}

// checkCloudKeys fails the apply closed if any referenced provider key is not
// present in the pinned Secret (§5).
func checkCloudKeys(ctx context.Context, kube kubeWriter, doc map[string]any) error {
	if kube == nil {
		return fmt.Errorf("no Kubernetes writer available for preflight")
	}
	aliases, _ := doc["aliases"].(map[string]any)
	needed := map[string]string{} // provider -> env key
	for name, v := range aliases {
		a, _ := v.(map[string]any)
		if a == nil {
			continue
		}
		if str(a["direction"], "") == "cloud" {
			provider := str(a["provider"], "")
			if k := providerEnv[provider]; k != "" {
				needed[k] = provider
			} else {
				return fmt.Errorf("alias %q: provider %q has no key mapping", name, provider)
			}
		}
		if fallback, ok := a["fallback"].(map[string]any); ok && fallback["enabled"] == true {
			provider := str(fallback["provider"], "")
			if k := providerEnv[provider]; k != "" {
				needed[k] = provider
			}
		}
	}
	for envKey, provider := range needed {
		data, _, err := kube.GetSecret(ctx, "gateway", "litellm-keys")
		if err != nil {
			return fmt.Errorf("preflight %s (%s): cannot read gateway/litellm-keys: %w", provider, envKey, err)
		}
		if len(data[envKey]) == 0 {
			return fmt.Errorf("preflight %s: %s is not set in gateway/litellm-keys — set it via Control -> keys.%s first", provider, envKey, provider)
		}
	}
	return nil
}

func fallbackEnabled(a map[string]any) bool {
	f, ok := a["fallback"].(map[string]any)
	return ok && f["enabled"] == true
}

func str(v any, fallback string) string {
	s, ok := v.(string)
	if !ok {
		return fallback
	}
	return s
}

// normalizeDoc fills schema defaults so stored docs always render completely
// and, on first read, match the conservative defaults (§4).
func (d scopeDefinition) normalizeDoc(doc map[string]any) map[string]any {
	if doc == nil {
		doc = map[string]any{}
	}
	if d.AliasSchema {
		aliases, _ := doc["aliases"].(map[string]any)
		for name, v := range aliases {
			a, _ := v.(map[string]any)
			aliases[name] = d.normalizeAlias(a)
		}
		if aliases == nil {
			doc["aliases"] = map[string]any{}
		}
	} else {
		for _, f := range d.Fields {
			if _, ok := doc[f.Name]; !ok && f.Default != nil {
				doc[f.Name] = f.Default
			}
		}
	}
	return doc
}

// docFromConfigMap converts Kubernetes' string-only ConfigMap data into the
// typed document advertised by the catalog. Unknown ConfigMap keys are never
// exposed and are preserved separately by configMapDataFromDoc on writes.
func (d scopeDefinition) docFromConfigMap(data map[string]string) map[string]any {
	doc := d.DefaultDoc()
	for _, f := range d.Fields {
		raw, ok := data[f.Name]
		if !ok {
			continue
		}
		switch f.Type {
		case FieldBool:
			value, err := strconv.ParseBool(strings.TrimSpace(raw))
			if err == nil {
				doc[f.Name] = value
			}
		case FieldNumber:
			value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
			if err == nil {
				doc[f.Name] = value
			}
		default:
			doc[f.Name] = raw
		}
	}
	return d.normalizeDoc(doc)
}

// configMapDataFromDoc merges the catalogued document into the live object.
// This avoids deleting controller-owned or forward-compatible keys.
func (d scopeDefinition) configMapDataFromDoc(current map[string]string, doc map[string]any) map[string]string {
	next := make(map[string]string, len(current)+len(d.Fields))
	for key, value := range current {
		next[key] = value
	}
	for _, f := range d.Fields {
		value, ok := doc[f.Name]
		if !ok {
			continue
		}
		switch f.Type {
		case FieldBool:
			next[f.Name] = strconv.FormatBool(value == true)
		case FieldNumber:
			if number, ok := value.(float64); ok {
				next[f.Name] = strconv.FormatFloat(number, 'f', -1, 64)
			}
		default:
			next[f.Name] = fmt.Sprint(value)
		}
	}
	return next
}

func (d scopeDefinition) normalizeAlias(a map[string]any) map[string]any {
	if a == nil {
		a = map[string]any{}
	}
	for _, f := range d.Fields {
		key := f.Name
		// "fallback" is a FieldBool control but carries an object
		// {enabled, provider, model}; applying the bool default would
		// clobber the map, so it is normalized separately below.
		if key == "fallback" {
			continue
		}
		if f.Type == FieldBool {
			if _, ok := a[key].(bool); !ok {
				a[key] = f.Default
			}
		} else if _, ok := a[key]; !ok {
			a[key] = f.Default
		}
	}
	if fb, ok := a["fallback"].(map[string]any); ok {
		if _, hasOwner := fb["enabled"]; !hasOwner {
			fb["enabled"] = false
		}
	} else if a["fallback"] != nil {
		// non-map fallback values are dropped for a clean schema view
		a["fallback"] = map[string]any{"enabled": false}
	} else {
		a["fallback"] = map[string]any{"enabled": false}
	}
	return a
}

func sortedAliasNames(aliases map[string]any) []string {
	names := make([]string, 0, len(aliases))
	for name := range aliases {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// flattenDoc turns a normalized doc into leaf paths (e.g.
// "aliases.engineering.direction") for field-level diffing and audit rows.
func flattenDoc(prefix string, v any, out map[string]json.RawMessage) {
	switch t := v.(type) {
	case map[string]any:
		if len(t) == 0 {
			out[prefix] = mustRaw(t)
			return
		}
		for k, child := range t {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flattenDoc(key, child, out)
		}
	case []any:
		out[prefix] = mustRaw(t)
	default:
		out[prefix] = mustRaw(v)
	}
}

func mustRaw(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return raw
}

// diffDocs produces one audit entry per changed leaf field.
func diffDocs(before, after map[string]any) []auditEntry {
	bBefore := map[string]json.RawMessage{}
	bAfter := map[string]json.RawMessage{}
	flattenDoc("", before, bBefore)
	flattenDoc("", after, bAfter)
	keys := map[string]bool{}
	for k := range bBefore {
		keys[k] = true
	}
	for k := range bAfter {
		keys[k] = true
	}
	out := []auditEntry{}
	for k := range keys {
		prev, okBefore := bBefore[k]
		next, okAfter := bAfter[k]
		if okBefore == okAfter && string(prev) == string(next) {
			continue
		}
		e := auditEntry{Field: k}
		if okBefore {
			e.Before = prev
		} else {
			e.Before = json.RawMessage("null")
		}
		if okAfter {
			e.After = next
		} else {
			e.After = json.RawMessage("null")
		}
		out = append(out, e)
	}
	return out
}
