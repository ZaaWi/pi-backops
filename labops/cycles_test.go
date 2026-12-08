package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeCudyCyclesPreservesExistingData(t *testing.T) {
	start := time.Now().Unix() - 86400
	st := &watchdogMemoryStore{}
	s := &server{st: st}
	if err := s.normalizeCudyCycles(context.Background()); err != nil || st.version != 0 {
		t.Fatalf("empty ledger was initialized: %v, version %d", err, st.version)
	}
	st.payload = fmt.Appendf(nil, `{"cycles":[{"id":"legacy","label":"Operator plan","start_ts":%d,"end_ts":null,"allowance_bytes":12345,"notes":"keep"}]}`, start)
	st.version = 1
	for i := 0; i < 2; i++ {
		if err := s.normalizeCudyCycles(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	view, err := loadCudyCycles(context.Background(), st)
	if err != nil || view.Version != 2 || len(st.rows) != 1 || view.ActiveCycle == nil {
		t.Fatalf("unexpected normalization: %+v, audit=%+v, error=%v", view, st.rows, err)
	}
	active := view.ActiveCycle
	if active.ID != "legacy" || active.StartTS != start || active.AllowanceBytes != 12345 || active.AllowanceUnit != "GiB" ||
		active.Label != "Operator plan" || active.Notes != "keep" || active.NightWindow.Enabled || active.NightWindow.Mode != "zero_rated" {
		t.Fatalf("incorrect normalized cycle: %+v", active)
	}
	if strings.Contains(string(st.rows[0].Before), "allowance_unit") {
		t.Fatalf("audit did not preserve legacy document: %+v", st.rows[0])
	}
}

func TestCudyRenewCommitsCyclesAndAuditTogether(t *testing.T) {
	now := time.Now().Unix()
	oldStart, newStart := now-86400, now-60
	old := newCudyCycle(oldStart, 300*bytesPerGiB, "Outgoing plan")
	payload, err := json.Marshal(CudyCycleDoc{Cycles: []CudyCycle{old}})
	if err != nil {
		t.Fatal(err)
	}
	st := &watchdogMemoryStore{payload: payload, version: 1}
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("since") != strconv.FormatInt(oldStart, 10) ||
			r.URL.Query().Get("until") != strconv.FormatInt(newStart, 10) {
			t.Errorf("unexpected closing window: %s", r.URL)
		}
		fmt.Fprintf(w, `{"cycle":{"start":%d,"end":%d,"available":true,"start_ts":%d,"end_ts":%d,"delta_bytes":456,"source":"15m"}}`,
			oldStart, newStart, oldStart+60, newStart-60)
	}))
	defer usage.Close()
	s := &server{st: st, watchdog: newWatchdog(nil, nil, usage.URL)}
	post := func() *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"version":1,"reason":"Plan renewed","allowance_gib":350,"start_ts":%d,"label":"Renewed plan"}`, newStart)
		s.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/control/cudy-cycles/renew", strings.NewReader(body)))
		return rec
	}
	if rec := post(); rec.Code != http.StatusForbidden || st.version != 1 {
		t.Fatalf("read-only renewal: %d %s", rec.Code, rec.Body)
	}
	s.mutations = true
	st.fail = true
	if rec := post(); rec.Code != http.StatusServiceUnavailable || st.version != 1 || len(st.rows) != 0 || string(st.payload) != string(payload) {
		t.Fatalf("failed transaction changed state: %d %s", rec.Code, rec.Body)
	}
	st.fail = false
	rec := post()
	if rec.Code != http.StatusOK || st.version != 2 || len(st.rows) != 2 {
		t.Fatalf("renew: %d %s; audit=%+v", rec.Code, rec.Body, st.rows)
	}
	var view cudyCycleView
	decodeWatchdogJSON(t, rec.Body.String(), &view)
	if view.ActiveCycle == nil || view.ActiveCycle.Label != "Renewed plan" || view.ActiveCycle.AllowanceBytes != 350*bytesPerGiB ||
		view.ActiveCycle.StartTS != newStart || view.ActiveCycle.EndTS != nil || len(view.Cycles) != 2 {
		t.Fatalf("incorrect active cycle: %+v", view)
	}
	closed := view.Cycles[1]
	if closed.EndTS == nil || *closed.EndTS != newStart || closed.ClosedUsedBytes == nil || *closed.ClosedUsedBytes != 456 {
		t.Fatalf("incorrect closed cycle: %+v", closed)
	}
	var before, after, added CudyCycle
	decodeWatchdogJSON(t, string(st.rows[0].Before), &before)
	decodeWatchdogJSON(t, string(st.rows[0].After), &after)
	decodeWatchdogJSON(t, string(st.rows[1].After), &added)
	if before.ID != old.ID || before.EndTS != nil || after.ID != old.ID || after.EndTS == nil || *after.EndTS != newStart ||
		string(st.rows[1].Before) != "null" || added.ID != view.ActiveCycle.ID ||
		st.rows[0].Reason != "Plan renewed" || st.rows[1].Scope != cudyCyclesScope {
		t.Fatalf("incorrect audit diff: %+v", st.rows)
	}
	if stale := post(); stale.Code != http.StatusConflict || st.version != 2 || len(st.rows) != 2 {
		t.Fatalf("stale version changed cycles: %d %s", stale.Code, stale.Body)
	}
}

func TestWatchdogQuotaUsesLedgerBoundary(t *testing.T) {
	now := time.Now().Unix()
	start := now - 3*86400 - 123
	cycle := newCudyCycle(start, 200*bytesPerGiB, "")
	raw, err := json.Marshal(CudyCycleDoc{Cycles: []CudyCycle{cycle}})
	if err != nil {
		t.Fatal(err)
	}
	usageCalls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cudy/config":
			t.Error("queried legacy config with an active ledger")
		case "/api/cudy/usage":
			usageCalls++
			since := r.URL.Query().Get("since")
			if usageCalls == 1 && since != strconv.FormatInt(start, 10) {
				t.Errorf("usage since = %s, want %d", since, start)
			}
			fmt.Fprintf(w, `{"cycle":{"available":true,"start_ts":%s,"end_ts":%d,"delta_bytes":%d,"source":"15m"}}`,
				since, now, 50*int64(bytesPerGiB))
		default:
			fmt.Fprint(w, "{}")
		}
	}))
	defer api.Close()
	w := newWatchdog(nil, nil, api.URL)
	w.cycleStore = &watchdogMemoryStore{payload: raw, version: 1}
	p := WatchdogPolicy{Enabled: true, Rules: map[string]WatchdogRuleConfig{"cudy_quota": {Enabled: true}}}
	in := w.collect(context.Background(), p)
	in.Plan = map[string]any{"reset_day": 1, "plan_cap_bytes": 50 * float64(bytesPerGiB)}
	sample := w.quotaSample(now, in)
	if sample.Value == nil || *sample.Value != 25 || sample.PaceEligible || !strings.HasPrefix(sample.Trend, "Cycle day 4;") || usageCalls != 2 {
		t.Fatalf("quota did not use the active cycle: %+v; calls=%d", sample, usageCalls)
	}
}

func cycleRequest(t *testing.T, s *server, method, suffix, body string, want int) (*httptest.ResponseRecorder, cudyCycleView) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest(method, "/api/control/cudy-cycles"+suffix, strings.NewReader(body)))
	if rec.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, suffix, rec.Code, want, rec.Body)
	}
	var view cudyCycleView
	if want == http.StatusOK {
		decodeWatchdogJSON(t, rec.Body.String(), &view)
	}
	return rec, view
}

func TestCudyCycleCRUDAndRecompute(t *testing.T) {
	now := time.Now().Unix()
	var telemetryUp atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !telemetryUp.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		start, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		end, _ := strconv.ParseInt(r.URL.Query().Get("until"), 10, 64)
		fmt.Fprintf(w, `{"cycle":{"start":%d,"end":%d,"available":true,"start_ts":%d,"end_ts":%d,"delta_bytes":321,"coverage_pct":85,"source":"15m"}}`,
			start, end, start+60, end-60)
	}))
	defer api.Close()
	st := &watchdogMemoryStore{}
	s := &server{st: st, mutations: true, watchdog: newWatchdog(nil, nil, api.URL)}
	_, empty := cycleRequest(t, s, http.MethodGet, "", "", 200)
	if empty.Version != 0 || empty.ActiveCycle != nil || empty.Cycles == nil {
		t.Fatalf("unexpected empty ledger: %+v", empty)
	}
	_, added := cycleRequest(t, s, http.MethodPost, "", fmt.Sprintf(`{"version":0,"reason":"Plan","label":"Current","start_ts":%d,"allowance_value":1.125,"allowance_unit":"GB"}`, now-7200), 200)
	active := added.ActiveCycle
	if added.Version != 1 || active == nil || active.AllowanceBytes != 1_125_000_000 || active.AllowanceUnit != "GB" {
		t.Fatalf("incorrect decimal allowance: %+v", added)
	}
	_, added = cycleRequest(t, s, http.MethodPost, "", fmt.Sprintf(`{"version":1,"reason":"Plan","label":"Older","start_ts":%d,"end_ts":%d,"allowance_value":"1.25","allowance_unit":"GiB"}`, now-14400, now-7200), 200)
	old := added.Cycles[1]
	if old.ClosedSource != "pending_recompute" || old.AllowanceBytes != 5*bytesPerGiB/4 || added.Cycles[0].ID != active.ID {
		t.Fatalf("incorrect historical add: %+v", added)
	}
	cycleRequest(t, s, http.MethodPut, "", `{"reason":"Plan","label":"Missing ID"}`, 400)
	overlap, _ := cycleRequest(t, s, http.MethodPut, "", fmt.Sprintf(`{"id":%q,"reason":"Plan","start_ts":%d}`, active.ID, now-7201), 400)
	if !strings.Contains(overlap.Body.String(), "overlaps") || st.version != 2 {
		t.Fatalf("overlapping edit changed state: %s", overlap.Body)
	}
	_, edited := cycleRequest(t, s, http.MethodPut, "", fmt.Sprintf(`{"version":2,"id":%q,"reason":"Plan","start_ts":%d,"label":"Current edited","notes":"test","night_window":{"enabled":true,"start_time":"02:00","end_time":"08:00","mode":"zero_rated"}}`, active.ID, now-7190), 200)
	if edited.ActiveCycle.Label != "Current edited" || !edited.ActiveCycle.NightWindow.Enabled || *edited.Cycles[1].EndTS != now-7200 {
		t.Fatalf("incorrect active edit: %+v", edited)
	}
	_, edited = cycleRequest(t, s, http.MethodPut, "", fmt.Sprintf(`{"version":3,"id":%q,"reason":"Plan","start_ts":%d,"end_ts":%d,"label":"Older edited","allowance_value":2,"allowance_unit":"GB","notes":"edited history"}`, old.ID, now-15000, now-7250), 200)
	if got := edited.Cycles[1]; got.Label != "Older edited" || got.Notes != "edited history" || got.StartTS != now-15000 ||
		*got.EndTS != now-7250 || got.AllowanceBytes != 2_000_000_000 || got.ClosedSource != "pending_recompute" {
		t.Fatalf("incorrect historical edit: %+v", got)
	}

	telemetryUp.Store(true)
	cycleRequest(t, s, http.MethodPost, "/recompute", fmt.Sprintf(`{"id":%q,"reason":"Plan"}`, active.ID), 400)
	_, recomputed := cycleRequest(t, s, http.MethodPost, "/recompute", fmt.Sprintf(`{"version":4,"id":%q,"reason":"Plan"}`, old.ID), 200)
	if got := recomputed.Cycles[1]; got.ClosedUsedBytes == nil || *got.ClosedUsedBytes != 321 || *got.ClosedBillableBytes != 321 ||
		*got.ClosedNightBytes != 0 || *got.ClosedCoveragePct != 85 || got.ClosedAvgDailyBytes == nil || got.ClosedSource != "15m" {
		t.Fatalf("incorrect summary: %+v", got)
	}
	telemetryUp.Store(false)
	_, retained := cycleRequest(t, s, http.MethodPost, "/recompute", fmt.Sprintf(`{"version":5,"id":%q,"reason":"Plan"}`, old.ID), 200)
	if got := retained.Cycles[1]; got.ClosedUsedBytes == nil || *got.ClosedUsedBytes != 321 || got.ClosedSource != "15m" {
		t.Fatalf("failed recompute discarded stored observations: %+v", got)
	}
	cycleRequest(t, s, http.MethodDelete, "?id="+active.ID, `{"version":6,"reason":"Plan"}`, 409)
	cycleRequest(t, s, http.MethodDelete, "?id="+active.ID, `{"version":5,"reason":"Plan","confirm_no_active":true}`, 409)
	_, deleted := cycleRequest(t, s, http.MethodDelete, "?id="+active.ID, `{"version":6,"reason":"Plan","confirm_no_active":true}`, 200)
	if deleted.ActiveCycle != nil || len(deleted.Cycles) != 1 || string(st.rows[len(st.rows)-1].After) != "null" {
		t.Fatalf("incorrect active deletion: %+v %+v", deleted, st.rows)
	}
	cycleRequest(t, s, http.MethodGet, "", "", 200)
	_, deleted = cycleRequest(t, s, http.MethodDelete, "?id="+old.ID, `{"version":7,"reason":"Plan"}`, 200)
	if deleted.ActiveCycle != nil || deleted.Cycles == nil || len(deleted.Cycles) != 0 || len(st.rows) != 8 {
		t.Fatalf("incorrect empty ledger after delete: %+v %+v", deleted, st.rows)
	}
}

func TestCudyRenewWithUnavailableTelemetry(t *testing.T) {
	now := time.Now().Unix()
	old := newCudyCycle(now-3600, 245_000_000_000, "Current")
	old.AllowanceUnit = "GB"
	old.NightWindow = NightWindow{Enabled: true, StartTime: "21:30", EndTime: "05:45", Mode: "separate_pool", NightAllowanceBytes: new(int64(500))}
	raw, _ := json.Marshal(CudyCycleDoc{Cycles: []CudyCycle{old}})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer api.Close()
	st := &watchdogMemoryStore{payload: raw, version: 1}
	s := &server{st: st, mutations: true, watchdog: newWatchdog(nil, nil, api.URL)}
	_, renewed := cycleRequest(t, s, http.MethodPost, "/renew", `{"version":1,"reason":"abcd"}`, 200)
	active, closed := renewed.ActiveCycle, renewed.Cycles[1]
	if active.StartTS < now || active.StartTS > time.Now().Unix() || active.AllowanceBytes != old.AllowanceBytes ||
		active.AllowanceUnit != "GB" || !reflect.DeepEqual(active.NightWindow, old.NightWindow) ||
		closed.EndTS == nil || *closed.EndTS != active.StartTS || closed.ClosedSource != "pending_recompute" || len(st.rows) != 2 {
		t.Fatalf("incorrect fallback renewal: %+v", renewed)
	}
}

func TestNightWindowSerialization(t *testing.T) {
	window := NightWindow{Enabled: true, StartTime: "22:00", EndTime: "07:30", Mode: "separate_pool", NightAllowanceBytes: new(int64(2_000_000_000))}
	data, err := json.Marshal(window)
	if err != nil || string(data) != `{"enabled":true,"start_time":"22:00","end_time":"07:30","mode":"separate_pool","night_allowance_bytes":2000000000}` {
		t.Fatalf("night window serialization = %s (%v)", data, err)
	}
	var decoded NightWindow
	decodeWatchdogJSON(t, string(data), &decoded)
	if err = decoded.validate(); err != nil || !reflect.DeepEqual(window, decoded) {
		t.Fatalf("night window round trip = %+v (%v)", decoded, err)
	}
	decoded.EndTime = "7:30"
	if err = decoded.validate(); err == nil {
		t.Fatal("invalid clock format was accepted")
	}
}

func TestWatchdogZeroRatedUsageAndNightClosingSummary(t *testing.T) {
	now := time.Now().In(cudyLocation)
	day := now.AddDate(0, 0, -24)
	start := time.Date(day.Year(), day.Month(), day.Day(), 21, 30, 0, 0, cudyLocation).Unix()
	end := start + 11*3600
	cycle := newCudyCycle(start, 100*bytesPerGiB, "Current")
	cycle.NightWindow = NightWindow{Enabled: true, StartTime: "22:00", EndTime: "06:00", Mode: "zero_rated"}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/cudy/usage" || q.Get("night_start") != "22:00" || q.Get("night_end") != "06:00" ||
			q.Get("night_mode") != "zero_rated" || q.Get("since") != strconv.FormatInt(start, 10) || q.Get("until") != strconv.FormatInt(end, 10) {
			t.Errorf("unexpected canonical usage query %s", r.URL)
		}
		fmt.Fprintf(w, `{"cycle":{"available":true,"start":%d,"end":%d,"start_ts":%d,"end_ts":%d,"delta_bytes":%d,"billable_bytes":%d,"night_bytes":%d,"coverage_pct":%.15f,"source":"kernel_wan"}}`,
			start, end, start, end-1, 100*bytesPerGiB, 85*bytesPerGiB/4, 315*bytesPerGiB/4, 300.0/11)
	}))
	defer api.Close()
	w := newWatchdog(nil, nil, api.URL)
	measurement, err := w.measureCudyUsage(context.Background(), start, end, cycle.NightWindow)
	if err != nil || !measurement.Available || *measurement.Delta != 100*bytesPerGiB ||
		*measurement.Night != (10+65)*bytesPerGiB+15*bytesPerGiB/4 || *measurement.Billable+*measurement.Night != *measurement.Delta {
		t.Fatalf("incorrect split: %+v (%v)", measurement, err)
	}
	closed := (&server{watchdog: w}).summarizeCudyCycle(context.Background(), cycle, end)
	if closed.ClosedBillableBytes == nil || *closed.ClosedBillableBytes != *measurement.Billable || *closed.ClosedCoveragePct != 300.0/11 {
		t.Fatalf("incorrect closing summary: %+v", closed)
	}
	if closed.ClosedSource != "kernel_wan" || *closed.ClosedNightBytes != *measurement.Night {
		t.Fatalf("recompute did not record canonical WAN: %+v", closed)
	}

	in := watchdogInput{ActiveCycle: &cycle, Usage: measurement.watchdogUsage()}
	sample := w.quotaSample(now.Unix(), in)
	if sample.Value == nil || *sample.Value != 21.25 || !sample.PaceEligible ||
		!strings.Contains(sample.Cause, "21.25 / 100.00 GiB billable") || !strings.Contains(sample.Cause, "100.00 GiB total") {
		t.Fatalf("quota did not use billable traffic: %+v", sample)
	}
	billableSample := sample
	cycle.NightWindow.Mode = "separate_pool"
	if sample = w.quotaSample(now.Unix(), in); sample.Value == nil || *sample.Value != 100 {
		t.Fatalf("separate pool changed Watchdog quota: %+v", sample)
	}
	for _, threshold := range []float64{75, 90, 96} {
		condition := RuleCondition{Op: ">", Threshold: threshold}
		if conditionMatches(condition, WatchdogRule{}, billableSample, false) ||
			!conditionMatches(condition, WatchdogRule{}, sample, false) {
			t.Fatalf("quota threshold %.0f used the wrong counter", threshold)
		}
	}
	lowPace := RuleCondition{Op: "pace_low", Threshold: 25}
	if !conditionMatches(lowPace, WatchdogRule{}, billableSample, false) ||
		conditionMatches(lowPace, WatchdogRule{}, sample, false) {
		t.Fatal("low pace did not evaluate billable usage")
	}
}
