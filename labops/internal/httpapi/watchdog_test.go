package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"labops/internal/audit"
	"labops/internal/db"
	"labops/internal/k8s"
	alarm "labops/internal/watchdog"

	"github.com/redis/go-redis/v9"
)

func decodeWatchdogJSON(t *testing.T, raw string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatal(err)
	}
}

type watchdogMemoryStore struct {
	afterSave func()
	payload   []byte
	version   int64
	rows      []audit.Row
	fail      bool
}

func (s *watchdogMemoryStore) Load(context.Context, string) ([]byte, int64, string, error) {
	return append([]byte{}, s.payload...), s.version, db.SourceRedis, nil
}
func (s *watchdogMemoryStore) SaveWithAudit(_ context.Context, scope string, payload []byte, version int64, actor, reason string, entries []audit.Entry) error {
	if s.fail {
		return errors.New("durable commit failed")
	}
	s.payload = append([]byte{}, payload...)
	s.version = version
	for _, e := range entries {
		s.rows = append(s.rows, audit.Row{Actor: actor, Scope: scope, Reason: reason, Field: e.Field, Before: e.Before, After: e.After})
	}
	if s.afterSave != nil {
		s.afterSave()
	}
	return nil
}
func (s *watchdogMemoryStore) AuditOnly(_ context.Context, actor, scope, reason string, entries []audit.Entry) error {
	if s.fail {
		return errors.New("audit failed")
	}
	for _, entry := range entries {
		s.rows = append(s.rows, audit.Row{Actor: actor, Scope: scope, Reason: reason, Field: entry.Field, Before: entry.Before, After: entry.After})
	}
	return nil
}
func (s *watchdogMemoryStore) RecentAudit(context.Context, audit.Filter) ([]audit.Row, error) {
	return s.rows, nil
}

