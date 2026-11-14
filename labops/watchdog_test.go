package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/redis/go-redis/v9"
	"gopkg.in/yaml.v3"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func decodeWatchdogJSON(t *testing.T, raw string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatal(err)
	}
}
func watchdogFixture(now int64) watchdogInput {
	in := watchdogInput{
		State: map[string]any{"cellular": map[string]any{"ts": float64(now), "connected": true, "band": float64(7), "ca_count": float64(2)}, "wan": map[string]any{"ts": float64(now), "connected": false}, "clients": map[string]any{"ts": float64(now), "clients": []any{}}},
		Plan:  map[string]any{"plan_cap_bytes": float64(1000), "reset_day": float64(1)}, Usage: map[string]any{"usage": map[string]any{"monthly_bytes": float64(0)}, "config": map[string]any{"monthly_stats_enabled": false}, "cycle": map[string]any{"available": true, "delta_bytes": float64(200), "start_ts": float64(now - 86400)}},
		Events: []map[string]any{}, EventSummary: map[string]any{"reconnects_24h": float64(10)}, Reboots: []map[string]any{}, Latest: map[string]int64{"sensor_temp_c": now, "sensor_humidity_pct": now, "sensor_analog": now}, Dirty: map[string]map[string]string{}, Workloads: map[string]deploymentList{}, Errors: map[string]string{}}
	_ = json.Unmarshal([]byte(`{"items":[{"metadata":{"name":"node-a"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`), &in.Nodes)
	_ = json.Unmarshal([]byte(`{"items":[{"metadata":{"name":"backup","creationTimestamp":"2026-11-14T03:15:00Z","ownerReferences":[{"kind":"CronJob","name":"postgres-backup"}]},"status":{"conditions":[{"type":"Complete","status":"True"}]}}]}`), &in.Jobs)
	return in
}
func isolatedWatchdog(id string) *watchdog {
	w := newWatchdog(nil, nil, "http://iot.invalid")
	p := defaultWatchdogPolicy()
	for key, r := range p.Rules {
		r.Enabled = key == id
		p.Rules[key] = r
	}
	w.setPolicy(p, 0, sourceDefault)
	return w
}
func evalWatchdog(w *watchdog, now int64, in watchdogInput) {
	w.evaluate(context.Background(), now, w.policySnapshot(), in)
}
func TestWatchdogDefaultsUseActualSchema(t *testing.T) {
	w := newWatchdog(nil, nil, "")
	evalWatchdog(w, 1800000000, watchdogFixture(1800000000))
	for id, c := range w.checks {
		want := "healthy"
		if id == "cudy_wired_wan" {
			want = "disabled"
		}
		if c.Status != want {
			t.Fatalf("%s: %+v", id, c)
		}
	}
	if len(w.checks) != len(watchdogRuleOrder) || w.policySnapshot().Recipients != "all" || *w.checks["cudy_quota_warn"].MeasuredValue != 20 || *w.checks["cudy_reconnects"].MeasuredValue != 0 {
		t.Fatal("wrong schema/defaults")
	}
}
func TestWatchdogConfiguredTimingSeverityAndRecovery(t *testing.T) {
	for _, id := range []string{"cudy_cellular_wan", "cudy_wired_wan", "cudy_band_ca", "cudy_bandwidth_hog", "cluster_node_health"} {
		t.Run(id, func(t *testing.T) {
			w := isolatedWatchdog(id)
			p := w.policySnapshot()
			r := p.Rules[id]
			r.DurationSec = 17
			r.CooldownSec = 120
			r.Severity = "info"
			p.Rules[id] = r
			w.setPolicy(p, 0, sourceDefault)
			now := int64(1800000000)
			for _, elapsed := range []int64{0, 16, 17, 30} {
				in := watchdogFixture(now + elapsed)
				switch id {
				case "cudy_cellular_wan":
					object(in.State["cellular"])["connected"] = false
				case "cudy_band_ca":
					object(in.State["cellular"])["band"] = float64(3)
				case "cudy_bandwidth_hog":
					object(in.State["clients"])["clients"] = []any{map[string]any{"mac": "test-client", "down_kbps": float64(35000)}}
				case "cluster_node_health":
					in.Nodes.Items[0].Status.Conditions[0].Status = "False"
				}
				evalWatchdog(w, now+elapsed, in)
				want := 0
				if elapsed >= 17 {
					want = 1
				}
				if len(w.alerts) != want {
					t.Fatalf("at %ds: %+v", elapsed, w.alerts)
				}
			}
			if w.alerts[0].Severity != "info" {
				t.Fatal("severity ignored")
			}
			in := watchdogFixture(now + 40)
			object(in.State["wan"])["connected"] = true
			evalWatchdog(w, now+40, in)
			if w.checks[id].Status != "healthy" || w.checks[id].LastStateChange != now+40 {
				t.Fatal("recovery not recorded")
			}
		})
	}
}
func TestWatchdogUnknownResetsTimerAndDisabledSkipsIO(t *testing.T) {
	w := isolatedWatchdog("cudy_cellular_wan")
	now := int64(1800000000)
	in := watchdogFixture(now)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now, in)
	in = watchdogFixture(now + 30)
	in.Errors["cudy_cellular_wan"] = "HTTP unavailable"
	evalWatchdog(w, now+30, in)
	if w.checks["cudy_cellular_wan"].Status != "unknown" {
		t.Fatal("source failure hidden")
	}
	in = watchdogFixture(now + 90)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now+90, in)
	if !w.checks["cudy_cellular_wan"].Pending || len(w.alerts) != 0 {
		t.Fatal("gap counted toward duration")
	}
	p := w.policySnapshot()
	for id, r := range p.Rules {
		r.Enabled = false
		p.Rules[id] = r
	}
	w.setPolicy(p, 1, sourceRedis)
	w.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("disabled rule fetched telemetry")
		return nil, nil
	})}
	in = w.collect(context.Background(), p)
	evalWatchdog(w, now+100, in)
	for _, c := range w.checks {
		if c.Status != "disabled" {
			t.Fatal("disabled rule evaluated")
		}
	}
}
func TestWatchdogReconnectWindowAndThreshold(t *testing.T) {
	now := int64(1800000000)
	w := isolatedWatchdog("cudy_reconnects")
	in := watchdogFixture(now)
	for _, v := range []struct {
		id string
		ts int64
	}{{"a", now - 100}, {"a", now - 100}, {"b", now - 90}, {"old", now - 3601}} {
		in.Events = append(in.Events, map[string]any{"id": v.id, "kind": "connectivity", "state": "up", "ts": float64(v.ts)})
	}
	evalWatchdog(w, now, in)
	if *w.checks["cudy_reconnects"].MeasuredValue != 2 {
		t.Fatal("event dedup/window failed")
	}
	in.Events = append(in.Events, map[string]any{"id": "c", "kind": "connectivity", "state": "up", "ts": float64(now)})
	evalWatchdog(w, now+1, in)
	if w.checks["cudy_reconnects"].Status != "firing" {
		t.Fatal("threshold ignored")
	}
	p := w.policySnapshot()
	r := p.Rules["cudy_reconnects"]
	r.Threshold = 4
	p.Rules[r.ID] = r
	w.setPolicy(p, 1, sourceRedis)
	evalWatchdog(w, now+2, in)
	if w.checks[r.ID].Status != "healthy" {
		t.Fatal("new threshold ignored")
	}
}
func TestWatchdogQuotaSensorsWorkloadsAndBackup(t *testing.T) {
	now := int64(1800000000)
	w := newWatchdog(nil, nil, "")
	in := watchdogFixture(now)
	object(in.Usage["cycle"])["delta_bytes"] = float64(960)
	in.Latest["sensor_temp_c"] = now - 601
	in.Dirty["sensor_cudy_rsrp"] = map[string]string{strconv.FormatInt(now-7201, 10): "2"}
	var rows deploymentList
	decodeWatchdogJSON(t, `{"items":[{"metadata":{"name":"postgres"},"spec":{"replicas":1},"status":{"readyReplicas":0}}]}`, &rows)
	in.Workloads["database/statefulsets"] = rows
	in.Workloads["mq-why/statefulsets"] = rows
	in.Jobs.Items[0].Status.Conditions[0].Type = "Failed"
	evalWatchdog(w, now, in)
	for _, id := range []string{"cudy_quota_warn", "cudy_quota_crit", "sensor_stream_stale", "ingestor_rollup_lag", "postgres_backup_health"} {
		if w.checks[id].Status != "firing" {
			t.Fatalf("%s did not fire", id)
		}
	}
	evalWatchdog(w, now+120, in)
	if *w.checks["cluster_workload_health"].MeasuredValue != 1 || w.checks["cluster_workload_health"].Status != "firing" {
		t.Fatal("workload/namespace policy ignored")
	}
}
func TestWatchdogCycleCalendar(t *testing.T) {
	start, end := watchdogCycleBounds(time.Date(2026, time.February, 28, 12, 0, 0, 0, time.UTC), 31)
	if time.Unix(start, 0).UTC().Day() != 28 || time.Unix(end, 0).UTC().Day() != 31 {
		t.Fatal("month-end cycle overflow")
	}
}

