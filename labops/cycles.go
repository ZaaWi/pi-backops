package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // The LabOps runtime image is scratch.
	"unicode/utf8"
)

const (
	cudyCyclesScope = "cudy_cycles"
	cudyCyclesKey   = "pi-mix:cudy:cycles"
	cudyTimezone    = "Africa/Tripoli"
	bytesPerGiB     = 1 << 30
)

var cudyLocation = func() *time.Location {
	loc, err := time.LoadLocation(cudyTimezone)
	if err != nil {
		panic(err)
	}
	return loc
}()

type CudyCycle struct {
	ID                  string   `json:"id"`
	Label               string   `json:"label"`
	StartTS             int64    `json:"start_ts"`
	EndTS               *int64   `json:"end_ts"`
	Timezone            string   `json:"timezone"`
	AllowanceBytes      int64    `json:"allowance_bytes"`
	Notes               string   `json:"notes"`
	ClosedUsedBytes     *int64   `json:"closed_used_bytes,omitempty"`
	ClosedCoveragePct   *float64 `json:"closed_coverage_pct,omitempty"`
	ClosedAvgDailyBytes *float64 `json:"closed_avg_daily_bytes,omitempty"`
	ClosedSource        string   `json:"closed_source,omitempty"`
}

type CudyCycleDoc struct {
	Cycles []CudyCycle `json:"cycles"`
}

type cudyCycleView struct {
	CudyCycleDoc
	Version     int64      `json:"version"`
	ActiveCycle *CudyCycle `json:"active_cycle"`
}

type cudyCycleChange struct {
	Version        *int64   `json:"version"`
	Reason         string   `json:"reason"`
	ID             string   `json:"id"`
	StartTS        *int64   `json:"start_ts"`
	AllowanceGiB   *float64 `json:"allowance_gib"`
	AllowanceBytes *int64   `json:"allowance_bytes"`
	Label          *string  `json:"label"`
	Notes          *string  `json:"notes"`
}

func newCudyCycle(start, allowance int64, label string) CudyCycle {
	date := time.Unix(start, 0).In(cudyLocation)
	if label == "" {
		label = fmt.Sprintf("%s · %s GiB", date.Format("Jan 2006"), strconv.FormatFloat(float64(allowance)/bytesPerGiB, 'f', -1, 64))
	}
	return CudyCycle{ID: date.Format("2006-01-02"), Label: label, StartTS: start, Timezone: cudyTimezone, AllowanceBytes: allowance}
}

func loadCudyCycles(ctx context.Context, st runtimeStore) (cudyCycleView, error) {
	out := cudyCycleView{CudyCycleDoc: CudyCycleDoc{Cycles: []CudyCycle{}}}
	if st == nil {
		return out, errors.New("runtime store unavailable")
	}
	payload, version, _, err := st.load(ctx, cudyCyclesScope)
	if err != nil || len(payload) == 0 {
		return out, err
	}
	if err := json.Unmarshal(payload, &out.CudyCycleDoc); err != nil {
		return out, err
	}
	if len(out.Cycles) == 0 || out.Cycles[0].EndTS != nil || out.Cycles[0].StartTS <= 0 || out.Cycles[0].AllowanceBytes <= 0 {
		return out, errors.New("invalid Cudy cycle ledger")
	}
	out.Version, out.ActiveCycle = version, &out.Cycles[0]
	return out, nil
}

func (s *server) saveCudyCycles(ctx context.Context, doc CudyCycleDoc, version int64, actor, reason string, entries []auditEntry) error {
	payload, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return s.st.saveWithAudit(ctx, cudyCyclesScope, payload, version, actor, reason, entries)
}

func cycleAudit(before, after *CudyCycle) auditEntry {
	oldJSON, _ := json.Marshal(before)
	newJSON, _ := json.Marshal(after)
	return auditEntry{Field: "cycles." + after.ID, Before: oldJSON, After: newJSON}
}