func policyServer() *server {
	return &server{st: &watchdogMemoryStore{}, watchdog: newWatchdog(nil, nil, ""), reg: newRegistry(), mutations: true}
}
func requestPolicy(t *testing.T, s *server, path string, p alarm.Policy, reason string, version *int64) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"policy": p, "reason": reason}
	if version != nil {
		body["version"] = *version
	}
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("PUT", path, strings.NewReader(string(raw))))
	return rec
}
func TestWatchdogPolicyEndpointsAuditHotApplyAndFailures(t *testing.T) {
	s := policyServer()
	p := alarm.DefaultPolicy()
	r := p.Rules["cudy_band_ca"]
	r.Conditions[0].Threshold = 3
	p.Rules[r.ID] = r
	for _, path := range []string{"/api/watchdog", "/api/watchdog/policy"} {
		rec := requestPolicy(t, s, path, p, "test", nil)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if s.watchdog.policySnapshot().Rules[r.ID].Conditions[0].Threshold != 3 {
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
	p, changed, err := alarm.Migrate([]byte(`{"enabled":true,"recipients":"self","band_target":3,"sensor_stale_sec":900}`))
	if err != nil || !changed || p.Recipients != "self" || p.Rules["cudy_band_ca"].Conditions[0].Threshold != 3 {
		t.Fatal("bad legacy migration")
	}
	p.Recipients = "self"
	raw, _ := json.Marshal(p)
	p, changed, err = alarm.Migrate(raw)
	if err != nil || changed || p.Recipients != "self" {
		t.Fatal("explicit self choice overwritten")
	}
	s := policyServer()
	raw, _ = json.Marshal(map[string]any{"doc": alarm.PolicyDoc(p), "reason": "test"})
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("PUT", "/api/control/watchdog", strings.NewReader(string(raw))))
	if rec.Code != 200 || s.watchdog.policySnapshot().Recipients != "self" {
		t.Fatalf("scope rejected structured policy: %d %s", rec.Code, rec.Body.String())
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
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/alerts?since=100", nil))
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
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/watchdog", nil))
	var full struct {
		Alerts []AlertEvent `json:"alerts"`
	}
	decodeWatchdogJSON(t, rec.Body.String(), &full)
	if len(full.Alerts) != 3 {
		t.Fatal("UI-only alerts hidden")
	}
	for _, minutes := range []int{30, 0} {
		rec = httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/mute", strings.NewReader(fmt.Sprintf(`{"minutes":%d}`, minutes))))
		if rec.Code != 200 {
			t.Fatal(rec.Body.String())
		}
	}
	rows := s.st.(*watchdogMemoryStore).rows
	if len(rows) != 2 || rows[0].Actor != "signal-bot" {
		t.Fatal("mute audit missing")
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/test", strings.NewReader(`{"reason":"test"}`)))
	if rec.Code != 200 || w.alerts[len(w.alerts)-1].Severity != "critical" {
		t.Fatal("test event failed")
	}
	s.mutations = false
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/test", nil))
	if rec.Code != 403 {
		t.Fatal("read-only test alert emitted")
	}
}
func TestWorkloadReadsAndScopedRuntimeWrites(t *testing.T) {
	type resource struct {
		Kind     string
		Metadata struct{ Name, Namespace string }
		Rules    []struct {
			Resources, Verbs []string
			ResourceNames    []string `yaml:"resourceNames"`
		}
		Subjects []struct{ Kind, Name, Namespace string }
		RoleRef  struct{ Kind, Name string } `yaml:"roleRef"`
	}
	platform := readManifest[resource](t, "../../../k8s/platform-rbac/labops-observability.yaml")
	workloads := readManifest[resource](t, "../../../k8s/labops.yaml")
	found := make(map[string]bool)
	logBindings := make(map[string]bool)
	const logRole = "backops-labops-pod-logs"
	logRoleFound := false
	for _, doc := range append(platform, workloads...) {
		switch doc.Kind {
		case "Role", "ClusterRole":
			if doc.Metadata.Name == logRole {
				if doc.Kind != "ClusterRole" || len(doc.Rules) != 1 ||
					!slices.Equal(doc.Rules[0].Resources, []string{"pods/log"}) ||
					!slices.Equal(doc.Rules[0].Verbs, []string{"get"}) {
					t.Fatalf("unexpected pod log role: %+v", doc)
				}
				logRoleFound = true
				continue
			}
			for _, rule := range doc.Rules {
				if doc.Kind == "ClusterRole" {
					if !slices.Equal(rule.Verbs, []string{"get", "list"}) {
						t.Fatalf("unscoped writes %+v", rule)
					}
					continue
				}
				allowed := map[string][]string{"backops/secrets": {"signal-bot-runtime"}, "backops/configmaps": {"signal-bot-config"}}
				key := doc.Metadata.Namespace + "/" + strings.Join(rule.Resources, ",")
				verbs := []string{"get", "update", "patch"}
				if len(rule.ResourceNames) == 0 || !slices.Equal(allowed[key], rule.ResourceNames) || !slices.Equal(rule.Verbs, verbs) {
					t.Fatalf("unexpected permissions: %+v", rule)
				}

			}
		case "ClusterRoleBinding":
			if doc.RoleRef.Name == logRole {
				t.Fatal("cluster-wide pod log binding")
			}
		case "RoleBinding":
			if doc.RoleRef.Name == logRole {
				if !slices.Contains(podLogNamespaces, doc.Metadata.Namespace) ||
					doc.RoleRef.Kind != "ClusterRole" || len(doc.Subjects) != 1 ||
					doc.Subjects[0].Kind != "ServiceAccount" || doc.Subjects[0].Name != "labops" ||
					doc.Subjects[0].Namespace != "backops" {
					t.Fatalf("unexpected pod log binding: %+v", doc)
				}
				logBindings[doc.Metadata.Namespace] = true
			}
			for _, subject := range doc.Subjects {
				if subject.Kind != "ServiceAccount" || subject.Name != "labops" || subject.Namespace != "backops" {
					continue
				}
				if doc.RoleRef.Kind == "ClusterRole" && doc.RoleRef.Name == "backops-labops-workload-read" {
					found[doc.Metadata.Namespace] = true
				}
				if doc.RoleRef.Kind == "Role" && doc.RoleRef.Name == "backops-labops-config-read" && doc.Metadata.Namespace == "llm-router" {
					t.Fatal("obsolete router binding")
				}
			}
		}
	}
	if !logRoleFound || len(logBindings) != len(podLogNamespaces) {
		t.Fatal("pod log RBAC does not match the endpoint allowlist")
	}
	for _, name := range []string{"backops", "pi-mix", "database", "monitoring", "dimora", "llm-router"} {
		if !found[name] {
			t.Errorf("missing read permission for %s", name)
		}
	}
}

func TestWatchdogDeploymentEnvironment(t *testing.T) {
	type deployment struct {
		Kind     string
		Metadata struct{ Name, Namespace string }
		Spec     struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name string
						Env  []struct{ Name, Value string }
					}
				}
			}
		}
	}
	for name, expected := range map[string]map[string]string{
		"labops": {
			"LABOPS_MUTATIONS":       "1",
			"INTEGRATIONS_NAMESPACE": "backops",
			"AI_CONTROL_URL":         "http://ai-control.llm-router.svc.cluster.local:8080",
		},
		"signal-bot": {
			"AI_CONTROL_URL": "http://ai-control.llm-router.svc.cluster.local:8080",
			"LABOPS_URL":     "http://labops.backops.svc.cluster.local:8080",
			"LLM_NAMESPACE":  "llm-router",
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := make(map[string]string)
			for _, doc := range readManifest[deployment](t, "../../../k8s/"+name+".yaml") {
				if doc.Kind != "Deployment" || doc.Metadata.Name != name || doc.Metadata.Namespace != "backops" {
					continue
				}
				for _, container := range doc.Spec.Template.Spec.Containers {
					if container.Name == name {
						for _, variable := range container.Env {
							env[variable.Name] = variable.Value
						}
					}
				}
			}
			for key, value := range expected {
				if env[key] != value {
					t.Errorf("%s = %q, want %q", key, env[key], value)
				}
			}
		})
	}
}

