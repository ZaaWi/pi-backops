package watchdog

import (
	"encoding/json"
	"maps"
	"reflect"
	"testing"
)

func TestEvaluateHoldLatchAndRecovery(t *testing.T) {
	r := Rule{DurationSec: 10, Hysteresis: 2, Conditions: []Condition{{ID: "warn", Op: ">", Enabled: true, Threshold: 60, Severity: "minor"}, {ID: "danger", Op: ">", Enabled: true, Threshold: 80, Severity: "critical"}}}
	state := Decision{}
	for _, s := range []struct {
		at   int64
		v    float64
		want string
	}{{1, 70, ""}, {11, 70, "minor"}, {12, 90, "minor"}, {22, 90, "critical"}, {23, 79, "critical"}, {24, 75, "minor"}, {25, 57, ""}} {
		holds, latched := maps.Clone(state.Holds), maps.Clone(state.Latched)
		next := Evaluate(s.at, r, Sample{Value: &s.v}, state.Holds, state.Latched)
		if next.Severity != s.want || !maps.Equal(holds, state.Holds) || !maps.Equal(latched, state.Latched) {
			t.Fatalf("transition at %d", s.at)
		}
		state = next
	}
}
func TestPolicyRoundTrip(t *testing.T) {
	p := DefaultPolicy()
	if len(p.NotifySeverities) != 5 {
		t.Fatal("delivery tiers")
	}
	for _, r := range p.Rules {
		if r.CooldownSec <= 0 || r.DurationSec < 0 {
			t.Fatal(r.ID)
		}
	}
	raw, _ := json.Marshal(p)
	next, err := Decode(raw)
	if err != nil || !reflect.DeepEqual(p, next) {
		t.Fatal(err)
	}
}
