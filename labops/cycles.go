package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // The LabOps runtime image is scratch.
)

const (
	cudyCyclesScope = "cudy_cycles"
	cudyCyclesKey   = "pi-mix:cudy:cycles"
	cudyTimezone    = "Africa/Tripoli"
	bytesPerGB      = 1_000_000_000
	bytesPerGiB     = 1 << 30
)

var cudyLocation = func() *time.Location {
	loc, err := time.LoadLocation(cudyTimezone)
	if err != nil {
		panic(err)
	}
	return loc
}()

type NightWindow struct {
	Enabled             bool   `json:"enabled"`
	StartTime           string `json:"start_time"`
	EndTime             string `json:"end_time"`
	Mode                string `json:"mode"`
	NightAllowanceBytes *int64 `json:"night_allowance_bytes,omitempty"`
}

func (n NightWindow) validate() error {
	if n.Mode != "zero_rated" && n.Mode != "separate_pool" {
		return errors.New("night window mode must be zero_rated or separate_pool")
	}
	if n.NightAllowanceBytes != nil && (n.Mode != "separate_pool" || *n.NightAllowanceBytes <= 0) {
		return errors.New("night allowance must be positive and use separate_pool")
	}
	if !n.Enabled && n.StartTime == "" && n.EndTime == "" {
		return nil
	}
	_, _, err := n.times()
	return err
}

func (n NightWindow) times() (time.Time, time.Time, error) {
	start, firstErr := time.Parse("15:04", n.StartTime)
	end, lastErr := time.Parse("15:04", n.EndTime)
	if firstErr != nil || lastErr != nil || start.Format("15:04") != n.StartTime ||
		end.Format("15:04") != n.EndTime || start.Equal(end) {
		return start, end, errors.New("night window requires distinct start and end times in HH:MM format")
	}
	return start, end, nil
}

type CudyCycle struct {
	ID                  string      `json:"id"`
	Label               string      `json:"label"`
	StartTS             int64       `json:"start_ts"`
	EndTS               *int64      `json:"end_ts"`
	Timezone            string      `json:"timezone"`
	AllowanceBytes      int64       `json:"allowance_bytes"`
	AllowanceUnit       string      `json:"allowance_unit"`
	NightWindow         NightWindow `json:"night_window"`
	Notes               string      `json:"notes"`
	ClosedUsedBytes     *int64      `json:"closed_used_bytes,omitempty"`
	ClosedBillableBytes *int64      `json:"closed_billable_bytes,omitempty"`
	ClosedNightBytes    *int64      `json:"closed_night_bytes,omitempty"`
	ClosedCoveragePct   *float64    `json:"closed_coverage_pct,omitempty"`
	ClosedAvgDailyBytes *float64    `json:"closed_avg_daily_bytes,omitempty"`
	ClosedSource        string      `json:"closed_source,omitempty"`
}

type CudyCycleDoc struct {
	Cycles []CudyCycle `json:"cycles"`
}

type cudyCycleView struct {
	CudyCycleDoc
	Version         int64      `json:"version"`
	ActiveCycle     *CudyCycle `json:"active_cycle"`
	RecomputeStatus string     `json:"recompute_status,omitempty"`
}

type cudyCycleChange struct {
	Version         *int64       `json:"version"`
	Reason          string       `json:"reason"`
	ID              string       `json:"id"`
	StartTS         *int64       `json:"start_ts"`
	EndTS           *int64       `json:"end_ts"`
	AllowanceValue  json.Number  `json:"allowance_value"`
	AllowanceUnit   string       `json:"allowance_unit"`
	AllowanceGiB    json.Number  `json:"allowance_gib"` // Older Control clients.
	AllowanceBytes  *int64       `json:"allowance_bytes"`
	NightWindow     *NightWindow `json:"night_window"`
	Label           *string      `json:"label"`
	Notes           *string      `json:"notes"`
	ConfirmNoActive bool         `json:"confirm_no_active"`
}

