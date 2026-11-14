package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
)

const watchdogPolicySchema = 2

type WatchdogRuleConfig struct {
	ID          string  `json:"id"`
	Category    string  `json:"category"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Enabled     bool    `json:"enabled"`
	Severity    string  `json:"severity"`
	Threshold   float64 `json:"threshold"`
	DurationSec int     `json:"duration_sec"`
	CooldownSec int     `json:"cooldown_sec"`
}

type WatchdogPolicy struct {
	SchemaVersion     int                           `json:"schema_version"`
	Enabled           bool                          `json:"enabled"`
	Recipients        string                        `json:"recipients"`
	NotifyMinSeverity string                        `json:"notify_min_severity"`
	MutedUntil        int64                         `json:"muted_until"`
	IgnoredNamespaces string                        `json:"ignored_namespaces"`
	Rules             map[string]WatchdogRuleConfig `json:"rules"`
}

var watchdogRuleOrder = []string{"cudy_cellular_wan", "cudy_wired_wan", "cudy_band_ca", "cudy_bandwidth_hog", "cudy_quota_warn", "cudy_quota_crit", "cudy_reconnects", "cudy_collector_stale", "cudy_router_reboot", "sensor_stream_stale", "ingestor_rollup_lag", "cluster_node_health", "cluster_workload_health", "postgres_backup_health"}

func defaultWatchdogPolicy() WatchdogPolicy {
	rules := []WatchdogRuleConfig{
		{"cudy_cellular_wan", "cudy", "Cellular connection", "Primary LTE connection; independent of the wired DHCP WAN port.", true, "critical", 0, 60, 1800},
		{"cudy_wired_wan", "cudy", "Wired WAN connection", "Optional Ethernet/DHCP WAN; disabled for LTE-primary installations.", false, "warning", 0, 60, 1800},
		{"cudy_band_ca", "cudy", "LTE band and carrier aggregation", "Threshold is the target LTE band; carrier aggregation must also be active.", true, "warning", 7, 300, 3600},
		{"cudy_bandwidth_hog", "cudy", "Client bandwidth", "Combined download and upload throughput, in Mbps, per client.", true, "info", 30, 180, 1800},
		{"cudy_quota_warn", "cudy", "Quota warning", "Observed billing-cycle usage as a percentage of /api/cudy/config plan capacity.", true, "warning", 80, 0, 86400},
		{"cudy_quota_crit", "cudy", "Quota critical", "Observed billing-cycle usage as a percentage of the configured plan capacity.", true, "critical", 95, 0, 86400},
		{"cudy_reconnects", "cudy", "Cellular reconnects", "Connectivity-up events in the last 60 minutes; summary counters are used as a fallback.", true, "warning", 3, 0, 3600},
		{"cudy_collector_stale", "cudy", "Collector freshness", "Age of the newest router telemetry, in seconds.", true, "critical", 300, 0, 1800},
		{"cudy_router_reboot", "cudy", "Router reboot", "Recent reboot events from the router timeline.", true, "warning", 0, 0, 86400},
		{"sensor_stream_stale", "sensors", "Sensor freshness", "Age of temperature, humidity and light samples in Redis RAM, in seconds.", true, "warning", 600, 0, 1800},
		{"ingestor_rollup_lag", "sensors", "Ingestion rollup lag", "Age of the oldest unrolled dirty hour in Redis RAM, in seconds.", true, "warning", 7200, 0, 3600},
		{"cluster_node_health", "cluster", "Node health", "Number of NotReady or memory/disk-pressured nodes; threshold is the tolerated count.", true, "critical", 0, 60, 1800},
		{"cluster_workload_health", "cluster", "Workload availability", "Unavailable Deployment/StatefulSet replicas in monitored namespaces; threshold is the tolerated count.", true, "critical", 0, 120, 1800},
		{"postgres_backup_health", "cluster", "PostgreSQL backup", "Failure of the most recent terminal postgres-backup job (0 = successful, 1 = failed).", true, "critical", 0, 0, 21600},
	}
	p := WatchdogPolicy{SchemaVersion: watchdogPolicySchema, Enabled: true, Recipients: "all", NotifyMinSeverity: "warning", IgnoredNamespaces: "mq-why,storage-system", Rules: map[string]WatchdogRuleConfig{}}
	for _, rule := range rules {
		p.Rules[rule.ID] = rule
	}
	return p
}

func (p WatchdogPolicy) clone() WatchdogPolicy { p.Rules = cloneRules(p.Rules); return p }
func cloneRules(rules map[string]WatchdogRuleConfig) map[string]WatchdogRuleConfig {
	out := make(map[string]WatchdogRuleConfig, len(rules))
	for id, r := range rules {
		out[id] = r
	}
	return out
}
func policyDoc(p WatchdogPolicy) map[string]any {
	raw, _ := json.Marshal(p)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	return doc
}
func watchdogScopeDefaults() map[string]any { return policyDoc(defaultWatchdogPolicy()) }

func watchdogScope() scopeDefinition {
	return scopeDefinition{Name: "watchdog", Title: "Watchdog & Alarm Policy", Help: "Per-rule thresholds, severity, timing and Signal delivery. Open the dedicated Watchdog page to edit the complete policy.", Section: "watchdog", ApplyMode: "hot-reload", DefaultDoc: watchdogScopeDefaults, Validate: validateWatchdogDoc,
		Fields: []FieldSpec{{Name: "enabled", Label: "Enabled", Type: FieldBool, Default: true}, {Name: "recipients", Label: "Recipients", Type: FieldText, Default: "all"}, {Name: "notify_min_severity", Label: "Minimum Signal severity", Type: FieldEnum, Options: []string{"critical", "warning", "info"}, Default: "warning"}}}
}

var signalRecipientRE = regexp.MustCompile(`^(\+[1-9][0-9]{7,14}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)
var namespaceRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func severityRank(s string) int {
	switch s {
	case "info":
		return 1
	case "warning":
		return 2
	case "critical":
		return 3
	}
	return 0
}
func validateWatchdogPolicy(p WatchdogPolicy) error {
	if p.SchemaVersion != watchdogPolicySchema {
		return fmt.Errorf("unsupported watchdog schema_version")
	}
	if severityRank(p.NotifyMinSeverity) == 0 {
		return fmt.Errorf("notify_min_severity must be critical, warning or info")
	}
	if p.MutedUntil < 0 || p.MutedUntil > 253402300799 {
		return fmt.Errorf("invalid muted_until")
	}
	if len(p.Recipients) > 4096 {
		return fmt.Errorf("recipients too long")
	}
	if p.Recipients != "self" && p.Recipients != "all" {
		for _, r := range strings.Split(p.Recipients, ",") {
			if !signalRecipientRE.MatchString(strings.TrimSpace(r)) {
				return fmt.Errorf("recipients must be all, self or an E.164/UUID CSV")
			}
		}
	}
	if len(p.IgnoredNamespaces) > 4096 {
		return fmt.Errorf("ignored_namespaces too long")
	}
	if p.IgnoredNamespaces != "" {
		for _, ns := range strings.Split(p.IgnoredNamespaces, ",") {
			if !namespaceRE.MatchString(strings.TrimSpace(ns)) {
				return fmt.Errorf("invalid ignored namespace")
			}
		}
	}
	defaults := defaultWatchdogPolicy().Rules
	if len(p.Rules) != len(defaults) {
		return fmt.Errorf("rules must contain the complete Watchdog catalog")
	}
	for id, r := range p.Rules {
		def, ok := defaults[id]
		if !ok || r.ID != id || r.Category != def.Category {
			return fmt.Errorf("invalid rule identity/category: %s", id)
		}
		if len(strings.TrimSpace(r.Name)) == 0 || len(r.Name) > 120 || len(r.Description) > 1000 {
			return fmt.Errorf("invalid rule name/description: %s", id)
		}
		if severityRank(r.Severity) == 0 {
			return fmt.Errorf("invalid severity: %s", id)
		}
		if math.IsNaN(r.Threshold) || math.IsInf(r.Threshold, 0) || r.Threshold < 0 || r.Threshold > 1e9 {
			return fmt.Errorf("invalid threshold: %s", id)
		}
		if r.DurationSec < 0 || r.DurationSec > 86400 || r.CooldownSec < 0 || r.CooldownSec > 31*86400 {
			return fmt.Errorf("invalid duration/cooldown: %s", id)
		}
		switch id {
		case "cudy_band_ca":
			if r.Threshold < 1 || r.Threshold > 256 || math.Trunc(r.Threshold) != r.Threshold {
				return fmt.Errorf("target band must be an integer from 1 to 256")
			}
		case "cudy_quota_warn", "cudy_quota_crit":
			if r.Threshold <= 0 || r.Threshold > 100 {
				return fmt.Errorf("quota threshold must be within (0,100]")
			}
		case "cudy_bandwidth_hog", "cudy_collector_stale", "sensor_stream_stale", "ingestor_rollup_lag", "cudy_reconnects":
			if r.Threshold <= 0 {
				return fmt.Errorf("threshold must be positive: %s", id)
			}
		}
	}
	if p.Rules["cudy_quota_warn"].Threshold >= p.Rules["cudy_quota_crit"].Threshold {
		return fmt.Errorf("quota warning must be below critical")
	}
	return nil
}

func decodeWatchdogPolicy(raw []byte) (WatchdogPolicy, error) {
	var p WatchdogPolicy
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return p, err
	}
	for _, key := range []string{"enabled", "recipients", "notify_min_severity", "muted_until", "ignored_namespaces", "rules"} {
		value, ok := fields[key]
		if !ok || string(value) == "null" {
			return p, fmt.Errorf("policy field %s is required", key)
		}
	}
	var rules map[string]map[string]json.RawMessage
	if err := json.Unmarshal(fields["rules"], &rules); err != nil {
		return p, err
	}
	for id, rule := range rules {
		for _, key := range []string{"id", "category", "name", "description", "enabled", "severity", "threshold", "duration_sec", "cooldown_sec"} {
			value, ok := rule[key]
			if !ok || string(value) == "null" {
				return p, fmt.Errorf("rule %s field %s is required", id, key)
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return p, fmt.Errorf("expected one policy document")
	}
	if p.SchemaVersion == 0 {
		p.SchemaVersion = watchdogPolicySchema
	}
	return p, validateWatchdogPolicy(p)
}
func validateWatchdogDoc(doc map[string]any) error {
	if doc == nil {
		return fmt.Errorf("policy document required")
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = decodeWatchdogPolicy(raw)
	return err
}

// Flat v1 documents are migrated once. A schema-2 operator selection of self
// remains self; migration never rewrites a later explicit routing choice.
func migrateWatchdogPolicy(raw []byte) (WatchdogPolicy, bool, error) {
	if len(raw) == 0 {
		return defaultWatchdogPolicy(), true, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return WatchdogPolicy{}, false, err
	}
	if _, ok := doc["rules"]; ok {
		p, err := decodeWatchdogPolicy(raw)
		return p, false, err
	}
	p := defaultWatchdogPolicy()
	if v, ok := doc["enabled"].(bool); ok {
		p.Enabled = v
	}
	if v, ok := doc["recipients"].(string); ok && v != "self" {
		p.Recipients = v
	}
	if v, ok := doc["ignored_namespaces"].(string); ok {
		p.IgnoredNamespaces = v
	}
	p.MutedUntil = int64(number(doc["muted_until"]))
	for _, group := range []string{"cudy", "sensors", "cluster"} {
		if doc[group+"_enabled"] == false {
			for id, r := range p.Rules {
				if r.Category == group {
					r.Enabled = false
					p.Rules[id] = r
				}
			}
		}
	}
	for field, id := range map[string]string{"band_target": "cudy_band_ca", "hog_mbps": "cudy_bandwidth_hog", "quota_warn_pct": "cudy_quota_warn", "quota_crit_pct": "cudy_quota_crit", "sensor_stale_sec": "sensor_stream_stale"} {
		if v, ok := doc[field]; ok {
			r := p.Rules[id]
			r.Threshold = number(v)
			p.Rules[id] = r
		}
	}
	return p, true, validateWatchdogPolicy(p)
}
