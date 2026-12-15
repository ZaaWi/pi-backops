package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"labops/internal/db"
	"labops/internal/network"
	alarm "labops/internal/watchdog"
)

const testDeviceMAC = "02:00:00:00:00:01"
const testUnknownMAC = "02:00:00:00:00:02"

func deviceFixture(now int64, macs ...string) watchdogInput {
	in := watchdogFixture(now)
	clients := []any{}
	for _, mac := range macs {
		clients = append(clients, map[string]any{"mac": strings.ToLower(mac), "ip": "192.0.2.10", "hostname": "test-host", "up_kbps": float64(1000), "down_kbps": float64(2000)})
	}
	in.State["clients"] = map[string]any{"ts": float64(now), "clients": clients}
	return in
}
func watchDevice(w *watchdog, mac string) {
	p := w.policySnapshot()
	p.KnownDevices[mac] = network.KnownDevice{MAC: mac, Name: "Test device", WatchPresence: true, AddedAt: 1}
	w.setPolicy(p, 0, db.SourceRedis)
}
func v2PolicyFixture(t *testing.T) []byte {
	t.Helper()
	p := alarm.DefaultPolicy()
	p.Recipients = "self"
	p.MutedUntil = 123
	p.IgnoredNamespaces = "example"
	r := p.Rules["room_temperature"]
	r.Enabled = false
	r.Hysteresis = 1.5
	r.Conditions[0].Threshold = 32
	r.Conditions[0].Severity = "critical"
	p.Rules[r.ID] = r
	d := alarm.PolicyDoc(p)
	d["schema_version"] = 2
	delete(d, "known_devices")
	rules := d["rules"].(map[string]any)
	delete(rules, "cassetto_sync_health")
	delete(rules, "cassetto_storage_budget")
	delete(rules, "cloud_backup_health")
	delete(rules, "cloud_backup_freshness")
	delete(rules, "unknown_device_joined")
	delete(rules, "known_device_presence")
	raw, _ := json.Marshal(d)
	return raw
}
func TestWatchdogV3MigrationPreservesV2AndSeedsOnce(t *testing.T) {
	raw := v2PolicyFixture(t)
	var before alarm.Policy
	_ = json.Unmarshal(raw, &before)
	p, changed, err := alarm.Migrate(raw)
	if err != nil || !changed || p.SchemaVersion != alarm.Schema || len(p.Rules) != 23 || p.Recipients != before.Recipients || p.MutedUntil != before.MutedUntil || p.IgnoredNamespaces != before.IgnoredNamespaces || !reflect.DeepEqual(p.NotifySeverities, before.NotifySeverities) {
		t.Fatalf("migration lost settings: %v %+v", err, p)
	}
	for id, r := range before.Rules {
		if !reflect.DeepEqual(r, p.Rules[id]) {
			t.Fatal("custom rule changed: " + id)
		}
	}
	now := time.Now().Unix()
	in := deviceFixture(now, testDeviceMAC, testUnknownMAC)
	st := &watchdogMemoryStore{payload: raw, version: 7}
	s := &server{st: st, watchdog: newWatchdog(nil, nil, "http://iot.invalid"), mutations: true}
	s.watchdog.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/state" {
			t.Error(r.URL.Path)
		}
		body, _ := json.Marshal(map[string]any{"cudy": in.State})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	if err := s.prepareWatchdogPolicy(context.Background()); err != nil {
		t.Fatal(err)
	}
	p = s.watchdog.policySnapshot()
	if len(p.KnownDevices) != 2 || st.version != 8 {
		t.Fatal("connected clients not seeded")
	}
	for mac, device := range p.KnownDevices {
		if mac != device.MAC || device.WatchPresence || device.AddedAt <= 0 {
			t.Fatal(device)
		}
	}
	if st.rows[0].Actor != "system-migration" || !strings.Contains(st.rows[0].Reason, "seed") {
		t.Fatal("migration audit missing")
	}
	evalWatchdog(s.watchdog, now, in)
	for _, a := range s.watchdog.alerts {
		if a.RuleID == "unknown_device_joined" || a.RuleID == "known_device_presence" {
			t.Fatal("initial household alert")
		}
	}
	rowCount := len(st.rows)
	if err := s.prepareWatchdogPolicy(context.Background()); err != nil || len(st.rows) != rowCount || st.version != 8 {
		t.Fatal("migration repeated")
	}
}
func TestWatchdogMigrationWaitsForFreshClientsAndDurableCommit(t *testing.T) {
	st := &watchdogMemoryStore{payload: v2PolicyFixture(t)}
	s := &server{st: st, watchdog: newWatchdog(nil, nil, "http://iot.invalid"), mutations: true}
	s.watchdog.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })}
	if err := s.prepareWatchdogPolicy(context.Background()); err == nil || st.version != 0 || len(st.rows) != 0 || s.watchdog.lastSample != 0 {
		t.Fatal("unsafe migration on missing clients")
	}
	now := time.Now().Unix()
	in := deviceFixture(now, testDeviceMAC)
	s.watchdog.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		body, _ := json.Marshal(map[string]any{"cudy": in.State})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	st.fail = true
	if err := s.prepareWatchdogPolicy(context.Background()); err == nil || len(s.watchdog.policySnapshot().KnownDevices) != 0 {
		t.Fatal("failed commit armed unknown-device evaluation")
	}
}
func TestUnknownDeviceJoinsClearsAndRetainsIncidentAcrossMissingData(t *testing.T) {
	w := isolatedWatchdog("unknown_device_joined")
	now := int64(1800000000)
	in := deviceFixture(now, testUnknownMAC)
	evalWatchdog(w, now, in)
	key := "unknown_device_joined:" + testUnknownMAC
	if w.states[key].Severity != "major" || len(w.alerts) != 1 || !strings.Contains(w.alerts[0].ProbableCause, testUnknownMAC) || !strings.Contains(w.alerts[0].ProbableCause, "192.0.2.10") || !strings.Contains(w.alerts[0].ProbableCause, "3.00 Mbps") {
		t.Fatal(w.alerts)
	}
	in = deviceFixture(now+30, testUnknownMAC)
	in.State["clients"].(map[string]any)["ts"] = float64(now - 600)
	evalWatchdog(w, now+30, in)
	if w.checks["unknown_device_joined"].Status != "unavailable" || w.states[key].Severity != "major" || len(w.alerts) != 1 {
		t.Fatal("missing snapshot was a false disconnect")
	}
	evalWatchdog(w, now+60, deviceFixture(now+60))
	evalWatchdog(w, now+120, deviceFixture(now+120))
	if len(w.alerts) != 2 || w.alerts[1].Severity != "cleared" || w.alerts[1].DurationSec != 120 {
		t.Fatal("disconnect did not clear the same MAC")
	}
}
func TestKnownPresenceIsPerMACAndTransitionOnly(t *testing.T) {
	w := isolatedWatchdog("known_device_presence")
	watchDevice(w, testDeviceMAC)
	now := int64(1800000000)
	evalWatchdog(w, now, deviceFixture(now, testDeviceMAC, testUnknownMAC))
	if len(w.alerts) != 1 || w.alerts[0].Severity != "info" || w.alerts[0].Key != "known_device_presence:"+testDeviceMAC {
		t.Fatal(w.alerts)
	}
	evalWatchdog(w, now+301, deviceFixture(now+301, testDeviceMAC))
	if len(w.alerts) != 1 {
		t.Fatal("presence emitted periodic spam")
	}
	evalWatchdog(w, now+310, deviceFixture(now+310))
	evalWatchdog(w, now+609, deviceFixture(now+609))
	if len(w.alerts) != 1 || w.checks["known_device_presence"].Status != "firing" {
		t.Fatal("presence cleared before offline debounce")
	}
	evalWatchdog(w, now+610, deviceFixture(now+610))
	if len(w.alerts) != 2 || w.alerts[1].Severity != "cleared" {
		t.Fatal("presence leave not emitted")
	}
}
func TestTrustingAnUnknownConnectedDeviceClearsItsAlarm(t *testing.T) {
	w := isolatedWatchdog("unknown_device_joined")
	now := int64(1800000000)
	evalWatchdog(w, now, deviceFixture(now, testUnknownMAC))
	watchDevice(w, testUnknownMAC)
	evalWatchdog(w, now+30, deviceFixture(now+30, testUnknownMAC))
	evalWatchdog(w, now+90, deviceFixture(now+90, testUnknownMAC))
	if len(w.alerts) != 2 || w.alerts[1].Severity != "cleared" || !strings.Contains(w.alerts[1].ProbableCause, "trusted") {
		t.Fatal(w.alerts)
	}
}
func TestKnownDeviceNormalizationAndValidation(t *testing.T) {
	p := alarm.DefaultPolicy()
	mac := "02:ab:cd:ef:00:01"
	p.KnownDevices[mac] = network.KnownDevice{MAC: mac, Name: " Laptop ", AddedAt: 1}
	raw, _ := json.Marshal(p)
	normalized, err := alarm.Decode(raw)
	if err != nil || normalized.KnownDevices[strings.ToUpper(mac)].Name != "Laptop" {
		t.Fatalf("MAC not normalized: %v", err)
	}
	for _, device := range []network.KnownDevice{{MAC: "bad", AddedAt: 1}, {MAC: testDeviceMAC, AddedAt: 0}, {MAC: testUnknownMAC, AddedAt: 1}} {
		p = alarm.DefaultPolicy()
		p.KnownDevices[testDeviceMAC] = device
		if alarm.Validate(p) == nil {
			t.Fatal("invalid registry accepted")
		}
	}
}
func TestDeviceListDeduplicatesAndRejectsMalformedSnapshots(t *testing.T) {
	now := int64(1800000000)
	in := deviceFixture(now, testDeviceMAC, testDeviceMAC)
	clients, err := connectedClients(in.State, now, alarm.DefaultPolicy())
	if err != nil || len(clients) != 1 {
		t.Fatal("duplicate client identities")
	}
	in.State["clients"].(map[string]any)["clients"] = []any{map[string]any{"mac": "bad"}}
	if _, err := connectedClients(in.State, now, alarm.DefaultPolicy()); err == nil {
		t.Fatal("malformed snapshot counted as empty network")
	}
}
func TestStatusSummaryIsCachedCompleteAndPreservesMissingValues(t *testing.T) {
	now := time.Now().Unix()
	w := newWatchdog(nil, nil, "")
	watchDevice(w, testDeviceMAC)
	in := deviceFixture(now, testDeviceMAC)
	for _, name := range watchdogNodes {
		m := in.NodeMetrics[name]
		m.CPUPercent = valuePtr(12.3)
		m.Load1 = valuePtr(0.75)
		in.NodeMetrics[name] = m
	}
	evalWatchdog(w, now, in)
	s := &server{watchdog: w}
	w.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("GET summary fetched telemetry"); return nil, nil })}
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/status/summary", nil))
		if rec.Code != 200 {
			t.Fatal(rec.Body.String())
		}
		var summary statusSummary
		decodeWatchdogJSON(t, rec.Body.String(), &summary)
		if *summary.Sensors.TempC != 24 || summary.Sensors.LightClassification != "dim" || *summary.Cudy.Quota.UsedPct != 20 || len(summary.Nodes) != 2 || *summary.Nodes[0].CPUPercent != 12.3 || *summary.Nodes[0].Disk.UsedPct != 30 || !summary.Cudy.Clients[0].Trusted || summary.Cudy.Clients[0].FriendlyName != "Test device" || summary.Watchdog.Counts["info"] != 1 {
			t.Fatalf("incomplete summary: %+v", summary)
		}
	}
	delete(in.SensorValues, "sensor_temp_c")
	m := in.NodeMetrics["the-bear"]
	m.CPUPercent = nil
	in.NodeMetrics["the-bear"] = m
	evalWatchdog(w, now+30, in)
	summary := w.statusSummary(now + 30)
	if summary.Sensors.TempC != nil || summary.Nodes[0].CPUPercent != nil {
		t.Fatal("missing value became zero")
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/api/status/summary", nil))
	if rec.Code != 405 {
		t.Fatal("summary accepts mutation")
	}
}
func TestStatusSummaryQueriesCPUAndLoadViaPrometheus(t *testing.T) {
	w := newWatchdog(nil, nil, "")
	w.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query().Get("query")
		if !strings.Contains(q, "node_cpu_seconds_total") && !strings.Contains(q, "node_load1") {
			t.Error(q)
		}
		if !strings.Contains(q, "group_left(nodename)") {
			t.Error("missing node join")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"nodename":"the-bear"},"value":[1,"12.5"]},{"metric":{"nodename":"vaio-server"},"value":[1,"6.5"]}]}}`))}, nil
	})}
	in := watchdogFixture(time.Now().Unix())
	w.collectSummaryMetrics(context.Background(), &in)
	if *in.NodeMetrics["the-bear"].CPUPercent != 12.5 || *in.NodeMetrics["vaio-server"].Load1 != 6.5 {
		t.Fatal("CPU/load missing")
	}
}
func TestDeviceHistoryHasBoundedRAMState(t *testing.T) {
	w := isolatedWatchdog("unknown_device_joined")
	now := int64(1800000000)
	for i := 0; i < 1100; i++ {
		w.states[fmt.Sprintf("unknown_device_joined:02:00:%02X:%02X:00:00", i/256, i%256)] = &alarmState{Changed: now - 10, Holds: map[string]int64{}, Latched: map[string]bool{}}
	}
	evalWatchdog(w, now, deviceFixture(now))
	if len(w.states) > maxWatchdogStates {
		t.Fatal("unbounded MAC history")
	}
}

func TestMigrationBlocksConcurrentPolicyAndMuteWrites(t *testing.T) {
	s := policyServer()
	s.watchdog.initializing = true
	if rec := requestPolicy(t, s, "/api/watchdog", alarm.DefaultPolicy(), "test", nil); rec.Code != 503 {
		t.Fatal("initializing policy was editable")
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/mute", strings.NewReader(`{"minutes":30}`)))
	if rec.Code != 503 {
		t.Fatal("mute bypassed migration")
	}
	if readOnly := s.watchdog.snapshot(0, false, false)["readOnly"]; readOnly != true {
		t.Fatal("initializing UI should be read-only")
	}
}

func TestClientMigrationRejectsPartialEmptySnapshot(t *testing.T) {
	now := time.Now().Unix()
	in := deviceFixture(now)
	in.State["clients"].(map[string]any)["count"] = float64(10)
	if _, err := connectedClients(in.State, now, alarm.DefaultPolicy()); err == nil {
		t.Fatal("partial empty snapshot accepted for seeding")
	}
}

func TestBusiestClientIdentityAndLinkType(t *testing.T) {
	w := isolatedWatchdog("cudy_bandwidth_hog")
	now := int64(1800000000)
	p := w.policySnapshot()
	p.KnownDevices["02:00:00:00:00:01"] = network.KnownDevice{Name: "Trusted laptop"}
	in := deviceFixture(now)
	alarm.Object(in.State["clients"])["clients"] = []any{
		map[string]any{"mac": "04:00:00:00:00:02", "hostname": "dhcp-host", "conn_type": "WiFi 5G", "up_kbps": 1500},
		map[string]any{"mac": "02:00:00:00:00:01", "hostname": "old-hostname", "conn_type": "Wired", "down_kbps": 1500},
		map[string]any{"mac": "88:00:00:00:00:01", "conn_type": "Wired"},
		map[string]any{"mac": "00:00:00:00:00:03", "status": "Offline", "down_kbps": 50000},
	}
	alarm.Object(in.State["clients"])["count"] = 4
	clients, err := connectedClients(in.State, now, p)
	if err != nil || len(clients) != 3 || clients[2].ConnectionLabel != "Wired LAN" || clients[2].Mbps == nil || *clients[2].Mbps != 0 || clients[1].ConnectionLabel != "Cudy Wi-Fi" {
		t.Fatalf("unexpected clients: %+v, %v", clients, err)
	}
	s := w.bandwidthSamples(now, p, in)[0]
	if s.Entity != "Trusted laptop" || s.Value == nil || *s.Value != 1.5 || !strings.Contains(s.Cause, "Wired LAN") || !strings.Contains(s.Cause, "[Randomized MAC]") {
		t.Fatalf("unexpected busiest client: %+v", s)
	}
}

func TestWatchdogV3AlarmDefaultsMigration(t *testing.T) {
	p := alarm.DefaultPolicy()
	p.AlarmDefaultsApplied = false
	p.KnownDevices["88:00:00:00:00:01"] = network.KnownDevice{MAC: "88:00:00:00:00:01", Name: "the-bear", WatchPresence: true, AddedAt: 123}
	p.NotifySeverities["minor"] = true
	p.NotifySeverities["info"] = true
	rule := p.Rules["cudy_quota"]
	rule.RecoverySec = 0
	rule.DurationSec = 0
	rule.Conditions[4].Enabled = true
	rule.Conditions[4].Severity = "major"
	p.Rules[rule.ID] = rule
	custom := p.Rules["room_temperature"]
	custom.DurationSec = 0
	p.Rules[custom.ID] = custom
	raw, _ := json.Marshal(p)
	store := &watchdogMemoryStore{payload: raw, version: 12}
	s := &server{st: store, watchdog: newWatchdog(nil, nil, ""), mutations: true}
	for range 2 {
		if err := s.prepareWatchdogPolicy(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	got := s.watchdog.policySnapshot()
	rule = got.Rules["cudy_quota"]
	if got.Rules[custom.ID].DurationSec != 0 || store.version != 13 || got.SchemaVersion != alarm.Schema || got.NotifySeverities["minor"] || got.NotifySeverities["info"] || !got.NotifySeverities["cleared"] || got.KnownDevices["88:00:00:00:00:01"].AddedAt != 123 || len(got.KnownDevices) != 1 || rule.DurationSec != 120 || rule.RecoverySec != 60 || rule.Conditions[4].Enabled || rule.Conditions[4].Severity != "info" {
		t.Fatalf("unexpected migrated policy: version=%d devices=%+v quota=%+v", store.version, got.KnownDevices, rule)
	}
}
