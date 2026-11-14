package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"gopkg.in/yaml.v3"
)

func watchdogFixture(now int64) watchdogInput {
	return watchdogInput{
		State: map[string]any{
			"cellular": map[string]any{"ts": float64(now), "connected": true, "band": float64(7), "ca_count": float64(2)},
			"clients":  map[string]any{"ts": float64(now), "clients": []any{}},
			"modem":    map[string]any{"ts": float64(now), "reconnects_24h": float64(0)},
		},
		Usage:  map[string]any{"plan_cap_bytes": float64(1000), "used_bytes": float64(100), "cycle_start_ts": float64(now - 86400), "cycle_end_ts": float64(now + 86400)},
		Latest: map[string]int64{"sensor_temp_c": now, "sensor_humidity_pct": now, "sensor_analog": now},
		Dirty:  map[string]map[string]string{}, Workloads: map[string]deploymentList{}, Errors: map[string]string{},
	}
}

func isolatedWatchdog(domain string) *watchdog {
	w := newWatchdog(nil, nil, "http://iot.invalid")
	doc := watchdogScopeDefaults()
	for _, key := range []string{"cudy", "sensors", "cluster"} {
		doc[key+"_enabled"] = key == domain
	}
	w.setConfig(doc)
	return w
}

func evalWatchdog(w *watchdog, now int64, in watchdogInput) {
	w.evaluate(context.Background(), now, w.configSnapshot(), in)
}
func alertCount(w *watchdog, prefix string) int {
	count := 0
	for _, a := range w.alerts {
		if strings.HasPrefix(a.Key, prefix) {
			count++
		}
	}
	return count
}

func TestWatchdogCudySustainedRulesAndRecovery(t *testing.T) {
	for _, test := range []struct {
		name, key string
		seconds   int64
		mutate    func(watchdogInput)
	}{
		{"disconnect", "cudy.wan", 60, func(in watchdogInput) { object(in.State["cellular"])["connected"] = false }},
		{"band", "cudy.band_ca", 300, func(in watchdogInput) { object(in.State["cellular"])["band"] = float64(3) }},
		{"CA", "cudy.band_ca", 300, func(in watchdogInput) { object(in.State["cellular"])["ca_count"] = float64(1) }},
		{"hog", "cudy.hog.", 180, func(in watchdogInput) {
			object(in.State["clients"])["clients"] = []any{map[string]any{"mac": "client-a", "down_kbps": float64(20000), "up_kbps": float64(15000)}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := isolatedWatchdog("cudy")
			now := int64(1800000000)
			for _, elapsed := range []int64{0, test.seconds - 1, test.seconds} {
				in := watchdogFixture(now + elapsed)
				test.mutate(in)
				evalWatchdog(w, now+elapsed, in)
				want := 0
				if elapsed == test.seconds {
					want = 1
				}
				if got := alertCount(w, test.key); got != want {
					t.Fatalf("at %ds got %d alerts, want %d: %+v", elapsed, got, want, w.alerts)
				}
			}
			in := watchdogFixture(now + test.seconds + 30)
			test.mutate(in)
			evalWatchdog(w, now+test.seconds+30, in)
			if alertCount(w, test.key) != 1 {
				t.Fatal("cooldown did not suppress repeated alert")
			}
			evalWatchdog(w, now+test.seconds+60, watchdogFixture(now+test.seconds+60))
			for key, check := range w.checks {
				if strings.HasPrefix(key, test.key) && check.Status != "healthy" {
					t.Fatalf("check did not recover: %+v", check)
				}
			}
		})
	}
}

func TestWatchdogUnknownInputResetsSustainedTimer(t *testing.T) {
	w := isolatedWatchdog("cudy")
	now := int64(1800000000)
	in := watchdogFixture(now)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now, in)
	in = watchdogFixture(now + 30)
	in.Errors["cudy"] = "HTTP unavailable"
	evalWatchdog(w, now+30, in)
	in = watchdogFixture(now + 90)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now+90, in)
	if alertCount(w, "cudy.wan") != 0 {
		t.Fatal("missing observations counted as sustained downtime")
	}
	if w.checks["cudy.wan"].Status != "pending" {
		t.Fatal("expected a new pending interval")
	}
}