func watchdogFixture(now int64) watchdogInput {
	cycleStart, _ := watchdogCycleBounds(time.Unix(now, 0), 1)
	in := watchdogInput{State: map[string]any{"cellular": map[string]any{"ts": float64(now), "connected": true, "band": float64(7), "ca_count": float64(2)}, "wan": map[string]any{"ts": float64(now), "connected": false}, "clients": map[string]any{"ts": float64(now), "clients": []any{}}}, Plan: map[string]any{"plan_cap_bytes": float64(1000), "reset_day": float64(1)}, Usage: map[string]any{"cycle": map[string]any{"available": true, "delta_bytes": float64(200), "start_ts": float64(cycleStart)}}, RecentUsage: map[string]any{"cycle": map[string]any{"available": true, "delta_bytes": float64(1000000), "start_ts": float64(now - 3600), "end_ts": float64(now)}}, Events: []map[string]any{}, EventSummary: map[string]any{}, Latest: map[string]int64{}, SensorValues: map[string]float64{}, SensorErrors: map[string]string{}, RollupLag: new(int64(0)), NodeMetrics: map[string]nodeMetric{}, Workloads: map[string]k8s.DeploymentList{}, Errors: map[string]string{}}
	for name, v := range map[string]float64{"sensor_temp_c": 24, "sensor_humidity_pct": 50, "sensor_analog": 200} {
		in.Latest[name] = now
		in.SensorValues[name] = v
	}
	for _, node := range watchdogNodes {
		in.NodeMetrics[node] = nodeMetric{DiskSize: valuePtr(100), DiskFree: valuePtr(70), DiskAvailable: valuePtr(65), MemoryTotal: valuePtr(100), MemoryAvailable: valuePtr(60)}
	}
	_ = json.Unmarshal([]byte(`{"items":[{"metadata":{"name":"the-bear"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"vaio-server"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`), &in.Nodes)
	_ = json.Unmarshal([]byte(`{"items":[{"metadata":{"name":"backup","creationTimestamp":"2026-11-15T00:00:00Z","ownerReferences":[{"kind":"CronJob","name":"postgres-backup"}]},"status":{"conditions":[{"type":"Complete","status":"True"}]}}]}`), &in.Jobs)
	return in
}
func isolatedWatchdog(id string) *watchdog {
	w := newWatchdog(nil, nil, "")
	p := w.policySnapshot()
	for key, r := range p.Rules {
		r.Enabled = key == id
		p.Rules[key] = r
	}
	w.setPolicy(p, 0, db.SourceDefault)
	return w
}
func evalWatchdog(w *watchdog, now int64, in watchdogInput) {
	w.evaluate(context.Background(), now, w.policySnapshot(), in)
}
func TestWatchdogCatalogAndRealShapes(t *testing.T) {
	w := newWatchdog(nil, nil, "")
	now := int64(1800000000)
	evalWatchdog(w, now, watchdogFixture(now))
	if len(w.checks) != 23 {
		t.Fatal(len(w.checks))
	}
	for id, c := range w.checks {
		want := "healthy"
		if strings.HasPrefix(id, "cassetto_") {
			want = "unavailable"
		}
		if id == "ambient_light" || id == "cudy_wired_wan" {
			want = "disabled"
		}
		if c.Status != want {
			t.Fatalf("%s: %+v", id, c)
		}
	}
	if *w.checks["cudy_quota"].MeasuredValue != 20 || len(w.checks["sensor_streams_health"].Readings) != 3 || len(w.checks["node_disk_usage"].Readings) != 2 {
		t.Fatal("missing real metrics/entities")
	}
}
func TestWatchdogHoldsEscalationHysteresisAndClear(t *testing.T) {
	w := isolatedWatchdog("room_temperature")
	base := int64(1800000000)
	step := func(dt int64, value float64) {
		in := watchdogFixture(base + dt)
		in.SensorValues["sensor_temp_c"] = value
		evalWatchdog(w, base+dt, in)
	}
	step(0, 30)
	step(179, 30)
	if len(w.alerts) != 0 {
		t.Fatal("hold ignored")
	}
	step(180, 30)
	if len(w.alerts) != 1 || w.alerts[0].Severity != "minor" {
		t.Fatal(w.alerts)
	}
	step(200, 35)
	step(379, 35)
	if len(w.alerts) != 1 {
		t.Fatal("escalation hold ignored")
	}
	step(380, 35)
	if len(w.alerts) != 2 || w.alerts[1].Severity != "major" {
		t.Fatal(w.alerts)
	}
	step(400, 33.5)
	if w.checks["room_temperature"].Severity != "major" {
		t.Fatal("hysteresis ignored")
	}
	step(410, 33)
	if w.checks["room_temperature"].Severity != "minor" || len(w.alerts) != 2 {
		t.Fatal("downgrade spam")
	}
	step(420, 28.5)
	if w.checks["room_temperature"].Status != "firing" {
		t.Fatal("premature clear")
	}
	step(430, 28)
	step(489, 28)
	if len(w.alerts) != 2 || w.checks["room_temperature"].Status != "firing" {
		t.Fatal("incident cleared before the recovery hold")
	}
	step(490, 28)
	if len(w.alerts) != 3 || w.alerts[2].Severity != "cleared" || w.alerts[2].DurationSec != 490 || w.checks["room_temperature"].Flaps24h != 1 {
		t.Fatalf("bad recovery: %+v", w.alerts)
	}
	for _, e := range w.alerts {
		if e.ProbableCause == "" || e.Trend == "" || e.SuggestedAction == "" {
			t.Fatal("missing diagnostics")
		}
	}
}
func TestWatchdogLowBoundsAndCooldown(t *testing.T) {
	w := isolatedWatchdog("room_temperature")
	p := w.policySnapshot()
	r := p.Rules["room_temperature"]
	r.DurationSec = 0
	r.CooldownSec = 100
	p.Rules[r.ID] = r
	w.setPolicy(p, 0, db.SourceDefault)
	now := int64(1800000000)
	for _, dt := range []int64{0, 50, 100} {
		in := watchdogFixture(now + dt)
		in.SensorValues["sensor_temp_c"] = 9
		evalWatchdog(w, now+dt, in)
	}
	if len(w.alerts) != 2 || w.alerts[0].Severity != "major" {
		t.Fatal(w.alerts)
	}
	in := watchdogFixture(now + 110)
	in.SensorValues["sensor_temp_c"] = 10.5
	evalWatchdog(w, now+110, in)
	if w.checks[r.ID].Severity != "major" {
		t.Fatal("low hysteresis ignored")
	}
}
func TestWatchdogEntitiesUnavailableAndGapRecovery(t *testing.T) {
	w := isolatedWatchdog("node_disk_usage")
	now := int64(1800000000)
	p := w.policySnapshot()
	r := p.Rules["node_disk_usage"]
	r.DurationSec = 0
	p.Rules[r.ID] = r
	w.setPolicy(p, 0, db.SourceDefault)
	in := watchdogFixture(now)
	m := in.NodeMetrics["the-bear"]
	m.DiskFree = valuePtr(20)
	m.DiskAvailable = valuePtr(15)
	in.NodeMetrics["the-bear"] = m
	evalWatchdog(w, now, in)
	if w.states["node_disk_usage:the-bear"].Severity != "minor" || w.states["node_disk_usage:vaio-server"].Severity != "" {
		t.Fatal("entity isolation lost")
	}
	for _, dt := range []int64{30, 60, 90, 120} {
		in = watchdogFixture(now + dt)
		delete(in.NodeMetrics, "the-bear")
		evalWatchdog(w, now+dt, in)
	}
	c := w.checks[r.ID]
	if c.Status != "unavailable" || c.Readings[0].Value != nil || w.states["node_disk_usage:the-bear"].Severity != "minor" || len(w.alerts) != 2 || w.alerts[1].Severity != "minor" || !strings.HasSuffix(w.alerts[1].Key, ":telemetry") {
		t.Fatalf("gap mishandled: %+v %+v", c, w.alerts)
	}
	evalWatchdog(w, now+150, watchdogFixture(now+150))
	evalWatchdog(w, now+210, watchdogFixture(now+210))
	if len(w.alerts) != 4 || w.alerts[2].Severity != "cleared" || w.alerts[3].Severity != "cleared" {
		t.Fatal("diagnostic and incident recovery missing")
	}
}
func TestWatchdogExactSensorsQuotaAndWorkloads(t *testing.T) {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC).Unix()
	in := watchdogFixture(now)
	w := isolatedWatchdog("sensor_streams_health")
	in.Latest["sensor_analog"] = now - 950
	evalWatchdog(w, now, in)
	evalWatchdog(w, now+60, in)
	if w.states["sensor_streams_health:ldr"].Severity != "major" || !strings.Contains(w.alerts[0].ProbableCause, "sensor_analog") {
		t.Fatal(w.alerts)
	}
	w = isolatedWatchdog("cudy_quota")
	in = watchdogFixture(now)
	in.Usage["cycle"].(map[string]any)["delta_bytes"] = float64(970)
	evalWatchdog(w, now, in)
	evalWatchdog(w, now+120, in)
	if len(w.alerts) != 1 || w.alerts[0].Severity != "critical" {
		t.Fatal("quota not unified")
	}
	w = isolatedWatchdog("cudy_quota")
	in = watchdogFixture(now)
	evalWatchdog(w, now, in)
	evalWatchdog(w, now+120, in)
	if w.checks["cudy_quota"].Severity != "info" {
		t.Fatal("late-cycle low pace missing")
	}
	w = isolatedWatchdog("cudy_quota")
	enableStalledCondition(w)
	for _, dt := range []int64{0, 10799, 10800} {
		in = watchdogFixture(now + dt)
		in.RecentUsage["cycle"].(map[string]any)["delta_bytes"] = float64(0)
		evalWatchdog(w, now+dt, in)
	}
	if w.checks["cudy_quota"].Severity != "major" {
		t.Fatal("online stalled counter hold ignored")
	}
	w = isolatedWatchdog("cluster_workload_health")
	in = watchdogFixture(now)
	var rows k8s.DeploymentList
	_ = json.Unmarshal([]byte(`{"items":[{"metadata":{"name":"broken"},"spec":{"replicas":3},"status":{"availableReplicas":0}}]}`), &rows)
	in.Workloads["iot/deployments"] = rows
	evalWatchdog(w, now, in)
	evalWatchdog(w, now+120, in)
	if w.checks["cluster_workload_health"].Severity != "major" || !strings.Contains(w.alerts[0].ProbableCause, "broken") {
		t.Fatal("must count workloads, not replicas")
	}
}

