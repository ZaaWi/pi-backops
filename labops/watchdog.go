package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const watchdogInterval = 30 * time.Second

type AlertEvent struct {
	ID        string `json:"id"`
	RuleID    string `json:"rule_id"`
	Key       string `json:"key"`
	Domain    string `json:"domain"`
	Severity  string `json:"severity"`
	Subject   string `json:"subject"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}
type watchdogCheck struct {
	Key             string   `json:"key"`
	RuleID          string   `json:"rule_id"`
	Domain          string   `json:"domain"`
	Name            string   `json:"name"`
	Severity        string   `json:"severity"`
	Status          string   `json:"status"`
	MeasuredValue   *float64 `json:"measured_value"`
	Message         string   `json:"message"`
	Pending         bool     `json:"pending"`
	Since           int64    `json:"since,omitempty"`
	LastStateChange int64    `json:"last_state_change"`
	UpdatedAt       int64    `json:"updated_at"`
}
type watchdogRedis interface {
	Get(context.Context, string) *redis.StringCmd
	SetNX(context.Context, string, interface{}, time.Duration) *redis.BoolCmd
	ZRangeWithScores(context.Context, string, int64, int64) *redis.ZSliceCmd
	HGetAll(context.Context, string) *redis.MapStringStringCmd
}
type watchdog struct {
	mu              sync.Mutex
	policy          WatchdogPolicy
	version         int64
	source          string
	alerts          []AlertEvent
	checks          map[string]watchdogCheck
	since           map[string]int64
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
	Events       []map[string]any
	EventSummary map[string]any
	Reboots      []map[string]any
	Latest       map[string]int64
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
	w := &watchdog{api: api, rdb: rdb, http: &http.Client{Timeout: 5 * time.Second}, iotURL: strings.TrimRight(iotURL, "/"), started: time.Now().Unix(), instance: hex.EncodeToString(nonce[:]), wake: make(chan struct{}, 1), checks: map[string]watchdogCheck{}, since: map[string]int64{}, cooldowns: map[string]int64{}, alerts: []AlertEvent{}}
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
		if !exists || old.Enabled != r.Enabled || old.Threshold != r.Threshold || p.Enabled != w.policy.Enabled || (r.Category == "cluster" && p.IgnoredNamespaces != w.policy.IgnoredNamespaces) {
			if id == "cudy_reconnects" {
				w.reconnectSeeded = false
				w.reconnects = nil
			}
			for key := range w.since {
				if key == id || strings.HasPrefix(key, id+":") {
					delete(w.since, key)
				}
			}
			check := watchdogCheck{Key: id, RuleID: id, Domain: r.Category, Name: r.Name, Severity: r.Severity, Status: "healthy", Message: "Waiting for a sample under the saved policy", LastStateChange: now, UpdatedAt: now}
			if !p.Enabled || !r.Enabled {
				check.Status = "disabled"
				check.Message = "Disabled by policy"
			}
			w.checks[id] = check
		} else {
			check := w.checks[id]
			check.Severity = r.Severity
			check.Name = r.Name
			w.checks[id] = check
		}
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
	s.watchdogControlMu.Lock()
	if s.st != nil {
		loadCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		raw, version, source, err := s.st.load(loadCtx, "watchdog")
		if err == nil {
			p, migrate, parseErr := migrateWatchdogPolicy(raw)
			if parseErr == nil {
				if migrate && s.mutations {
					next, _ := json.Marshal(p)
					var before map[string]any
					_ = json.Unmarshal(raw, &before)
					entries := diffDocs(before, policyDoc(p))
					if saveErr := s.st.saveWithAudit(loadCtx, "watchdog", next, version+1, "system", "Migrate Watchdog policy to schema 2", entries); saveErr == nil {
						version++
						source = sourceRedis
					} else {
						log.Printf("watchdog policy migration persistence failed: %v", saveErr)
					}
				}
				s.watchdog.setPolicy(p, version, source)
			} else {
				log.Printf("watchdog stored policy invalid: %v", parseErr)
			}
		} else {
			log.Printf("watchdog config load failed: %v", err)
		}
		cancel()
	}
	s.watchdogControlMu.Unlock()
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
		in := w.collect(tickCtx, p)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.iotURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := w.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out)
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
	in := watchdogInput{Errors: map[string]string{}, Latest: map[string]int64{}, Dirty: map[string]map[string]string{}, Workloads: map[string]deploymentList{}}
	enabled := func(id string) bool { return p.Enabled && p.Rules[id].Enabled }
	stateRules := []string{"cudy_cellular_wan", "cudy_wired_wan", "cudy_band_ca", "cudy_bandwidth_hog", "cudy_collector_stale"}
	needState := false
	for _, id := range stateRules {
		needState = needState || enabled(id)
	}
	if needState {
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
	if enabled("cudy_quota_warn") || enabled("cudy_quota_crit") {
		err := w.getJSON(ctx, "/api/cudy/config", &in.Plan)
		if err == nil {
			start, _ := watchdogCycleBounds(time.Now().UTC(), int(number(in.Plan["reset_day"])))
			err = w.getJSON(ctx, "/api/cudy/usage?days=1&since="+strconv.FormatInt(start, 10), &in.Usage)
		}
		if err != nil {
			in.Errors["cudy_quota_warn"] = safeError(err)
			in.Errors["cudy_quota_crit"] = safeError(err)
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
	if enabled("cudy_router_reboot") {
		var payload struct {
			Events []map[string]any `json:"events"`
		}
		if err := w.getJSON(ctx, "/api/cudy/events?since="+strconv.FormatInt(w.started, 10)+"&kind=reboot&limit=100", &payload); err != nil {
			in.Errors["cudy_router_reboot"] = safeError(err)
		} else {
			in.Reboots = payload.Events
		}
	}
	for _, id := range []string{"sensor_stream_stale", "ingestor_rollup_lag"} {
		if enabled(id) && w.rdb == nil {
			in.Errors[id] = "Redis reader unavailable"
		}
	}
	if enabled("sensor_stream_stale") && w.rdb != nil {
		for _, name := range watchdogSensorNames {
			rows, err := w.rdb.ZRangeWithScores(ctx, "pi-mix:raw:"+name, -1, -1).Result()
			if err != nil {
				in.Errors["sensor_stream_stale"] = safeError(err)
			} else if len(rows) > 0 {
				in.Latest[name] = int64(rows[0].Score)
			}
		}
	}
	if enabled("ingestor_rollup_lag") && w.rdb != nil {
		for _, name := range watchdogDirtyMetrics() {
			fields, err := w.rdb.HGetAll(ctx, "pi-mix:dirty:"+name).Result()
			if err != nil {
				in.Errors["ingestor_rollup_lag"] = safeError(err)
				break
			}
			in.Dirty[name] = fields
		}
	}
	for _, id := range []string{"cluster_node_health", "cluster_workload_health", "postgres_backup_health"} {
		if enabled(id) && w.api == nil {
			in.Errors[id] = "Kubernetes reader unavailable"
		}
	}
	if enabled("cluster_node_health") && w.api != nil {
		if err := w.api.Get(ctx, "/api/v1/nodes", &in.Nodes); err != nil {
			in.Errors["cluster_node_health"] = safeError(err)
		}
	}
	ignored := csvSet(p.IgnoredNamespaces)
	if enabled("cluster_workload_health") && w.api != nil {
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
	if enabled("postgres_backup_health") && w.api != nil && !ignored["database"] {
		if err := w.api.Get(ctx, "/apis/batch/v1/namespaces/database/jobs", &in.Jobs); err != nil {
			in.Errors["postgres_backup_health"] = safeError(err)
		}
	}
	return in
}

func watchdogCycleBounds(now time.Time, day int) (int64, int64) {
	if day < 1 || day > 31 {
		day = 1
	}
	boundary := func(year int, month time.Month) time.Time {
		first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
		last := first.AddDate(0, 1, -1).Day()
		return time.Date(first.Year(), first.Month(), min(day, last), 0, 0, 0, 0, time.UTC)
	}
	start := boundary(now.Year(), now.Month())
	if now.Before(start) {
		start = boundary(now.Year(), now.Month()-1)
	}
	next := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	return start.Unix(), boundary(next.Year(), next.Month()).Unix()
}

type ruleSample struct {
	entity  string
	value   float64
	bad     bool
	message string
}

func sample(value float64, bad bool, message string) []ruleSample {
	return []ruleSample{{value: value, bad: bad, message: message}}
}

// ruleSamples adapts the actual Pi API schema. Policy carries every alarm
// threshold and timing value; source failures are surfaced rather than hidden.
func (w *watchdog) ruleSamples(now int64, p WatchdogPolicy, r WatchdogRuleConfig, in watchdogInput) ([]ruleSample, error) {
	if message := in.Errors[r.ID]; message != "" {
		return nil, fmt.Errorf("%s", message)
	}
	freshArea := func(name string) (map[string]any, error) {
		area := object(in.State[name])
		ts := int64(number(area["ts"]))
		if area == nil || ts == 0 || now-ts > int64(p.Rules["cudy_collector_stale"].Threshold) {
			return nil, fmt.Errorf("fresh %s telemetry unavailable", name)
		}
		return area, nil
	}
	switch r.ID {
	case "cudy_cellular_wan", "cudy_wired_wan":
		area := "cellular"
		if r.ID == "cudy_wired_wan" {
			area = "wan"
		}
		values, err := freshArea(area)
		if err != nil {
			return nil, err
		}
		up, ok := values["connected"].(bool)
		if !ok {
			return nil, fmt.Errorf("%s connection state unavailable", area)
		}
		value := 0.0
		if up {
			value = 1
		}
		return sample(value, value <= r.Threshold, fmt.Sprintf("%s connected=%t", area, up)), nil
	case "cudy_band_ca":
		values, err := freshArea("cellular")
		if err != nil {
			return nil, err
		}
		band := number(values["band"])
		if band == 0 {
			n := regexp.MustCompile(`[0-9]+`).FindString(text(values["band"]))
			band, _ = strconv.ParseFloat(n, 64)
		}
		if band == 0 {
			return nil, fmt.Errorf("LTE band unavailable")
		}
		ca := number(values["ca_count"]) > 1 || number(values["scc_count"]) > 0 || values["ca_active"] == true
		return sample(band, band != r.Threshold || !ca, fmt.Sprintf("LTE band %.0f (target %.0f); CA active=%t", band, r.Threshold, ca)), nil
	case "cudy_bandwidth_hog":
		values, err := freshArea("clients")
		if err != nil {
			return nil, err
		}
		entries, ok := values["clients"].([]any)
		if !ok {
			return nil, fmt.Errorf("client list unavailable")
		}
		out := []ruleSample{}
		for _, entry := range entries {
			client := object(entry)
			mac := text(client["mac"])
			if mac == "" {
				continue
			}
			value := (number(client["up_kbps"]) + number(client["down_kbps"])) / 1000
			out = append(out, ruleSample{mac, value, value > r.Threshold, fmt.Sprintf("Client %s: %.1f Mbps combined", mac, value)})
		}
		if len(out) == 0 {
			return sample(0, false, "No active client traffic"), nil
		}
		return out, nil
	case "cudy_quota_warn", "cudy_quota_crit":
		capBytes := number(in.Plan["plan_cap_bytes"])
		if capBytes <= 0 {
			return nil, fmt.Errorf("plan capacity is not configured")
		}
		cycle := object(in.Usage["cycle"])
		used := 0.0
		description := ""
		if cycle["available"] == true {
			delta, ok := cycle["delta_bytes"]
			if !ok {
				return nil, fmt.Errorf("cycle delta_bytes unavailable")
			}
			used = number(delta)
			description = fmt.Sprintf("observed since %s", time.Unix(int64(number(cycle["start_ts"])), 0).UTC().Format("2006-01-02"))
		} else {
			config := object(in.Usage["config"])
			usage := object(in.Usage["usage"])
			if config["monthly_stats_enabled"] != true || int(number(config["start_date"])) != int(number(in.Plan["reset_day"])) {
				return nil, fmt.Errorf("billing-cycle history unavailable")
			}
			var ok bool
			var raw any
			raw, ok = config["monthly_used_bytes"]
			if !ok {
				raw, ok = usage["monthly_bytes"]
			}
			if !ok {
				return nil, fmt.Errorf("monthly usage unavailable")
			}
			used = number(raw)
			description = "router monthly counter"
		}
		pct := used / capBytes * 100
		return sample(pct, pct >= r.Threshold, fmt.Sprintf("Cycle usage %.2f%%: %.2f / %.2f GiB (%s)", pct, used/(1<<30), capBytes/(1<<30), description)), nil
	case "cudy_reconnects":
		count := 0.0
		if in.Events != nil {
			seen := map[string]bool{}
			for _, event := range in.Events {
				ts := int64(number(event["ts"]))
				if text(event["kind"]) != "connectivity" || text(event["state"]) != "up" || ts < now-3600 || ts > now {
					continue
				}
				id := text(event["id"])
				if id == "" {
					id = fmt.Sprint(ts)
				}
				if !seen[id] {
					seen[id] = true
					count++
				}
			}
		} else if raw, ok := in.EventSummary["reconnects_24h"]; ok {
			value := int64(number(raw))
			if w.reconnectSeeded && value > w.lastReconnect {
				w.reconnects = append(w.reconnects, reconnectDelta{now, value - w.lastReconnect})
			}
			w.lastReconnect = value
			w.reconnectSeeded = true
			kept := w.reconnects[:0]
			for _, v := range w.reconnects {
				if v.ts >= now-3600 {
					kept = append(kept, v)
					count += float64(v.count)
				}
			}
			w.reconnects = kept
		} else {
			return nil, fmt.Errorf("connectivity events/summary unavailable")
		}
		return sample(count, count >= r.Threshold, fmt.Sprintf("%.0f reconnects in the last hour", count)), nil
	case "cudy_collector_stale":
		latest := int64(0)
		for _, area := range in.State {
			latest = max(latest, int64(number(object(area)["ts"])))
		}
		value := float64(max(int64(0), now-latest))
		return sample(value, value > r.Threshold, fmt.Sprintf("Newest router sample age %.0fs", value)), nil
	case "cudy_router_reboot":
		count := 0.0
		for _, event := range in.Reboots {
			ts := int64(number(event["ts"]))
			if text(event["kind"]) == "reboot" && ts >= w.started && ts <= now && now-ts <= 300 {
				count++
			}
		}
		return sample(count, count > r.Threshold, fmt.Sprintf("%.0f recent router reboot events", count)), nil
	case "sensor_stream_stale":
		out := []ruleSample{}
		for _, name := range watchdogSensorNames {
			age := float64(max(int64(0), now-in.Latest[name]))
			out = append(out, ruleSample{name, age, age > r.Threshold, fmt.Sprintf("%s latest sample age %.0fs", name, age)})
		}
		return out, nil
	case "ingestor_rollup_lag":
		oldest := now
		metric := "none"
		for name, fields := range in.Dirty {
			for field := range fields {
				ts, err := strconv.ParseInt(field, 10, 64)
				if err == nil && ts > 0 && ts < oldest {
					oldest = ts
					metric = name
				}
			}
		}
		age := float64(now - oldest)
		return sample(age, age > r.Threshold, fmt.Sprintf("Oldest dirty hour: %s, age %.0fs", metric, age)), nil
	case "cluster_node_health":
		if len(in.Nodes.Items) == 0 {
			return nil, fmt.Errorf("node inventory unavailable")
		}
		bad := []string{}
		for _, node := range in.Nodes.Items {
			ready := false
			pressure := false
			for _, c := range node.Status.Conditions {
				if c.Type == "Ready" {
					ready = c.Status == "True"
				}
				if (c.Type == "MemoryPressure" || c.Type == "DiskPressure") && c.Status == "True" {
					pressure = true
				}
			}
			if !ready || pressure {
				bad = append(bad, node.Metadata.Name)
			}
		}
		sort.Strings(bad)
		return sample(float64(len(bad)), float64(len(bad)) > r.Threshold, fmt.Sprintf("%d unhealthy nodes: %s", len(bad), strings.Join(bad, ", "))), nil
	case "cluster_workload_health":
		count := 0
		names := []string{}
		ignored := csvSet(p.IgnoredNamespaces)
		for group, items := range in.Workloads {
			parts := strings.SplitN(group, "/", 2)
			if len(parts) != 2 || ignored[parts[0]] {
				continue
			}
			for _, d := range items.Items {
				desired := 1
				if d.Spec.Replicas != nil {
					desired = *d.Spec.Replicas
				}
				available := d.Status.AvailableReplicas
				if parts[1] == "statefulsets" {
					available = d.Status.ReadyReplicas
				}
				if missing := desired - available; missing > 0 {
					count += missing
					names = append(names, group+"/"+d.Metadata.Name)
				}
			}
		}
		sort.Strings(names)
		return sample(float64(count), float64(count) > r.Threshold, fmt.Sprintf("%d unavailable replicas: %s", count, strings.Join(names, ", "))), nil
	case "postgres_backup_health":
		if csvSet(p.IgnoredNamespaces)["database"] {
			return sample(0, false, "Database namespace excluded by policy"), nil
		}
		latest := -1
		for i, job := range in.Jobs.Items {
			owned := false
			for _, owner := range job.Metadata.OwnerReferences {
				if owner.Kind == "CronJob" && owner.Name == "postgres-backup" {
					owned = true
				}
			}
			terminal := false
			for _, c := range job.Status.Conditions {
				if (c.Type == "Complete" || c.Type == "Failed") && c.Status == "True" {
					terminal = true
				}
			}
			if owned && terminal && (latest < 0 || job.Metadata.CreationTimestamp.After(in.Jobs.Items[latest].Metadata.CreationTimestamp)) {
				latest = i
			}
		}
		if latest < 0 {
			return nil, fmt.Errorf("no terminal postgres-backup job found")
		}
		job := in.Jobs.Items[latest]
		value := 0.0
		for _, c := range job.Status.Conditions {
			if c.Type == "Failed" && c.Status == "True" {
				value = 1
			}
		}
		return sample(value, value > r.Threshold, fmt.Sprintf("Latest backup %s: failed=%t", job.Metadata.Name, value > 0)), nil
	}
	return nil, fmt.Errorf("unimplemented rule %s", r.ID)
}

func (w *watchdog) evaluate(ctx context.Context, now int64, p WatchdogPolicy, in watchdogInput) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !reflect.DeepEqual(w.policy, p) {
		return
	}
	activeTimers := map[string]bool{}
	for _, id := range watchdogRuleOrder {
		r := p.Rules[id]
		old := w.checks[id]
		c := watchdogCheck{Key: id, RuleID: id, Domain: r.Category, Name: r.Name, Severity: r.Severity, Status: "healthy", LastStateChange: now, UpdatedAt: now}
		if !p.Enabled || !r.Enabled {
			c.Status = "disabled"
			c.Message = "Disabled by policy"
		} else {
			samples, err := w.ruleSamples(now, p, r, in)
			if err != nil {
				c.Status = "unknown"
				c.Message = err.Error()
			} else {
				worst := -1.0
				for _, s := range samples {
					if math.IsNaN(s.value) || math.IsInf(s.value, 0) {
						c.Status = "unknown"
						c.Message = "Invalid measured value"
						continue
					}
					if s.value > worst {
						worst = s.value
						c.MeasuredValue = floatPtr(s.value)
						c.Message = s.message
					}
					key := id
					if s.entity != "" {
						key += ":" + s.entity
					}
					if !s.bad {
						continue
					}
					activeTimers[key] = true
					since, exists := w.since[key]
					if !exists {
						since = now
						w.since[key] = now
					}
					if c.Since == 0 || since < c.Since {
						c.Since = since
					}
					if now-since >= int64(r.DurationSec) {
						c.Status = "firing"
						c.Message = s.message
						w.emit(ctx, now, r, key, s.message)
					} else {
						c.Pending = true
					}
				}
			}
		}
		if old.Status == c.Status && old.LastStateChange > 0 {
			c.LastStateChange = old.LastStateChange
		}
		w.checks[id] = c
	}
	for key := range w.since {
		if !activeTimers[key] {
			delete(w.since, key)
		}
	}
	for key, expiry := range w.cooldowns {
		if expiry <= now {
			delete(w.cooldowns, key)
		}
	}
}
func (w *watchdog) emit(ctx context.Context, now int64, r WatchdogRuleConfig, key, message string) {
	if w.cooldowns[key] > now {
		return
	}
	expiry := now + int64(r.CooldownSec)
	if r.CooldownSec > 0 && w.rdb != nil {
		digest := sha256.Sum256([]byte(key))
		redisKey := "pi-mix:watchdog:cooldown:" + hex.EncodeToString(digest[:])
		claimed, err := w.rdb.SetNX(ctx, redisKey, expiry, time.Duration(r.CooldownSec)*time.Second).Result()
		if err == nil && !claimed {
			if saved, err := w.rdb.Get(ctx, redisKey).Int64(); err == nil && saved > now {
				expiry = saved
			}
			w.cooldowns[key] = expiry
			return
		}
	}
	if r.CooldownSec > 0 {
		w.cooldowns[key] = expiry
	}
	w.appendAlert(now, r.ID, key, r.Category, r.Severity, r.Name, message)
}
func (w *watchdog) appendAlert(now int64, ruleID, key, domain, severity, subject, message string) AlertEvent {
	w.sequence++
	event := AlertEvent{ID: fmt.Sprintf("%d-%s-%d", now, w.instance, w.sequence), RuleID: ruleID, Key: key, Domain: domain, Severity: severity, Subject: subject, Message: message, Timestamp: now}
	w.alerts = append(w.alerts, event)
	if len(w.alerts) > 100 {
		w.alerts = append([]AlertEvent{}, w.alerts[len(w.alerts)-100:]...)
	}
	return event
}
