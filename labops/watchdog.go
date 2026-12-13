package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const watchdogInterval = 30 * time.Second

type alarmDiagnostic struct {
	ProbableCause   string `json:"probable_cause"`
	Trend           string `json:"trend"`
	SuggestedAction string `json:"suggested_action"`
	DurationSec     int64  `json:"duration_sec"`
	Flaps24h        int    `json:"flaps_24h"`
}
type AlertEvent struct {
	alarmDiagnostic
	ID        string `json:"id"`
	RuleID    string `json:"rule_id"`
	Key       string `json:"key"`
	Domain    string `json:"domain"`
	Category  string `json:"category"`
	RuleName  string `json:"rule_name"`
	Severity  string `json:"severity"`
	Subject   string `json:"subject"`
	Summary   string `json:"summary"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}
type WatchdogReading struct {
	alarmDiagnostic
	Entity           string   `json:"entity"`
	Value            *float64 `json:"value"`
	DisplayValue     string   `json:"display_value"`
	Source           string   `json:"source"`
	Status           string   `json:"status"`
	Severity         string   `json:"severity"`
	Pending          bool     `json:"pending"`
	LastStateChange  int64    `json:"last_state_change"`
	ActiveConditions []string `json:"active_conditions"`
}
type watchdogCheck struct {
	alarmDiagnostic
	Key             string            `json:"key"`
	RuleID          string            `json:"rule_id"`
	Domain          string            `json:"domain"`
	Category        string            `json:"category"`
	Name            string            `json:"name"`
	Severity        string            `json:"severity"`
	Status          string            `json:"status"`
	MeasuredValue   *float64          `json:"measured_value"`
	DisplayValue    string            `json:"display_value"`
	Unit            string            `json:"unit"`
	Message         string            `json:"message"`
	Pending         bool              `json:"pending"`
	Since           int64             `json:"since,omitempty"`
	LastStateChange int64             `json:"last_state_change"`
	UpdatedAt       int64             `json:"updated_at"`
	Readings        []WatchdogReading `json:"readings"`
}
type watchdogRedis interface {
	Get(context.Context, string) *redis.StringCmd
	Set(context.Context, string, interface{}, time.Duration) *redis.StatusCmd
	SetNX(context.Context, string, interface{}, time.Duration) *redis.BoolCmd
}
type watchdog struct {
	cassetto        *cassettoClient
	backups         *store
	initializing    bool
	mu              sync.Mutex
	policy          WatchdogPolicy
	version         int64
	source          string
	alerts          []AlertEvent
	checks          map[string]watchdogCheck
	states          map[string]*alarmState
	history         map[string][]trendPoint
	stateStore      runtimeStore
	lastInput       watchdogInput
	lastSample      int64
	stateVersion    int64
	promURL         string
	cooldowns       map[string]int64
	sequence        uint64
	instance        string
	wake            chan struct{}
	api             kubeReader
	rdb             watchdogRedis
	http            *http.Client
	iotURL          string
	started         int64
	reconnects      []reconnectDelta
	lastReconnect   int64
	reconnectSeeded bool
}
type reconnectDelta struct{ ts, count int64 }
type watchdogInput struct {
	Cassetto           cassettoStatus
	BackupUnconfigured bool
	BackupStatus       string
	BackupDiagnostic   string
	BackupStale        bool
	State              map[string]any
	Usage              map[string]any
	Plan               map[string]any
	ActiveCycle        *CudyCycle
	Events             []map[string]any
	EventSummary       map[string]any
	Latest             map[string]int64
	SensorValues       map[string]float64
	SensorErrors       map[string]string
	NodeMetrics        map[string]nodeMetric
	RecentUsage        map[string]any
	RollupLag          *int64
	DirtySeries        int
	Nodes              nodeList
	Workloads          map[string]deploymentList
	Jobs               backupJobList
	Errors             map[string]string
}
type backupJobList struct {
	Items []struct {
		Metadata struct {
			Name              string    `json:"name"`
			CreationTimestamp time.Time `json:"creationTimestamp"`
			OwnerReferences   []struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"ownerReferences"`
		} `json:"metadata"`
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	} `json:"items"`
}

