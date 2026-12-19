package cassetto

import (
	"encoding/json"
	"testing"
)

func TestCassettoPolicy(t *testing.T) {
	base := Policy{true, "Africa/Tripoli", "02:15", "07:00", 1500, 28}
	if !base.Valid() {
		t.Fatal("invalid defaults")
	}
	for _, bad := range []string{`{"timezone":"Mars/Tripoli"}`, `{"timezone":""}`, `{"window_start":"7:00"}`, `{"window_end":"24:00"}`, `{"window_end":"02:15"}`, `{"bwlimit_kbps":0}`, `{"bwlimit_kbps":1000001}`, `{"hot_cache_cap_gb":-1}`, `{"hot_cache_cap_gb":41}`} {
		p := base
		if json.Unmarshal([]byte(bad), &p) != nil || p.Valid() {
			t.Fatal(bad)
		}
	}
	base.Start = "23:59"
	base.Cap = 0
	if !base.Valid() {
		t.Fatal("overnight window and zero cap should be allowed")
	}
}

func TestVerificationAnalysis(t *testing.T) {
	for _, tc := range []struct {
		Status           string
		missing, corrupt int64
		want             string
	}{
		{"ok", 0, 0, "succeeded"}, {"ok", 1, 0, "partial"}, {"error", 0, 2, "partial"}, {"error", 0, 0, "failed"},
	} {
		v := Verification{Status: tc.Status, Checked: new(int64(3)), Bytes: new(int64(100)), Missing: &tc.missing, Corrupt: &tc.corrupt}
		if got, _ := v.Analysis(); got != tc.want {
			t.Error(tc, got)
		}
	}
	if got, _ := (Verification{Status: "ok"}).Analysis(); got != "failed" {
		t.Fatal("incomplete result passed")
	}
}

func TestRunMetrics(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		items, bytes  int64
	}{
		{"current", `{"items_synced":279,"bytes_synced":786945726}`, 279, 786945726},
		{"legacy", `{"items_count":13,"size_bytes":9876543210}`, 13, 9876543210},
		{"current zero wins", `{"items_synced":0,"bytes_synced":0,"items_count":13,"size_bytes":42}`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var run Run
			if err := json.Unmarshal([]byte(tc.payload), &run); err != nil ||
				run.Items == nil || *run.Items != tc.items || run.Size == nil || *run.Size != tc.bytes {
				t.Fatalf("unexpected run metrics: %+v, %v", run, err)
			}
		})
	}
}