func TestWatchdogQuotaReconnectRebootAndStaleness(t *testing.T) {
	now := int64(1800000000)
	w := isolatedWatchdog("cudy")
	w.started = now
	in := watchdogFixture(now)
	in.Usage["used_bytes"] = float64(960)
	in.Events = []map[string]any{{"kind": "reboot", "ts": float64(now - 1)}, {"kind": "reboot", "ts": float64(now)}}
	evalWatchdog(w, now, in)
	if alertCount(w, "cudy.quota.") != 2 || alertCount(w, "cudy.reboot.") != 1 {
		t.Fatalf("quota/reboot rules: %+v", w.alerts)
	}
	evalWatchdog(w, now, in)
	if alertCount(w, "cudy.quota.") != 2 || alertCount(w, "cudy.reboot.") != 1 {
		t.Fatal("cycle/event deduplication failed")
	}
	in = watchdogFixture(now + 30)
	object(in.State["modem"])["reconnects_24h"] = float64(3)
	evalWatchdog(w, now+30, in)
	if alertCount(w, "cudy.reconnects") != 1 {
		t.Fatal("three reconnect deltas did not fire")
	}
	in = watchdogFixture(now + 3631)
	object(in.State["modem"])["reconnects_24h"] = float64(3)
	evalWatchdog(w, now+3631, in)
	if w.checks["cudy.reconnects"].Status != "healthy" {
		t.Fatal("reconnect window did not expire")
	}
	in = watchdogFixture(now)
	evalWatchdog(w, now+301, in)
	if alertCount(w, "cudy.collector_stale") != 1 || w.checks["cudy.band_ca"].Status != "unknown" {
		t.Fatal("stale collector was treated as fresh")
	}
}

func TestWatchdogSensorFreshnessAndDirtyBacklog(t *testing.T) {
	now := int64(1800000000)
	w := isolatedWatchdog("sensors")
	in := watchdogFixture(now)
	in.Latest["sensor_temp_c"] = now - 601
	delete(in.Latest, "sensor_humidity_pct")
	in.Dirty["sensor_cudy_rsrp"] = map[string]string{strconv.FormatInt(now-7201, 10): "2"}
	evalWatchdog(w, now, in)
	if alertCount(w, "sensors.") != 3 || w.checks["sensors.sensor_analog"].Status != "healthy" {
		t.Fatalf("unexpected sensor checks: %+v", w.checks)
	}
	in = watchdogFixture(now + 30)
	in.Errors["sensors.sensor_analog"] = "NOPERM"
	evalWatchdog(w, now+30, in)
	if w.checks["sensors.sensor_analog"].Status != "unknown" {
		t.Fatal("Redis error was misreported as health")
	}
}

func decodeWatchdogJSON(t *testing.T, raw string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatal(err)
	}
}
func TestWatchdogNodesWorkloadsAndBackup(t *testing.T) {
	now := int64(1800000000)
	w := isolatedWatchdog("cluster")
	in := watchdogFixture(now)
	decodeWatchdogJSON(t, `{"items":[{"metadata":{"name":"node-a"},"status":{"conditions":[{"type":"Ready","status":"True"},{"type":"MemoryPressure","status":"True"}]}},{"metadata":{"name":"node-b"},"status":{"conditions":[{"type":"Ready","status":"Unknown"}]}}]}`, &in.Nodes)
	var deployments deploymentList
	decodeWatchdogJSON(t, `{"items":[{"metadata":{"name":"api"},"spec":{"replicas":1},"status":{"availableReplicas":0}},{"metadata":{"name":"stopped"},"spec":{"replicas":0}}]}`, &deployments)
	in.Workloads["iot/deployments"] = deployments
	in.Workloads["mq-why/deployments"] = deployments
	var stateful deploymentList
	decodeWatchdogJSON(t, `{"items":[{"metadata":{"name":"postgres"},"spec":{"replicas":1},"status":{"readyReplicas":0}}]}`, &stateful)
	in.Workloads["database/statefulsets"] = stateful
	decodeWatchdogJSON(t, `{"items":[{"metadata":{"name":"backup-old","creationTimestamp":"2026-01-01T00:00:00Z","ownerReferences":[{"kind":"CronJob","name":"postgres-backup"}]},"status":{"conditions":[{"type":"Complete","status":"True"}]}},{"metadata":{"name":"backup-new","creationTimestamp":"2026-01-02T00:00:00Z","ownerReferences":[{"kind":"CronJob","name":"postgres-backup"}]},"status":{"conditions":[{"type":"Failed","status":"True"}]}}]}`, &in.Jobs)
	evalWatchdog(w, now, in)
	if alertCount(w, "cluster.node.") != 2 || alertCount(w, "cluster.backup.") != 1 {
		t.Fatal("node/backup checks failed")
	}
	if alertCount(w, "cluster.iot/deployments.") != 0 {
		t.Fatal("workload fired before sustained threshold")
	}
	evalWatchdog(w, now+120, in)
	if alertCount(w, "cluster.iot/deployments.api") != 1 || alertCount(w, "cluster.database/statefulsets.postgres") != 1 || alertCount(w, "cluster.mq-why") != 0 {
		t.Fatalf("workload checks: %+v", w.alerts)
	}
	// A later successful backup clears the previous job's firing state.
	in.Jobs.Items[1].Status.Conditions[0].Type = "Complete"
	evalWatchdog(w, now+150, in)
	if w.checks["cluster.backup.backup-new"].Status != "healthy" {
		t.Fatal("successful backup did not recover")
	}
}

