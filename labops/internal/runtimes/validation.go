package runtimes

import (
	"fmt"
	"regexp"
	"strings"
)

func ValidateSignalBotDoc(doc map[string]any) error {
	if doc == nil {
		return fmt.Errorf("empty document")
	}
	if v := Str(doc["mode"], ""); v != "single" && v != "multi" {
		return fmt.Errorf("mode must be single or multi")
	}
	backend := Str(doc["backend"], "")
	if backend != "gateway" && backend != "ollama" {
		return fmt.Errorf("backend must be gateway or ollama")
	}
	if backend == "gateway" && strings.TrimSpace(Str(doc["gateway-model"], "")) == "" {
		return fmt.Errorf("gateway-model is required for the gateway backend")
	}
	prompt := strings.TrimSpace(Str(doc["system-prompt"], ""))
	if prompt == "" || len(prompt) > 4000 {
		return fmt.Errorf("system-prompt must contain 1 to 4000 characters")
	}
	if err := NumberInRange(doc, "max-context", 1, 100); err != nil {
		return err
	}
	if err := NumberInRange(doc, "idle-nap-seconds", 30, 86400); err != nil {
		return err
	}
	if err := NumberInRange(doc, "response-max-tokens", 16, 2048); err != nil {
		return err
	}
	if err := NumericInRange(doc, "temperature", 0, 2); err != nil {
		return err
	}
	if err := NumberInRange(doc, "chat-timeout-seconds", 10, 600); err != nil {
		return err
	}
	for key, limits := range map[string][2]float64{
		"max-input-chars":             {256, 20000},
		"history-max-chars":           {0, 100000},
		"history-ttl-seconds":         {300, 2592000},
		"knowledge-timeout-seconds":   {1, 60},
		"knowledge-report-limit":      {1, 10},
		"knowledge-max-chars":         {1024, 20000},
		"signal-send-timeout-seconds": {3, 60},
		"max-reply-chars":             {500, 1999},
		"max-reply-chunks":            {1, 20},
	} {
		if err := NumberInRange(doc, key, limits[0], limits[1]); err != nil {
			return err
		}
	}
	if err := NumberInRange(doc, "agent-timeout-seconds", 30, 1800); err != nil {
		return err
	}
	for _, key := range []string{"structured-output-policy", "agent-structured-output-policy"} {
		value := Str(doc[key], "")
		if value != "block" && value != "extract-text" && value != "allow" {
			return fmt.Errorf("%s must be block, extract-text, or allow", key)
		}
	}
	command := strings.TrimSpace(Str(doc["agent-command"], ""))
	if !regexp.MustCompile(`^/[a-z][a-z0-9_-]{1,30}$`).MatchString(command) {
		return fmt.Errorf("agent-command must be a slash command such as /agent")
	}
	if doc["agent-enabled"] == true && strings.TrimSpace(Str(doc["agent-gateway-model"], "")) == "" {
		return fmt.Errorf("agent-gateway-model is required when agent mode is enabled")
	}
	for _, key := range []string{"self-talk", "audit-content", "agent-enabled", "knowledge-enabled"} {
		if _, ok := doc[key].(bool); !ok {
			return fmt.Errorf("%s must be true or false", key)
		}
	}
	return nil
}

func NumericInRange(doc map[string]any, key string, min, max float64) error {
	v, ok := doc[key].(float64)
	if !ok || v < min || v > max {
		return fmt.Errorf("%s must be a number from %v to %v", key, min, max)
	}
	return nil
}

func NumberInRange(doc map[string]any, key string, min, max float64) error {
	v, ok := doc[key].(float64)
	if !ok || v != float64(int(v)) || v < min || v > max {
		return fmt.Errorf("%s must be a whole number from %v to %v", key, min, max)
	}
	return nil
}

var AliasNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

