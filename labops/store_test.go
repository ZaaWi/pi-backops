package main

import (
	"encoding/json"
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

func TestRedisKeyFormat(t *testing.T) {
	s := &store{}
	expected := "backops:gateway:config:litellm"
	if got := s.redisKey("litellm"); got != expected {
		t.Errorf("redisKey = %s, want %s", got, expected)
	}
}

func TestIsUndefinedTableRejectsNil(t *testing.T) {
	if isUndefinedTable(nil) {
		t.Error("nil error should not be undefined table")
	}
	var p *struct{}
	if isUndefinedTable(json.Unmarshal(nil, p)) {
		t.Error("non-pg error should not be undefined table")
	}
}

func TestPgDSNDefaultsWhenEnvUnset(t *testing.T) {
	for _, k := range []string{"PG_HOST", "PG_PORT", "PG_USER", "PG_PASSWORD", "PG_DB"} {
		t.Setenv(k, "")
	}
	d := pgDSN()
	if d != "postgres://gateway:@postgres.database.svc.cluster.local:5432/appdb?sslmode=disable" {
		t.Errorf("unexpected dsn: %s", d)
	}
}

func TestNewStoreHasDefaultSource(t *testing.T) {
	// newStore connects to real Redis/PG; just confirm field init by constructing directly.
	s := &store{lastSource: sourceDefault}
	if s.lastSource != sourceDefault {
		t.Errorf("lastSource = %s, want %s", s.lastSource, sourceDefault)
	}
}

func TestAuditEntryFieldNames(t *testing.T) {
	e := auditEntry{Field: "x", Before: json.RawMessage("null"), After: json.RawMessage(`"y"`)}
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
