package httpapi

import (
	alarm "labops/internal/watchdog"
)

// Schema 5 adds Cassetto sync and storage monitoring.
func watchdogScopeDefaults() map[string]any { return alarm.PolicyDoc(alarm.DefaultPolicy()) }
func watchdogScope() scopeDefinition {
	return scopeDefinition{Name: "watchdog", Title: "Watchdog & Alarm Policy", Help: "Multi-condition alarms, lifecycle and independent Signal delivery tiers.", Section: "watchdog", ApplyMode: "hot-reload", DefaultDoc: watchdogScopeDefaults, Validate: alarm.ValidateDoc, Fields: []FieldSpec{{Name: "enabled", Label: "Enabled", Type: FieldBool, Default: true}, {Name: "recipients", Label: "Recipients", Type: FieldText, Default: "all"}}}
}

type WatchdogRule = alarm.Rule
type RuleCondition = alarm.Condition
type metricSample = alarm.Sample

var severityRank = alarm.Rank
