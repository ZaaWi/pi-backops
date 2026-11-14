package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const watchdogInterval = 30 * time.Second

func watchdogScope() scopeDefinition {
	boolField := func(name, label string) FieldSpec {
		return FieldSpec{Name: name, Label: label, Type: FieldBool, Default: true}
	}
	numberField := func(name, label string, value, min, max float64) FieldSpec {
		return FieldSpec{Name: name, Label: label, Type: FieldNumber, Default: value, Min: floatPtr(min), Max: floatPtr(max), Required: true}
	}
	fields := []FieldSpec{
		boolField("enabled", "Enable Watchdog"),
		{Name: "recipients", Label: "Signal recipients", Type: FieldText, Default: "self", Help: "self = active account; all = account and authorized senders; or an explicit comma-separated E.164/UUID list."},
		numberField("muted_until", "Mute until (Unix seconds)", 0, 0, 253402300799),
		boolField("cudy_enabled", "Check Cudy router"), boolField("sensors_enabled", "Check sensors and ingestion"), boolField("cluster_enabled", "Check cluster workloads"),
		numberField("band_target", "Target LTE band", 7, 1, 256), numberField("hog_mbps", "Client throughput threshold (Mbps)", 30, 0.1, 100000),
		numberField("quota_warn_pct", "Quota warning (%)", 80, 1, 100), numberField("quota_crit_pct", "Quota critical (%)", 95, 1, 100),
		numberField("sensor_stale_sec", "Sensor staleness (seconds)", 600, 30, 86400),
		{Name: "ignored_namespaces", Label: "Ignored namespaces", Type: FieldText, Default: "mq-why,storage-system", Help: "Comma-separated namespaces to exclude from workload checks."},
	}
	fields[7].Step = floatPtr(0.1)
	return scopeDefinition{Name: "watchdog", Title: "Watchdog", Help: "Router, sensor ingestion and cluster health checks with shared Signal delivery and mute controls.", Section: "watchdog", ApplyMode: "hot-reload", Fields: fields,
		DefaultDoc: func() map[string]any {
			doc := map[string]any{}
			for _, f := range fields {
				doc[f.Name] = f.Default
			}
			return doc
		}, Validate: validateWatchdogDoc}
}

