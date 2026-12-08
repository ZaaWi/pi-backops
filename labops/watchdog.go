package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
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
	ZRangeWithScores(context.Context, string, int64, int64) *redis.ZSliceCmd
	HGetAll(context.Context, string) *redis.MapStringStringCmd
}
type watchdog struct {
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
	cycleStore      runtimeStore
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
	State        map[string]any
	Usage        map[string]any
	Plan         map[string]any
	ActiveCycle  *CudyCycle
	Events       []map[string]any
	EventSummary map[string]any
	Reboots      []map[string]any
	Latest       map[string]int64
	SensorValues map[string]float64
	SensorErrors map[string]string
	NodeMetrics  map[string]nodeMetric
	RecentUsage  map[string]any
	Dirty        map[string]map[string]string
	Nodes        nodeList
	Workloads    map[string]deploymentList
	Jobs         backupJobList
	Errors       map[string]string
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
	w := &watchdog{api: api, rdb: rdb, http: &http.Client{Timeout: 5 * time.Second}, iotURL: strings.TrimRight(iotURL, "/"), started: time.Now().Unix(), instance: hex.EncodeToString(nonce[:]), wake: make(chan struct{}, 1), checks: map[string]watchdogCheck{}, states: map[string]*alarmState{}, history: map[string][]trendPoint{}, promURL: "http://kps-kube-prometheus-stack-prometheus.monitoring.svc.cluster.local:9090", cooldowns: map[string]int64{}, alerts: []AlertEvent{}}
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

// Load/migrate configuration once. Telemetry ticks never read PostgreSQL.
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

// Bounded, audited metric inventory: no SCAN/KEYS/SMEMBERS permissions needed.
func watchdogDirtyMetrics() []string {
	names := append([]string{}, watchdogSensorNames...)
	names = append(names, "sensor_weight_kg", "sensor_bits")
	for _, name := range strings.Fields("rssi rsrp rsrq sinr band ul_bandwidth dl_bandwidth connected pcid cell_id_num ca_count scc_count session_traffic_bytes current_bytes monthly_bytes total_bytes clients_count") {
		names = append(names, "sensor_cudy_"+name)
	}
	for _, iface := range []string{"wn001", "1", "lan", "cellular", "wlan24", "wlan5"} {
		for _, counter := range []string{"rx_bytes", "tx_bytes", "rx_pkts", "tx_pkts"} {
			names = append(names, "sensor_cudy_"+iface+"_"+counter)
			names = append(names, "sensor_cudy_if_"+iface+"_"+counter)
		}
	}
	return names
}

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
func firstNumber(m map[string]any, keys ...string) float64 {
	for _, key := range keys {
		if v, ok := m[key]; ok {
			return number(v)
		}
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
	in := watchdogInput{Errors: map[string]string{}, Latest: map[string]int64{}, SensorValues: map[string]float64{}, SensorErrors: map[string]string{}, Dirty: map[string]map[string]string{}, Workloads: map[string]deploymentList{}, NodeMetrics: map[string]nodeMetric{}}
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
		var err error
		if w.cycleStore != nil {
			var view cudyCycleView
			view, err = loadCudyCycles(ctx, w.cycleStore)
			in.ActiveCycle = view.ActiveCycle
			if err == nil && view.Version > 0 && view.ActiveCycle == nil {
				err = errors.New("No active billing cycle")
			}
		}
		var start int64
		if err == nil {
			if in.ActiveCycle != nil {
				start = in.ActiveCycle.StartTS
			} else {
				err = w.getJSON(ctx, "/api/cudy/config", &in.Plan)
				start, _ = watchdogCycleBounds(time.Now(), int(number(in.Plan["reset_day"])))
			}
		}
		if err == nil {
			if in.ActiveCycle.zeroRated() {
				var measured cudyCycleMeasurement
				measured, err = w.measureCudyNightUsage(ctx, start, time.Now().Unix(), in.ActiveCycle.NightWindow)
				in.Usage = measured.watchdogUsage()
			} else {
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
	if need {
		for _, name := range watchdogSensorNames {
			if w.rdb == nil {
				in.SensorErrors[name] = "Redis unavailable"
				continue
			}
			rows, err := w.rdb.ZRangeWithScores(ctx, "pi-mix:raw:"+name, -1, -1).Result()
			if err != nil {
				in.SensorErrors[name] = safeError(err)
				continue
			}
			if len(rows) == 0 {
				in.SensorErrors[name] = "No samples in Redis RAM"
				continue
			}
			row := rows[0]
			parts := strings.SplitN(text(row.Member), ":", 2)
			if len(parts) != 2 {
				in.SensorErrors[name] = "Malformed Redis sample"
				continue
			}
			v, err := strconv.ParseFloat(parts[1], 64)
			if err != nil || !finite(v) {
				in.SensorErrors[name] = "Invalid sensor value"
				continue
			}
			if row.Score <= 0 || row.Score > float64(time.Now().Unix()+60) {
				in.SensorErrors[name] = "Invalid sample timestamp"
				continue
			}
			in.Latest[name] = int64(row.Score)
			in.SensorValues[name] = v
		}
	}
	if enabled("ingestor_rollup_lag") {
		if w.rdb == nil {
			in.Errors["ingestor_rollup_lag"] = "Redis unavailable"
		} else {
			for _, name := range watchdogDirtyMetrics() {
				fields, err := w.rdb.HGetAll(ctx, "pi-mix:dirty:"+name).Result()
				if err != nil {
					in.Errors["ingestor_rollup_lag"] = safeError(err)
					break
				}
				in.Dirty[name] = fields
			}
		}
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
			for _, ns := range overviewNamespaces {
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
	if enabled("postgres_backup_health") && !ignored["database"] {
		if w.api == nil {
			in.Errors["postgres_backup_health"] = "Kubernetes reader unavailable"
		} else if err := w.api.Get(ctx, "/apis/batch/v1/namespaces/database/jobs", &in.Jobs); err != nil {
			in.Errors["postgres_backup_health"] = safeError(err)
		}
	}
	return in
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