type watchdogFakeRedis struct {
	values map[string]string
	claims map[string]bool
	calls  []string
	fail   bool
}

func (r *watchdogFakeRedis) Get(_ context.Context, key string) *redis.StringCmd {
	r.calls = append(r.calls, "GET "+key)
	if v, ok := r.values[key]; ok {
		return redis.NewStringResult(v, nil)
	}
	return redis.NewStringResult("", redis.Nil)
}
func (r *watchdogFakeRedis) Set(_ context.Context, key string, v interface{}, ttl time.Duration) *redis.StatusCmd {
	r.calls = append(r.calls, "SET "+key)
	if r.fail {
		return redis.NewStatusResult("", errors.New("offline"))
	}
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = fmt.Sprint(v)
	return redis.NewStatusResult("OK", nil)
}
func (r *watchdogFakeRedis) SetNX(_ context.Context, key string, v interface{}, ttl time.Duration) *redis.BoolCmd {
	r.calls = append(r.calls, "SETNX "+key)
	if r.fail {
		return redis.NewBoolResult(false, errors.New("offline"))
	}
	if r.claims == nil {
		r.claims = map[string]bool{}
	}
	if r.claims[key] {
		return redis.NewBoolResult(false, nil)
	}
	r.claims[key] = true
	return redis.NewBoolResult(true, nil)
}
func TestWatchdogPersistenceOnlyOnTransitionsAndRestart(t *testing.T) {
	w := isolatedWatchdog("node_disk_usage")
	st := &watchdogMemoryStore{}
	w.stateStore = st
	rdb := &watchdogFakeRedis{}
	w.rdb = rdb
	now := int64(1800000000)
	for i := int64(0); i < 5; i++ {
		evalWatchdog(w, now+i*30, watchdogFixture(now+i*30))
	}
	if st.version != 0 {
		t.Fatal("healthy ticks wrote PostgreSQL")
	}
	for _, dt := range []int64{150, 270} {
		in := watchdogFixture(now + dt)
		m := in.NodeMetrics["the-bear"]
		m.DiskFree = valuePtr(20)
		m.DiskAvailable = valuePtr(15)
		in.NodeMetrics["the-bear"] = m
		evalWatchdog(w, now+dt, in)
	}
	if st.version != 1 {
		t.Fatal("start transition not mirrored")
	}
	// Restore the latest RAM checkpoint and verify the original outage/cooldown.
	var hot struct {
		Version int64           `json:"version"`
		Payload json.RawMessage `json:"payload"`
	}
	decodeWatchdogJSON(t, rdb.values[watchdogStateKey], &hot)
	resumed := isolatedWatchdog("node_disk_usage")
	resumed.stateStore = st
	resumed.rdb = rdb
	if err := resumed.restoreState(hot.Payload, hot.Version); err != nil {
		t.Fatal(err)
	}
	in := watchdogFixture(now + 300)
	m := in.NodeMetrics["the-bear"]
	m.DiskFree = valuePtr(20)
	m.DiskAvailable = valuePtr(15)
	in.NodeMetrics["the-bear"] = m
	evalWatchdog(resumed, now+300, in)
	if resumed.checks["node_disk_usage"].DurationSec != 150 || len(resumed.alerts) != 1 || st.version != 1 {
		t.Fatal("restart lost state or spammed")
	}
	resumed.rdb = nil
	in = watchdogFixture(now + 2100)
	m = in.NodeMetrics["the-bear"]
	m.DiskFree = valuePtr(20)
	m.DiskAvailable = valuePtr(15)
	in.NodeMetrics["the-bear"] = m
	evalWatchdog(resumed, now+2100, in)
	if st.version != 1 || len(resumed.alerts) != 2 {
		t.Fatal("cooldown re-notification wrote PostgreSQL or failed to emit")
	}
	evalWatchdog(resumed, now+2130, watchdogFixture(now+2130))
	evalWatchdog(resumed, now+2190, watchdogFixture(now+2190))
	if st.version != 2 || resumed.alerts[len(resumed.alerts)-1].Severity != "cleared" {
		t.Fatal("clear transition missing")
	}
}
func TestWatchdogMigrationAuditAndStrictValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	st := &watchdogMemoryStore{payload: []byte(`{"enabled":true,"recipients":"self","muted_until":123,"ignored_namespaces":"test","band_target":3}`), afterSave: cancel}
	s := &server{st: st, watchdog: newWatchdog(nil, nil, ""), mutations: true}
	s.watchdog.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"cudy":{"clients":{"ts":%d,"clients":[]}}}`, time.Now().Unix()))), Header: http.Header{}}, nil
	})}
	s.runWatchdog(ctx)
	p, err := alarm.Decode(st.payload)
	if err != nil || p.Recipients != "self" || p.MutedUntil != 123 || p.IgnoredNamespaces != "test" || st.rows[0].Actor != "system-migration" {
		t.Fatalf("migration: %v %+v", err, st)
	}
	for _, change := range []func(*alarm.Policy){func(p *alarm.Policy) { delete(p.NotifySeverities, "cleared") }, func(p *alarm.Policy) {
		r := p.Rules["room_temperature"]
		r.Conditions[0].Severity = "warning"
		p.Rules[r.ID] = r
	}, func(p *alarm.Policy) { r := p.Rules["node_disk_usage"]; r.Hysteresis = -1; p.Rules[r.ID] = r }, func(p *alarm.Policy) {
		r := p.Rules["cudy_band_ca"]
		r.Conditions[0].Threshold = 1.5
		p.Rules[r.ID] = r
	}} {
		p := alarm.DefaultPolicy()
		change(&p)
		if alarm.Validate(p) == nil {
			t.Fatal("invalid policy accepted")
		}
	}
}
func TestWatchdogPrometheusAndPiMixHealth(t *testing.T) {
	w := isolatedWatchdog("node_disk_usage")
	w.promURL = "http://prom.invalid"
	w.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query().Get("query")
		if !strings.Contains(q, "group_left(nodename)") || !strings.Contains(q, `mountpoint="/"`) {
			t.Error(q)
		}
		body := `{"status":"success","data":{"resultType":"vector","result":[]}}`
		if !strings.Contains(q, "offset") {
			value := 100.0
			if strings.Contains(q, "free_bytes") {
				value = 24
			}
			if strings.Contains(q, "avail_bytes") {
				value = 19
			}
			body = fmt.Sprintf(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"nodename":"the-bear"},"value":[1,"%g"]}]}}`, value)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	in := watchdogFixture(1800000000)
	in.NodeMetrics = map[string]nodeMetric{}
	w.collectNodeMetrics(context.Background(), w.policySnapshot(), &in)
	evalWatchdog(w, 1800000000, in)
	if w.checks["node_disk_usage"].Status != "unavailable" || *w.checks["node_disk_usage"].Readings[0].Value != 76 {
		t.Fatal(w.checks["node_disk_usage"])
	}
	w = isolatedWatchdog("sensor_streams_health")
	policy := w.policySnapshot()
	rollup := policy.Rules["ingestor_rollup_lag"]
	rollup.Enabled = true
	policy.Rules["ingestor_rollup_lag"] = rollup
	rdb := &watchdogFakeRedis{}
	w.rdb = rdb
	now := time.Now().Unix()
	requests := 0
	w.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/api/internal/rollup-health" {
			t.Errorf("unexpected health request: %s %s", r.Method, r.URL.Path)
		}
		body := fmt.Sprintf(`{"oldest_dirty_lag_sec":42,"dirty_series_count":1,"streams":{"sensor_temp_c":{"last_seen":%d,"value":0}}}`, now)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	in = w.collect(context.Background(), policy)
	if requests != 1 || len(rdb.calls) != 0 || in.RollupLag == nil || *in.RollupLag != 42 ||
		in.DirtySeries != 1 || in.Latest["sensor_temp_c"] != now || in.SensorValues["sensor_temp_c"] != 0 ||
		in.SensorErrors["sensor_humidity_pct"] == "" {
		t.Fatalf("unexpected health or Redis use: %+v, requests=%d, Redis=%v", in, requests, rdb.calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w.run(ctx)
}

func TestWatchdogMinorDeliveryIndependentOfCriticalAndCleared(t *testing.T) {
	w := newWatchdog(nil, nil, "")
	p := w.policySnapshot()
	p.NotifySeverities = map[string]bool{"info": false, "minor": true, "major": false, "critical": false, "cleared": true}
	w.setPolicy(p, 0, db.SourceDefault)
	for i, s := range alarm.Severities {
		w.appendAlert(int64(100+i), "test", "test", "cluster", s, s, s)
	}
	delivery := w.snapshot(100, true, false)
	events := delivery["alerts"].([]AlertEvent)
	if len(events) != 2 || events[0].Severity != "minor" || events[1].Severity != "cleared" {
		t.Fatal(events)
	}
	if len(w.snapshot(0, false, false)["alerts"].([]AlertEvent)) != 5 {
		t.Fatal("UI lost filtered events")
	}
	for i := 0; i < 101; i++ {
		w.appendAlert(int64(200+i), "test", "test", "cluster", "info", "test", "test")
	}
	if len(w.alerts) != 100 {
		t.Fatal("unbounded alert history")
	}
}
func TestWatchdogLegacyPrototypePreservesCustomStates(t *testing.T) {
	raw := []byte(`{"schema_version":2,"enabled":true,"recipients":"self","notify_min_severity":"critical","muted_until":123456,"ignored_namespaces":"example","rules":{"cudy_band_ca":{"enabled":false,"threshold":3,"severity":"critical","duration_sec":42,"cooldown_sec":123},"cudy_quota_warn":{"enabled":false,"threshold":85},"cudy_quota_crit":{"enabled":false,"threshold":98},"sensor_stream_stale":{"enabled":false,"threshold":1200}}}`)
	p, migrated, err := alarm.Migrate(raw)
	r := p.Rules["cudy_band_ca"]
	if err != nil || !migrated || p.Recipients != "self" || p.MutedUntil != 123456 || p.IgnoredNamespaces != "example" || r.Enabled || r.Conditions[0].Threshold != 3 || r.Conditions[0].Severity != "critical" || r.DurationSec != 42 || r.CooldownSec != 123 || p.Rules["cudy_quota"].Enabled || p.Rules["sensor_streams_health"].Enabled || p.NotifySeverities["major"] {
		t.Fatalf("custom states lost: %v %+v", err, p)
	}
	encoded, _ := json.Marshal(p)
	_, again, err := alarm.Migrate(encoded)
	if err != nil || again {
		t.Fatal("migration not idempotent")
	}
}
func enableStalledCondition(w *watchdog) {
	p := w.policySnapshot()
	r := p.Rules["cudy_quota"]
	for i := range r.Conditions {
		if r.Conditions[i].Op == "stalled" {
			r.Conditions[i].Enabled = true
			r.Conditions[i].Severity = "major"
		}
	}
	p.Rules[r.ID] = r
	w.setPolicy(p, 0, db.SourceDefault)
}

func TestWatchdogStalledUnknownOfflineAndPaceCalendar(t *testing.T) {
	now := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC).Unix()
	w := isolatedWatchdog("cudy_quota")
	enableStalledCondition(w)
	in := watchdogFixture(now)
	in.RecentUsage = nil
	evalWatchdog(w, now, in)
	if w.checks["cudy_quota"].Status != "unavailable" {
		t.Fatal("missing hourly delta became zero")
	}
	in = watchdogFixture(now + 30)
	alarm.Object(in.State["cellular"])["connected"] = false
	in.RecentUsage = nil
	evalWatchdog(w, now+30, in)
	if w.checks["cudy_quota"].Status != "healthy" {
		t.Fatal("offline should not trigger counter stall")
	}
	in = watchdogFixture(now + 60)
	in.Plan["reset_day"] = float64(14)
	startOfCycle, _ := watchdogCycleBounds(time.Unix(now, 0), 14)
	alarm.Object(in.Usage["cycle"])["start_ts"] = startOfCycle
	evalWatchdog(w, now+60, in)
	if w.checks["cudy_quota"].Severity != "" {
		t.Fatal("pace notice before cycle day 22")
	}
	start, end := watchdogCycleBounds(time.Date(2026, 2, 28, 12, 0, 0, 0, time.UTC), 31)
	if time.Unix(start, 0).In(cudyLocation).Day() != 28 || time.Unix(end, 0).In(cudyLocation).Day() != 31 {
		t.Fatal("month-end cycle broken")
	}
}
func TestWatchdogSourceContractAndDisabledNoIO(t *testing.T) {
	w := newWatchdog(nil, nil, "http://iot.invalid")
	p := w.policySnapshot()
	for id, r := range p.Rules {
		r.Enabled = false
		p.Rules[id] = r
	}
	w.setPolicy(p, 0, db.SourceDefault)
	w.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatal("disabled policy made HTTP request")
		return nil, nil
	})}
	in := w.collect(context.Background(), p)
	evalWatchdog(w, 1800000000, in)
	for _, c := range w.checks {
		if c.Status != "disabled" {
			t.Fatal(c)
		}
	}
	w = isolatedWatchdog("cudy_quota")
	paths := []string{}
	now := time.Now().Unix()
	fixture := watchdogFixture(now)
	w.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.RequestURI())
		var data any
		switch r.URL.Path {
		case "/api/state":
			data = map[string]any{"cudy": fixture.State}
		case "/api/cudy/cycles":
			data = map[string]any{"version": 1, "active_cycle": nil}
		case "/api/cudy/config":
			data = fixture.Plan
		case "/api/cudy/usage":
			if r.URL.Query().Get("since") == strconv.FormatInt(now-3600, 10) {
				data = fixture.RecentUsage
			} else {
				data = fixture.Usage
			}
		default:
			t.Error(r.URL.Path)
		}
		raw, _ := json.Marshal(data)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw))), Header: http.Header{}}, nil
	})}
	in = w.collect(context.Background(), w.policySnapshot())
	evalWatchdog(w, now, in)
	if len(paths) != 5 || w.checks["cudy_quota"].Status == "unavailable" {
		t.Fatalf("bad actual API contract: %v %+v", paths, w.checks["cudy_quota"])
	}
}

