package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
)

// Schema 5 adds Cassetto sync and storage monitoring.
const watchdogPolicySchema = 5

type RuleCondition struct {
	ID        string  `json:"id"`
	Enabled   bool    `json:"enabled"`
	Severity  string  `json:"severity"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	Label     string  `json:"label"`
	// Optional condition-specific hold for stalled traffic.
	DurationSec int `json:"duration_sec,omitempty"`
}
type WatchdogRule struct {
	ID              string          `json:"id"`
	Category        string          `json:"category"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	Unit            string          `json:"unit"`
	Kind            string          `json:"kind"`
	Enabled         bool            `json:"enabled"`
	Hysteresis      float64         `json:"hysteresis"`
	DurationSec     int             `json:"duration_sec"`
	RecoverySec     int             `json:"recovery_sec,omitempty"`
	CooldownSec     int             `json:"cooldown_sec"`
	SuggestedAction string          `json:"suggested_action"`
	Conditions      []RuleCondition `json:"conditions"`
}
type KnownDevice struct {
	MAC           string `json:"mac"`
	Name          string `json:"name"`
	WatchPresence bool   `json:"watch_presence"`
	AddedAt       int64  `json:"added_at"`
}

type WatchdogPolicy struct {
	KnownDevices         map[string]KnownDevice  `json:"known_devices"`
	AlarmDefaultsApplied bool                    `json:"alarm_defaults_applied,omitempty"`
	SchemaVersion        int                     `json:"schema_version"`
	Enabled              bool                    `json:"enabled"`
	Recipients           string                  `json:"recipients"`
	NotifySeverities     map[string]bool         `json:"notify_severities"`
	MutedUntil           int64                   `json:"muted_until"`
	IgnoredNamespaces    string                  `json:"ignored_namespaces"`
	Rules                map[string]WatchdogRule `json:"rules"`
}

var alarmSeverities = []string{"info", "minor", "major", "critical", "cleared"}
var watchdogRuleOrder = []string{"cudy_cellular_wan", "cudy_quota", "cudy_band_ca", "cudy_bandwidth_hog", "cudy_reconnects", "cudy_collector_freshness", "cudy_wired_wan", "room_temperature", "room_humidity", "ambient_light", "sensor_streams_health", "ingestor_rollup_lag", "node_disk_usage", "node_memory_usage", "node_ready", "cluster_workload_health", "postgres_backup_health", "cloud_backup_health", "cloud_backup_freshness", "cassetto_sync_health", "cassetto_storage_budget", "unknown_device_joined", "known_device_presence"}

