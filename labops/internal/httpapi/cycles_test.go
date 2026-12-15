package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	alarm "labops/internal/watchdog"
)

func TestWatchdogQuotaUsesLedgerBoundary(t *testing.T) {
	now := time.Now().Unix()
	start := now - 3*86400 - 123
	usageCalls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cudy/cycles":
			fmt.Fprintf(w, `{"active_cycle":{"id":"cycle-1","start_ts":%d,"allowance_bytes":%d}}`, start, 200*int64(bytesPerGiB))
		case "/api/cudy/config":
			t.Error("queried legacy config with an active ledger")
		case "/api/cudy/usage":
			usageCalls++
			since := r.URL.Query().Get("since")
			if usageCalls == 1 {
				if id := r.URL.Query().Get("cycle_id"); id != "cycle-1" {
					t.Errorf("usage cycle_id = %q, want cycle-1", id)
				}
				since = strconv.FormatInt(start, 10)
			}
			fmt.Fprintf(w, `{"cycle":{"available":true,"start_ts":%s,"end_ts":%d,"delta_bytes":%d,"source":"15m"}}`,
				since, now, 50*int64(bytesPerGiB))
		default:
			fmt.Fprint(w, "{}")
		}
	}))
	defer api.Close()
	w := newWatchdog(nil, nil, api.URL)
	p := alarm.Policy{Enabled: true, Rules: map[string]WatchdogRule{"cudy_quota": {Enabled: true}}}
	in := w.collect(context.Background(), p)
	in.Plan = map[string]any{"reset_day": 1, "plan_cap_bytes": 50 * float64(bytesPerGiB)}
	sample := w.quotaSample(now, in)
	if sample.Value == nil || *sample.Value != 25 || sample.PaceEligible || !strings.HasPrefix(sample.Trend, "Cycle day 4;") || usageCalls != 2 {
		t.Fatalf("quota did not use the active cycle: %+v; calls=%d", sample, usageCalls)
	}
}

func TestLabOpsCycleViewUsesPiMix(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != cudyCyclesPath {
			t.Errorf("unexpected pi-mix request: %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"version":7,"cycles":[],"active_cycle":null}`)
	}))
	defer api.Close()
	s := &server{watchdog: newWatchdog(nil, nil, api.URL)}
	mux := s.routes()
	for method, status := range map[string]int{http.MethodGet: http.StatusOK, http.MethodPost: http.StatusMethodNotAllowed} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/control/cudy-cycles", nil))
		if rec.Code != status || (status == http.StatusOK && !strings.Contains(rec.Body.String(), `"version":7`)) {
			t.Fatalf("%s: %d %s", method, rec.Code, rec.Body.String())
		}
	}
}