func TestWatchdogRoutingSeverityAndLabelEditsKeepEvidence(t *testing.T) {
	w := isolatedWatchdog("room_temperature")
	base := int64(1800000000)
	in := watchdogFixture(base)
	in.SensorValues["sensor_temp_c"] = 30
	evalWatchdog(w, base, in)
	p := w.policySnapshot()
	p.MutedUntil = base + 3600
	r := p.Rules["room_temperature"]
	r.Conditions[0].Severity = "major"
	r.Conditions[0].Label = "Updated wording"
	p.Rules[r.ID] = r
	w.setPolicy(p, 1, db.SourceRedis)
	in = watchdogFixture(base + 180)
	in.SensorValues["sensor_temp_c"] = 30
	evalWatchdog(w, base+180, in)
	if len(w.alerts) != 1 || w.alerts[0].Severity != "major" || w.states["room_temperature:dht11_temperature"].Started != base {
		t.Fatal("saved policy reset evidence")
	}
}

func TestDisabledLimitsDisplayAlreadyCollectedTelemetry(t *testing.T) {
	w := newWatchdog(nil, nil, "")
	now := int64(1800000000)
	evalWatchdog(w, now, watchdogFixture(now))
	for id, value := range map[string]float64{"ambient_light": 200, "cudy_wired_wan": 0} {
		c := w.checks[id]
		if c.Status != "disabled" || len(c.Readings) != 1 || c.Readings[0].Status != "disabled" || *c.MeasuredValue != value {
			t.Fatalf("off alarm lost live telemetry: %+v", c)
		}
	}
	if _, ok := w.states["ambient_light:ldr"]; ok {
		t.Fatal("disabled alarm created incident state")
	}
}