var signalRecipientRE = regexp.MustCompile(`^(\+[1-9][0-9]{7,14}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)
var namespaceRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func validateWatchdogDoc(doc map[string]any) error {
	if doc == nil {
		return fmt.Errorf("empty document")
	}
	d := watchdogScopeDefaults()
	for key, value := range doc {
		if _, ok := d[key]; !ok {
			return fmt.Errorf("unknown watchdog field %s", key)
		}
		d[key] = value
	}
	for _, key := range []string{"enabled", "cudy_enabled", "sensors_enabled", "cluster_enabled"} {
		if _, ok := d[key].(bool); !ok {
			return fmt.Errorf("%s must be true or false", key)
		}
	}
	for _, r := range []struct {
		key      string
		min, max float64
	}{{"muted_until", 0, 253402300799}, {"band_target", 1, 256}, {"quota_warn_pct", 1, 100}, {"quota_crit_pct", 1, 100}, {"sensor_stale_sec", 30, 86400}, {"hog_mbps", 0.1, 100000}} {
		n, ok := d[r.key].(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < r.min || n > r.max || (r.key != "hog_mbps" && math.Trunc(n) != n) {
			return fmt.Errorf("invalid %s", r.key)
		}
	}
	if d["quota_warn_pct"].(float64) >= d["quota_crit_pct"].(float64) {
		return fmt.Errorf("quota_warn_pct must be below quota_crit_pct")
	}
	recipients, ok := d["recipients"].(string)
	if !ok || len(recipients) > 4096 {
		return fmt.Errorf("invalid recipients")
	}
	if recipients != "self" && recipients != "all" {
		for _, v := range strings.Split(recipients, ",") {
			if !signalRecipientRE.MatchString(strings.TrimSpace(v)) {
				return fmt.Errorf("recipients must be self, all or an E.164/UUID CSV")
			}
		}
	}
	ignored, ok := d["ignored_namespaces"].(string)
	if !ok || len(ignored) > 4096 {
		return fmt.Errorf("invalid ignored_namespaces")
	}
	if ignored != "" {
		for _, ns := range strings.Split(ignored, ",") {
			if !namespaceRE.MatchString(strings.TrimSpace(ns)) {
				return fmt.Errorf("invalid ignored namespace")
			}
		}
	}
	return nil
}

// Separate defaults avoid recursion between catalog construction and validation.
func watchdogScopeDefaults() map[string]any { return watchdogScope().DefaultDoc() }

type watchdogConfig struct {
	Enabled           bool    `json:"enabled"`
	Recipients        string  `json:"recipients"`
	MutedUntil        int64   `json:"muted_until"`
	CudyEnabled       bool    `json:"cudy_enabled"`
	SensorsEnabled    bool    `json:"sensors_enabled"`
	ClusterEnabled    bool    `json:"cluster_enabled"`
	BandTarget        int     `json:"band_target"`
	HogMbps           float64 `json:"hog_mbps"`
	QuotaWarnPct      int     `json:"quota_warn_pct"`
	QuotaCritPct      int     `json:"quota_crit_pct"`
	SensorStaleSec    int     `json:"sensor_stale_sec"`
	IgnoredNamespaces string  `json:"ignored_namespaces"`
}

type watchdogAlert struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Domain    string `json:"domain"`
	Severity  string `json:"severity"`
	Subject   string `json:"subject"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

type watchdogCheck struct {
	Key       string `json:"key"`
	Domain    string `json:"domain"`
	Status    string `json:"status"` // healthy, pending, firing, unknown, disabled
	Message   string `json:"message"`
	Since     int64  `json:"since,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

type watchdogRedis interface {
	Get(context.Context, string) *redis.StringCmd
	SetNX(context.Context, string, interface{}, time.Duration) *redis.BoolCmd
	ZRangeWithScores(context.Context, string, int64, int64) *redis.ZSliceCmd
	HGetAll(context.Context, string) *redis.MapStringStringCmd
}

type watchdog struct {
	mu              sync.Mutex
	config          watchdogConfig
	alerts          []watchdogAlert
	checks          map[string]watchdogCheck
	since           map[string]int64
	cooldowns       map[string]int64
	reconnects      []reconnectDelta
	lastReconnect   int64
	reconnectSeeded bool
	started         int64
	sequence        uint64
	api             kubeReader
	rdb             watchdogRedis
	http            *http.Client
	iotURL          string
}

type reconnectDelta struct{ ts, count int64 }
type watchdogInput struct {
	State     map[string]any
	Usage     map[string]any
	Events    []map[string]any
	Latest    map[string]int64
	Dirty     map[string]map[string]string
	Nodes     nodeList
	Workloads map[string]deploymentList
	Jobs      backupJobList
	Errors    map[string]string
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
	w := &watchdog{api: api, rdb: rdb, http: &http.Client{Timeout: 5 * time.Second}, iotURL: strings.TrimRight(iotURL, "/"), started: time.Now().Unix(), alerts: []watchdogAlert{}, checks: map[string]watchdogCheck{}, since: map[string]int64{}, cooldowns: map[string]int64{}}
	w.setConfig(watchdogScopeDefaults())
	return w
}

func (w *watchdog) setConfig(doc map[string]any) {
	d := watchdogScope().normalizeDoc(doc)
	raw, _ := json.Marshal(d)
	var cfg watchdogConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Printf("watchdog config decode failed: %v", err)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// Delivery-only changes must preserve observations and reconnect history.
	previous := w.config
	previous.Recipients, previous.MutedUntil = cfg.Recipients, cfg.MutedUntil
	if previous != cfg {
		w.since = map[string]int64{}
		w.checks = map[string]watchdogCheck{}
		w.reconnects = nil
		w.reconnectSeeded = false
	}
	w.config = cfg
}

func (w *watchdog) configSnapshot() watchdogConfig { w.mu.Lock(); defer w.mu.Unlock(); return w.config }

// Configuration is hydrated once. Every subsequent operator write hot-applies
// the in-memory config; telemetry ticks never enter the PostgreSQL store.
func (s *server) runWatchdog(ctx context.Context) {
	s.watchdogControlMu.Lock()
	if s.st != nil {
		loadCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		raw, _, _, err := s.st.load(loadCtx, "watchdog")
		cancel()
		if err == nil && len(raw) > 0 {
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil && validateWatchdogDoc(doc) == nil {
				s.watchdog.setConfig(doc)
			}
		}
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
		cfg := w.configSnapshot()
		input := w.collect(tickCtx, cfg)
		if ctx.Err() == nil {
			w.evaluate(tickCtx, time.Now().Unix(), cfg, input)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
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

func (w *watchdog) collect(ctx context.Context, cfg watchdogConfig) watchdogInput {
	in := watchdogInput{Errors: map[string]string{}, Latest: map[string]int64{}, Dirty: map[string]map[string]string{}, Workloads: map[string]deploymentList{}}
	if !cfg.Enabled {
		return in
	}
	if cfg.CudyEnabled {
		var state map[string]any
		if err := w.getJSON(ctx, "/api/state", &state); err != nil {
			in.Errors["cudy"] = safeError(err)
		} else {
			in.State = object(state["cudy"])
		}
		if err := w.getJSON(ctx, "/api/cudy/usage", &in.Usage); err != nil {
			in.Errors["cudy.quota"] = safeError(err)
		}
		var events struct {
			Events []map[string]any `json:"events"`
		}
		if err := w.getJSON(ctx, "/api/cudy/events?since="+strconv.FormatInt(w.started-300, 10)+"&limit=100", &events); err != nil {
			in.Errors["cudy.events"] = safeError(err)
		} else {
			in.Events = events.Events
		}
	}
	if cfg.SensorsEnabled {
		if w.rdb == nil {
			in.Errors["sensors"] = "Redis reader unavailable"
		} else {
			for _, sensor := range watchdogSensorNames {
				samples, err := w.rdb.ZRangeWithScores(ctx, "pi-mix:raw:"+sensor, -1, -1).Result()
				if err != nil {
					in.Errors["sensors."+sensor] = safeError(err)
				} else if len(samples) > 0 {
					in.Latest[sensor] = int64(samples[0].Score)
				}
			}
			for _, metric := range watchdogDirtyMetrics() {
				fields, err := w.rdb.HGetAll(ctx, "pi-mix:dirty:"+metric).Result()
				if err != nil {
					in.Errors["sensors.dirty"] = safeError(err)
					break
				}
				in.Dirty[metric] = fields
			}
		}
	}
	if cfg.ClusterEnabled {
		if w.api == nil {
			in.Errors["cluster"] = "Kubernetes reader unavailable"
			return in
		}
		if err := w.api.Get(ctx, "/api/v1/nodes", &in.Nodes); err != nil {
			in.Errors["cluster.nodes"] = safeError(err)
		}
		ignored := csvSet(cfg.IgnoredNamespaces)
		for _, ns := range overviewNamespaces {
			if ignored[ns] {
				continue
			}
			for _, kind := range []string{"deployments", "statefulsets"} {
				key := ns + "/" + kind
				var items deploymentList
				if err := w.api.Get(ctx, "/apis/apps/v1/namespaces/"+ns+"/"+kind, &items); err != nil {
					in.Errors["cluster."+key] = safeError(err)
				} else {
					in.Workloads[key] = items
				}
			}
		}
		if !ignored["database"] {
			if err := w.api.Get(ctx, "/apis/batch/v1/namespaces/database/jobs", &in.Jobs); err != nil {
				in.Errors["cluster.backup"] = safeError(err)
			}
		}
	}
	return in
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

func (w *watchdog) unknown(key, domain, message string, now int64) {
	delete(w.since, key)
	w.checks[key] = watchdogCheck{Key: key, Domain: domain, Status: "unknown", Message: message, UpdatedAt: now}
}

func (w *watchdog) observe(ctx context.Context, now int64, key, domain, severity, message string, bad bool, after, cooldown int64) {
	check := watchdogCheck{Key: key, Domain: domain, Status: "healthy", Message: message, UpdatedAt: now}
	if !bad {
		delete(w.since, key)
		w.checks[key] = check
		return
	}
	since, ok := w.since[key]
	if !ok {
		since = now
		w.since[key] = now
	}
	check.Since = since
	check.Status = "pending"
	if now-since >= after {
		check.Status = "firing"
		w.emit(ctx, now, key, domain, severity, message, cooldown)
	}
	w.checks[key] = check
}

func (w *watchdog) emit(ctx context.Context, now int64, key, domain, severity, message string, cooldown int64) {
	if w.cooldowns[key] > now {
		return
	}
	expiry := now + cooldown
	if w.rdb != nil {
		digest := sha256.Sum256([]byte(key))
		redisKey := "pi-mix:watchdog:cooldown:" + hex.EncodeToString(digest[:])
		claimed, err := w.rdb.SetNX(ctx, redisKey, expiry, time.Duration(cooldown)*time.Second).Result()
		if err == nil && !claimed {
			if raw, err := w.rdb.Get(ctx, redisKey).Int64(); err == nil && raw > now {
				expiry = raw
			}
			w.cooldowns[key] = expiry
			return
		}
	}
	w.cooldowns[key] = expiry
	w.sequence++
	w.alerts = append(w.alerts, watchdogAlert{ID: fmt.Sprintf("%d-%d", now, w.sequence), Key: key, Domain: domain, Severity: severity, Subject: "Watchdog: " + key, Message: message, Timestamp: now})
	if len(w.alerts) > 100 {
		w.alerts = append([]watchdogAlert{}, w.alerts[len(w.alerts)-100:]...)
	}
}

func (w *watchdog) evaluate(ctx context.Context, now int64, cfg watchdogConfig, in watchdogInput) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// A control write while collection was in flight invalidates this sample.
	if w.config != cfg {
		return
	}
	oldChecks := w.checks
	w.checks = map[string]watchdogCheck{}
	for _, domain := range []struct {
		name    string
		enabled bool
	}{{"cudy", cfg.CudyEnabled}, {"sensors", cfg.SensorsEnabled}, {"cluster", cfg.ClusterEnabled}} {
		if !cfg.Enabled || !domain.enabled {
			w.checks[domain.name] = watchdogCheck{Key: domain.name, Domain: domain.name, Status: "disabled", Message: "Checks disabled", UpdatedAt: now}
			continue
		}
		switch domain.name {
		case "cudy":
			w.evaluateCudy(ctx, now, cfg, in)
		case "sensors":
			w.evaluateSensors(ctx, now, cfg, in)
		case "cluster":
			w.evaluateCluster(ctx, now, cfg, in)
		}
	}
	for key := range w.since {
		if _, ok := w.checks[key]; !ok {
			delete(w.since, key)
		}
	}
	// Preserve disappeared checks as unknown for a failed source, never healthy.
	for key, check := range oldChecks {
		if _, ok := w.checks[key]; ok {
			continue
		}
		for source := range in.Errors {
			if strings.HasPrefix(key, source) {
				check.Status = "unknown"
				check.Message = in.Errors[source]
				check.Since = 0
				check.UpdatedAt = now
				w.checks[key] = check
				break
			}
		}
	}
	for key, expiry := range w.cooldowns {
		if expiry <= now {
			delete(w.cooldowns, key)
		}
	}
}

func (w *watchdog) evaluateCudy(ctx context.Context, now int64, cfg watchdogConfig, in watchdogInput) {
	if err := in.Errors["cudy"]; err != "" {
		w.unknown("cudy", "cudy", err, now)
		w.reconnectSeeded = false
		w.reconnects = nil
		return
	}
	cellular := object(in.State["cellular"])
	latest := int64(0)
	for _, area := range in.State {
		if ts := int64(number(object(area)["ts"])); ts > latest {
			latest = ts
		}
	}
	w.observe(ctx, now, "cudy.collector_stale", "cudy", "warning", fmt.Sprintf("Collector telemetry age %ds (limit 300s)", now-latest), latest == 0 || now-latest > 300, 0, 3600)
	if cellular == nil || now-int64(number(cellular["ts"])) > 300 {
		w.unknown("cudy.wan", "cudy", "Fresh cellular telemetry unavailable", now)
		w.unknown("cudy.band_ca", "cudy", "Fresh cellular telemetry unavailable", now)
	} else {
		connected, known := cellular["connected"].(bool)
		wan := object(in.State["wan"])
		if value, ok := wan["connected"].(bool); ok && now-int64(number(wan["ts"])) <= 300 {
			if known {
				connected = connected && value
			} else {
				connected = value
			}
			known = true
		}
		if !known {
			w.unknown("cudy.wan", "cudy", "Connection status unavailable", now)
		} else {
			w.observe(ctx, now, "cudy.wan", "cudy", "critical", fmt.Sprintf("Cellular/WAN connected=%t", connected), !connected, 60, 3600)
			if connected {
				band := int(number(cellular["band"]))
				if band == 0 {
					parts := regexp.MustCompile(`[0-9]+`).FindString(text(cellular["band"]))
					band, _ = strconv.Atoi(parts)
				}
				ca := number(cellular["ca_count"]) > 1 || number(cellular["scc_count"]) > 0 || cellular["ca_active"] == true
				if band == 0 {
					w.unknown("cudy.band_ca", "cudy", "LTE band unavailable", now)
				} else {
					w.observe(ctx, now, "cudy.band_ca", "cudy", "warning", fmt.Sprintf("LTE band %d (target %d), carrier aggregation %t", band, cfg.BandTarget, ca), band != cfg.BandTarget || !ca, 300, 3600)
				}
			}
		}
	}
	clients := object(in.State["clients"])
	if clients != nil && now-int64(number(clients["ts"])) <= 300 {
		entries, _ := clients["clients"].([]any)
		for _, entry := range entries {
			client := object(entry)
			mac := text(client["mac"])
			if mac == "" {
				continue
			}
			mbps := (number(client["down_kbps"]) + number(client["up_kbps"])) / 1000
			w.observe(ctx, now, "cudy.hog."+mac, "cudy", "warning", fmt.Sprintf("Client %s combined throughput %.1f Mbps (threshold %.1f)", mac, mbps, cfg.HogMbps), mbps > cfg.HogMbps, 180, 1800)
		}
	} else {
		w.unknown("cudy.clients", "cudy", "Fresh client telemetry unavailable", now)
	}
	w.evaluateQuota(ctx, now, cfg, in)
	modem := object(in.State["modem"])
	if modem != nil && now-int64(number(modem["ts"])) <= 300 {
		count := int64(number(modem["reconnects_24h"]))
		if w.reconnectSeeded && count > w.lastReconnect {
			w.reconnects = append(w.reconnects, reconnectDelta{now, count - w.lastReconnect})
		}
		w.lastReconnect = count
		w.reconnectSeeded = true
		total := int64(0)
		kept := w.reconnects[:0]
		for _, delta := range w.reconnects {
			if delta.ts > now-3600 {
				kept = append(kept, delta)
				total += delta.count
			}
		}
		w.reconnects = kept
		w.observe(ctx, now, "cudy.reconnects", "cudy", "warning", fmt.Sprintf("%d reconnects in the last hour", total), total >= 3, 0, 3600)
	} else {
		w.reconnectSeeded = false
		w.reconnects = nil
		w.unknown("cudy.reconnects", "cudy", "Fresh modem counters unavailable", now)
	}
	if err := in.Errors["cudy.events"]; err != "" {
		w.unknown("cudy.events", "cudy", err, now)
	} else {
		for _, event := range in.Events {
			ts := int64(firstNumber(event, "ts", "timestamp"))
			if text(event["kind"]) != "reboot" || ts < w.started || ts > now || now-ts > 300 {
				continue
			}
			key := "cudy.reboot." + strconv.FormatInt(ts, 10)
			w.observe(ctx, now, key, "cudy", "warning", "Router reboot reported", true, 0, 32*86400)
		}
	}
}

func (w *watchdog) evaluateQuota(ctx context.Context, now int64, cfg watchdogConfig, in watchdogInput) {
	if in.Errors["cudy.quota"] != "" {
		w.unknown("cudy.quota", "cudy", in.Errors["cudy.quota"], now)
		return
	}
	usage := in.Usage
	cycle := object(usage["cycle"])
	if cycle == nil {
		cycle = usage
	}
	capBytes := firstNumber(usage, "plan_cap_bytes", "cap_bytes")
	if capBytes == 0 {
		capBytes = firstNumber(cycle, "plan_cap_bytes", "cap_bytes")
	}
	if capBytes == 0 {
		capBytes = number(object(usage["config"])["plan_cap_bytes"])
	}
	used := firstNumber(cycle, "used_bytes", "cycle_used_bytes", "cycle_bytes", "cycle_total_bytes", "monthly_bytes")
	pct := firstNumber(cycle, "used_pct", "usage_pct", "pct")
	if capBytes > 0 {
		pct = used / capBytes * 100
	}
	start := int64(firstNumber(cycle, "start_ts", "cycle_start_ts", "cycle_start"))
	end := int64(firstNumber(cycle, "end_ts", "cycle_end_ts", "cycle_end"))
	if start == 0 {
		start = int64(firstNumber(usage, "cycle_start_ts", "cycle_start"))
	}
	if start == 0 || (capBytes <= 0 && pct <= 0) {
		w.unknown("cudy.quota", "cudy", "Billing cycle or configured quota unavailable", now)
		return
	}
	if end <= now {
		end = nextWatchdogCycle(start)
		if end <= now {
			w.unknown("cudy.quota", "cudy", "Billing cycle is out of date", now)
			return
		}
	}
	for _, tier := range []struct {
		name, severity string
		threshold      int
	}{{"warn", "warning", cfg.QuotaWarnPct}, {"crit", "critical", cfg.QuotaCritPct}} {
		key := fmt.Sprintf("cudy.quota.%s.%d", tier.name, start)
		w.observe(ctx, now, key, "cudy", tier.severity, fmt.Sprintf("Billing cycle usage %.1f%% (threshold %d%%)", pct, tier.threshold), pct >= float64(tier.threshold), 0, end-now)
	}
}

// Clamp month-end cycles (e.g. January 31 -> February 28), rather than
// allowing AddDate to overflow into the following billing month.
func nextWatchdogCycle(start int64) int64 {
	t := time.Unix(start, 0).UTC()
	next := time.Date(t.Year(), t.Month()+1, 1, t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	day := t.Day()
	if last := next.AddDate(0, 1, -1).Day(); day > last {
		day = last
	}
	return time.Date(next.Year(), next.Month(), day, t.Hour(), t.Minute(), t.Second(), 0, time.UTC).Unix()
}

func (w *watchdog) evaluateSensors(ctx context.Context, now int64, cfg watchdogConfig, in watchdogInput) {
	if err := in.Errors["sensors"]; err != "" {
		w.unknown("sensors", "sensors", err, now)
		return
	}
	for _, sensor := range watchdogSensorNames {
		key := "sensors." + sensor
		if err := in.Errors[key]; err != "" {
			w.unknown(key, "sensors", err, now)
			continue
		}
		ts := in.Latest[sensor]
		w.observe(ctx, now, key, "sensors", "warning", fmt.Sprintf("%s latest sample age %ds (limit %ds)", sensor, now-ts, cfg.SensorStaleSec), ts == 0 || now-ts > int64(cfg.SensorStaleSec), 0, 1800)
	}
	if err := in.Errors["sensors.dirty"]; err != "" {
		w.unknown("sensors.dirty", "sensors", err, now)
	} else {
		oldest := now
		metric := ""
		for name, fields := range in.Dirty {
			for field := range fields {
				ts, err := strconv.ParseInt(field, 10, 64)
				if err == nil && ts > 0 && ts < oldest {
					oldest = ts
					metric = name
				}
			}
		}
		w.observe(ctx, now, "sensors.dirty", "sensors", "warning", fmt.Sprintf("Oldest unrolled hour %s: age %ds", metric, now-oldest), now-oldest > 7200, 0, 3600)
	}
}

func (w *watchdog) evaluateCluster(ctx context.Context, now int64, cfg watchdogConfig, in watchdogInput) {
	for key, message := range in.Errors {
		if strings.HasPrefix(key, "cluster") {
			w.unknown(key, "cluster", message, now)
		}
	}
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
		w.observe(ctx, now, "cluster.node."+node.Metadata.Name, "cluster", "critical", fmt.Sprintf("Node %s ready=%t pressure=%t", node.Metadata.Name, ready, pressure), !ready || pressure, 0, 3600)
	}
	ignored := csvSet(cfg.IgnoredNamespaces)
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
			key := "cluster." + group + "." + d.Metadata.Name
			w.observe(ctx, now, key, "cluster", "critical", fmt.Sprintf("%s/%s available %d/%d", group, d.Metadata.Name, available, desired), available < desired, 120, 3600)
		}
	}
	if ignored["database"] {
		return
	}
	// Only the newest terminal backup job matters; an old failed job must not
	// keep firing after a newer successful backup.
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
	if latest >= 0 {
		job := in.Jobs.Items[latest]
		failed := false
		for _, c := range job.Status.Conditions {
			if c.Type == "Failed" && c.Status == "True" {
				failed = true
			}
		}
		key := "cluster.backup." + job.Metadata.Name
		w.observe(ctx, now, key, "cluster", "critical", "Latest postgres-backup job: "+job.Metadata.Name, failed, 0, 86400)
	} else if in.Errors["cluster.backup"] == "" {
		w.unknown("cluster.backup", "cluster", "No terminal postgres-backup job found", now)
	}
}

func (s *server) alertsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	if s.watchdog == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "watchdog unavailable")
		return
	}
	since := int64(0)
	if raw := r.URL.Query().Get("since"); raw != "" {
		var err error
		since, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || since < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid since")
			return
		}
	}
	s.watchdog.mu.Lock()
	alerts := []watchdogAlert{}
	for _, alert := range s.watchdog.alerts {
		if alert.Timestamp >= since {
			alerts = append(alerts, alert)
		}
	}
	checks := []watchdogCheck{}
	for _, check := range s.watchdog.checks {
		checks = append(checks, check)
	}
	cfg := s.watchdog.config
	s.watchdog.mu.Unlock()
	sort.Slice(checks, func(i, j int) bool { return checks[i].Key < checks[j].Key })
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts, "checks": checks, "config": cfg, "readOnly": !s.mutations})
}

func (s *server) alertsMuteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	if !s.mutations {
		writeJSONError(w, http.StatusForbidden, "read-only mode: LABOPS_MUTATIONS is not enabled")
		return
	}
	if s.st == nil || s.watchdog == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "watchdog store unavailable")
		return
	}
	var body struct {
		Minutes *int `json:"minutes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Minutes == nil || *body.Minutes < 0 || *body.Minutes > 43200 {
		writeJSONError(w, http.StatusBadRequest, "minutes must be between 0 and 43200")
		return
	}
	s.watchdogControlMu.Lock()
	defer s.watchdogControlMu.Unlock()
	raw, version, _, err := s.st.load(r.Context(), "watchdog")
	if err != nil {
		writeJSONError(w, 503, "watchdog config read failed")
		return
	}
	doc := watchdogScopeDefaults()
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			writeJSONError(w, 503, "watchdog config invalid")
			return
		}
	}
	before := watchdogScope().normalizeDoc(doc)
	next := map[string]any{}
	for k, v := range before {
		next[k] = v
	}
	until := int64(0)
	if *body.Minutes > 0 {
		until = time.Now().Unix() + int64(*body.Minutes)*60
	}
	next["muted_until"] = float64(until)
	if err := validateWatchdogDoc(next); err != nil {
		writeJSONError(w, 503, "watchdog config invalid")
		return
	}
	payload, _ := json.Marshal(next)
	// This endpoint has one fixed audit identity; callers cannot spoof it.
	entries := diffDocs(before, next)
	if len(entries) == 0 {
		entries = []auditEntry{{Field: "muted_until", Before: mustRaw(before["muted_until"]), After: mustRaw(next["muted_until"])}}
	}
	if err := s.st.saveWithAudit(r.Context(), "watchdog", payload, version+1, "signal-bot", fmt.Sprintf("Signal alert mute: %d minutes", *body.Minutes), entries); err != nil {
		writeJSONError(w, 503, "watchdog config save failed")
		return
	}
	s.watchdog.setConfig(next)
	writeJSON(w, http.StatusOK, map[string]any{"muted_until": until, "applied": true})
}