// closeCudyCycle records a summary only for observations in the requested
// window. An empty history is valid; a failed or incompatible request isn't.
func (s *server) closeCudyCycle(ctx context.Context, cycle CudyCycle, end int64) (CudyCycle, error) {
	cycle.EndTS = &end
	cycle.ClosedUsedBytes, cycle.ClosedCoveragePct, cycle.ClosedAvgDailyBytes, cycle.ClosedSource = nil, nil, nil, ""
	var usage struct {
		Cycle struct {
			WindowStart int64  `json:"start"`
			WindowEnd   int64  `json:"end"`
			Available   bool   `json:"available"`
			Start       int64  `json:"start_ts"`
			End         int64  `json:"end_ts"`
			Delta       *int64 `json:"delta_bytes"`
			Source      string `json:"source"`
		} `json:"cycle"`
	}
	if s.watchdog == nil {
		return cycle, errors.New("pi-mix client unavailable")
	}
	path := fmt.Sprintf("/api/cudy/usage?since=%d&until=%d", cycle.StartTS, end)
	if err := s.watchdog.getJSON(ctx, path, &usage); err != nil {
		return cycle, err
	}
	u := usage.Cycle
	if u.WindowStart != cycle.StartTS || u.WindowEnd != end {
		return cycle, errors.New("pi-mix did not report the requested closing window")
	}
	if !u.Available {
		return cycle, nil
	}
	if u.Start < cycle.StartTS || u.End >= end || u.End <= u.Start || u.Delta == nil || *u.Delta < 0 || u.Source == "" {
		return cycle, errors.New("pi-mix returned an invalid closing summary")
	}
	span := float64(u.End - u.Start)
	cycle.ClosedUsedBytes = u.Delta
	cycle.ClosedCoveragePct = valuePtr(100 * span / float64(end-cycle.StartTS))
	cycle.ClosedAvgDailyBytes = valuePtr(float64(*u.Delta) * 86400 / span)
	cycle.ClosedSource = u.Source
	return cycle, nil
}

func (s *server) seedCudyCycles(ctx context.Context) error {
	view, err := loadCudyCycles(ctx, s.st)
	if err != nil || view.ActiveCycle != nil {
		return err
	}
	nov := time.Date(2026, time.November, 8, 0, 0, 0, 0, cudyLocation).Unix()
	dec := time.Date(2026, time.December, 8, 0, 0, 0, 0, cudyLocation).Unix()
	active := newCudyCycle(dec, 300*bytesPerGiB, "")
	closed, summaryErr := s.closeCudyCycle(ctx, newCudyCycle(nov, 300*bytesPerGiB, ""), dec)
	if summaryErr != nil {
		log.Printf("Cudy seed closing summary unavailable: %v", summaryErr)
	}
	doc := CudyCycleDoc{Cycles: []CudyCycle{active, closed}}
	err = s.saveCudyCycles(ctx, doc, 1, "labops", "Seed initial Cudy billing cycles", []auditEntry{cycleAudit(nil, &closed), cycleAudit(nil, &active)})
	if errors.Is(err, errStoreVersionConflict) {
		return nil // Another LabOps pod seeded while this one fetched usage.
	}
	return err
}