func TestQuotaRejectsTruncatedHistory(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC).Unix()
	w := isolatedWatchdog("cudy_quota")
	for _, cycle := range []map[string]any{
		{"available": true, "source": "raw", "delta_bytes": 0, "start_ts": now - 15*3600},
		{"available": true, "source": "15m", "delta_bytes": 0, "start_ts": now - 13*3600 + 1},
		{"available": false, "reason": "insufficient_history_coverage"},
	} {
		in := watchdogFixture(now)
		in.Usage["cycle"] = cycle
		if s := w.quotaSample(now, in); s.Value != nil || s.Error != "Insufficient billing-cycle history coverage" {
			t.Fatalf("partial cycle was accepted: %+v", s)
		}
	}
}

func TestWatchdogCooldownSurvivesRecoveryAndRedisError(t *testing.T) {
	for _, fail := range []bool{true, false} {
		w := isolatedWatchdog("cudy_cellular_wan")
		rdb := &watchdogFakeRedis{fail: fail}
		w.rdb = rdb
		base := int64(1800000000)
		step := func(dt int64, up bool) {
			in := watchdogFixture(base + dt)
			alarm.Object(in.State["cellular"])["connected"] = up
			evalWatchdog(w, base+dt, in)
		}
		step(0, false)
		step(60, false)
		step(90, true)
		step(150, true)
		rdb.fail = true
		step(180, false)
		step(240, false)
		if len(w.alerts) != 2 || w.alerts[0].Severity != "critical" || w.alerts[1].Severity != "cleared" || w.checks["cudy_cellular_wan"].Status != "firing" {
			t.Fatalf("Redis initially failing %t: %+v", fail, w.alerts)
		}
	}
}

func TestCloudBackupUnconfigured(t *testing.T) {
	for _, id := range []string{"cloud_backup_health", "cloud_backup_freshness"} {
		w := isolatedWatchdog(id)
		w.api = fakeCredentialAPI(t)
		w.backups = &db.Store{}
		in := w.collect(t.Context(), w.policySnapshot())
		in.BackupStale, in.BackupStatus = true, "failed"
		for now := int64(1800000000); now <= 1800000180; now += 30 {
			evalWatchdog(w, now, in)
			c := w.checks[id]
			if c.Status != "unavailable" || len(c.Readings) != 1 || c.Readings[0].ProbableCause != "Cloud storage credentials not configured" || len(w.alerts) != 0 {
				t.Fatalf("%s: unexpected check %+v, alerts %d", id, c, len(w.alerts))
			}
		}
	}
}

var watchdogNodes = []string{"the-bear", "vaio-server"}
