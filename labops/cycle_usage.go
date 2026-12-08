package main

import (
	"context"
	"errors"
	"fmt"
	"math"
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
	var u cudyCycleMeasurement
	var err error
	if cycle.NightWindow.Enabled {
		u, err = s.watchdog.measureCudyNightUsage(ctx, cycle.StartTS, end, cycle.NightWindow)
	} else {
		var usage struct {
			Cycle cudyCycleMeasurement `json:"cycle"`
		}
		path := fmt.Sprintf("/api/cudy/usage?since=%d&until=%d", cycle.StartTS, end)
		err = s.watchdog.getJSON(ctx, path, &usage)
		u = usage.Cycle
		u.Billable, u.Night = u.Delta, new(int64(0))
	}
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
	cycle.ClosedAvgDailyBytes = valuePtr(float64(*u.Delta) * 86400 / span)
	cycle.ClosedSource = u.Source
	return cycle
}

// Attribute a counter delta in proportion to the sampled interval on each
// side of the free window. This includes windows that cross local midnight.
func cudyNightSeconds(from, to int64, start, end time.Time) int64 {
	first := time.Unix(from, 0).In(cudyLocation)
	day := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, cudyLocation)
	wraps := !end.After(start)
	if wraps {
		day = day.AddDate(0, 0, -1)
	}
	var seconds int64
	for day.Unix() < to {
		nightStart := time.Date(day.Year(), day.Month(), day.Day(), start.Hour(), start.Minute(), 0, 0, cudyLocation)
		endDay := day
		if wraps {
			endDay = day.AddDate(0, 0, 1)
		}
		nightEnd := time.Date(endDay.Year(), endDay.Month(), endDay.Day(), end.Hour(), end.Minute(), 0, 0, cudyLocation)
		seconds += max(0, min(to, nightEnd.Unix())-max(from, nightStart.Unix()))
		day = day.AddDate(0, 0, 1)
	}
	return seconds
}

type cudyCounterPoint struct {
	ts    int64
	bytes float64
}

func (w *watchdog) measureCudyNightUsage(ctx context.Context, start, end int64, window NightWindow) (cudyCycleMeasurement, error) {
	out := cudyCycleMeasurement{WindowStart: start, WindowEnd: end}
	nightStart, nightEnd, err := window.times()
	if err != nil || end <= start {
		return out, err
	}
	// pi-mix retains hourly WAN counters for 90 days. Align the query to a
	// bucket start, then retain only samples in the cycle's half-open window.
	queryStart := max(start, time.Now().Unix()-90*86400)
	if queryStart >= end {
		return out, nil
	}
	query := url.Values{
		"query": {`{__name__="sensor_cudy_total_bytes"}`},
		"start": {strconv.FormatInt(queryStart-queryStart%3600, 10)},
		"end":   {strconv.FormatInt(end-1, 10)},
		"agg":   {"last"},
	}
	var history struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Values [][]float64 `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	headers, err := w.getJSONWithHeaders(ctx, "/api/history?"+query.Encode(), &history)
	if err != nil {
		return out, err
	}
	if history.Status != "success" || len(history.Data.Result) != 1 {
		return out, errors.New("pi-mix returned invalid WAN history")
	}
	source := headers.Get("X-History-Source")
	var cadence int64
	switch source {
	case "raw":
		cadence = 120
	case "15m":
		cadence = 900
	case "1h":
		cadence = 3600
	}
	var last cudyCounterPoint
	var used, covered int64
	var night float64
	for _, point := range history.Data.Result[0].Values {
		if len(point) != 2 || point[1] < 0 || !finite(point[1]) {
			return out, errors.New("pi-mix returned an invalid WAN counter")
		}
		ts := int64(point[0])
		if ts < start || ts >= end || ts <= last.ts {
			continue
		}
		if last.ts == 0 {
			out.Start = ts
		} else {
			delta := point[1] - last.bytes
			if delta < 0 {
				delta = point[1] // Router counter reset.
			}
			if delta >= float64(math.MaxInt64) || int64(math.Round(delta)) > math.MaxInt64-used {
				return out, errors.New("WAN counter delta exceeds int64")
			}
			span := ts - last.ts
			step := int64(math.Round(delta))
			used += step
			night += float64(step) * float64(cudyNightSeconds(last.ts, ts, nightStart, nightEnd)) / float64(span)
			covered += min(span, cadence)
		}
		last = cudyCounterPoint{ts, point[1]}
	}
	if last.ts <= out.Start {
		return out, nil
	}
	if cadence == 0 {
		return out, errors.New("pi-mix returned an unknown WAN history resolution")
	}
	nightBytes := used
	if night < float64(used) {
		nightBytes = int64(math.Round(night))
	}
	out.End, out.Available, out.Source = last.ts, true, source
	out.Delta, out.Night, out.Billable = &used, &nightBytes, new(used-nightBytes)
	out.CoveragePct = valuePtr(float64(covered) * 100 / float64(end-start))
	return out, nil
}

func (m cudyCycleMeasurement) watchdogUsage() map[string]any {
	cycle := map[string]any{"available": m.Available, "start_ts": m.Start, "end_ts": m.End, "source": m.Source}
	if m.Available {
		cycle["delta_bytes"], cycle["billable_bytes"] = *m.Delta, *m.Billable
	}
	return map[string]any{"cycle": cycle}
}

func (cycle *CudyCycle) zeroRated() bool {
	return cycle != nil && cycle.NightWindow.Enabled && cycle.NightWindow.Mode == "zero_rated"
}
