package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"reflect"
	"sort"
	"strings"
	"time"
)

const watchdogStateKey = "pi-mix:watchdog:state"

type alarmState struct {
	Severity    string           `json:"severity"`
	Started     int64            `json:"started"`
	Changed     int64            `json:"changed"`
	LastEmit    int64            `json:"last_emit"`
	Latched     map[string]bool  `json:"latched"`
	Holds       map[string]int64 `json:"holds"`
	Recoveries  []int64          `json:"recoveries"`
	GapSince    int64            `json:"gap_since"`
	GapLastTick int64            `json:"gap_last_tick"`
	GapTicks    int              `json:"gap_ticks"`
	GapNotified bool             `json:"gap_notified"`
}
type alarmStateSnapshot struct {
	SchemaVersion int                    `json:"schema_version"`
	States        map[string]*alarmState `json:"states"`
	Alerts        []AlertEvent           `json:"alerts"`
}

func (w *watchdog) restoreState(raw []byte, version int64) error {
	if len(raw) == 0 {
		return nil
	}
	var d alarmStateSnapshot
	if err := json.Unmarshal(raw, &d); err != nil {
		return err
	}
	if d.SchemaVersion != 1 || len(d.States) > maxWatchdogStates || len(d.Alerts) > 100 {
		return fmt.Errorf("invalid alarm state snapshot")
	}
	for key, s := range d.States {
		id, _, ok := strings.Cut(key, ":")
		if !ok || w.policy.Rules[id].ID == "" || s == nil || s.Started < 0 || s.LastEmit < 0 || s.Changed < 0 || len(s.Recoveries) > 2880 || len(s.Holds) > 20 || len(s.Latched) > 20 || (s.Severity != "" && severityRank(s.Severity) == 0) {
			return fmt.Errorf("invalid state for %s", key)
		}
		if s.Latched == nil {
			s.Latched = map[string]bool{}
		}
		if s.Holds == nil {
			s.Holds = map[string]int64{}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.states = d.States
	if w.states == nil {
		w.states = map[string]*alarmState{}
	}
	w.alerts = d.Alerts
	if w.alerts == nil {
		w.alerts = []AlertEvent{}
	}
	w.stateVersion = version
	return nil
}

// This is the sole durable state write site. A healthy/stable/renotify tick
// checkpoints RAM only. PostgreSQL is touched only for an incident transition.
func (w *watchdog) checkpoint(ctx context.Context, raw []byte, version int64, transition bool) {
	if w.rdb != nil {
		hot, _ := json.Marshal(map[string]any{"version": version, "payload": json.RawMessage(raw)})
		if err := w.rdb.Set(ctx, watchdogStateKey, string(hot), 0).Err(); err != nil {
			log.Printf("watchdog RAM state checkpoint failed: %v", err)
		}
	}
	if transition && w.stateStore != nil {
		if err := w.stateStore.saveWithAudit(ctx, "watchdog_state", raw, version, "watchdog", "Automatic alarm state transition", nil); err != nil {
			log.Printf("watchdog transition mirror failed (RAM state retained): %v", err)
		}
	}
}
func (w *watchdog) appendAlert(now int64, ruleID, key, category, severity, subject, message string) AlertEvent {
	w.sequence++
	e := AlertEvent{ID: fmt.Sprintf("%d-%s-%d", now, w.instance, w.sequence), RuleID: ruleID, Key: key, Category: category, Domain: category, RuleName: subject, Subject: subject, Summary: message, Message: message, Severity: severity, Timestamp: now, alarmDiagnostic: alarmDiagnostic{ProbableCause: message, Trend: "Trend unavailable for this event", SuggestedAction: "Review the Watchdog live readings and incident context."}}
	w.alerts = append(w.alerts, e)
	if len(w.alerts) > 100 {
		w.alerts = append([]AlertEvent{}, w.alerts[len(w.alerts)-100:]...)
	}
	return e
}
func (w *watchdog) event(ctx context.Context, now int64, r WatchdogRule, key, severity, summary string, d alarmDiagnostic, started int64) {
	// A severity-specific NX key lets escalation pass the lower-tier cooldown.
	// Including incident start prevents a recent recovery from suppressing a new outage.
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", key, started, severity)))
	ttl := time.Duration(max(30, r.CooldownSec)) * time.Second
	if w.rdb != nil {
		claimed, err := w.rdb.SetNX(ctx, "pi-mix:watchdog:cooldown:"+hex.EncodeToString(digest[:]), now, ttl).Result()
		if err == nil && !claimed {
			return
		}
	}
	w.appendAlert(now, r.ID, key, r.Category, severity, r.Name, summary)
	w.alerts[len(w.alerts)-1].alarmDiagnostic = d
}
func conditionMatches(c RuleCondition, r WatchdogRule, s metricSample, latched bool) bool {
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
func (w *watchdog) sampleTrend(key string, now int64, v float64, unit string) string {
	points := w.history[key]
	kept := points[:0]
	for _, p := range points {
		if p.TS >= now-86400 {
			kept = append(kept, p)
		}
	}
	points = kept
	if len(points) == 0 || points[len(points)-1].TS < now {
		points = append(points, trendPoint{now, v})
	}
	if len(points) > 2881 {
		points = points[len(points)-2881:]
	}
	w.history[key] = points
	if len(points) < 2 || now-points[0].TS < 30 {
		return "Collecting change-rate history"
	}
	rate := (v - points[0].Value) / float64(now-points[0].TS) * 3600
	return fmt.Sprintf("%+.2f %s/hour over %.0f min", rate, unit, float64(now-points[0].TS)/60)
}
func (w *watchdog) evaluate(ctx context.Context, now int64, p WatchdogPolicy, in watchdogInput) {
	w.mu.Lock()
	if !reflect.DeepEqual(w.policy, p) {
		w.mu.Unlock()
		return
	}
	w.lastInput = in
	w.lastSample = now
	transition := false
	for _, id := range watchdogRuleOrder {
		r := p.Rules[id]
		old := w.checks[id]
		c := watchdogCheck{Key: id, RuleID: id, Name: r.Name, Category: r.Category, Domain: r.Category, Unit: r.Unit, Status: "healthy", UpdatedAt: now, LastStateChange: now, Readings: []WatchdogReading{}, alarmDiagnostic: alarmDiagnostic{SuggestedAction: r.SuggestedAction}}
		if !p.Enabled || !r.Enabled {
			c.Status = "disabled"
			c.Message = "Disabled by policy"
			c.DisplayValue = "Off"
			c.ProbableCause = "Rule disabled by policy"
			c.Trend = "Evaluation disabled"
			// These default-off alarms share telemetry already collected by enabled
			// router/freshness rules. Display the live value without evaluating limits
			// or fetching additional data on behalf of a disabled rule.
			if p.Enabled && (r.ID == "ambient_light" || r.ID == "cudy_wired_wan") {
				for _, s := range w.samples(now, p, r, in) {
					if s.Value == nil || s.Error != "" {
						continue
					}
					reading := WatchdogReading{Entity: s.Entity, Value: s.Value, DisplayValue: s.Display, Source: s.Source, Status: "disabled", LastStateChange: old.LastStateChange, ActiveConditions: []string{}, alarmDiagnostic: alarmDiagnostic{ProbableCause: "Alarm disabled; " + s.Cause, Trend: "Live reading; alarm evaluation disabled", SuggestedAction: r.SuggestedAction}}
					c.Readings = append(c.Readings, reading)
					c.MeasuredValue = s.Value
					c.DisplayValue = s.Display
				}
			}
		} else {
			samples := w.samples(now, p, r, in)
			for _, s := range samples {
				key := id + ":" + s.Entity
				st := w.states[key]
				if st == nil {
					st = &alarmState{Latched: map[string]bool{}, Holds: map[string]int64{}, Changed: now}
					w.states[key] = st
				}
				recovered := st.Recoveries[:0]
				for _, ts := range st.Recoveries {
					if ts >= now-86400 {
						recovered = append(recovered, ts)
					}
				}
				st.Recoveries = recovered
				reading := WatchdogReading{Entity: s.Entity, Value: s.Value, DisplayValue: s.Display, Source: s.Source, Status: "healthy", LastStateChange: st.Changed, ActiveConditions: []string{}, alarmDiagnostic: alarmDiagnostic{ProbableCause: s.Cause, Trend: s.Trend, SuggestedAction: r.SuggestedAction, Flaps24h: len(st.Recoveries)}}
				if s.Value == nil || !finite(*s.Value) || s.Error != "" {
					reading.Value = nil
					reading.Status = "unavailable"
					reading.DisplayValue = "Unavailable"
					reading.Severity = st.Severity
					reading.ProbableCause = s.Error
					if reading.ProbableCause == "" {
						reading.ProbableCause = "Missing or invalid metric sample"
					}
					reading.Trend = "Telemetry unavailable; existing incident retained"
					// Missing readings reset unqualified holds, never clear an active incident.
					for cid := range st.Holds {
						if !st.Latched[cid] {
							delete(st.Holds, cid)
						}
					}
					if st.GapSince == 0 {
						st.GapSince = now
						st.Changed = now
					}
					if st.GapTicks == 0 || now-st.GapLastTick >= 30 {
						st.GapTicks++
						st.GapLastTick = now
					}
					if st.GapTicks >= 3 && now-st.GapSince >= 90 && !st.GapNotified {
						d := reading.alarmDiagnostic
						d.DurationSec = now - st.GapSince
						w.event(ctx, now, r, key+":telemetry", "minor", "Telemetry unavailable for "+s.Entity+": "+reading.ProbableCause, d, st.GapSince)
						st.GapNotified = true
						transition = true
					}
				} else {
					if st.GapNotified {
						d := reading.alarmDiagnostic
						d.DurationSec = now - st.GapSince
						w.event(ctx, now, r, key+":telemetry", "cleared", "Telemetry restored for "+s.Entity, d, st.GapSince)
						transition = true
					}
					if st.GapSince != 0 {
						st.Changed = now
					}
					st.GapSince = 0
					st.GapTicks = 0
					st.GapNotified = false
					if reading.Trend == "" {
						reading.Trend = w.sampleTrend(key, now, *s.Value, r.Unit)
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
							reading.ActiveConditions = append(reading.ActiveConditions, condition.ID)
							if severityRank(condition.Severity) > severityRank(best) {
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
					reading.Pending = pending
					previous := st.Severity
					if best != "" {
						if previous == "" {
							st.Started = now
							for _, ts := range st.Holds {
								if ts < st.Started {
									st.Started = ts
								}
							}
							st.Changed = now
							transition = true
						} else if best != previous {
							st.Changed = now
							transition = true
						}
						st.Severity = best
						reading.Status = "firing"
						reading.Severity = best
						reading.DurationSec = max(int64(0), now-st.Started)
						if previous == "" || severityRank(best) > severityRank(previous) || (r.ID != "known_device_presence" && now-st.LastEmit >= int64(r.CooldownSec)) {
							d := reading.alarmDiagnostic
							w.event(ctx, now, r, key, best, r.Name+" · "+s.Entity+": "+s.Display, d, st.Started)
							st.LastEmit = now
						}
					} else if previous != "" {
						reading.DurationSec = max(int64(0), now-st.Started)
						st.Recoveries = append(st.Recoveries, now)
						reading.Flaps24h = len(st.Recoveries)
						w.event(ctx, now, r, key, "cleared", r.Name+" recovered · "+s.Entity+": "+s.Display, reading.alarmDiagnostic, st.Started)
						st.Severity = ""
						st.Started = 0
						st.LastEmit = 0
						st.Changed = now
						transition = true
					}
				}
				if st.Severity != "" && reading.Status == "unavailable" {
					reading.DurationSec = max(int64(0), now-st.Started)
				}
				reading.LastStateChange = st.Changed
				c.Readings = append(c.Readings, reading)
			}
			c.DisplayValue = ""
			causes := []string{}
			trends := []string{}
			worst := -1
			for i, reading := range c.Readings {
				if c.DisplayValue != "" {
					c.DisplayValue += " · "
				}
				c.DisplayValue += reading.DisplayValue
				causes = append(causes, reading.Entity+": "+reading.ProbableCause)
				trends = append(trends, reading.Entity+": "+reading.Trend)
				c.Pending = c.Pending || reading.Pending
				c.DurationSec = max(c.DurationSec, reading.DurationSec)
				c.Flaps24h += reading.Flaps24h
				if reading.Status == "unavailable" {
					c.Status = "unavailable"
				} else if reading.Status == "firing" && c.Status != "unavailable" {
					c.Status = "firing"
				}
				if severityRank(reading.Severity) > severityRank(c.Severity) {
					c.Severity = reading.Severity
				}
				if reading.Value != nil && (worst < 0 || severityRank(reading.Severity) > severityRank(c.Readings[worst].Severity) || (severityRank(reading.Severity) == severityRank(c.Readings[worst].Severity) && *reading.Value > *c.Readings[worst].Value)) {
					worst = i
				}
			}
			if worst >= 0 {
				c.MeasuredValue = c.Readings[worst].Value
			}
			c.ProbableCause = strings.Join(causes, "; ")
			c.Trend = strings.Join(trends, "; ")
			c.Message = c.ProbableCause
		}
		if c.Status == old.Status && c.Severity == old.Severity && old.LastStateChange > 0 {
			c.LastStateChange = old.LastStateChange
		}
		w.checks[id] = c
	}
	for key, st := range w.states {
		if (strings.HasPrefix(key, "unknown_device_joined:") || strings.HasPrefix(key, "known_device_presence:")) && st.Severity == "" && st.GapSince == 0 && now-st.Changed > 86400 {
			delete(w.states, key)
			delete(w.history, key)
		}
	}
	if len(w.states) > maxWatchdogStates {
		idle := []string{}
		for key, st := range w.states {
			if (strings.HasPrefix(key, "unknown_device_joined:") || strings.HasPrefix(key, "known_device_presence:")) && st.Severity == "" && st.GapSince == 0 {
				idle = append(idle, key)
			}
		}
		sort.Slice(idle, func(i, j int) bool { return w.states[idle[i]].Changed < w.states[idle[j]].Changed })
		for _, key := range idle {
			if len(w.states) <= maxWatchdogStates {
				break
			}
			delete(w.states, key)
			delete(w.history, key)
		}
	}
	if transition {
		w.stateVersion++
	}
	raw, _ := json.Marshal(alarmStateSnapshot{SchemaVersion: 1, States: w.states, Alerts: w.alerts})
	version := w.stateVersion
	w.mu.Unlock()
	w.checkpoint(ctx, raw, version, transition)
}

// Sorting makes composite alarm identities and test snapshots reproducible.
func activeConditionLabels(r WatchdogRule, ids []string) []string {
	out := []string{}
	for _, c := range r.Conditions {
		for _, id := range ids {
			if id == c.ID {
				out = append(out, c.Label)
			}
		}
	}
	sort.Strings(out)
	return out
}
