package httpapi

import (
	"encoding/json"
	"testing"

	"labops/internal/audit"
	"labops/internal/runtimes"
)

func TestLitellmScopeValidationHappyPath(t *testing.T) {
	doc := map[string]any{
		"aliases": map[string]any{
			"engineering": map[string]any{
				"direction":        "local",
				"provider":         "ollama",
				"model":            "llama3.1:8b",
				"data_class":       "A",
				"fallback":         map[string]any{"enabled": false},
				"budget_daily_usd": float64(0),
			},
		},
	}
	if err := runtimes.ValidateLitellmDoc(doc); err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
}

func TestValidateLitellmDocRejectsInvalids(t *testing.T) {
	okAlias := func() map[string]any {
		return map[string]any{
			"direction":  "local",
			"provider":   "ollama",
			"model":      "llama3.1:8b",
			"data_class": "A",
		}
	}
	cases := []struct {
		name   string
		mutate func(a map[string]any)
	}{
		{"nil doc", func(a map[string]any) {}},
		{"not an object", func(a map[string]any) {
			a = nil
		}},
		{"bad alias name", func(a map[string]any) {}},
		{"descriptor not object", func(a map[string]any) {}},
		{"unknown provider", func(a map[string]any) {
			a["provider"] = "anthropic"
		}},
		{"cloud lane without model", func(a map[string]any) {
			a["direction"] = "cloud"
			a["provider"] = "openrouter"
			a["model"] = "missing"
		}},
		{"class A non-local", func(a map[string]any) {
			a["direction"] = "cloud"
			a["provider"] = "openrouter"
			a["model"] = "openrouter/gpt-4o"
		}},
		{"class A fallback", func(a map[string]any) {
			a["fallback"] = map[string]any{"enabled": true, "provider": "openrouter", "model": "openrouter/gpt-4o"}
		}},
		{"fallback missing provider", func(a map[string]any) {
			a["data_class"] = "B"
			a["fallback"] = map[string]any{"enabled": true, "model": "x"}
		}},
	}
	for _, tc := range cases {
		switch tc.name {
		case "nil doc":
			if runtimes.ValidateLitellmDoc(nil) == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		case "not an object":
			if runtimes.ValidateLitellmDoc(map[string]any{"aliases": "nope"}) == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		case "bad alias name":
			if runtimes.ValidateLitellmDoc(map[string]any{"aliases": map[string]any{"Bad Name!": okAlias()}}) == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		case "descriptor not object":
			if runtimes.ValidateLitellmDoc(map[string]any{"aliases": map[string]any{"x": "nope"}}) == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		default:
			aliases := map[string]any{"engineering": okAlias()}
			tc.mutate(aliases["engineering"].(map[string]any))
			if err := runtimes.ValidateLitellmDoc(map[string]any{"aliases": aliases}); err == nil {
				t.Errorf("%s: expected an error", tc.name)
			}
		}
	}
}

func TestAliasDirectionOffNeedsNoProvider(t *testing.T) {
	err := runtimes.ValidateLitellmDoc(map[string]any{"aliases": map[string]any{
		"offed": map[string]any{"direction": "off"},
	}})
	if err != nil {
		t.Fatalf("off aliases need no provider/model: %v", err)
	}
}

func TestAliasNameRegex(t *testing.T) {
	good := []string{"engineering", "local-fast", "code-review.v2", "a-b_c", "x"}
	for _, name := range good {
		if !runtimes.AliasNameRE.MatchString(name) {
			t.Errorf("%q should match alias pattern %s", name, runtimes.AliasNameRE.String())
		}
	}
	bad := []string{"", "Bad", "has space", "-lead", "x12345678901234567890123456789012345678901234567890123456789012345", "UPPER"}
	for _, name := range bad {
		if runtimes.AliasNameRE.MatchString(name) {
			t.Errorf("%q should not match alias pattern", name)
		}
	}
}