func ValidateLitellmDoc(doc map[string]any) error {
	if doc == nil {
		return fmt.Errorf("empty document")
	}
	for key := range doc {
		switch key {
		case "aliases", "router_budget_daily_usd", "breaker_enabled", "breaker_allowed_fails", "breaker_cooldown_seconds":
		default:
			return fmt.Errorf("unknown gateway field")
		}
	}
	aliases, ok := doc["aliases"].(map[string]any)
	if !ok {
		return fmt.Errorf("aliases must be an object")
	}
	for name, v := range aliases {
		if !AliasNameRE.MatchString(name) {
			return fmt.Errorf("alias %q: must match %s", name, AliasNameRE.String())
		}
		alias, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("alias %q: descriptor must be an object", name)
		}
		if err := ValidateAlias(name, alias); err != nil {
			return err
		}
	}
	if raw, ok := doc["router_budget_daily_usd"]; ok {
		if _, bad := raw.(float64); !bad {
			return fmt.Errorf("router_budget_daily_usd must be a number")
		}
	}
	if raw, exists := doc["breaker_enabled"]; exists {
		if _, ok := raw.(bool); !ok {
			return fmt.Errorf("breaker_enabled must be true or false")
		}
	}
	if _, exists := doc["breaker_allowed_fails"]; exists {
		if err := NumberInRange(doc, "breaker_allowed_fails", 0, 100); err != nil {
			return err
		}
	}
	if _, exists := doc["breaker_cooldown_seconds"]; exists {
		if err := NumberInRange(doc, "breaker_cooldown_seconds", 1, 86400); err != nil {
			return err
		}
	}
	return nil
}

func ValidateAlias(name string, a map[string]any) error {
	for key, value := range a {
		switch key {
		case "provider", "model", "direction", "data_class":
			if _, ok := value.(string); !ok {
				return fmt.Errorf("invalid alias field")
			}
		case "budget_daily_usd":
			if _, ok := value.(float64); !ok {
				return fmt.Errorf("invalid budget")
			}
		case "fallback":
			fb, ok := value.(map[string]any)
			if !ok {
				return fmt.Errorf("invalid fallback")
			}
			for k, v := range fb {
				switch k {
				case "enabled":
					if _, ok := v.(bool); !ok {
						return fmt.Errorf("invalid fallback switch")
					}
				case "model", "provider":
					if _, ok := v.(string); !ok {
						return fmt.Errorf("invalid fallback target")
					}
				default:
					return fmt.Errorf("unknown fallback field")
				}
			}
		default:
			return fmt.Errorf("unknown alias field")
		}
	}
	direction := Str(a["direction"], "")
	if direction != "local" && direction != "cloud" && direction != "off" {
		return fmt.Errorf("alias %q: direction must be local, cloud, or off", name)
	}
	if direction == "off" {
		return nil
	}
	provider := Str(a["provider"], "")
	if _, ok := map[string]bool{"ollama": true, "openrouter": true, "nvidia": true}[provider]; !ok {
		return fmt.Errorf("alias %q: unknown provider %q", name, provider)
	}
	model := Str(a["model"], "")
	if model == "" {
		return fmt.Errorf("alias %q: model is required", name)
	}
	class := Str(a["data_class"], "A")
	if class != "A" && class != "B" && class != "C" {
		return fmt.Errorf("alias %q: data_class must be A, B, or C", name)
	}

	if fallback, ok := a["fallback"].(map[string]any); ok {
		if fallback["enabled"] == true {
			if class == "A" {
				return fmt.Errorf("alias %q: class A aliases cannot enable fallback (§3)", name)
			}
			fp := Str(fallback["provider"], "")
			fm := Str(fallback["model"], "")
			if fp == "" || fm == "" {
				return fmt.Errorf("alias %q: fallback needs provider and model", name)
			}
		}
	}

	// Provider consistency.
	localLane := provider == "ollama"
	if class == "A" {
		if !localLane || direction != "local" {
			return fmt.Errorf("alias %q: class A aliases are local-only (§2)", name)
		}
		if FallbackEnabled(a) {
			return fmt.Errorf("alias %q: class A aliases have fallback locked to none (§3)", name)
		}
	} else if !localLane && !strings.Contains(model, "/") {
		return fmt.Errorf("alias %q: cloud lanes need a provider-qualified model (e.g. %s/model)", name, provider)
	}
	return nil
}

// checkCloudKeys fails the apply closed if any referenced provider key is not
// present in the pinned Secret (§5).
func FallbackEnabled(a map[string]any) bool {
	f, ok := a["fallback"].(map[string]any)
	return ok && f["enabled"] == true
}

func Str(v any, fallback string) string {
	s, ok := v.(string)
	if !ok {
		return fallback
	}
	return s
}
