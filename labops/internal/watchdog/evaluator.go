package watchdog

import "maps"

type Condition struct {
	ID        string  `json:"id"`
	Enabled   bool    `json:"enabled"`
	Severity  string  `json:"severity"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	Label     string  `json:"label"`
	// Optional condition-specific hold for stalled traffic.
	DurationSec int `json:"duration_sec,omitempty"`
}
type Rule struct {
	ID              string      `json:"id"`
	Category        string      `json:"category"`
	Name            string      `json:"name"`
	Description     string      `json:"description"`
	Unit            string      `json:"unit"`
	Kind            string      `json:"kind"`
	Enabled         bool        `json:"enabled"`
	Hysteresis      float64     `json:"hysteresis"`
	DurationSec     int         `json:"duration_sec"`
	RecoverySec     int         `json:"recovery_sec,omitempty"`
	CooldownSec     int         `json:"cooldown_sec"`
	SuggestedAction string      `json:"suggested_action"`
	Conditions      []Condition `json:"conditions"`
}

func Rank(s string) int {
	switch s {
	case "info":
		return 1
	case "minor":
		return 2
	case "major":
		return 3
	case "critical":
		return 4
	}
	return 0
}

type Sample struct {
	Entity, EntityKey                    string
	Value                                *float64
	Display, Source, Cause, Trend, Error string
	Partial                              bool
	Fault, Unconfigured                  bool
	CA                                   bool
	Online                               bool
	PaceEligible                         bool
	RateMBPerHour                        *float64
}

func conditionMatches(c Condition, r Rule, s Sample, latched bool) bool {
	if s.Value == nil {
		return false
	}
	v := *s.Value
	switch c.Op {
	case ">":
		if latched {
			return v > c.Threshold-r.Hysteresis
		}
		return v > c.Threshold
	case "<":
		if latched {
			return v < c.Threshold+r.Hysteresis
		}
		return v < c.Threshold
	case "bool":
		if r.ID == "cloud_backup_health" {
			return s.Fault && (c.ID == "partial") == s.Partial
		}
		if r.ID == "cudy_band_ca" {
			return v != c.Threshold || !s.CA
		}
		return s.Fault
	case "stalled":
		return s.Online && s.RateMBPerHour != nil && *s.RateMBPerHour == 0
	case "pace_low":
		if !s.PaceEligible {
			return false
		}
		if latched {
			return v < c.Threshold+r.Hysteresis
		}
		return v < c.Threshold
	}
	return false
}

type Decision struct {
	Severity string
	Active   []string
	Pending  bool
	Holds    map[string]int64
	Latched  map[string]bool
}

// Evaluate advances one sample without changing the prior state or doing I/O.
func Evaluate(now int64, r Rule, s Sample, holds map[string]int64, latched map[string]bool) Decision {
	st := Decision{Holds: maps.Clone(holds), Latched: maps.Clone(latched), Active: []string{}}
	if st.Holds == nil {
		st.Holds = map[string]int64{}
	}
	if st.Latched == nil {
		st.Latched = map[string]bool{}
	}
	best := ""
	pending := false
	valid := map[string]bool{}
	for _, condition := range r.Conditions {
		valid[condition.ID] = condition.Enabled
		if !condition.Enabled {
			delete(st.Holds, condition.ID)
			delete(st.Latched, condition.ID)
			continue
		}
		matches := conditionMatches(condition, r, s, st.Latched[condition.ID])
		if !matches {
			delete(st.Holds, condition.ID)
			delete(st.Latched, condition.ID)
			continue
		}
		since, ok := st.Holds[condition.ID]
		if !ok {
			since = now
			st.Holds[condition.ID] = now
		}
		hold := max(r.DurationSec, condition.DurationSec)
		if st.Latched[condition.ID] || now-since >= int64(hold) {
			st.Latched[condition.ID] = true
			st.Active = append(st.Active, condition.ID)
			if Rank(condition.Severity) > Rank(best) {
				best = condition.Severity
			}
		} else {
			pending = true
		}
	}
	for cid := range st.Latched {
		if !valid[cid] {
			delete(st.Latched, cid)
			delete(st.Holds, cid)
		}
	}
	st.Pending = pending

	st.Severity = best
	return st
}
