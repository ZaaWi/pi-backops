package httpapi

import (
	"context"
	"net/http"
	"sync"
	"time"

	"labops/internal/cassetto"
	"labops/internal/compute"
	"labops/internal/network"
	alarm "labops/internal/watchdog"
)

type resourceStatus struct {
	UsedGiB  *float64 `json:"used_gib"`
	TotalGiB *float64 `json:"total_gib"`
	UsedPct  *float64 `json:"used_pct"`
}
type nodeStatus struct {
	Name       string         `json:"name"`
	CPUPercent *float64       `json:"cpu_pct"`
	Load1      *float64       `json:"load1"`
	Ready      *bool          `json:"ready"`
	RAM        resourceStatus `json:"ram"`
	DiskGrowth *float64       `json:"disk_delta_24h_bytes"`
	Disk       resourceStatus `json:"disk"`
	Errors     []string       `json:"errors"`
}
type quotaStatus struct {
	UsedGiB *float64 `json:"used_gib"`
	CapGiB  *float64 `json:"cap_gib"`
	UsedPct *float64 `json:"used_pct"`
	Error   string   `json:"error,omitempty"`
}
type cudyStatus struct {
	Connected    *bool                  `json:"connected"`
	Band         *float64               `json:"band"`
	CAActive     *bool                  `json:"ca_active"`
	Signal       map[string]*float64    `json:"signal"`
	AgeSec       *int64                 `json:"age_sec"`
	Quota        quotaStatus            `json:"quota"`
	Clients      []network.DeviceClient `json:"clients"`
	Error        string                 `json:"error,omitempty"`
	ClientsError string                 `json:"clients_error,omitempty"`
}
type sensorsStatus struct {
	TempC               *float64          `json:"temp_c"`
	HumidityPct         *float64          `json:"humidity_pct"`
	LightRaw            *float64          `json:"light_raw"`
	LightClassification string            `json:"light_classification"`
	AgeSec              map[string]*int64 `json:"age_sec"`
	Errors              map[string]string `json:"errors"`
}
type activeAlarm struct {
	alarmDiagnostic
	RuleID   string `json:"rule_id"`
	Entity   string `json:"entity"`
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
}
type watchdogStatus struct {
	Counts       map[string]int `json:"counts"`
	ActiveAlarms []activeAlarm  `json:"active_alarms"`
}
type statusSummary struct {
	Cassetto  *cassetto.Status `json:"cassetto,omitempty"`
	SampledAt int64            `json:"sampled_at"`
	AgeSec    int64            `json:"age_sec"`
	Cudy      cudyStatus       `json:"cudy"`
	Sensors   sensorsStatus    `json:"sensors"`
	Nodes     []nodeStatus     `json:"nodes"`
	Watchdog  watchdogStatus   `json:"watchdog"`
}