func (s *server) syncCudyCycles(ctx context.Context) {
	ticker := time.NewTicker(watchdogInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 25*time.Second)
		if err := s.seedCudyCycles(attempt); err != nil {
			log.Printf("Cudy cycle initialization: %v", err)
		} else if st, ok := s.st.(*store); ok {
			if err := st.syncCudyCycleMirror(attempt); err != nil {
				log.Printf("Cudy cycle mirror: %v", err)
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (change cudyCycleChange) allowance() (int64, error) {
	switch {
	case change.AllowanceBytes != nil && change.AllowanceGiB != nil:
		return 0, errors.New("provide one allowance field")
	case change.AllowanceBytes != nil:
		if *change.AllowanceBytes > 0 {
			return *change.AllowanceBytes, nil
		}
	case change.AllowanceGiB != nil:
		bytes := math.Round(*change.AllowanceGiB * bytesPerGiB)
		if bytes >= 1 && bytes < float64(math.MaxInt64) {
			return int64(bytes), nil
		}
	default:
		return 0, nil
	}
	return 0, errors.New("allowance must be positive and fit in bytes")
}

func (s *server) changeCudyCycles(ctx context.Context, doc *CudyCycleDoc, change cudyCycleChange, renew bool, now int64) ([]auditEntry, int, error) {
	bad := func(message string) ([]auditEntry, int, error) {
		return nil, http.StatusBadRequest, errors.New(message)
	}
	allowance, err := change.allowance()
	if err != nil {
		return bad(err.Error())
	}
	if change.StartTS != nil && (*change.StartTS <= 0 || *change.StartTS > now) {
		return bad("start_ts must be positive and at or before the current time")
	}

	active := doc.Cycles[0]
	if renew {
		if change.ID != "" {
			return bad("renewal always closes the active cycle")
		}
		if allowance == 0 {
			return bad("renewal requires an allowance")
		}
		start := now
		if change.StartTS != nil {
			start = *change.StartTS
		}
		if start <= active.StartTS {
			return bad("renewal must start after the active cycle")
		}
		label := ""
		if change.Label != nil {
			label = strings.TrimSpace(*change.Label)
		}
		next := newCudyCycle(start, allowance, label)
		ids := make(map[string]bool, len(doc.Cycles))
		for _, cycle := range doc.Cycles {
			ids[cycle.ID] = true
		}
		baseID := next.ID
		for suffix := 2; ids[next.ID]; suffix++ {
			next.ID = baseID + "-" + strconv.Itoa(suffix)
		}
		if change.Notes != nil {
			next.Notes = *change.Notes
		}
		closed, err := s.closeCudyCycle(ctx, active, start)
		if err != nil {
			return nil, http.StatusBadGateway, err
		}
		doc.Cycles[0] = closed
		doc.Cycles = append([]CudyCycle{next}, doc.Cycles...)
		return []auditEntry{cycleAudit(&active, &closed), cycleAudit(nil, &next)}, 0, nil
	}

	for i, before := range doc.Cycles {
		if change.ID != "" && before.ID != change.ID {
			continue
		}
		if i > 0 && (change.Label != nil || change.StartTS != nil || allowance != 0) {
			return bad("historical cycles allow notes edits only")
		}
		after := before
		if change.Notes != nil {
			after.Notes = *change.Notes
		}
		if change.Label != nil {
			after.Label = strings.TrimSpace(*change.Label)
			if after.Label == "" {
				return bad("label cannot be empty")
			}
		}
		if allowance != 0 {
			after.AllowanceBytes = allowance
		}
		entries := []auditEntry{}
		if change.StartTS != nil && *change.StartTS != before.StartTS {
			after.StartTS = *change.StartTS
			if len(doc.Cycles) > 1 {
				previous := doc.Cycles[1]
				if after.StartTS <= previous.StartTS {
					return bad("active cycle must start after the previous cycle began")
				}
				closed, err := s.closeCudyCycle(ctx, previous, after.StartTS)
				if err != nil {
					return nil, http.StatusBadGateway, err
				}
				doc.Cycles[1] = closed
				entries = append(entries, cycleAudit(&previous, &closed))
			}
		}
		if after != before {
			doc.Cycles[i] = after
			entries = append(entries, cycleAudit(&before, &after))
		}
		return entries, 0, nil
	}
	return nil, http.StatusNotFound, errors.New("Cudy cycle not found")
}

func (s *server) cudyCyclesHandler(w http.ResponseWriter, r *http.Request) {
	renew := strings.HasSuffix(r.URL.Path, "/renew")
	if !renew && r.Method == http.MethodGet {
		view, err := loadCudyCycles(r.Context(), s.st)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "Cudy cycle ledger unavailable: "+safeError(err))
			return
		}
		writeJSON(w, http.StatusOK, view)
		return
	}
	method := http.MethodPut
	if renew {
		method = http.MethodPost
	}
	if r.Method != method {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.mutations {
		writeJSONError(w, http.StatusForbidden, "read-only mode: LABOPS_MUTATIONS is not enabled")
		return
	}
	var change cudyCycleChange
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&change); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body: "+safeError(err))
		return
	}
	reason := strings.TrimSpace(change.Reason)
	if utf8.RuneCountInString(reason) < 4 {
		writeJSONError(w, http.StatusBadRequest, "a change reason of at least 4 characters is required")
		return
	}
	view, err := loadCudyCycles(r.Context(), s.st)
	if err != nil || view.ActiveCycle == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Cudy cycle ledger unavailable")
		return
	}
	if change.Version != nil && *change.Version != view.Version {
		writeJSONError(w, http.StatusConflict, "cycle ledger changed; reload and retry")
		return
	}
	entries, status, err := s.changeCudyCycles(r.Context(), &view.CudyCycleDoc, change, renew, time.Now().Unix())
	if err != nil {
		writeJSONError(w, status, safeError(err))
		return
	}
	if len(entries) > 0 {
		view.Version++
		err = s.saveCudyCycles(r.Context(), view.CudyCycleDoc, view.Version, s.operator(), reason, entries)
		if errors.Is(err, errStoreVersionConflict) {
			writeJSONError(w, http.StatusConflict, "cycle ledger changed; reload and retry")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "Cudy cycle save failed: "+safeError(err))
			return
		}
		if s.watchdog != nil {
			select {
			case s.watchdog.wake <- struct{}{}:
			default:
			}
		}
	}
	view.ActiveCycle = &view.Cycles[0]
	writeJSON(w, http.StatusOK, view)
}