func newWatchdog(api kubeReader, rdb watchdogRedis, iotURL string) *watchdog {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	w := &watchdog{api: api, rdb: rdb, http: &http.Client{Timeout: 5 * time.Second}, iotURL: strings.TrimRight(iotURL, "/"), started: time.Now().Unix(), instance: hex.EncodeToString(nonce[:]), wake: make(chan struct{}, 1), checks: map[string]watchdogCheck{}, states: map[string]*alarmState{}, history: map[string][]trendPoint{}, promURL: strings.TrimRight(env("PROMETHEUS_URL", "http://kps-kube-prometheus-stack-prometheus.monitoring.svc.cluster.local:9090"), "/"), cooldowns: map[string]int64{}, alerts: []AlertEvent{}}
	w.setPolicy(defaultWatchdogPolicy(), 0, sourceDefault)
	return w
}
func (w *watchdog) policySnapshot() WatchdogPolicy {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.policy.clone()
}
func (w *watchdog) setPolicy(p WatchdogPolicy, version int64, source string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	initialized := w.policy.Rules != nil
	now := time.Now().Unix()
	for id, r := range p.Rules {
		old, exists := w.policy.Rules[id]
		// Preserve evidence across routing, text, severity and timing edits.
		// Only a changed predicate or disabled source invalidates an unqualified hold.
		if exists {
			for key, state := range w.states {
				if !strings.HasPrefix(key, id+":") {
					continue
				}
				for cid := range state.Holds {
					var before, after *RuleCondition
					for i := range old.Conditions {
						if old.Conditions[i].ID == cid {
							before = &old.Conditions[i]
						}
					}
					for i := range r.Conditions {
						if r.Conditions[i].ID == cid {
							after = &r.Conditions[i]
						}
					}
					changed := before == nil || after == nil || before.Op != after.Op || before.Threshold != after.Threshold || before.Enabled != after.Enabled
					if changed {
						delete(state.Holds, cid)
						delete(state.Latched, cid)
					} else if (!p.Enabled || !r.Enabled || p.IgnoredNamespaces != w.policy.IgnoredNamespaces) && !state.Latched[cid] {
						delete(state.Holds, cid)
					}
				}
			}
		}
		c, ok := w.checks[id]
		if !ok {
			c = watchdogCheck{Key: id, RuleID: id, Status: "unavailable", LastStateChange: now, Message: "Waiting for first source sample", Readings: []WatchdogReading{}}
		}
		c.Name = r.Name
		c.Domain = r.Category
		c.Category = r.Category
		c.Unit = r.Unit
		c.SuggestedAction = r.SuggestedAction
		if !p.Enabled || !r.Enabled {
			c.Status = "disabled"
			c.Severity = ""
			c.Pending = false
			c.Message = "Disabled by policy"
			c.Readings = []WatchdogReading{}
		}
		w.checks[id] = c
	}
	w.policy = p.clone()
	w.version = version
	w.source = source
	if initialized {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

// Load/migrate configuration once. Backup checks read the current run state independently.
func (s *server) runWatchdog(ctx context.Context) {
	s.watchdog.mu.Lock()
	s.watchdog.initializing = true
	s.watchdog.mu.Unlock()
	if !s.initializeWatchdog(ctx) {
		return
	}
	s.watchdog.mu.Lock()
	s.watchdog.initializing = false
	s.watchdog.mu.Unlock()
	if s.st != nil {
		s.watchdog.stateStore = s.st
		loadCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if raw, version, _, err := s.st.load(loadCtx, "watchdog_state"); err == nil {
			if err = s.watchdog.restoreState(raw, version); err != nil {
				log.Printf("watchdog state restore failed: %v", err)
			}
		} else {
			log.Printf("watchdog state load failed: %v", err)
		}
		cancel()
	}
	s.watchdog.run(ctx)
}
func (w *watchdog) run(ctx context.Context) {
	ticker := time.NewTicker(watchdogInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		tickCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		p := w.policySnapshot()
		in := w.collectWithSummary(tickCtx, p)
		if ctx.Err() == nil {
			w.evaluate(tickCtx, time.Now().Unix(), p, in)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.wake:
		}
	}
}
func (w *watchdog) getJSON(ctx context.Context, path string, out any) error {
	_, err := w.getJSONWithHeaders(ctx, path, out)
	return err
}

func (w *watchdog) getJSONWithHeaders(ctx context.Context, path string, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.iotURL+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := w.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.Header, json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out)
}

var watchdogSensorNames = []string{"sensor_temp_c", "sensor_humidity_pct", "sensor_analog"}

func csvSet(raw string) map[string]bool {
	out := map[string]bool{}
	for _, v := range strings.Split(raw, ",") {
		out[strings.TrimSpace(v)] = true
	}
	return out
}
func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func number(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}
func text(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func (w *watchdog) collect(ctx context.Context, p WatchdogPolicy) watchdogInput {
	in := watchdogInput{Errors: map[string]string{}, Latest: map[string]int64{}, SensorValues: map[string]float64{}, SensorErrors: map[string]string{}, Workloads: map[string]deploymentList{}, NodeMetrics: map[string]nodeMetric{}}
	enabled := func(id string) bool { return p.Enabled && p.Rules[id].Enabled }
	stateRules := []string{"cudy_cellular_wan", "cudy_wired_wan", "cudy_band_ca", "cudy_bandwidth_hog", "cudy_collector_freshness", "cudy_quota", "unknown_device_joined", "known_device_presence"}
	need := false
	for _, id := range stateRules {
		need = need || enabled(id)
	}
	if need {
		var state map[string]any
		if err := w.getJSON(ctx, "/api/state", &state); err != nil {
			for _, id := range stateRules {
				if enabled(id) {
					in.Errors[id] = safeError(err)
				}
			}
		} else {
			in.State = object(state["cudy"])
		}
	}
	if enabled("cudy_quota") {
		var view struct {
			ActiveCycle *CudyCycle `json:"active_cycle"`
		}
		err := w.getJSON(ctx, cudyCyclesPath, &view)
		in.ActiveCycle = view.ActiveCycle
		if err == nil && in.ActiveCycle != nil {
			err = w.getJSON(ctx, "/api/cudy/usage?cycle_id="+url.QueryEscape(in.ActiveCycle.ID), &in.Usage)
		} else if err == nil {
			err = w.getJSON(ctx, "/api/cudy/config", &in.Plan)
			if err == nil {
				start, _ := watchdogCycleBounds(time.Now(), int(number(in.Plan["reset_day"])))
				err = w.getJSON(ctx, "/api/cudy/usage?days=1&since="+strconv.FormatInt(start, 10), &in.Usage)
			}
		}
		if err != nil {
			in.Errors["cudy_quota"] = safeError(err)
		} else {
			if err := w.getJSON(ctx, "/api/cudy/usage?days=1&since="+strconv.FormatInt(time.Now().Unix()-3600, 10), &in.RecentUsage); err != nil {
				in.Errors["quota_rate"] = safeError(err)
			}
		}
	}
	if enabled("cudy_reconnects") {
		var payload struct {
			Events  []map[string]any `json:"events"`
			Summary map[string]any   `json:"summary"`
		}
		if err := w.getJSON(ctx, "/api/cudy/events?since="+strconv.FormatInt(time.Now().Unix()-3600, 10)+"&kind=connectivity&limit=1000", &payload); err != nil {
			in.Errors["cudy_reconnects"] = safeError(err)
		} else {
			in.Events = payload.Events
			in.EventSummary = payload.Summary
		}
	}
	sensorRules := []string{"room_temperature", "room_humidity", "ambient_light", "sensor_streams_health"}
	need = false
	for _, id := range sensorRules {
		need = need || enabled(id)
	}
	if need || enabled("ingestor_rollup_lag") {
		w.collectRollupHealth(ctx, &in)
	}
	if enabled("node_ready") {
		if w.api == nil {
			in.Errors["node_ready"] = "Kubernetes reader unavailable"
		} else if err := w.api.Get(ctx, "/api/v1/nodes", &in.Nodes); err != nil {
			in.Errors["node_ready"] = safeError(err)
		}
	}
	if enabled("node_disk_usage") || enabled("node_memory_usage") {
		w.collectNodeMetrics(ctx, p, &in)
	}
	ignored := csvSet(p.IgnoredNamespaces)
	if enabled("cluster_workload_health") {
		if w.api == nil {
			in.Errors["cluster_workload_health"] = "Kubernetes reader unavailable"
		} else {
			for _, ns := range watchdogNamespaces() {
				if ignored[ns] {
					continue
				}
				for _, kind := range []string{"deployments", "statefulsets"} {
					var rows deploymentList
					if err := w.api.Get(ctx, "/apis/apps/v1/namespaces/"+ns+"/"+kind, &rows); err != nil {
						in.Errors["cluster_workload_health"] = safeError(err)
					} else {
						in.Workloads[ns+"/"+kind] = rows
					}
				}
			}
		}
	}
	if enabled("cassetto_sync_health") || enabled("cassetto_storage_budget") {
		in.Cassetto = w.cassetto.status(ctx)
	}
	if w.backups != nil && (enabled("cloud_backup_health") || enabled("cloud_backup_freshness")) {
		w.collectCloudBackup(ctx, &in)
	}
	database := databaseNamespace()
	if enabled("postgres_backup_health") && !ignored[database] {
		if w.api == nil {
			in.Errors["postgres_backup_health"] = "Kubernetes reader unavailable"
		} else if err := w.api.Get(ctx, "/apis/batch/v1/namespaces/"+database+"/jobs", &in.Jobs); err != nil {
			in.Errors["postgres_backup_health"] = safeError(err)
		}
	}
	return in
}

func (w *watchdog) collectRollupHealth(ctx context.Context, in *watchdogInput) {
	var health struct {
		OldestDirtyLag *int64 `json:"oldest_dirty_lag_sec"`
		DirtySeries    int    `json:"dirty_series_count"`
		Streams        map[string]struct {
			LastSeen *int64   `json:"last_seen"`
			Value    *float64 `json:"value"`
		} `json:"streams"`
	}
	if err := w.getJSON(ctx, "/api/internal/rollup-health", &health); err != nil {
		in.Errors["ingestor_rollup_lag"] = safeError(err)
		for _, name := range watchdogSensorNames {
			in.SensorErrors[name] = safeError(err)
		}
		return
	}
	in.RollupLag, in.DirtySeries = health.OldestDirtyLag, health.DirtySeries
	now := time.Now().Unix()
	for _, name := range watchdogSensorNames {
		stream := health.Streams[name]
		if stream.LastSeen == nil || *stream.LastSeen <= 0 || *stream.LastSeen > now+60 {
			in.SensorErrors[name] = "No valid sample timestamp from pi-mix"
			continue
		}
		if stream.Value == nil || !finite(*stream.Value) {
			in.SensorErrors[name] = "No valid sample value from pi-mix"
			continue
		}
		in.Latest[name] = *stream.LastSeen
		in.SensorValues[name] = *stream.Value
	}
}

func watchdogCycleBounds(now time.Time, day int) (int64, int64) {
	if day < 1 || day > 31 {
		day = 1
	}
	now = now.In(cudyLocation)
	boundary := func(year int, month time.Month) time.Time {
		first := time.Date(year, month, 1, 0, 0, 0, 0, cudyLocation)
		last := first.AddDate(0, 1, -1).Day()
		return time.Date(first.Year(), first.Month(), min(day, last), 0, 0, 0, 0, cudyLocation)
	}
	start := boundary(now.Year(), now.Month())
	if now.Before(start) {
		start = boundary(now.Year(), now.Month()-1)
	}
	next := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, cudyLocation)
	return start.Unix(), boundary(next.Year(), next.Month()).Unix()
}

func (w *watchdog) collectCloudBackup(ctx context.Context, in *watchdogInput) {
	var created *time.Time
	if k, ok := w.api.(*kubeClient); ok {
		doc, err := k.backupCredentials(ctx)
		if err != nil {
			for _, id := range []string{"cloud_backup_health", "cloud_backup_freshness"} {
				in.Errors[id] = "Kubernetes: " + safeError(err)
			}
			return
		}
		status := statusOf(doc)
		if !status.HasConfig || !status.HasPassword {
			in.BackupUnconfigured = true
			return
		}
		created = doc.Metadata.CreationTimestamp
	}
	c, err := w.backups.connect(ctx)
	if err == nil {
		// A missing Secret can produce the same message once per failed task.
		err = c.QueryRow(ctx, `SELECT coalesce(latest.status,'no completed runs'),
 concat_ws(' · ', (SELECT string_agg(target_id, ', ' ORDER BY seq) FROM backup_tasks
 WHERE run_id=latest.run_id AND status='failed' AND strpos(coalesce(latest.error_message,''),target_id)=0), nullif(latest.error_message,'')),
 s.enabled AND coalesce((SELECT max(finished_at) FROM backup_runs
 WHERE status='succeeded' AND mode<>'verify_only' AND remote_name=s.active_remote),
 $1::timestamptz, '-infinity') < now()-make_interval(hours=>s.freshness_hours)
 FROM backup_settings s LEFT JOIN LATERAL (
 SELECT run_id,status,error_message FROM backup_runs
 WHERE finished_at IS NOT NULL AND remote_name=s.active_remote AND mode<>'verify_only'
 AND NOT (started_at < coalesce($1::timestamptz,'-infinity')
 AND coalesce(error_message,'') ~ '^backup credentials missing(, backup credentials missing)*$')
 ORDER BY finished_at DESC, started_at DESC LIMIT 1
 ) latest ON true`, created).Scan(&in.BackupStatus, &in.BackupDiagnostic, &in.BackupStale)
		c.Close(ctx)
	}
	if err != nil {
		for _, id := range []string{"cloud_backup_health", "cloud_backup_freshness"} {
			in.Errors[id] = "Backup state unavailable"
		}
	}
}