func (w *watchdog) collectWithSummary(ctx context.Context, p alarm.Policy) watchdogInput {
	sources := p.Clone()
	sources.Enabled = true
	required := csvSet("cassetto_sync_health,cudy_cellular_wan,cudy_quota,cudy_bandwidth_hog,sensor_streams_health,node_disk_usage,node_memory_usage,node_ready")
	for id, r := range sources.Rules {
		r.Enabled = required[id] || p.Enabled && r.Enabled
		sources.Rules[id] = r
	}
	in := w.collect(ctx, sources)
	w.collectSummaryMetrics(ctx, &in)
	return in
}
func (w *watchdog) collectSummaryMetrics(ctx context.Context, in *watchdogInput) {
	cpuQuery := `max by(nodename) ((100 - avg by(instance,job) (rate(node_cpu_seconds_total{job="node-exporter",mode="idle"}[2m])) * 100) * on(instance,job) group_left(nodename) node_uname_info{job="node-exporter"})`
	var cpu, load map[string]float64
	var cpuErr, loadErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); cpu, cpuErr = compute.Query(ctx, w.http, w.promURL, cpuQuery) }()
	go func() {
		defer wg.Done()
		load, loadErr = compute.Query(ctx, w.http, w.promURL, compute.NodeQuery("node_load1", "", ""))
	}()
	wg.Wait()
	for _, node := range in.nodeNames(cpu, load) {
		m := in.NodeMetrics[node]
		if v, ok := cpu[node]; ok && v >= 0 && v <= 100 {
			m.CPUPercent = valuePtr(v)
		} else {
			m.CPUError = "CPU metric unavailable"
			if cpuErr != nil {
				m.CPUError = safeError(cpuErr)
			}
		}
		if v, ok := load[node]; ok && v >= 0 {
			m.Load1 = valuePtr(v)
		} else {
			m.LoadError = "Load metric unavailable"
			if loadErr != nil {
				m.LoadError = safeError(loadErr)
			}
		}
		in.NodeMetrics[node] = m
	}
}
func optionalNumber(values map[string]any, key string) *float64 {
	v, err := network.RequireNumber(values, key)
	if err != nil {
		return nil
	}
	return valuePtr(v)
}
func boolPtr(v bool) *bool { return &v }
func memoryStatus(total, available *float64) resourceStatus {
	if total == nil || available == nil || *total <= 0 || *available < 0 || *available > *total {
		return resourceStatus{}
	}
	return resourceStatus{UsedGiB: valuePtr((*total - *available) / (1 << 30)), TotalGiB: valuePtr(*total / (1 << 30)), UsedPct: valuePtr(100 * (*total - *available) / *total)}
}
func (w *watchdog) statusSummary(now int64) statusSummary {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.policy
	in := w.lastInput
	age := max(int64(0), now-w.lastSample)
	out := statusSummary{SampledAt: w.lastSample, AgeSec: age, Cudy: cudyStatus{Signal: map[string]*float64{}, Clients: []network.DeviceClient{}}, Sensors: sensorsStatus{AgeSec: map[string]*int64{}, Errors: map[string]string{}, LightClassification: "unavailable"}, Nodes: []nodeStatus{}, Watchdog: watchdogStatus{Counts: map[string]int{"critical": 0, "major": 0, "minor": 0, "info": 0, "unavailable": 0}, ActiveAlarms: []activeAlarm{}}}
	if age <= 90 && in.Cassetto.Reachable && in.Cassetto.Connected {
		out.Cassetto = &in.Cassetto
	}
	cell := alarm.Object(in.State["cellular"])
	ts, err := network.RequireNumber(cell, "ts")
	if err != nil || ts <= 0 || now-int64(ts) > 300 || ts > float64(now+60) || age > 90 {
		out.Cudy.Error = "Fresh cellular telemetry unavailable"
	} else {
		seconds := max(int64(0), now-int64(ts))
		out.Cudy.AgeSec = &seconds
		if up, ok := cell["connected"].(bool); ok {
			out.Cudy.Connected = boolPtr(up)
		}
		out.Cudy.Band = optionalNumber(cell, "band")
		caCount, e1 := network.RequireNumber(cell, "ca_count")
		scc, e2 := network.RequireNumber(cell, "scc_count")
		active, ok := cell["ca_active"].(bool)
		if e1 == nil || e2 == nil || ok {
			out.Cudy.CAActive = boolPtr(caCount > 1 || scc > 0 || active)
		}
		for _, key := range []string{"rssi", "rsrp", "rsrq", "sinr"} {
			out.Cudy.Signal[key] = optionalNumber(cell, key)
		}
	}
	quota := w.quotaSample(now, in)
	if quota.Value != nil && quota.Error == "" && age <= 90 {
		if cap, err := watchdogQuotaCap(in); err == nil && cap > 0 {
			out.Cudy.Quota = quotaStatus{UsedGiB: valuePtr(*quota.Value / 100 * cap / (1 << 30)), CapGiB: valuePtr(cap / (1 << 30)), UsedPct: quota.Value}
		}
	} else {
		out.Cudy.Quota.Error = "Billing-cycle quota unavailable"
	}
	clients, err := connectedClients(in.State, now, p)
	if err != nil || age > 90 {
		out.Cudy.ClientsError = "Fresh client snapshot unavailable"
	} else {
		out.Cudy.Clients = clients
	}
	for _, name := range watchdogSensorNames {
		ts := in.Latest[name]
		if ts > 0 {
			seconds := max(int64(0), now-ts)
			out.Sensors.AgeSec[name] = &seconds
		} else {
			out.Sensors.AgeSec[name] = nil
		}
		v, ok := in.SensorValues[name]
		if !ok || in.SensorErrors[name] != "" || ts <= 0 || now-ts > 300 || age > 90 {
			out.Sensors.Errors[name] = "Fresh sensor reading unavailable"
			continue
		}
		switch name {
		case "sensor_temp_c":
			out.Sensors.TempC = valuePtr(v)
		case "sensor_humidity_pct":
			out.Sensors.HumidityPct = valuePtr(v)
		case "sensor_analog":
			out.Sensors.LightRaw = valuePtr(v)
			out.Sensors.LightClassification = "dim"
			if v < 80 {
				out.Sensors.LightClassification = "dark"
			} else if v > 850 {
				out.Sensors.LightClassification = "bright"
			}
		}
	}
	for _, name := range in.nodeNames() {
		m := in.NodeMetrics[name]
		node := nodeStatus{Name: name, Errors: []string{}}
		if age <= 90 {
			node.CPUPercent = m.CPUPercent
			node.Load1 = m.Load1
			node.RAM = memoryStatus(m.MemoryTotal, m.MemoryAvailable)
			node.DiskGrowth = m.DiskGrowth
			node.Disk = memoryStatus(m.DiskSize, m.DiskFree)
			for _, n := range in.Nodes.Items {
				if n.Metadata.Name == name {
					for _, c := range n.Status.Conditions {
						if c.Type == "Ready" {
							node.Ready = boolPtr(c.Status == "True")
						}
					}
				}
			}
		}
		if node.CPUPercent == nil {
			node.Errors = append(node.Errors, "CPU unavailable")
		}
		if node.Load1 == nil {
			node.Errors = append(node.Errors, "Load unavailable")
		}
		if node.RAM.UsedPct == nil {
			node.Errors = append(node.Errors, "RAM unavailable")
		}
		if node.Disk.UsedPct == nil {
			node.Errors = append(node.Errors, "Disk unavailable")
		}
		out.Nodes = append(out.Nodes, node)
	}
	for _, id := range alarm.Order {
		c, ok := w.checks[id]
		if !ok {
			continue
		}
		if c.Status == "disabled" {
			continue
		}
		if age > 90 || len(c.Readings) == 0 && c.Status == "unavailable" {
			out.Watchdog.Counts["unavailable"]++
			continue
		}
		for _, reading := range c.Readings {
			if reading.Status == "unavailable" {
				out.Watchdog.Counts["unavailable"]++
			}
			if reading.Severity != "" && (reading.Status == "firing" || reading.Status == "unavailable") {
				out.Watchdog.Counts[reading.Severity]++
				out.Watchdog.ActiveAlarms = append(out.Watchdog.ActiveAlarms, activeAlarm{RuleID: id, Entity: reading.Entity, Severity: reading.Severity, Summary: c.Name + ": " + reading.DisplayValue, alarmDiagnostic: reading.alarmDiagnostic})
			}
		}
	}
	return out
}
func (s *server) statusSummaryHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, 405, "GET only")
		return
	}
	if s.watchdog == nil {
		writeJSONError(w, 503, "watchdog unavailable")
		return
	}
	summary := s.watchdog.statusSummary(time.Now().Unix())
	if summary.SampledAt == 0 {
		writeJSONError(w, 503, "status snapshot not ready")
		return
	}
	writeJSON(w, 200, summary)
}