func condition(id, severity, op string, threshold float64, label string) RuleCondition {
	return RuleCondition{ID: id, Enabled: true, Severity: severity, Op: op, Threshold: threshold, Label: label}
}
func defaultWatchdogPolicy() WatchdogPolicy {
	rules := []WatchdogRule{
		{ID: "unknown_device_joined", Category: "cudy", Name: "Unknown device joined", Description: "An unrecognized MAC is connected to the router; trusting it or disconnecting clears its incident.", Kind: "boolean", Enabled: true, CooldownSec: 1800, SuggestedAction: "Identify the device before trusting its MAC; review router access if it is unexpected.", Conditions: []RuleCondition{condition("unknown", "major", "bool", 0, "Unrecognized MAC connected")}},
		{ID: "known_device_presence", Category: "cudy", Name: "Known device presence", Description: "Join/leave events for trusted devices with presence watching enabled.", Kind: "boolean", Enabled: true, CooldownSec: 300, SuggestedAction: "Review the trusted device's expected presence and network connection.", Conditions: []RuleCondition{condition("online", "info", "bool", 0, "Watched known device online")}},
		{ID: "cudy_cellular_wan", Category: "cudy", Name: "Cellular WAN", Description: "Primary LTE connection, independent of the Ethernet WAN port.", Kind: "boolean", Enabled: true, DurationSec: 60, CooldownSec: 1800, SuggestedAction: "Check SIM registration, antenna signal and router uplink status.", Conditions: []RuleCondition{condition("disconnected", "critical", "bool", 0, "Cellular disconnected")}},
		{ID: "cudy_quota", Category: "cudy", Name: "Billing-cycle quota", Description: "Observed cycle traffic against the operator plan; also checks idle counters and unused quota pace.", Unit: "%", Kind: "numeric", Enabled: true, Hysteresis: 2, DurationSec: 120, CooldownSec: 86400, SuggestedAction: "Review the plan allowance/reset date and top clients in the Pi dashboard before changing limits.", Conditions: []RuleCondition{condition("minor", "minor", ">", 75, "Quota high"), condition("major", "major", ">", 90, "Quota very high"), condition("critical", "critical", ">", 96, "Quota exhausted"), condition("pace", "info", "pace_low", 30, "Low usage after cycle day 22"), {ID: "stalled", Severity: "info", Op: "stalled", Threshold: 0, Label: "Online counter stalled (0 MB/h)", DurationSec: 10800}}},
		{ID: "cudy_band_ca", Category: "cudy", Name: "LTE band & aggregation", Description: "Target band 7 and carrier aggregation; the boolean condition compares the target band or missing CA.", Unit: "band", Kind: "numeric", Enabled: true, DurationSec: 300, CooldownSec: 3600, SuggestedAction: "Inspect radio signal, antenna placement and the router's band/CA configuration.", Conditions: []RuleCondition{condition("band_ca", "minor", "bool", 7, "Band differs from target or CA dropped")}},
		{ID: "cudy_bandwidth_hog", Category: "cudy", Name: "Top client bandwidth", Description: "Combined upload/download rate of the busiest client, identified by MAC and IP.", Unit: "Mbps", Kind: "numeric", Enabled: true, Hysteresis: 3, DurationSec: 180, CooldownSec: 1800, SuggestedAction: "Identify the client and review downloads, backups or streaming before applying traffic limits.", Conditions: []RuleCondition{condition("info", "info", ">", 30, "Busy client"), condition("minor", "minor", ">", 60, "Heavy client")}},
		{ID: "cudy_reconnects", Category: "cudy", Name: "Cellular reconnects", Description: "Distinct connection-up events in the past 60 minutes.", Unit: "count", Kind: "numeric", Enabled: true, CooldownSec: 3600, SuggestedAction: "Inspect LTE signal trends and connectivity events for unstable radio or power.", Conditions: []RuleCondition{condition("minor", "minor", ">", 2, "3+ reconnects/hour"), condition("major", "major", ">", 5, "6+ reconnects/hour")}},
		{ID: "cudy_collector_freshness", Category: "cudy", Name: "Collector freshness", Description: "Age of the latest cellular telemetry from the Cudy collector.", Unit: "sec", Kind: "numeric", Enabled: true, DurationSec: 60, CooldownSec: 1800, SuggestedAction: "Check the Cudy collector, MQTT connectivity and router availability.", Conditions: []RuleCondition{condition("major", "major", ">", 300, "Collector delayed"), condition("critical", "critical", ">", 900, "Collector stale")}},
		{ID: "cudy_wired_wan", Category: "cudy", Name: "Wired WAN", Description: "Optional Ethernet/DHCP WAN; off by default for the LTE-primary setup.", Kind: "boolean", Enabled: false, DurationSec: 60, CooldownSec: 1800, SuggestedAction: "Check Ethernet cabling and DHCP only if wired WAN is intended to be in use.", Conditions: []RuleCondition{condition("disconnected", "minor", "bool", 0, "Wired WAN disconnected")}},
		{ID: "room_temperature", Category: "sensors", Name: "Room temperature", Description: "Latest DHT11 temperature, with independent high and low bounds.", Unit: "°C", Kind: "numeric", Enabled: true, Hysteresis: 1, DurationSec: 180, CooldownSec: 1800, SuggestedAction: "Check room ventilation/heating and compare the DHT11 reading with a reference thermometer.", Conditions: []RuleCondition{condition("high", "minor", ">", 29, "High temperature"), condition("very_high", "major", ">", 34, "Very high temperature"), condition("low", "minor", "<", 15, "Low temperature"), condition("very_low", "major", "<", 10, "Very low temperature")}},
		{ID: "room_humidity", Category: "sensors", Name: "Room humidity", Description: "Latest DHT11 relative humidity, with high and low bounds.", Unit: "%", Kind: "numeric", Enabled: true, Hysteresis: 2, DurationSec: 300, CooldownSec: 1800, SuggestedAction: "Check ventilation, condensation or excessive dryness and verify sensor placement.", Conditions: []RuleCondition{condition("high", "minor", ">", 72, "High humidity"), condition("very_high", "major", ">", 82, "Very high humidity"), condition("low", "minor", "<", 28, "Low humidity")}},
		{ID: "ambient_light", Category: "sensors", Name: "Ambient light", Description: "Raw LDR value; enable after calibrating for local lighting.", Unit: "raw", Kind: "numeric", Enabled: false, Hysteresis: 30, DurationSec: 600, CooldownSec: 1800, SuggestedAction: "Check room lighting and calibrate LDR limits to the installed sensor.", Conditions: []RuleCondition{condition("bright", "info", ">", 850, "Bright"), condition("dark", "info", "<", 80, "Dark")}},
		{ID: "sensor_streams_health", Category: "sensors", Name: "Sensor streams", Description: "Individual freshness of DHT11 temperature, DHT11 humidity and LDR streams in Redis RAM.", Unit: "sec", Kind: "numeric", Enabled: true, DurationSec: 60, CooldownSec: 1800, SuggestedAction: "Check the named sensor publisher, MQTT bridge and ingestion path.", Conditions: []RuleCondition{condition("minor", "minor", ">", 300, "Sensor delayed"), condition("major", "major", ">", 900, "Sensor stale")}},
		{ID: "ingestor_rollup_lag", Category: "pipeline", Name: "Ingestion rollup lag", Description: "Age of the oldest dirty hour awaiting rollup, read exclusively from Redis RAM.", Unit: "sec", Kind: "numeric", Enabled: true, DurationSec: 120, CooldownSec: 3600, SuggestedAction: "Inspect ingestor logs, backlog and database availability; do not query telemetry tables from the watchdog.", Conditions: []RuleCondition{condition("minor", "minor", ">", 5400, "Rollup delayed"), condition("major", "major", ">", 10800, "Rollup stalled")}},
		{ID: "node_disk_usage", Category: "cluster", Name: "Node root disk", Description: "Real root filesystem usage on the-bear and vaio-server, with capacity and growth context.", Unit: "%", Kind: "numeric", Enabled: true, Hysteresis: 2, DurationSec: 120, CooldownSec: 1800, SuggestedAction: "Inspect filesystem growth and retention; prune unused images/logs only after operator review.", Conditions: []RuleCondition{condition("minor", "minor", ">", 70, "Disk filling"), condition("major", "major", ">", 82, "Disk nearly full"), condition("critical", "critical", ">", 92, "Disk critically full")}},
		{ID: "node_memory_usage", Category: "cluster", Name: "Node RAM", Description: "Host RAM utilization from MemTotal minus MemAvailable on each node.", Unit: "%", Kind: "numeric", Enabled: true, Hysteresis: 2, DurationSec: 180, CooldownSec: 1800, SuggestedAction: "Inspect memory-heavy workloads and limits before restarting or rescheduling anything.", Conditions: []RuleCondition{condition("minor", "minor", ">", 82, "RAM high"), condition("major", "major", ">", 90, "RAM very high"), condition("critical", "critical", ">", 95, "RAM critical")}},
		{ID: "node_ready", Category: "cluster", Name: "Node Ready", Description: "Kubernetes node Ready condition on each node.", Kind: "boolean", Enabled: true, DurationSec: 60, CooldownSec: 1800, SuggestedAction: "Inspect node conditions, kubelet, network connectivity and power before recovery actions.", Conditions: []RuleCondition{condition("not_ready", "critical", "bool", 0, "Node NotReady")}},
		{ID: "cluster_workload_health", Category: "cluster", Name: "Workload availability", Description: "Unavailable Deployment/StatefulSet replicas in monitored namespaces, with failing workload names.", Unit: "count", Kind: "numeric", Enabled: true, DurationSec: 120, CooldownSec: 1800, SuggestedAction: "Inspect the named workloads' events, readiness probes and resource requests.", Conditions: []RuleCondition{condition("major", "major", ">", 0, "1+ unavailable replica"), condition("critical", "critical", ">", 1, "2+ unavailable replicas")}},
		{ID: "cassetto_sync_health", Category: "cassetto", Name: "Cassetto sync health", Description: "Last transfer result and age of the oldest staged original while scheduled sync is enabled.", Kind: "boolean", Enabled: true, CooldownSec: 21600, SuggestedAction: "Test the remote and check the night window in Backups.", Conditions: []RuleCondition{condition("failed", "major", "bool", 0, "Sync error or staged over 48 hours")}},
		{ID: "cassetto_storage_budget", Category: "cassetto", Name: "Cassetto storage budget", Description: "Used share of the vault volume. Uploads stop at 85%.", Kind: "numeric", Unit: "%", Enabled: true, CooldownSec: 21600, SuggestedAction: "Check the sync queue before evicting verified cache entries.", Conditions: []RuleCondition{condition("minor", "minor", ">", 75, "Volume filling"), condition("major", "major", ">", 85, "Upload limit exceeded"), condition("critical", "critical", ">", 93, "Volume nearly full")}},
		{ID: "cloud_backup_health", Category: "cluster", Name: "Cloud backup health", Description: "Result of the latest completed cloud run.", CooldownSec: 21600, Kind: "boolean", Enabled: true, SuggestedAction: "Inspect run history and resolve repository or delta errors.", Conditions: []RuleCondition{condition("failed", "critical", "bool", 0, "Backup failed or paused"), condition("partial", "major", "bool", 0, "Some backup targets failed")}},
		{ID: "cloud_backup_freshness", Category: "cluster", Name: "Cloud backup freshness", Description: "Successful backup age against the backup policy.", CooldownSec: 21600, Kind: "boolean", Enabled: true, SuggestedAction: "Check the upload window and run a full backup.", Conditions: []RuleCondition{condition("stale", "major", "bool", 0, "No recent backup")}},
		{ID: "postgres_backup_health", Category: "cluster", Name: "PostgreSQL backup", Description: "Terminal result of the latest postgres-backup CronJob execution.", Kind: "boolean", Enabled: true, CooldownSec: 21600, SuggestedAction: "Inspect the latest backup Job logs and destination capacity, then verify a usable backup.", Conditions: []RuleCondition{condition("failed", "critical", "bool", 0, "Latest backup failed")}},
	}
	p := WatchdogPolicy{AlarmDefaultsApplied: true, SchemaVersion: watchdogPolicySchema, KnownDevices: map[string]KnownDevice{}, Enabled: true, Recipients: "all", NotifySeverities: map[string]bool{"info": false, "minor": false, "major": true, "critical": true, "cleared": true}, IgnoredNamespaces: env("WATCHDOG_IGNORED_NAMESPACES", "mq-why,storage-system"), Rules: map[string]WatchdogRule{}}
	for _, r := range rules {
		if r.RecoverySec == 0 {
			r.RecoverySec = 60
		}
		p.Rules[r.ID] = r
	}
	return p
}
func (p WatchdogPolicy) clone() WatchdogPolicy {
	p.KnownDevices = cloneDevices(p.KnownDevices)
	p.Rules = cloneRules(p.Rules)
	p.NotifySeverities = cloneBools(p.NotifySeverities)
	return p
}
func cloneDevices(in map[string]KnownDevice) map[string]KnownDevice {
	out := map[string]KnownDevice{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
func cloneBools(in map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
func cloneRules(in map[string]WatchdogRule) map[string]WatchdogRule {
	out := map[string]WatchdogRule{}
	for k, v := range in {
		v.Conditions = append([]RuleCondition{}, v.Conditions...)
		out[k] = v
	}
	return out
}
func policyDoc(p WatchdogPolicy) map[string]any {
	raw, _ := json.Marshal(p)
	var d map[string]any
	_ = json.Unmarshal(raw, &d)
	return d
}
func watchdogScopeDefaults() map[string]any { return policyDoc(defaultWatchdogPolicy()) }
func watchdogScope() scopeDefinition {
	return scopeDefinition{Name: "watchdog", Title: "Watchdog & Alarm Policy", Help: "Multi-condition alarms, lifecycle and independent Signal delivery tiers.", Section: "watchdog", ApplyMode: "hot-reload", DefaultDoc: watchdogScopeDefaults, Validate: validateWatchdogDoc, Fields: []FieldSpec{{Name: "enabled", Label: "Enabled", Type: FieldBool, Default: true}, {Name: "recipients", Label: "Recipients", Type: FieldText, Default: "all"}}}
}

var signalRecipientRE = regexp.MustCompile(`^(\+[1-9][0-9]{7,14}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)
var namespaceRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
var conditionIDRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func severityRank(s string) int {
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
func validateWatchdogPolicy(p WatchdogPolicy) error {
	if p.SchemaVersion != watchdogPolicySchema {
		return fmt.Errorf("unsupported watchdog schema")
	}
	if len(p.NotifySeverities) != 5 {
		return fmt.Errorf("notify_severities must contain all five tiers")
	}
	for _, s := range alarmSeverities {
		if _, ok := p.NotifySeverities[s]; !ok {
			return fmt.Errorf("missing delivery tier %s", s)
		}
	}
	if p.MutedUntil < 0 || p.MutedUntil > 253402300799 {
		return fmt.Errorf("invalid muted_until")
	}
	if len(p.Recipients) > 4096 {
		return fmt.Errorf("recipients too long")
	}
	if p.Recipients != "all" && p.Recipients != "self" {
		for _, v := range strings.Split(p.Recipients, ",") {
			if !signalRecipientRE.MatchString(strings.TrimSpace(v)) {
				return fmt.Errorf("invalid recipient CSV")
			}
		}
	}
	if len(p.IgnoredNamespaces) > 4096 {
		return fmt.Errorf("ignored_namespaces too long")
	}
	if p.IgnoredNamespaces != "" {
		for _, v := range strings.Split(p.IgnoredNamespaces, ",") {
			if !namespaceRE.MatchString(strings.TrimSpace(v)) {
				return fmt.Errorf("invalid namespace")
			}
		}
	}
	if p.KnownDevices == nil || len(p.KnownDevices) > 256 {
		return fmt.Errorf("known_devices must contain at most 256 devices")
	}
	for key, device := range p.KnownDevices {
		mac, err := normalizeMAC(key)
		if err != nil || mac != key || device.MAC != key || len(device.Name) > 120 || device.AddedAt <= 0 || device.AddedAt > 253402300799 {
			return fmt.Errorf("invalid known device: %s", key)
		}
	}
	defs := defaultWatchdogPolicy().Rules
	if len(p.Rules) != len(defs) {
		return fmt.Errorf("rules must include the complete metric catalog")
	}
	for id, r := range p.Rules {
		d, ok := defs[id]
		if !ok || r.ID != id || r.Category != d.Category || r.Kind != d.Kind || r.Unit != d.Unit {
			return fmt.Errorf("invalid metric identity: %s", id)
		}
		if strings.TrimSpace(r.Name) == "" || len(r.Name) > 120 || len(r.Description) > 1000 || len(r.SuggestedAction) > 2000 {
			return fmt.Errorf("invalid rule text: %s", id)
		}
		if r.Category == "cassetto" && r.CooldownSec < 21600 {
			return fmt.Errorf("Cassetto cooldown must be at least six hours")
		}
		if !finite(r.Hysteresis) || r.Hysteresis < 0 || r.Hysteresis > 1e6 || r.DurationSec < 0 || r.DurationSec > 86400 || r.RecoverySec < 0 || r.RecoverySec > 86400 || r.CooldownSec < 0 || r.CooldownSec > 31*86400 {
			return fmt.Errorf("invalid timing/hysteresis: %s", id)
		}
		if len(r.Conditions) == 0 || len(r.Conditions) > 20 {
			return fmt.Errorf("each rule needs 1..20 conditions")
		}
		seen := map[string]bool{}
		for _, c := range r.Conditions {
			if !conditionIDRE.MatchString(c.ID) || seen[c.ID] || severityRank(c.Severity) == 0 || !finite(c.Threshold) || math.Abs(c.Threshold) > 1e12 || len(c.Label) > 200 || c.DurationSec < 0 || c.DurationSec > 86400 {
				return fmt.Errorf("invalid condition: %s/%s", id, c.ID)
			}
			seen[c.ID] = true
			switch c.Op {
			case ">", "<":
				if r.Kind == "boolean" || id == "cudy_band_ca" {
					return fmt.Errorf("boolean/band rules require bool conditions")
				}
			case "bool":
				if r.Kind != "boolean" && id != "cudy_band_ca" {
					return fmt.Errorf("bool operator needs boolean/band rule")
				}
			case "stalled", "pace_low":
				if id != "cudy_quota" {
					return fmt.Errorf("pace/stalled only applies to quota")
				}
			default:
				return fmt.Errorf("invalid condition operator")
			}
			if id == "cudy_band_ca" && (c.Threshold < 1 || c.Threshold > 256 || math.Trunc(c.Threshold) != c.Threshold) {
				return fmt.Errorf("invalid target band")
			}
			if id == "cudy_quota" && c.Op != "stalled" && (c.Threshold < 0 || c.Threshold > 100) {
				return fmt.Errorf("quota percentages must be 0..100")
			}
			if c.Op == "stalled" && c.Threshold != 0 {
				return fmt.Errorf("stalled threshold must be zero")
			}
		}
	}
	return nil
}
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func decodeWatchdogPolicy(raw []byte) (WatchdogPolicy, error) {
	var p WatchdogPolicy
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return p, err
	}
	for _, k := range []string{"enabled", "recipients", "notify_severities", "muted_until", "ignored_namespaces", "rules", "known_devices"} {
		if v, ok := fields[k]; !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return p, fmt.Errorf("required policy field: %s", k)
		}
	}
	// Reject null/missing values rather than silently turning them into false/0.
	var rules map[string]map[string]json.RawMessage
	if err := json.Unmarshal(fields["rules"], &rules); err != nil {
		return p, err
	}
	for id, r := range rules {
		for _, k := range []string{"id", "category", "name", "description", "unit", "kind", "enabled", "hysteresis", "duration_sec", "cooldown_sec", "suggested_action", "conditions"} {
			if v, ok := r[k]; !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				return p, fmt.Errorf("required rule field: %s/%s", id, k)
			}
		}
		var cs []map[string]json.RawMessage
		if err := json.Unmarshal(r["conditions"], &cs); err != nil {
			return p, err
		}
		for _, c := range cs {
			for _, k := range []string{"id", "enabled", "severity", "op", "threshold", "label"} {
				if v, ok := c[k]; !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
					return p, fmt.Errorf("required condition field: %s", k)
				}
			}
		}
	}
	var devices map[string]map[string]json.RawMessage
	if err := json.Unmarshal(fields["known_devices"], &devices); err != nil {
		return p, err
	}
	for _, device := range devices {
		for _, key := range []string{"mac", "name", "watch_presence", "added_at"} {
			if value, ok := device[key]; !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return p, fmt.Errorf("required known device field: %s", key)
			}
		}
	}
	var tiers map[string]json.RawMessage
	_ = json.Unmarshal(fields["notify_severities"], &tiers)
	for _, v := range tiers {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return p, fmt.Errorf("delivery tiers must be booleans")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return p, fmt.Errorf("expected one document")
	}
	if p.SchemaVersion == 0 {
		p.SchemaVersion = watchdogPolicySchema
	}
	normalized := map[string]KnownDevice{}
	for key, device := range p.KnownDevices {
		mac, err := normalizeMAC(key)
		if err != nil {
			return p, err
		}
		value, err := normalizeMAC(device.MAC)
		if err != nil || value != mac {
			return p, fmt.Errorf("known device MAC must match its key")
		}
		if _, exists := normalized[mac]; exists {
			return p, fmt.Errorf("duplicate normalized device MAC")
		}
		device.MAC = mac
		device.Name = strings.TrimSpace(device.Name)
		normalized[mac] = device
	}
	p.KnownDevices = normalized
	return p, validateWatchdogPolicy(p)
}
func validateWatchdogDoc(d map[string]any) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = decodeWatchdogPolicy(raw)
	return err
}

// Both flat v1 and the deployed single-threshold prototype migrate once.
// Operator overrides survive; obsolete prototype defaults become the new defaults.
func migrateWatchdogPolicy(raw []byte) (WatchdogPolicy, bool, error) {
	p := defaultWatchdogPolicy()
	if len(raw) == 0 {
		return p, true, nil
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return p, false, err
	}
	if rawVersion, exists := d["schema_version"]; exists {
		version, err := requireNumber(map[string]any{"version": rawVersion}, "version")
		if err != nil || version < 0 || version > watchdogPolicySchema || version != math.Trunc(version) {
			return p, false, fmt.Errorf("unsupported stored watchdog schema")
		}
		if version >= 3 {
			if version < watchdogPolicySchema {
				rules := object(d["rules"])
				added := []string{"cassetto_sync_health", "cassetto_storage_budget"}
				if version == 3 {
					added = append(added, "cloud_backup_health", "cloud_backup_freshness")
				}
				if len(rules) != len(p.Rules)-len(added) {
					return p, false, fmt.Errorf("incomplete stored catalog")
				}
				for _, id := range added {
					rules[id] = p.Rules[id]
				}
				d["schema_version"] = watchdogPolicySchema
				raw, _ = json.Marshal(d)
			}
			next, err := decodeWatchdogPolicy(raw)
			if err != nil {
				return next, false, err
			}
			changed := version < watchdogPolicySchema
			for _, id := range []string{"cloud_backup_health", "cloud_backup_freshness"} {
				rule := next.Rules[id]
				if rule.CooldownSec == 0 {
					rule.CooldownSec = p.Rules[id].CooldownSec
					changed = true
				}
				if id == "cloud_backup_health" && !slices.ContainsFunc(rule.Conditions, func(c RuleCondition) bool { return c.ID == "partial" }) {
					rule.Conditions = append(rule.Conditions, p.Rules[id].Conditions[1])
					changed = true
				}
				next.Rules[id] = rule
			}
			return next, changed, nil
		}
	}
	if _, ok := d["notify_severities"]; ok {
		if version := number(d["schema_version"]); version != 0 && version != 2 {
			return p, false, fmt.Errorf("unsupported stored watchdog schema")
		}
		oldRules := object(d["rules"])
		if len(oldRules) != 17 {
			return p, false, fmt.Errorf("v2 policy must contain its complete 17-rule catalog")
		}
		for _, id := range watchdogRuleOrder {
			if strings.HasPrefix(id, "cassetto_") || strings.HasPrefix(id, "cloud_backup_") || id == "unknown_device_joined" || id == "known_device_presence" {
				continue
			}
			if _, exists := oldRules[id]; !exists {
				return p, false, fmt.Errorf("missing v2 rule %s", id)
			}
		}
		for _, id := range []string{"cassetto_sync_health", "cassetto_storage_budget", "unknown_device_joined", "known_device_presence", "cloud_backup_health", "cloud_backup_freshness"} {
			oldRules[id] = policyDoc(defaultWatchdogPolicy())["rules"].(map[string]any)[id]
		}
		d["rules"] = oldRules
		d["schema_version"] = watchdogPolicySchema
		d["known_devices"] = map[string]KnownDevice{}
		upgraded, _ := json.Marshal(d)
		p, err := decodeWatchdogPolicy(upgraded)
		return p, true, err
	}
	if v, ok := d["enabled"].(bool); ok {
		p.Enabled = v
	}
	if v, ok := d["recipients"].(string); ok {
		p.Recipients = v
	}
	if v, ok := d["ignored_namespaces"].(string); ok {
		p.IgnoredNamespaces = v
	}
	p.MutedUntil = int64(number(d["muted_until"]))
	if minimum, ok := d["notify_min_severity"].(string); ok && minimum != "warning" {
		switch minimum {
		case "info":
			p.NotifySeverities["info"] = true
			p.NotifySeverities["minor"] = true
		case "critical":
			p.NotifySeverities["major"] = false
		}
	}
	oldRules := object(d["rules"])
	rename := map[string]string{"cudy_collector_stale": "cudy_collector_freshness", "sensor_stream_stale": "sensor_streams_health", "cluster_node_health": "node_ready"}
	for old, rawRule := range oldRules {
		id := old
		if v := rename[old]; v != "" {
			id = v
		}
		r, ok := p.Rules[id]
		if !ok {
			continue
		}
		v := object(rawRule)
		if b, ok := v["enabled"].(bool); ok {
			r.Enabled = b
		}
		if n, ok := v["duration_sec"]; ok {
			r.DurationSec = int(number(n))
		}
		if n, ok := v["cooldown_sec"]; ok {
			r.CooldownSec = int(number(n))
		}
		// Preserve non-default scalar overrides in the first relevant condition.
		oldDefaults := map[string]float64{"cudy_band_ca": 7, "cudy_bandwidth_hog": 30, "cudy_reconnects": 3, "cudy_collector_stale": 300, "sensor_stream_stale": 600, "ingestor_rollup_lag": 7200, "cluster_node_health": 0, "cluster_workload_health": 0, "cudy_cellular_wan": 0, "cudy_wired_wan": 0, "postgres_backup_health": 0}
		if n, ok := v["threshold"]; ok && number(n) != oldDefaults[old] {
			r.Conditions[0].Threshold = number(n)
			if old == "cudy_reconnects" {
				r.Conditions[0].Threshold--
			}
		}
		if severity, ok := v["severity"].(string); ok {
			oldS := map[string]string{"cudy_cellular_wan": "critical", "cudy_wired_wan": "warning", "cudy_band_ca": "warning", "cudy_bandwidth_hog": "info", "cudy_reconnects": "warning", "cudy_collector_stale": "critical", "sensor_stream_stale": "warning", "ingestor_rollup_lag": "warning", "cluster_node_health": "critical", "cluster_workload_health": "critical", "postgres_backup_health": "critical"}
			if severity != oldS[old] {
				if severity == "warning" {
					severity = "major"
				}
				for i := range r.Conditions {
					r.Conditions[i].Severity = severity
				}
			}
		}
		p.Rules[id] = r
	}
	// Merge two old quota limits into one metric; preserve custom values/routing.
	for old, idx := range map[string]int{"cudy_quota_warn": 0, "cudy_quota_crit": 2} {
		if v := object(oldRules[old]); v != nil {
			r := p.Rules["cudy_quota"]
			def := 80.0
			if idx == 2 {
				def = 95
			}
			if t, ok := v["threshold"]; ok && number(t) != def {
				r.Conditions[idx].Threshold = number(t)
			}
			if v["enabled"] == false {
				r.Conditions[idx].Enabled = false
			}
			p.Rules[r.ID] = r
		}
	}
	if oldRules != nil {
		a, b := object(oldRules["cudy_quota_warn"]), object(oldRules["cudy_quota_crit"])
		if a["enabled"] == false && b["enabled"] == false {
			r := p.Rules["cudy_quota"]
			r.Enabled = false
			p.Rules[r.ID] = r
		}
	}
	for group, ids := range map[string][]string{"cudy": {"cudy_cellular_wan", "cudy_quota", "cudy_band_ca", "cudy_bandwidth_hog", "cudy_reconnects", "cudy_collector_freshness", "cudy_wired_wan", "unknown_device_joined", "known_device_presence"}, "sensors": {"room_temperature", "room_humidity", "ambient_light", "sensor_streams_health", "ingestor_rollup_lag"}, "cluster": {"node_disk_usage", "node_memory_usage", "node_ready", "cluster_workload_health", "postgres_backup_health"}} {
		if d[group+"_enabled"] == false {
			for _, id := range ids {
				r := p.Rules[id]
				r.Enabled = false
				p.Rules[id] = r
			}
		}
	}
	for field, id := range map[string]string{"band_target": "cudy_band_ca", "hog_mbps": "cudy_bandwidth_hog", "sensor_stale_sec": "sensor_streams_health", "quota_warn_pct": "cudy_quota", "quota_crit_pct": "cudy_quota"} {
		if v, ok := d[field]; ok {
			r := p.Rules[id]
			idx := 0
			if field == "quota_crit_pct" {
				idx = 2
			}
			r.Conditions[idx].Threshold = number(v)
			p.Rules[id] = r
		}
	}
	return p, true, validateWatchdogPolicy(p)
}
