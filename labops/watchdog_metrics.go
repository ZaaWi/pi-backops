package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var watchdogNodes = []string{"the-bear", "vaio-server"}

type nodeMetric struct {
	CPUPercent, Load1                                               *float64
	CPUError, LoadError                                             string
	DiskSize, DiskFree, DiskAvailable, MemoryTotal, MemoryAvailable *float64
	DiskGrowth                                                      *float64
	DiskError, MemoryError                                          string
}
type trendPoint struct {
	TS    int64
	Value float64
}
type metricSample struct {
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

func formatDurationHuman(sec int64) string {
	sec = max(0, sec)
	switch {
	case sec >= 86400:
		return fmt.Sprintf("%dd %dh", sec/86400, sec%86400/3600)
	case sec >= 3600:
		return fmt.Sprintf("%dh %dm", sec/3600, sec%3600/60)
	case sec >= 60:
		return fmt.Sprintf("%dm %ds", sec/60, sec%60)
	default:
		return fmt.Sprintf("%ds", sec)
	}
}

func valuePtr(v float64) *float64 { return &v }
func metricValue(entity string, v float64, display, cause, source string) metricSample {
	return metricSample{Entity: entity, Value: valuePtr(v), Display: display, Cause: cause, Source: source}
}
func unavailable(entity, reason string) metricSample {
	return metricSample{Entity: entity, Error: reason, Source: "unavailable"}
}

// Join exporter instance labels to uname rather than hardcoding node IPs.
func nodePromQuery(metric, selector, offset string) string {
	if selector == "" {
		selector = `job="node-exporter"`
	} else {
		selector += `,job="node-exporter"`
	}
	return `max by (nodename) (` + metric + `{` + selector + `} ` + offset + ` * on (instance,job) group_left(nodename) node_uname_info{job="node-exporter",nodename=~"the-bear|vaio-server"} ` + offset + `)`
}
func (w *watchdog) queryProm(ctx context.Context, query string) (map[string]float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.promURL+"/api/v1/query?"+url.Values{"query": {query}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := w.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Prometheus HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	if payload.Status != "success" || payload.Data.ResultType != "vector" {
		return nil, fmt.Errorf("invalid Prometheus vector")
	}
	out := map[string]float64{}
	for _, row := range payload.Data.Result {
		node := row.Metric["nodename"]
		if !csvSet(strings.Join(watchdogNodes, ","))[node] || len(row.Value) != 2 {
			continue
		}
		var raw string
		if err := json.Unmarshal(row.Value[1], &raw); err != nil {
			return nil, err
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || !finite(v) {
			return nil, fmt.Errorf("invalid %s sample", node)
		}
		out[node] = v
	}
	return out, nil
}
func (w *watchdog) collectNodeMetrics(ctx context.Context, p WatchdogPolicy, in *watchdogInput) {
	type querySpec struct{ key, metric, selector, offset string }
	specs := []querySpec{}
	if p.Enabled && p.Rules["node_disk_usage"].Enabled {
		for _, s := range []querySpec{{"size", "node_filesystem_size_bytes", `mountpoint="/",fstype!~"tmpfs|overlay"`, ""}, {"free", "node_filesystem_free_bytes", `mountpoint="/",fstype!~"tmpfs|overlay"`, ""}, {"avail", "node_filesystem_avail_bytes", `mountpoint="/",fstype!~"tmpfs|overlay"`, ""}, {"old_size", "node_filesystem_size_bytes", `mountpoint="/",fstype!~"tmpfs|overlay"`, "offset 24h"}, {"old_free", "node_filesystem_free_bytes", `mountpoint="/",fstype!~"tmpfs|overlay"`, "offset 24h"}} {
			specs = append(specs, s)
		}
	}
	if p.Enabled && p.Rules["node_memory_usage"].Enabled {
		specs = append(specs, querySpec{"mem_total", "node_memory_MemTotal_bytes", "", ""}, querySpec{"mem_avail", "node_memory_MemAvailable_bytes", "", ""})
	}
	results := map[string]map[string]float64{}
	errs := map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, spec := range specs {
		wg.Add(1)
		go func(s querySpec) {
			defer wg.Done()
			rows, err := w.queryProm(ctx, nodePromQuery(s.metric, s.selector, s.offset))
			mu.Lock()
			defer mu.Unlock()
			results[s.key] = rows
			errs[s.key] = err
		}(spec)
	}
	wg.Wait()
	for _, node := range watchdogNodes {
		m := nodeMetric{}
		for key, target := range map[string]**float64{"size": &m.DiskSize, "free": &m.DiskFree, "avail": &m.DiskAvailable, "mem_total": &m.MemoryTotal, "mem_avail": &m.MemoryAvailable} {
			if v, ok := results[key][node]; ok {
				*target = valuePtr(v)
			}
		}
		for _, key := range []string{"size", "free", "avail"} {
			if errs[key] != nil {
				m.DiskError = "Prometheus: " + safeError(errs[key])
				break
			}
		}
		for _, key := range []string{"mem_total", "mem_avail"} {
			if errs[key] != nil {
				m.MemoryError = "Prometheus: " + safeError(errs[key])
				break
			}
		}
		oldSize, sizeOK := results["old_size"][node]
		oldFree, freeOK := results["old_free"][node]
		if sizeOK && freeOK && m.DiskSize != nil && m.DiskFree != nil && oldSize == *m.DiskSize {
			m.DiskGrowth = valuePtr((*m.DiskSize - *m.DiskFree) - (oldSize - oldFree))
		}
		in.NodeMetrics[node] = m
	}
}
func requireNumber(m map[string]any, key string) (float64, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, fmt.Errorf("missing %s", key)
	}
	var v float64
	var err error
	switch n := raw.(type) {
	case float64:
		v = n
	case int:
		v = float64(n)
	case int64:
		v = float64(n)
	case json.Number:
		v, err = n.Float64()
	case string:
		v, err = strconv.ParseFloat(n, 64)
	default:
		err = fmt.Errorf("not a number")
	}
	if err != nil || !finite(v) {
		return 0, fmt.Errorf("invalid %s", key)
	}
	return v, nil
}
func (w *watchdog) samples(now int64, p WatchdogPolicy, r WatchdogRule, in watchdogInput) []metricSample {
	entity := "router"
	if r.Category == "pipeline" {
		entity = "ingestor"
	}
	if r.Category == "cluster" {
		entity = "cluster"
	}
	if r.ID == "cudy_bandwidth_hog" {
		return w.bandwidthSamples(now, p, in)
	}
	if message := in.Errors[r.ID]; message != "" && r.ID != "unknown_device_joined" && r.ID != "known_device_presence" {
		if r.ID == "node_ready" {
			out := []metricSample{}
			for _, node := range watchdogNodes {
				out = append(out, unavailable(node, message))
			}
			return out
		}
		return []metricSample{unavailable(entity, message)}
	}
	area := func(name string) (map[string]any, error) {
		v := object(in.State[name])
		ts, err := requireNumber(v, "ts")
		if err != nil || now-int64(ts) > 300 || ts > float64(now+60) {
			return nil, fmt.Errorf("fresh %s telemetry unavailable", name)
		}
		return v, nil
	}
	switch r.ID {
	case "unknown_device_joined", "known_device_presence":
		return w.deviceSamples(now, p, r, in)
	case "cudy_cellular_wan", "cudy_wired_wan":
		name := "cellular"
		if r.ID == "cudy_wired_wan" {
			name = "wan"
		}
		v, err := area(name)
		if err != nil {
			return []metricSample{unavailable(entity, err.Error())}
		}
		up, ok := v["connected"].(bool)
		if !ok {
			return []metricSample{unavailable(entity, "connection state missing")}
		}
		n := 0.0
		status := "Disconnected"
		if up {
			n = 1
			status = "Connected"
		}
		link := "Cellular WAN"
		if name == "wan" {
			link = "Wired WAN"
		}
		s := metricValue(entity, n, status, link+" "+strings.ToLower(status), "api-server")
		s.Fault = !up
		return []metricSample{s}
	case "cudy_band_ca":
		v, err := area("cellular")
		if err != nil {
			return []metricSample{unavailable(entity, err.Error())}
		}
		band, err := requireNumber(v, "band")
		if err != nil || band <= 0 {
			return []metricSample{unavailable(entity, "LTE band missing/invalid")}
		}
		caCount, caErr := requireNumber(v, "ca_count")
		sccCount, sccErr := requireNumber(v, "scc_count")
		active, caOK := v["ca_active"].(bool)
		if caErr != nil && sccErr != nil && !caOK {
			return []metricSample{unavailable(entity, "carrier aggregation telemetry missing")}
		}
		ca := caCount > 1 || sccCount > 0 || active
		status := "inactive"
		if ca {
			status = "active"
		}
		display := fmt.Sprintf("Band %.0f · CA %s", band, status)
		s := metricValue(entity, band, display, display, "api-server")
		s.CA = ca
		return []metricSample{s}
	case "cudy_collector_freshness":
		ts, err := requireNumber(object(in.State["cellular"]), "ts")
		if err != nil || ts <= 0 || ts > float64(now+60) {
			return []metricSample{unavailable(entity, "collector timestamp missing/invalid")}
		}
		age := max(0, float64(now)-ts)
		return []metricSample{metricValue(entity, age, formatDurationHuman(int64(age)), "Age of cellular telemetry from the Cudy collector", "api-server")}
	case "cudy_quota":
		s := w.quotaSample(now, in)
		for _, c := range r.Conditions {
			if c.Enabled && c.Op == "stalled" {
				cell := object(in.State["cellular"])
				ts, err := requireNumber(cell, "ts")
				_, known := cell["connected"].(bool)
				if !known || err != nil || now-int64(ts) > 300 {
					s.Error = "Cellular state unavailable for stalled-counter evaluation"
				} else if s.Online && s.RateMBPerHour == nil {
					s.Error = "Hourly traffic delta unavailable for stalled-counter evaluation"
				}
			}
		}
		return []metricSample{s}
	case "cudy_reconnects":
		count := 0.0
		if in.Events != nil {
			seen := map[string]bool{}
			for _, e := range in.Events {
				ts, err := requireNumber(e, "ts")
				if err != nil {
					continue
				}
				if e["kind"] != "connectivity" || e["state"] != "up" || int64(ts) < now-3600 || int64(ts) > now {
					continue
				}
				id := text(e["id"])
				if id == "" {
					id = fmt.Sprint(ts)
				}
				if !seen[id] {
					seen[id] = true
					count++
				}
			}
		} else if value, err := requireNumber(in.EventSummary, "reconnects_24h"); err == nil {
			if w.reconnectSeeded && int64(value) > w.lastReconnect {
				w.reconnects = append(w.reconnects, reconnectDelta{now, int64(value) - w.lastReconnect})
			}
			w.lastReconnect = int64(value)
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
			return []metricSample{unavailable(entity, "connectivity events/summary missing")}
		}
		return []metricSample{metricValue(entity, count, fmt.Sprintf("%.0f reconnects/hour", count), "Distinct cellular connection-up events over the last hour", "api-server")}
	case "room_temperature", "room_humidity", "ambient_light":
		name := map[string]string{"room_temperature": "sensor_temp_c", "room_humidity": "sensor_humidity_pct", "ambient_light": "sensor_analog"}[r.ID]
		id := sensorEntity(name)
		v, ok := in.SensorValues[name]
		if !ok || in.SensorErrors[name] != "" {
			return []metricSample{unavailable(id, "Missing/invalid "+name+": "+in.SensorErrors[name])}
		}
		if now-in.Latest[name] > 300 {
			return []metricSample{unavailable(id, "Stale "+name+"; see sensor streams health")}
		}
		return []metricSample{metricValue(id, v, fmt.Sprintf("%.1f %s", v, r.Unit), "Latest "+sensorLabel(name)+" ("+name+")", "pi-mix API")}
	case "sensor_streams_health":
		out := []metricSample{}
		for _, name := range watchdogSensorNames {
			id := sensorEntity(name)
			ts := in.Latest[name]
			if ts <= 0 || in.SensorErrors[name] != "" {
				out = append(out, unavailable(id, "Missing "+sensorLabel(name)+" ("+name+"): "+in.SensorErrors[name]))
				continue
			}
			age := float64(max(int64(0), now-ts))
			out = append(out, metricValue(id, age, formatDurationHuman(int64(age))+" · "+sensorLabel(name), sensorLabel(name)+" stream "+name, "pi-mix API"))
		}
		return out
	case "ingestor_rollup_lag":
		if in.RollupLag == nil || *in.RollupLag < 0 || in.DirtySeries < 0 {
			return []metricSample{unavailable(entity, "Missing or invalid rollup health from pi-mix")}
		}
		age := *in.RollupLag
		message := fmt.Sprintf("Oldest unrolled dirty hour across %d series", in.DirtySeries)
		return []metricSample{metricValue(entity, float64(age), formatDurationHuman(age), message, "pi-mix API")}
	case "node_disk_usage", "node_memory_usage":
		out := []metricSample{}
		for _, node := range watchdogNodes {
			m := in.NodeMetrics[node]
			if r.ID == "node_disk_usage" {
				if m.DiskError != "" || m.DiskSize == nil || m.DiskFree == nil || m.DiskAvailable == nil {
					out = append(out, unavailable(node, "Root filesystem metrics missing: "+m.DiskError))
					continue
				}
				size, free, avail := *m.DiskSize, *m.DiskFree, *m.DiskAvailable
				if size <= 0 || free < 0 || free > size || avail < 0 || avail > free {
					out = append(out, unavailable(node, "Invalid filesystem metrics"))
					continue
				}
				used := size - free
				s := metricValue(node, 100*used/size, fmt.Sprintf("%.1f%% · %.2f / %.2f GiB on %s", 100*used/size, used/(1<<30), size/(1<<30), node), fmt.Sprintf("%s root disk: %.2f GiB used, %.2f GiB available, %.2f GiB reserved", node, used/(1<<30), avail/(1<<30), (free-avail)/(1<<30)), "Prometheus node-exporter")
				s.Trend = "24h growth unavailable: exporter history is shorter than 24h"
				if m.DiskGrowth != nil {
					s.Trend = fmt.Sprintf("24h disk growth %+.3f GiB", *m.DiskGrowth/(1<<30))
					if *m.DiskGrowth > 0 {
						if days := avail / *m.DiskGrowth; days <= 365 {
							s.Trend += fmt.Sprintf(" · available space at this pace %.1f days", days)
						}
					}
				}
				out = append(out, s)
			} else {
				if m.MemoryError != "" || m.MemoryTotal == nil || m.MemoryAvailable == nil {
					out = append(out, unavailable(node, "Host memory metrics missing: "+m.MemoryError))
					continue
				}
				total, avail := *m.MemoryTotal, *m.MemoryAvailable
				if total <= 0 || avail < 0 || avail > total {
					out = append(out, unavailable(node, "Invalid host memory metrics"))
					continue
				}
				used := total - avail
				out = append(out, metricValue(node, 100*used/total, fmt.Sprintf("%.1f%% · %.2f / %.2f GiB on %s", 100*used/total, used/(1<<30), total/(1<<30), node), node+" RAM utilization (MemTotal - MemAvailable)", "Prometheus node-exporter"))
			}
		}
		return out
	case "node_ready":
		out := []metricSample{}
		for _, name := range watchdogNodes {
			found := false
			for _, node := range in.Nodes.Items {
				if node.Metadata.Name != name {
					continue
				}
				for _, c := range node.Status.Conditions {
					if c.Type == "Ready" {
						found = true
						ready := c.Status == "True"
						v := 0.0
						status := "Not Ready"
						if ready {
							v = 1
							status = "Ready"
						}
						display := name + " " + status
						s := metricValue(name, v, display, display, "Kubernetes API")
						s.Fault = !ready
						out = append(out, s)
					}
				}
			}
			if !found {
				out = append(out, unavailable(name, "Node Ready condition missing"))
			}
		}
		return out
	case "cluster_workload_health":
		count := 0
		names := []string{}
		for group, items := range in.Workloads {
			parts := strings.SplitN(group, "/", 2)
			if len(parts) != 2 || csvSet(p.IgnoredNamespaces)[parts[0]] {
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
				if desired > available {
					count++
					names = append(names, group+"/"+d.Metadata.Name)
				}
			}
		}
		sort.Strings(names)
		display := fmt.Sprintf("%d unavailable workloads", count)
		cause := display
		if count > 0 {
			cause = "Unavailable workloads: " + strings.Join(names, ", ")
		}
		return []metricSample{metricValue(entity, float64(count), display, cause, "Kubernetes API")}
	case "cassetto_sync_health", "cassetto_storage_budget":
		st := in.Cassetto
		if !st.Reachable || !st.Connected || (r.ID == "cassetto_storage_budget" && st.Usage == nil) {
			reason := "Dimora telemetry unavailable"
			if st.Reachable && !st.Connected {
				reason = "Cloud storage disconnected"
			}
			sample := unavailable("Cassetto", reason)
			sample.Unconfigured = true // Suppress gap notifications throughout rollout and disconnection.
			return []metricSample{sample}
		}
		if r.ID == "cassetto_storage_budget" {
			return []metricSample{metricValue("Cassetto", *st.Usage, fmt.Sprintf("%.1f%%", *st.Usage), "Vault PVC usage", "Dimora")}
		}
		display := fmt.Sprintf("%s · %d queued", st.Result, st.Queued)
		fault := st.Result == "error"
		if st.Policy.Enabled && st.Staged > 0 && st.Oldest != nil && time.Unix(now, 0).Sub(*st.Oldest) > 48*time.Hour {
			fault = true
			display += " · staged over 48 hours"
		}
		value := 0.0
		if fault {
			value = 1
		}
		sample := metricValue("Cassetto", value, display, display, "Dimora")
		sample.Fault = fault
		return []metricSample{sample}
	case "cloud_backup_health", "cloud_backup_freshness":
		if in.BackupUnconfigured {
			sample := unavailable(entity, "Cloud storage credentials not configured")
			sample.Unconfigured = true
			return []metricSample{sample}
		}
		display := in.BackupStatus
		partial := r.ID == "cloud_backup_health" && display == "partial"
		fault := partial || display == "failed" || display == "paused_delta"
		if fault && in.BackupDiagnostic != "" {
			display += " · " + in.BackupDiagnostic
		}
		if r.ID == "cloud_backup_freshness" {
			fault = in.BackupStale
			display = "Within policy"
			if fault {
				display = "No successful backup within policy"
			}
		}
		value := 0.0
		if fault {
			value = 1
		}
		sample := metricValue(entity, value, display, display, "Backup history")
		sample.Partial = partial
		sample.Fault = fault
		return []metricSample{sample}
	case "postgres_backup_health":
		if csvSet(p.IgnoredNamespaces)[databaseNamespace()] {
			return []metricSample{unavailable(entity, "Database excluded by policy")}
		}
		latest := -1
		for i, j := range in.Jobs.Items {
			owned, terminal := false, false
			for _, o := range j.Metadata.OwnerReferences {
				owned = owned || o.Kind == "CronJob" && o.Name == "postgres-backup"
			}
			for _, c := range j.Status.Conditions {
				terminal = terminal || (c.Type == "Complete" || c.Type == "Failed") && c.Status == "True"
			}
			if owned && terminal && (latest < 0 || j.Metadata.CreationTimestamp.After(in.Jobs.Items[latest].Metadata.CreationTimestamp)) {
				latest = i
			}
		}
		if latest < 0 {
			return []metricSample{unavailable(entity, "No terminal postgres-backup Job found")}
		}
		j := in.Jobs.Items[latest]
		failed := false
		for _, c := range j.Status.Conditions {
			failed = failed || c.Type == "Failed" && c.Status == "True"
		}
		v := 0.0
		result := "succeeded"
		if failed {
			v = 1
			result = "failed"
		}
		display := j.Metadata.Name + " " + result
		s := metricValue(entity, v, display, display, "Kubernetes API")
		s.Fault = failed
		return []metricSample{s}
	}
	return []metricSample{unavailable(entity, "Metric adapter unavailable")}
}
func sensorEntity(name string) string {
	return map[string]string{"sensor_temp_c": "dht11_temperature", "sensor_humidity_pct": "dht11_humidity", "sensor_analog": "ldr"}[name]
}
func sensorLabel(name string) string {
	return map[string]string{"sensor_temp_c": "DHT11 temperature", "sensor_humidity_pct": "DHT11 humidity", "sensor_analog": "LDR"}[name]
}
func watchdogQuotaCap(in watchdogInput) (float64, error) {
	if in.ActiveCycle != nil {
		return float64(in.ActiveCycle.AllowanceBytes), nil
	}
	return requireNumber(in.Plan, "plan_cap_bytes")
}

func (w *watchdog) quotaSample(now int64, in watchdogInput) metricSample {
	fail := func(s string) metricSample { return unavailable("router", s) }
	cap, err := watchdogQuotaCap(in)
	var start, end int64
	if in.ActiveCycle != nil {
		start = in.ActiveCycle.StartTS
		local := time.Unix(start, 0).In(cudyLocation)
		_, next := watchdogCycleBounds(local, local.Day())
		end = next + int64(local.Hour()*3600+local.Minute()*60+local.Second())
	} else {
		start, end = watchdogCycleBounds(time.Unix(now, 0), int(number(in.Plan["reset_day"])))
	}
	if err != nil || cap <= 0 {
		if message := in.Errors["cudy_quota"]; message != "" {
			return fail(message)
		}
		return fail("Plan capacity missing/invalid")
	}
	cycle := object(in.Usage["cycle"])
	used := 0.0
	coverage := ""
	if (in.ActiveCycle == nil && cycle["source"] == "raw") || number(cycle["start_ts"]) > float64(start+7200) || cycle["reason"] == "insufficient_history_coverage" {
		return fail("Insufficient billing-cycle history coverage")
	}
	if cycle["available"] == true {
		first, err := requireNumber(cycle, "start_ts")
		if err != nil || first <= 0 || (in.ActiveCycle != nil && first < float64(start)) {
			return fail("Cycle start missing/invalid")
		}
		used, err = requireNumber(cycle, "delta_bytes")
		if err != nil || used < 0 {
			return fail("Cycle delta missing/invalid")
		}
		coverage = "observed since " + time.Unix(int64(first), 0).In(cudyLocation).Format("2006-01-02")
	} else {
		if in.ActiveCycle != nil {
			return fail("Billing-cycle usage unavailable")
		}
		config := object(in.Usage["config"])
		if config["monthly_stats_enabled"] != true || int(number(config["start_date"])) != int(number(in.Plan["reset_day"])) {
			return fail("Billing-cycle usage unavailable")
		}
		used, err = requireNumber(config, "monthly_used_bytes")
		if err != nil {
			used, err = requireNumber(object(in.Usage["usage"]), "monthly_bytes")
		}
		if err != nil || used < 0 {
			return fail("Monthly usage missing/invalid")
		}
		coverage = "router monthly counter"
	}
	total := used
	if in.ActiveCycle.zeroRated() {
		used, err = requireNumber(cycle, "billable_bytes")
		if err != nil || used < 0 || used > total {
			return fail("Billable billing-cycle usage unavailable")
		}
	}
	pct := used / cap * 100
	display := fmt.Sprintf("%.2f%% · %.2f / %.2f GiB", pct, used/bytesPerGiB, cap/bytesPerGiB)
	summary := "Billing-cycle quota, " + coverage
	if in.ActiveCycle.zeroRated() {
		display = fmt.Sprintf("%.2f%% · %.2f / %.2f GiB billable · %.2f GiB total", pct, used/bytesPerGiB, cap/bytesPerGiB, total/bytesPerGiB)
		summary = display + ", " + coverage
	}
	s := metricValue("router", pct, display, summary, "api-server")
	s.PaceEligible = now-start >= 21*86400
	cell := object(in.State["cellular"])
	online, ok := cell["connected"].(bool)
	ts, tsErr := requireNumber(cell, "ts")
	s.Online = ok && online && tsErr == nil && now-int64(ts) <= 300
	recent := object(in.RecentUsage["cycle"])
	if recent["available"] == true {
		delta, e1 := requireNumber(recent, "delta_bytes")
		t0, e2 := requireNumber(recent, "start_ts")
		t1, e3 := requireNumber(recent, "end_ts")
		if e1 == nil && e2 == nil && e3 == nil && delta >= 0 && t1-t0 >= 1800 {
			s.RateMBPerHour = valuePtr(delta / (t1 - t0) * 3600 / 1e6)
		}
	}
	s.Trend = fmt.Sprintf("Cycle day %d; %.2f%% used", (now-start)/86400+1, pct)
	if now > start && now < end {
		s.Trend += fmt.Sprintf("; projected cycle %.1f%%", pct*float64(end-start)/float64(now-start))
	}
	if s.RateMBPerHour != nil {
		s.Trend += fmt.Sprintf("; %.2f MB/h", *s.RateMBPerHour)
	} else {
		s.Trend += "; hourly counter delta unavailable"
	}
	return s
}