func TestDiffDocsDetectsChanges(t *testing.T) {
	before := map[string]any{"aliases": map[string]any{
		"engineering": map[string]any{"direction": "local", "model": "a:1"},
		"gone":        map[string]any{"direction": "local", "model": "b:1"},
	}}
	after := map[string]any{"aliases": map[string]any{
		"engineering": map[string]any{"direction": "off", "model": "a:1"},
		"new":         map[string]any{"direction": "local", "model": "c:1"},
	}}
	entries := diffDocs(before, after)
	byField := map[string]audit.Entry{}
	for _, e := range entries {
		byField[e.Field] = e
	}
	if len(entries) != 5 {
		t.Fatalf("want 5 changed leaves, got %d: %+v", len(entries), entries)
	}
	if e := byField["aliases.engineering.direction"]; string(e.Before) != `"local"` || string(e.After) != `"off"` {
		t.Errorf("direction diff = %s -> %s", e.Before, e.After)
	}
	if e := byField["aliases.gone.direction"]; string(e.After) != "null" {
		t.Errorf("removed field after should be null, got %s", e.After)
	}
	if e := byField["aliases.new.direction"]; string(e.Before) != "null" {
		t.Errorf("added field before should be null, got %s", e.Before)
	}
}

func TestDiffDocsNoChangeIsEmpty(t *testing.T) {
	doc := map[string]any{"aliases": map[string]any{
		"engineering": map[string]any{"direction": "local", "model": "a:1"},
	}}
	if got := diffDocs(doc, doc); len(got) != 0 {
		t.Fatalf("identical docs should produce no audit entries, got %+v", got)
	}
}

func TestFlattenDocValuesAreCanonical(t *testing.T) {
	flat := map[string]json.RawMessage{}
	flattenDoc("", map[string]any{
		"list":   []any{"a", "b"},
		"nested": map[string]any{"int": float64(3)},
	}, flat)
	if string(flat["list"]) != `["a","b"]` {
		t.Errorf("list = %s", flat["list"])
	}
	if string(flat["nested.int"]) != `3` {
		t.Errorf("nested.int = %s", flat["nested.int"])
	}
}

func TestRegistryOrderAndUniqueness(t *testing.T) {
	r := newRegistry()
	list := r.list()
	if len(list) != 2 || list[0].Name != "signal-bot" || list[1].Name != "watchdog" {
		t.Fatal("unexpected registry")
	}
	defer func() {
		if recover() == nil {
			t.Error("duplicate scope add should panic")
		}
	}()
	r.add(signalBotScope())
}

func TestSignalBotValidation(t *testing.T) {
	d := signalBotScope()
	doc := d.normalizeDoc(nil)
	if err := d.Validate(doc); err != nil {
		t.Fatalf("default signal document: %v", err)
	}
	doc["backend"] = "gateway"
	doc["gateway-model"] = ""
	if err := d.Validate(doc); err == nil {
		t.Fatal("gateway without a model alias must fail")
	}
	doc = d.normalizeDoc(nil)
	doc["idle-nap-seconds"] = float64(2)
	if err := d.Validate(doc); err == nil {
		t.Fatal("too-small idle timeout must fail")
	}
}

func TestSignalConfigMapRoundTripPreservesTypes(t *testing.T) {
	d := signalBotScope()
	doc := d.docFromConfigMap(map[string]string{
		"mode": "multi", "backend": "gateway", "gateway-model": "hybrid-general",
		"system-prompt": "Be useful.", "max-context": "14", "idle-nap-seconds": "600",
		"self-talk": "false", "audit-content": "true",
	})
	if doc["max-context"] != float64(14) || doc["self-talk"] != false || doc["audit-content"] != true {
		t.Fatalf("typed config conversion failed: %#v", doc)
	}
	data := d.configMapDataFromDoc(map[string]string{"unmanaged": "keep"}, doc)
	if data["max-context"] != "14" || data["audit-content"] != "true" || data["unmanaged"] != "keep" {
		t.Fatalf("ConfigMap conversion failed: %#v", data)
	}
}