type watchdogFakeRedis struct {
	values map[string]int64
	calls  []string
	fail   bool
}

func (r *watchdogFakeRedis) Get(_ context.Context, key string) *redis.StringCmd {
	r.calls = append(r.calls, "GET "+key)
	if r.fail {
		return redis.NewStringResult("", errors.New("unavailable"))
	}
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

func TestWatchdogCooldownSurvivesRestartAndRedisFailure(t *testing.T) {
	r := &watchdogFakeRedis{values: map[string]int64{}}
	now := int64(1800000000)
	for i := 0; i < 2; i++ {
		w := newWatchdog(nil, r, "")
		w.emit(context.Background(), now, "same", "cluster", "warning", "test", 3600)
		if len(w.alerts) != 1-i {
			t.Fatalf("restart %d: duplicate alert", i)
		}
	}
	w := newWatchdog(nil, r, "")
	r.fail = true
	for i := 0; i < 2; i++ {
		w.emit(context.Background(), now, "fallback", "cluster", "warning", "test", 3600)
	}
	if len(w.alerts) != 1 {
		t.Fatal("in-memory fallback cooldown failed")
	}
	for i := 0; i < 150; i++ {
		w.emit(context.Background(), now, fmt.Sprint(i), "cluster", "warning", "test", 3600)
	}
	if len(w.alerts) != 100 {
		t.Fatal("alert ring exceeded bounds")
	}
}

func TestWatchdogCollectionUsesOnlyReadOnlyRAMSources(t *testing.T) {
	r := &watchdogFakeRedis{values: map[string]int64{}}
	w := isolatedWatchdog("sensors")
	w.rdb = r
	in := w.collect(context.Background(), w.configSnapshot())
	if len(in.Latest) != 3 || len(in.Dirty) != len(watchdogDirtyMetrics()) {
		t.Fatalf("incomplete RAM metric collection: %+v", in)
	}
	for _, call := range r.calls {
		if !strings.HasPrefix(call, "ZRANGE pi-mix:raw:") && !strings.HasPrefix(call, "HGETALL pi-mix:dirty:") {
			t.Fatalf("unexpected telemetry command %s", call)
		}
	}
	w = isolatedWatchdog("cudy")
	paths := []string{}
	w.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.Host != "iot.invalid" {
			t.Fatal("unexpected telemetry target")
		}
		paths = append(paths, req.URL.Path)
		body := `{}`
		if req.URL.Path == "/api/state" {
			body = `{"cudy":{"cellular":{"connected":true}}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	w.collect(context.Background(), w.configSnapshot())
	if !reflect.DeepEqual(paths, []string{"/api/state", "/api/cudy/usage", "/api/cudy/events"}) {
		t.Fatalf("HTTP sources = %v", paths)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { w.run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watchdog ignored cancellation")
	}
}

type watchdogMemoryStore struct {
	payload []byte
	version int64
	rows    []auditRow
	fail    bool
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
	return nil
}
func (s *watchdogMemoryStore) auditOnly(context.Context, string, string, string, []auditEntry) error {
	return nil
}
func (s *watchdogMemoryStore) recentAudit(context.Context, int) ([]auditRow, error) {
	return s.rows, nil
}

func TestWatchdogHandlersAuditAndReadOnly(t *testing.T) {
	st := &watchdogMemoryStore{}
	w := newWatchdog(nil, nil, "")
	s := &server{st: st, watchdog: w, reg: newRegistry(), mutations: true}
	h := s.handler()
	w.emit(context.Background(), 100, "old", "cudy", "warning", "old", 100)
	w.emit(context.Background(), 101, "new", "cudy", "warning", "new", 100)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/alerts?since=101", nil))
	var response struct {
		Alerts []watchdogAlert `json:"alerts"`
		Checks []watchdogCheck `json:"checks"`
		Config watchdogConfig  `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || len(response.Alerts) != 1 || response.Alerts[0].Key != "new" || !response.Config.Enabled || response.Checks == nil {
		t.Fatalf("alerts response: %d %s", rec.Code, rec.Body.String())
	}
	for _, minutes := range []int{30, 0} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/mute", strings.NewReader(fmt.Sprintf(`{"minutes":%d}`, minutes))))
		if rec.Code != 200 {
			t.Fatalf("mute: %d %s", rec.Code, rec.Body.String())
		}
		cfg := w.configSnapshot()
		if (minutes == 0 && cfg.MutedUntil != 0) || (minutes > 0 && cfg.MutedUntil < time.Now().Unix()+1798) {
			t.Fatal("mute not applied")
		}
	}
	if len(st.rows) != 2 || st.rows[0].Actor != "signal-bot" || st.rows[0].Scope != "watchdog" || st.rows[0].Field != "muted_until" {
		t.Fatalf("missing mute audit: %+v", st.rows)
	}
	for _, body := range []string{`{}`, `{"minutes":-1}`, `{"minutes":1.5}`, `{"minutes":43201}`} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/mute", strings.NewReader(body)))
		if rec.Code != 400 {
			t.Fatalf("invalid mute accepted: %s", body)
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/alerts?since=invalid", nil))
	if rec.Code != 400 {
		t.Fatal("invalid cursor accepted")
	}
	st.fail = true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/mute", strings.NewReader(`{"minutes":30}`)))
	if rec.Code != 503 || w.configSnapshot().MutedUntil != 0 {
		t.Fatal("failed audit changed mute state")
	}
	s.mutations = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/alerts/mute", strings.NewReader(`{"minutes":30}`)))
	if rec.Code != 403 {
		t.Fatal("mute bypassed read-only mode")
	}
}

func TestWatchdogControlScopeValidationAndHotApply(t *testing.T) {
	st := &watchdogMemoryStore{}
	w := newWatchdog(nil, nil, "")
	s := &server{st: st, watchdog: w, reg: newRegistry(), mutations: true}
	doc := watchdogScopeDefaults()
	doc["band_target"] = float64(3)
	raw, _ := json.Marshal(map[string]any{"reason": "change target LTE band", "doc": doc})
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("PUT", "/api/control/watchdog", strings.NewReader(string(raw))))
	if rec.Code != 200 || w.configSnapshot().BandTarget != 3 || len(st.rows) != 1 {
		t.Fatalf("watchdog scope needs no Kubernetes writer: %d %s", rec.Code, rec.Body.String())
	}
	for key, value := range map[string]any{"enabled": "true", "hog_mbps": -1.0, "band_target": 1.2, "quota_warn_pct": 99.0, "recipients": "arbitrary", "ignored_namespaces": "BadNamespace", "extra": true} {
		doc := watchdogScopeDefaults()
		doc[key] = value
		if validateWatchdogDoc(doc) == nil {
			t.Fatalf("invalid %s accepted", key)
		}
	}
	if err := validateWatchdogDoc(watchdogScopeDefaults()); err != nil {
		t.Fatal(err)
	}
	key := (&store{}).redisKey("watchdog")
	if key != "pi-mix:gateway:config:watchdog" {
		t.Fatal(key)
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

func TestWatchdogDeliveryChangesPreserveSustainedEvidence(t *testing.T) {
	w := isolatedWatchdog("cudy")
	now := int64(1800000000)
	in := watchdogFixture(now)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now, in)
	raw, _ := json.Marshal(w.configSnapshot())
	var doc map[string]any
	json.Unmarshal(raw, &doc)
	doc["muted_until"] = float64(now + 3600)
	doc["recipients"] = "all"
	w.setConfig(doc)
	in = watchdogFixture(now + 60)
	object(in.State["cellular"])["connected"] = false
	evalWatchdog(w, now+60, in)
	if w.checks["cudy.wan"].Status != "firing" {
		t.Fatal("mute or recipients reset the sustained failure timer")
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

func TestWatchdogQuotaMonthEndAndNextCycle(t *testing.T) {
	start := time.Date(2026, time.January, 31, 0, 0, 0, 0, time.UTC).Unix()
	end := time.Date(2026, time.February, 28, 0, 0, 0, 0, time.UTC).Unix()
	if nextWatchdogCycle(start) != end {
		t.Fatal("billing cycle overflowed February")
	}
	w := isolatedWatchdog("cudy")
	now := start + 86400
	in := watchdogFixture(now)
	in.Usage = map[string]any{"cycle": map[string]any{"start_ts": float64(start), "used_bytes": float64(960), "cap_bytes": float64(1000)}}
	evalWatchdog(w, now, in)
	evalWatchdog(w, now+30, in)
	if alertCount(w, "cudy.quota.") != 2 {
		t.Fatal("quota repeated within a cycle")
	}
	in = watchdogFixture(end + 30)
	in.Usage = map[string]any{"cycle": map[string]any{"start_ts": float64(end), "used_bytes": float64(960), "cap_bytes": float64(1000)}}
	evalWatchdog(w, end+30, in)
	if alertCount(w, "cudy.quota.") != 4 {
		t.Fatal("new billing cycle did not reset tier suppression")
	}
}