type watchdogFakeRedis struct {
	values map[string]int64
	calls  []string
	fail   bool
}

func (r *watchdogFakeRedis) Get(_ context.Context, key string) *redis.StringCmd {
	r.calls = append(r.calls, "GET "+key)
	return redis.NewStringResult(strconv.FormatInt(r.values[key], 10), nil)
}
func (r *watchdogFakeRedis) SetNX(_ context.Context, key string, value interface{}, ttl time.Duration) *redis.BoolCmd {
	r.calls = append(r.calls, "SET "+key)
	if r.fail {
		return redis.NewBoolResult(false, errors.New("unavailable"))
	}
	if ttl <= 0 {
		return redis.NewBoolResult(false, errors.New("TTL required"))
	}
	if _, ok := r.values[key]; ok {
		return redis.NewBoolResult(false, nil)
	}
	r.values[key] = value.(int64)
	return redis.NewBoolResult(true, nil)
}
func (r *watchdogFakeRedis) ZRangeWithScores(_ context.Context, key string, start, stop int64) *redis.ZSliceCmd {
	r.calls = append(r.calls, "ZRANGE "+key)
	cmd := redis.NewZSliceCmd(context.Background())
	cmd.SetVal([]redis.Z{{Score: 1800000000, Member: "1800000000:1"}})
	return cmd
}
func (r *watchdogFakeRedis) HGetAll(_ context.Context, key string) *redis.MapStringStringCmd {
	r.calls = append(r.calls, "HGETALL "+key)
	return redis.NewMapStringStringResult(map[string]string{}, nil)
}
func TestWatchdogCooldownRestartFallbackAndRing(t *testing.T) {
	rdb := &watchdogFakeRedis{values: map[string]int64{}}
	now := int64(1800000000)
	r := defaultWatchdogPolicy().Rules["cudy_band_ca"]
	for i := 0; i < 2; i++ {
		w := newWatchdog(nil, rdb, "")
		w.emit(context.Background(), now, r, r.ID, "test")
		if len(w.alerts) != 1-i {
			t.Fatal("restart cooldown lost")
		}
	}
	w := newWatchdog(nil, rdb, "")
	rdb.fail = true
	w.emit(context.Background(), now, r, "fallback", "test")
	w.emit(context.Background(), now, r, "fallback", "test")
	if len(w.alerts) != 1 {
		t.Fatal("fallback cooldown lost")
	}
	for i := 0; i < 120; i++ {
		w.emit(context.Background(), now, r, fmt.Sprint(i), "test")
	}
	if len(w.alerts) != 100 {
		t.Fatal("unbounded ring")
	}
}
func TestWatchdogCollectionContractAndRAMOnly(t *testing.T) {
	w := newWatchdog(nil, nil, "http://iot.invalid")
	p := w.policySnapshot()
	for id, r := range p.Rules {
		r.Enabled = r.Category == "cudy"
		p.Rules[id] = r
	}
	w.setPolicy(p, 0, sourceDefault)
	paths := []string{}
	w.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		body := `{}`
		switch req.URL.Path {
		case "/api/state":
			body = `{"cudy":{}}`
		case "/api/cudy/config":
			body = `{"plan_cap_bytes":1000,"reset_day":1}`
		case "/api/cudy/usage":
			if req.URL.Query().Get("since") == "" {
				t.Fatal("missing cycle boundary")
			}
			body = `{"cycle":{"available":true,"delta_bytes":20}}`
		case "/api/cudy/events":
			body = `{"events":[],"summary":{"reconnects_24h":3}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	in := w.collect(context.Background(), p)
	if len(paths) != 5 || number(in.EventSummary["reconnects_24h"]) != 3 {
		t.Fatalf("contract not read: %v", paths)
	}
	rdb := &watchdogFakeRedis{values: map[string]int64{}}
	w = isolatedWatchdog("sensor_stream_stale")
	p = w.policySnapshot()
	r := p.Rules["ingestor_rollup_lag"]
	r.Enabled = true
	p.Rules[r.ID] = r
	w.rdb = rdb
	w.collect(context.Background(), p)
	for _, call := range rdb.calls {
		if !strings.HasPrefix(call, "ZRANGE pi-mix:raw:") && !strings.HasPrefix(call, "HGETALL pi-mix:dirty:") {
			t.Fatal(call)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { w.run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown ignored")
	}
}

type watchdogMemoryStore struct {
	afterSave func()
	payload   []byte
	version   int64
	rows      []auditRow
	fail      bool
}

func (s *watchdogMemoryStore) load(context.Context, string) ([]byte, int64, string, error) {
	return append([]byte{}, s.payload...), s.version, sourceRedis, nil
}
func (s *watchdogMemoryStore) saveWithAudit(_ context.Context, scope string, payload []byte, version int64, actor, reason string, entries []auditEntry) error {
	if s.fail {
		return errors.New("durable commit failed")
	}
	s.payload = append([]byte{}, payload...)
	s.version = version
	for _, e := range entries {
		s.rows = append(s.rows, auditRow{Actor: actor, Scope: scope, Reason: reason, Field: e.Field, Before: e.Before, After: e.After})
	}
	if s.afterSave != nil {
		s.afterSave()
	}
	return nil
}
func (s *watchdogMemoryStore) auditOnly(_ context.Context, actor, scope, reason string, entries []auditEntry) error {
	if s.fail {
		return errors.New("audit failed")
	}
	for _, entry := range entries {
		s.rows = append(s.rows, auditRow{Actor: actor, Scope: scope, Reason: reason, Field: entry.Field, Before: entry.Before, After: entry.After})
	}
	return nil
}
func (s *watchdogMemoryStore) recentAudit(context.Context, int) ([]auditRow, error) {
	return s.rows, nil
}

func policyServer() *server {
	return &server{st: &watchdogMemoryStore{}, watchdog: newWatchdog(nil, nil, ""), reg: newRegistry(), mutations: true}
}
func requestPolicy(t *testing.T, s *server, path string, p WatchdogPolicy, reason string, version *int64) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"policy": p, "reason": reason}
	if version != nil {
		body["version"] = *version
	}
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("PUT", path, strings.NewReader(string(raw))))
	return rec
}
func TestWatchdogPolicyEndpointsAuditHotApplyAndFailures(t *testing.T) {
	s := policyServer()
	p := defaultWatchdogPolicy()
	r := p.Rules["cudy_band_ca"]
	r.Threshold = 3
	p.Rules[r.ID] = r
	for _, path := range []string{"/api/watchdog", "/api/watchdog/policy"} {
		rec := requestPolicy(t, s, path, p, "test", nil)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if s.watchdog.policySnapshot().Rules[r.ID].Threshold != 3 {
		t.Fatal("not hot-applied")
	}
	st := s.st.(*watchdogMemoryStore)
	if len(st.rows) < 2 || st.rows[0].Scope != "watchdog" {
		t.Fatal("missing field audit")
	}
	stale := int64(0)
	if rec := requestPolicy(t, s, "/api/watchdog", p, "test", &stale); rec.Code != 409 {
		t.Fatal("stale edit accepted")
	}
	if rec := requestPolicy(t, s, "/api/watchdog", p, "bad", nil); rec.Code != 400 {
		t.Fatal("short reason accepted")
	}
	st.fail = true
	p.Recipients = "self"
	if rec := requestPolicy(t, s, "/api/watchdog", p, "test", nil); rec.Code != 503 || s.watchdog.policySnapshot().Recipients != "all" {
		t.Fatal("failed commit changed memory")
	}
	s.mutations = false
	if rec := requestPolicy(t, s, "/api/watchdog", p, "test", nil); rec.Code != 403 {
		t.Fatal("read-only bypass")
	}
}
func TestWatchdogPolicyMigrationAndControlScope(t *testing.T) {
	p, changed, err := migrateWatchdogPolicy([]byte(`{"enabled":true,"recipients":"self","band_target":3,"sensor_stale_sec":900}`))
	if err != nil || !changed || p.Recipients != "all" || p.Rules["cudy_band_ca"].Threshold != 3 {
		t.Fatal("bad legacy migration")
	}
	p.Recipients = "self"
	raw, _ := json.Marshal(p)
	p, changed, err = migrateWatchdogPolicy(raw)
	if err != nil || changed || p.Recipients != "self" {
		t.Fatal("explicit self choice overwritten")
	}
	s := policyServer()
	raw, _ = json.Marshal(map[string]any{"doc": policyDoc(p), "reason": "test"})
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("PUT", "/api/control/watchdog", strings.NewReader(string(raw))))
	if rec.Code != 200 || s.watchdog.policySnapshot().Recipients != "self" {
		t.Fatalf("scope rejected structured policy: %d %s", rec.Code, rec.Body.String())
	}
}
func TestWatchdogPolicyValidation(t *testing.T) {
	for _, mutate := range []func(*WatchdogPolicy){func(p *WatchdogPolicy) { p.NotifyMinSeverity = "silent" }, func(p *WatchdogPolicy) { p.Recipients = "arbitrary" }, func(p *WatchdogPolicy) { p.IgnoredNamespaces = "BadNamespace" }, func(p *WatchdogPolicy) { r := p.Rules["cudy_band_ca"]; r.Threshold = 1.5; p.Rules[r.ID] = r }, func(p *WatchdogPolicy) { r := p.Rules["cudy_band_ca"]; r.CooldownSec = -1; p.Rules[r.ID] = r }, func(p *WatchdogPolicy) { delete(p.Rules, "sensor_stream_stale") }} {
		p := defaultWatchdogPolicy()
		mutate(&p)
		if validateWatchdogPolicy(p) == nil {
			t.Fatal("invalid policy accepted")
		}
	}
	raw, _ := json.Marshal(defaultWatchdogPolicy())
	raw = []byte(strings.Replace(string(raw), `"duration_sec":60`, `"duration_sec":1.2`, 1))
	if _, err := decodeWatchdogPolicy(raw); err == nil {
		t.Fatal("fractional duration accepted")
	}
}
func TestWatchdogSeverityFeedMuteAndTestAlert(t *testing.T) {
	s := policyServer()
	w := s.watchdog
	w.mu.Lock()
	w.appendAlert(100, "hog", "hog", "cudy", "info", "Info", "UI only")
	w.appendAlert(101, "cell", "cell", "cudy", "critical", "Critical", "Deliver")
	w.appendAlert(102, "hog2", "hog2", "cudy", "info", "Info", "UI only")
	w.mu.Unlock()
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/alerts?since=100", nil))
	var feed struct {
		Alerts []AlertEvent `json:"alerts"`
		Cursor struct {
			Timestamp int64    `json:"timestamp"`
			IDs       []string `json:"ids"`
		} `json:"cursor"`
	}
	decodeWatchdogJSON(t, rec.Body.String(), &feed)
	if len(feed.Alerts) != 1 || feed.Cursor.Timestamp != 102 {
		t.Fatal("severity filter/cursor wrong")
	}
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/watchdog", nil))
	var full struct {
		Alerts []AlertEvent `json:"alerts"`
	}
	decodeWatchdogJSON(t, rec.Body.String(), &full)
	if len(full.Alerts) != 3 {
		t.Fatal("UI-only alerts hidden")
	}
	for _, minutes := range []int{30, 0} {
		rec = httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/mute", strings.NewReader(fmt.Sprintf(`{"minutes":%d}`, minutes))))
		if rec.Code != 200 {
			t.Fatal(rec.Body.String())
		}
	}
	rows := s.st.(*watchdogMemoryStore).rows
	if len(rows) != 2 || rows[0].Actor != "signal-bot" {
		t.Fatal("mute audit missing")
	}
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/test", strings.NewReader(`{"reason":"test"}`)))
	if rec.Code != 200 || w.alerts[len(w.alerts)-1].Severity != "critical" {
		t.Fatal("test event failed")
	}
	s.mutations = false
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/test", nil))
	if rec.Code != 403 {
		t.Fatal("read-only test alert emitted")
	}
}
func TestWatchdogRBACNewNamespacesAreReadOnly(t *testing.T) {
	raw, err := os.ReadFile("rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
	found := map[string]bool{}
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			Rules []struct {
				Verbs []string `yaml:"verbs"`
			} `yaml:"rules"`
		}
		if err := decoder.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if doc.Kind != "Role" || !csvSet("cudy,database,monitoring")[doc.Metadata.Namespace] {
			continue
		}
		found[doc.Metadata.Namespace] = true
		for _, rule := range doc.Rules {
			if !reflect.DeepEqual(rule.Verbs, []string{"get", "list"}) {
				t.Fatalf("monitoring role grants mutation: %+v", rule)
			}
		}
	}
	if len(found) != 3 {
		t.Fatalf("missing monitoring roles: %v", found)
	}
}

func TestWatchdogNetworkPoliciesAndBotEnvironment(t *testing.T) {
	type port struct {
		Protocol string `yaml:"protocol"`
		Port     int    `yaml:"port"`
	}
	type rule struct {
		From  []networkPolicyPeer `yaml:"from"`
		To    []networkPolicyPeer `yaml:"to"`
		Ports []port              `yaml:"ports"`
	}
	type policy struct {
		Kind string `yaml:"kind"`
		Spec struct {
			Ingress  []rule `yaml:"ingress"`
			Egress   []rule `yaml:"egress"`
			Template struct {
				Spec struct {
					Containers []struct {
						Env []struct {
							Name  string `yaml:"name"`
							Value string `yaml:"value"`
						} `yaml:"env"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	hasPeer := func(rules []rule, namespace, label, value string, ingress bool) bool {
		for _, rule := range rules {
			tcp8080 := false
			for _, p := range rule.Ports {
				if p.Port == 8080 && p.Protocol == "TCP" {
					tcp8080 = true
				}
			}
			if !tcp8080 {
				continue
			}
			peers := rule.To
			if ingress {
				peers = rule.From
			}
			for _, peer := range peers {
				if peer.NamespaceSelector != nil && peer.PodSelector != nil && peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == namespace && peer.PodSelector.MatchLabels[label] == value {
					return true
				}
			}
		}
		return false
	}
	raw, err := os.ReadFile("networkpolicy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var labopsPolicy policy
	if err := yaml.Unmarshal(raw, &labopsPolicy); err != nil {
		t.Fatal(err)
	}
	if !hasPeer(labopsPolicy.Spec.Ingress, "integrations", "app.kubernetes.io/name", "signal-bot", true) || !hasPeer(labopsPolicy.Spec.Egress, "iot", "app", "api-server", false) {
		t.Fatal("missing narrow Watchdog network paths")
	}
	raw, err = os.ReadFile("../deploy/integrations/signal-bot.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	egress, environment := false, false
	for {
		var doc policy
		if err := dec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if doc.Kind == "NetworkPolicy" {
			egress = hasPeer(doc.Spec.Egress, "labops", "app.kubernetes.io/name", "labops", false)
		}
		if doc.Kind == "Deployment" {
			for _, container := range doc.Spec.Template.Spec.Containers {
				for _, env := range container.Env {
					if env.Name == "LABOPS_URL" && env.Value == "http://labops.labops.svc.cluster.local:8080" {
						environment = true
					}
				}
			}
		}
	}
	if !egress || !environment {
		t.Fatal("Signal bot missing LabOps URL or narrow egress")
	}
}

func TestWatchdogBootMigrationIsPersistedAndAudited(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &watchdogMemoryStore{payload: []byte(`{"enabled":true,"recipients":"self"}`), afterSave: cancel}
	s := &server{st: st, watchdog: newWatchdog(nil, nil, ""), mutations: true}
	s.runWatchdog(ctx)
	policy, err := decodeWatchdogPolicy(st.payload)
	if err != nil || policy.Recipients != "all" || st.version != 1 || len(st.rows) == 0 || st.rows[0].Actor != "system" {
		t.Fatalf("migration was not durable/audited: %v %+v", err, st)
	}
	if s.watchdog.policySnapshot().Recipients != "all" {
		t.Fatal("migration not applied in memory")
	}
}
func TestWatchdogMuteAndSeverityChangesKeepSustainedEvidence(t *testing.T) {
	w := isolatedWatchdog("cudy_cellular_wan")
	now := int64(1800000000)
	in := watchdogFixture(now)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now, in)
	p := w.policySnapshot()
	p.MutedUntil = now + 3600
	p.Recipients = "self"
	r := p.Rules["cudy_cellular_wan"]
	r.Severity = "warning"
	p.Rules[r.ID] = r
	w.setPolicy(p, 1, sourceRedis)
	in = watchdogFixture(now + 60)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now+60, in)
	if w.checks[r.ID].Status != "firing" {
		t.Fatal("delivery-only change reset sustained timer")
	}
}
