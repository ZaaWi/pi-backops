package main

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

type cudyCycleMeasurement struct {
	WindowStart int64    `json:"start"`
	WindowEnd   int64    `json:"end"`
	Available   bool     `json:"available"`
	Start       int64    `json:"start_ts"`
	End         int64    `json:"end_ts"`
	Delta       *int64   `json:"delta_bytes"`
	Billable    *int64   `json:"billable_bytes"`
	Night       *int64   `json:"night_bytes"`
	Covered     int64    `json:"coverage_seconds"`
	CoveragePct *float64 `json:"coverage_pct"`
	Source      string   `json:"source"`
}

func (s *server) summarizeCudyCycle(ctx context.Context, cycle CudyCycle, end int64) CudyCycle {
	cycle.EndTS = &end
	cycle.ClosedUsedBytes, cycle.ClosedBillableBytes, cycle.ClosedNightBytes = nil, nil, nil
	cycle.ClosedCoveragePct, cycle.ClosedAvgDailyBytes = nil, nil
	cycle.ClosedSource = "pending_recompute"
	if s.watchdog == nil {
		return cycle
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	u, err := s.watchdog.measureCudyUsage(ctx, cycle.StartTS, end, cycle.NightWindow)
	if err != nil || u.WindowStart != cycle.StartTS || u.WindowEnd != end {
		return cycle
	}
	if !u.Available {
		cycle.ClosedSource = "no_observations"
		return cycle
	}
	if u.Start < cycle.StartTS || u.End >= end || u.End <= u.Start || u.Delta == nil || *u.Delta < 0 || u.Source == "" {
		return cycle
	}
	span := float64(u.End - u.Start)
	cycle.ClosedUsedBytes, cycle.ClosedBillableBytes, cycle.ClosedNightBytes = u.Delta, u.Billable, u.Night
	cycle.ClosedCoveragePct = u.CoveragePct
	if cycle.ClosedCoveragePct == nil {
		cycle.ClosedCoveragePct = valuePtr(100 * span / float64(end-cycle.StartTS))
	}
	if u.Covered > 0 {
		span = float64(u.Covered)
	}
	cycle.ClosedAvgDailyBytes = valuePtr(float64(*u.Delta) * 86400 / span)
	cycle.ClosedSource = u.Source
	return cycle
}

// Ask pi-mix to account for the proposed boundaries and Night Window. LabOps
// computes the summary before the changed cycle is saved to the Redis mirror.
func (w *watchdog) measureCudyUsage(ctx context.Context, start, end int64, window NightWindow) (cudyCycleMeasurement, error) {
	query := url.Values{
		"since": {strconv.FormatInt(start, 10)},
		"until": {strconv.FormatInt(end, 10)},
	}
	if window.Enabled {
		query.Set("night_start", window.StartTime)
		query.Set("night_end", window.EndTime)
		query.Set("night_mode", window.Mode)
	}
	var result struct {
		Cycle cudyCycleMeasurement `json:"cycle"`
	}
	err := w.getJSON(ctx, "/api/cudy/usage?"+query.Encode(), &result)
	if !window.Enabled && result.Cycle.Billable == nil {
		result.Cycle.Billable, result.Cycle.Night = result.Cycle.Delta, new(int64(0))
	}
	return result.Cycle, err
}

func (m cudyCycleMeasurement) watchdogUsage() map[string]any {
	cycle := map[string]any{"available": m.Available, "start_ts": m.Start, "end_ts": m.End, "source": m.Source}
	if m.Available && m.Delta != nil && m.Billable != nil {
		cycle["delta_bytes"], cycle["billable_bytes"] = *m.Delta, *m.Billable
	}
	return map[string]any{"cycle": cycle}
}

func (cycle *CudyCycle) zeroRated() bool {
	return cycle != nil && cycle.NightWindow.Enabled && cycle.NightWindow.Mode == "zero_rated"
}
