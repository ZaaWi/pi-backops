package audit

import (
	"encoding/json"
	"net/url"
	"testing"
)

func TestDefaultNull(t *testing.T) {
	if got := defaultNull(""); got != "null" {
		t.Errorf("defaultNull(\"\") = %s, want null", got)
	}
	if got := defaultNull("val"); got != "val" {
		t.Errorf("defaultNull(val) = %s, want val", got)
	}
}

func TestJSONOrNull(t *testing.T) {
	if got := jsonOrNull(nil); got != nil {
		t.Errorf("nil raw = %v, want nil", got)
	}
	if got := jsonOrNull(json.RawMessage("")); got != nil {
		t.Errorf("empty raw = %v, want nil", got)
	}
	if got := jsonOrNull(json.RawMessage("null")); got != nil {
		t.Errorf("null raw = %v, want nil", got)
	}
	if got := jsonOrNull(json.RawMessage(`"abc"`)); got != `"abc"` {
		t.Errorf("string raw = %v, want string abc", got)
	}
}

func TestAuditEntryFieldNames(t *testing.T) {
	e := Entry{Field: "x", Before: json.RawMessage("null"), After: json.RawMessage(`"y"`)}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out["field"] != "x" {
		t.Errorf("field = %v, want x", out["field"])
	}
	if out["before"] != nil {
		t.Errorf("before = %v, want null", out["before"])
	}
	if out["after"] != "y" {
		t.Errorf("after = %v, want y", out["after"])
	}
}
func TestPagination(t *testing.T) {
	f, e := Parse(url.Values{"scope": {"runtime"}, "page": {"2"}, "page_size": {"7"}})
	if e != nil || f.Scope != "runtime" || f.Size != 7 || f.Page != 2 {
		t.Fatal(f)
	}
	for _, bad := range []string{"0", "-1", "101", "a"} {
		if _, err := Parse(url.Values{"page_size": {bad}}); err == nil {
			t.Fatal(bad)
		}
	}
	if ValidReason("  abc ") || !ValidReason("تغيير") || ValidReason("line\nbreak") {
		t.Fatal("invalid reason validation")
	}
}
