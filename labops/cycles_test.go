package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSeedCudyCyclesIsIdempotent(t *testing.T) {
	const nov = int64(1794088800)
	const dec = int64(1796680800)
	st := &watchdogMemoryStore{}
	requests := 0
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/cudy/usage" || r.URL.Query().Get("since") != strconv.FormatInt(nov, 10) ||
			r.URL.Query().Get("until") != strconv.FormatInt(dec, 10) {
			t.Errorf("unexpected usage window: %s", r.URL)
		}
		fmt.Fprintf(w, `{"cycle":{"start":%d,"end":%d,"available":true,"start_ts":%d,"end_ts":%d,"delta_bytes":123,"source":"1h"}}`,
			nov, dec, nov+3600, dec-3600)
	}))
	defer usage.Close()
	s := &server{st: st, watchdog: newWatchdog(nil, nil, usage.URL)}

	for i := 0; i < 2; i++ {
		if err := s.seedCudyCycles(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	view, err := loadCudyCycles(context.Background(), st)
	if err != nil || view.Version != 1 || len(view.Cycles) != 2 || len(st.rows) != 2 || requests != 1 {
		t.Fatalf("unexpected seed result: %+v, audit=%+v, requests=%d, error=%v", view, st.rows, requests, err)
	}
	active, closed := view.Cycles[0], view.Cycles[1]
	if active.ID != "2026-12-08" || active.StartTS != dec || active.EndTS != nil || active.AllowanceBytes != 300*bytesPerGiB ||
		active.Timezone != cudyTimezone || closed.StartTS != nov || closed.EndTS == nil || *closed.EndTS != dec ||
		closed.ClosedUsedBytes == nil || *closed.ClosedUsedBytes != 123 ||
		closed.ClosedCoveragePct == nil || *closed.ClosedCoveragePct < 99 || *closed.ClosedCoveragePct >= 100 ||
		closed.ClosedAvgDailyBytes == nil || closed.ClosedSource != "1h" {
		t.Fatalf("incorrect seeded cycles: %+v %+v", active, closed)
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