func (v *cudyCycleView) index() {
	slices.SortStableFunc(v.Cycles, func(a, b CudyCycle) int {
		if a.StartTS > b.StartTS {
			return -1
		}
		if a.StartTS < b.StartTS {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	v.ActiveCycle = nil
	for i := range v.Cycles {
		if v.Cycles[i].EndTS == nil {
			v.ActiveCycle = &v.Cycles[i]
			break
		}
	}
}

func (doc CudyCycleDoc) validate() error {
	ids := make(map[string]bool, len(doc.Cycles))
	for i, cycle := range doc.Cycles {
		if cycle.ID == "" || ids[cycle.ID] || cycle.StartTS <= 0 || cycle.AllowanceBytes <= 0 {
			return errors.New("invalid cycle ID, start, or allowance")
		}
		ids[cycle.ID] = true
		if cycle.EndTS != nil && *cycle.EndTS <= cycle.StartTS {
			return fmt.Errorf("cycle %q must end after it starts", cycle.Label)
		}
		if i > 0 && (cycle.EndTS == nil || *cycle.EndTS > doc.Cycles[i-1].StartTS) {
			return fmt.Errorf("cycle %q overlaps %q", cycle.Label, doc.Cycles[i-1].Label)
		}
	}
	return nil
}

func readCudyCycles(ctx context.Context, st runtimeStore) (cudyCycleView, []auditEntry, error) {
	out := cudyCycleView{CudyCycleDoc: CudyCycleDoc{Cycles: []CudyCycle{}}}
	if st == nil {
		return out, nil, errors.New("runtime store unavailable")
	}
	payload, version, _, err := st.load(ctx, cudyCyclesScope)
	out.Version = version
	if err != nil || len(payload) == 0 {
		return out, nil, err
	}
	if err = json.Unmarshal(payload, &out.CudyCycleDoc); err != nil {
		return out, nil, err
	}
	if out.Cycles == nil {
		return out, nil, errors.New("missing cycles array")
	}

	// Legacy cycles were displayed in GiB and had no free time.
	var changes []auditEntry
	var originals struct {
		Cycles []json.RawMessage `json:"cycles"`
	}
	if err = json.Unmarshal(payload, &originals); err != nil {
		return out, nil, err
	}
	for i := range out.Cycles {
		cycle := &out.Cycles[i]
		before := *cycle
		if cycle.AllowanceUnit == "" {
			cycle.AllowanceUnit = "GiB"
		}
		if cycle.NightWindow.Mode == "" {
			cycle.NightWindow.Mode = "zero_rated"
		}
		if cycle.EndTS != nil && !cycle.NightWindow.Enabled && cycle.ClosedUsedBytes != nil && cycle.ClosedBillableBytes == nil && cycle.ClosedNightBytes == nil {
			cycle.ClosedBillableBytes = cycle.ClosedUsedBytes
			cycle.ClosedNightBytes = new(int64(0))
		}
		if before != *cycle {
			entry := cycleAudit(nil, cycle)
			entry.Before = originals.Cycles[i]
			changes = append(changes, entry)
		}
	}
	out.index()
	return out, changes, out.validate()
}

func loadCudyCycles(ctx context.Context, st runtimeStore) (cudyCycleView, error) {
	view, _, err := readCudyCycles(ctx, st)
	return view, err
}

func (s *server) saveCudyCycles(ctx context.Context, doc CudyCycleDoc, version int64, actor, reason string, entries []auditEntry) error {
	payload, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return s.st.saveWithAudit(ctx, cudyCyclesScope, payload, version, actor, reason, entries)
}

func cycleAudit(before, after *CudyCycle) auditEntry {
	cycle := after
	if cycle == nil {
		cycle = before
	}
	oldJSON, _ := json.Marshal(before)
	newJSON, _ := json.Marshal(after)
	return auditEntry{Field: "cycles." + cycle.ID, Before: oldJSON, After: newJSON}
}

func (s *server) normalizeCudyCycles(ctx context.Context) error {
	view, entries, err := readCudyCycles(ctx, s.st)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		err = s.saveCudyCycles(ctx, view.CudyCycleDoc, view.Version+1, "labops", "Normalize Cudy billing cycle schema", entries)
		if err != nil && !errors.Is(err, errStoreVersionConflict) {
			return err
		}
	}
	if st, ok := s.st.(*store); ok {
		return st.syncCudyCycleMirror(ctx)
	}
	return nil
}

func (s *server) syncCudyCycles(ctx context.Context) {
	ticker := time.NewTicker(watchdogInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 25*time.Second)
		if err := s.normalizeCudyCycles(attempt); err != nil {
			log.Printf("Cudy cycle mirror: %v", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (change cudyCycleChange) allowance() (int64, string, error) {
	value, unit := change.AllowanceValue, change.AllowanceUnit
	if change.AllowanceGiB != "" || change.AllowanceBytes != nil {
		if value != "" || unit != "" || change.AllowanceGiB != "" && change.AllowanceBytes != nil {
			return 0, "", errors.New("provide one allowance")
		}
		if change.AllowanceBytes != nil {
			if *change.AllowanceBytes <= 0 {
				return 0, "", errors.New("allowance must be positive")
			}
			return *change.AllowanceBytes, "GiB", nil
		}
		value, unit = change.AllowanceGiB, "GiB"
	}
	if value == "" && unit == "" {
		return 0, "", nil
	}
	if unit != "GB" && unit != "GiB" || len(value) > 64 {
		return 0, "", errors.New("allowance requires a decimal value and GB or GiB")
	}
	if i := strings.IndexAny(value.String(), "eE"); i >= 0 {
		exponent, err := strconv.Atoi(value.String()[i+1:])
		if err != nil || exponent < -128 || exponent > 128 {
			return 0, "", errors.New("allowance must be positive and fit in bytes")
		}
	}
	multiplier := int64(bytesPerGB)
	if unit == "GiB" {
		multiplier = bytesPerGiB
	}
	amount, ok := new(big.Rat).SetString(value.String())
	if ok && amount.Sign() > 0 {
		amount.Mul(amount, big.NewRat(multiplier, 1))
		amount.Add(amount, big.NewRat(1, 2)) // Round to the nearest whole byte.
		bytes := new(big.Int).Quo(amount.Num(), amount.Denom())
		if bytes.IsInt64() && bytes.Sign() > 0 {
			return bytes.Int64(), unit, nil
		}
	}
	return 0, "", errors.New("allowance must be positive and fit in bytes")
}

func newCudyCycle(start, allowance int64, label string) CudyCycle {
	return CudyCycle{ID: strconv.FormatInt(start, 10), Label: label, StartTS: start, Timezone: cudyTimezone,
		AllowanceBytes: allowance, AllowanceUnit: "GiB", NightWindow: NightWindow{Mode: "zero_rated"}}
}

func (change cudyCycleChange) applyTo(cycle *CudyCycle) error {
	bytes, unit, err := change.allowance()
	if err != nil {
		return err
	}
	if bytes > 0 {
		cycle.AllowanceBytes, cycle.AllowanceUnit = bytes, unit
	}
	if change.Label != nil {
		cycle.Label = strings.TrimSpace(*change.Label)
	}
	if change.StartTS != nil {
		cycle.StartTS = *change.StartTS
	}
	if change.Notes != nil {
		cycle.Notes = *change.Notes
	}
	if change.NightWindow != nil {
		window := *change.NightWindow
		if !window.Enabled && window.Mode == "" {
			window.Mode = "zero_rated"
		}
		if err := window.validate(); err != nil {
			return err
		}
		cycle.NightWindow = window
	}
	if cycle.Label == "" || cycle.AllowanceBytes <= 0 {
		return errors.New("label and a positive allowance are required")
	}
	return nil
}

func (s *server) changeCudyCycles(ctx context.Context, view *cudyCycleView, change cudyCycleChange, action string, now int64) ([]auditEntry, int, error) {
	bad := func(message string) ([]auditEntry, int, error) {
		return nil, http.StatusBadRequest, errors.New(message)
	}
	if change.StartTS != nil && (*change.StartTS <= 0 || *change.StartTS > now) {
		return bad("start_ts must be positive and at or before the current time")
	}
	if change.EndTS != nil && (*change.EndTS <= 0 || *change.EndTS > now) {
		return bad("end_ts must be positive and at or before the current time")
	}

	var before, outgoing *CudyCycle
	var after CudyCycle
	switch action {
	case "add", "renew":
		if change.ID != "" {
			return bad("new cycles receive a generated ID")
		}
		start := now
		if change.StartTS != nil {
			start = *change.StartTS
		}
		after = newCudyCycle(start, 0, "")
		after.EndTS = change.EndTS
		if action == "add" && change.StartTS == nil {
			return bad("start_ts is required")
		}
		if action == "renew" {
			if change.EndTS != nil {
				return bad("renewal starts an open cycle")
			}
			if view.ActiveCycle == nil {
				return nil, http.StatusConflict, errors.New("there is no active cycle to renew")
			}
			outgoing = new(*view.ActiveCycle)
			if start <= outgoing.StartTS {
				return bad("renewal must start after the active cycle")
			}
			after.Label = outgoing.Label
			after.AllowanceBytes, after.AllowanceUnit = outgoing.AllowanceBytes, outgoing.AllowanceUnit
			after.NightWindow = outgoing.NightWindow
		}
		if err := change.applyTo(&after); err != nil {
			return bad(err.Error())
		}
		base := after.ID
		for i := 2; slices.ContainsFunc(view.Cycles, func(c CudyCycle) bool { return c.ID == after.ID }); i++ {
			after.ID = base + "-" + strconv.Itoa(i)
		}
		if outgoing != nil {
			view.ActiveCycle.EndTS = &start
		}
		view.Cycles = append(view.Cycles, after)
	default:
		if change.ID == "" {
			return bad("cycle ID is required")
		}
		i := slices.IndexFunc(view.Cycles, func(c CudyCycle) bool { return c.ID == change.ID })
		if i < 0 {
			return nil, http.StatusNotFound, errors.New("Cudy cycle not found")
		}
		after = view.Cycles[i]
		before = new(after)
		switch action {
		case "delete":
			if after.EndTS == nil && !change.ConfirmNoActive {
				return nil, http.StatusConflict, errors.New("deleting this cycle leaves no active cycle; confirm to continue")
			}
			view.Cycles = slices.Delete(view.Cycles, i, i+1)
			view.index()
			return []auditEntry{cycleAudit(before, nil)}, 0, nil
		case "edit":
			if change.EndTS != nil {
				if after.EndTS == nil {
					return bad("use Renew Plan to close the active cycle")
				}
				after.EndTS = change.EndTS
			}
			if err := change.applyTo(&after); err != nil {
				return bad(err.Error())
			}
			view.Cycles[i] = after
		case "recompute":
			if after.EndTS == nil {
				return bad("only closed cycles can be recomputed")
			}
		}
	}

	view.index()
	if err := view.validate(); err != nil {
		return nil, http.StatusBadRequest, err
	}
	var entries []auditEntry
	if outgoing != nil {
		closed := s.summarizeCudyCycle(ctx, *outgoing, after.StartTS)
		i := slices.IndexFunc(view.Cycles, func(c CudyCycle) bool { return c.ID == outgoing.ID })
		view.Cycles[i] = closed
		entries = append(entries, cycleAudit(outgoing, &closed))
	}

	summaryChanged := before == nil || before.StartTS != after.StartTS ||
		!reflect.DeepEqual(before.EndTS, after.EndTS) || !reflect.DeepEqual(before.NightWindow, after.NightWindow)
	if after.EndTS != nil && (summaryChanged || action == "recompute") {
		measured := s.summarizeCudyCycle(ctx, after, *after.EndTS)
		// Recomputing after telemetry expires must preserve a recorded summary.
		if summaryChanged || measured.ClosedUsedBytes != nil || after.ClosedUsedBytes == nil {
			after = measured
		} else {
			view.RecomputeStatus = "preserved"
		}
	}
	if action == "recompute" || before == nil || !reflect.DeepEqual(*before, after) {
		i := slices.IndexFunc(view.Cycles, func(c CudyCycle) bool { return c.ID == after.ID })
		view.Cycles[i] = after
		entries = append(entries, cycleAudit(before, &after))
	}
	return entries, 0, nil
}

func (s *server) cudyCyclesHandler(w http.ResponseWriter, r *http.Request) {
	action := ""
	switch r.URL.Path {
	case "/api/control/cudy-cycles":
		switch r.Method {
		case http.MethodGet:
			view, err := loadCudyCycles(r.Context(), s.st)
			if err != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "Cudy cycle ledger unavailable: "+safeError(err))
				return
			}
			writeJSON(w, http.StatusOK, view)
			return
		case http.MethodPost:
			action = "add"
		case http.MethodPut:
			action = "edit"
		case http.MethodDelete:
			action = "delete"
		}
	case "/api/control/cudy-cycles/renew":
		if r.Method == http.MethodPost {
			action = "renew"
		}
	case "/api/control/cudy-cycles/recompute":
		if r.Method == http.MethodPost {
			action = "recompute"
		}
	}
	if action == "" {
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
	if action == "delete" {
		change.ID = r.URL.Query().Get("id")
	}
	reason := strings.TrimSpace(change.Reason)
	if !validReason(reason) {
		writeJSONError(w, http.StatusBadRequest, "a change reason of at least 4 characters is required")
		return
	}
	view, normalization, err := readCudyCycles(r.Context(), s.st)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Cudy cycle ledger unavailable: "+safeError(err))
		return
	}
	if change.Version != nil && *change.Version != view.Version {
		writeJSONError(w, http.StatusConflict, "cycle ledger changed; reload and retry")
		return
	}
	entries, status, err := s.changeCudyCycles(r.Context(), &view, change, action, time.Now().Unix())
	if err != nil {
		writeJSONError(w, status, safeError(err))
		return
	}
	if len(entries) > 0 {
		view.Version++
		err = s.saveCudyCycles(r.Context(), view.CudyCycleDoc, view.Version, s.operator(), reason, append(normalization, entries...))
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
	writeJSON(w, http.StatusOK, view)
}
