package httpapi

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"

	"labops/internal/audit"
	"labops/internal/dataops"
)

const dataopsPath = "/api/runtimes/dataops"

type dataopsView struct {
	Configured bool             `json:"configured"`
	Status     string           `json:"status"`
	ReadOnly   bool             `json:"readOnly"`
	Config     *dataops.Runtime `json:"config,omitempty"`
}

func (s *server) dataopsStatus(w http.ResponseWriter, r *http.Request) {
	view := dataopsView{
		Configured: s.dataops != nil,
		Status:     "unconfigured",
		ReadOnly:   !s.mutations || !s.dataopsMutations,
	}
	if view.Configured {
		cfg, err := s.dataops.Config(r.Context())
		if err != nil {
			view.Status = "unavailable"
		} else {
			view.Config = &cfg
			view.Status = "paused"
			if cfg.PipelineEnabled && cfg.PipelineIntervalSeconds > 0 {
				view.Status = "active"
			}
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) dataopsUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.dataopsReady(w, r) {
		return
	}
	if r.ContentLength > dataops.MaxConfigBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "DataOps configuration is too large.")
		return
	}
	var next *dataops.Update
	if !strictBody(r, &next) || next == nil || next.Version < 1 || !s.dataops.SafeSettings(next.Settings) {
		writeJSONError(w, http.StatusBadRequest, "Check the DataOps version and source URLs.")
		return
	}
	current, err := s.dataops.Config(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "DataOps operations unavailable.")
		return
	}
	const conflict = "DataOps settings changed. Discard this draft to load the latest settings."
	if next.Version != current.Version || next.Version == math.MaxInt64 {
		writeJSONError(w, http.StatusConflict, conflict)
		return
	}

	var before, after map[string]any
	_ = json.Unmarshal(mustRaw(current.Settings), &before)
	_ = json.Unmarshal(mustRaw(next.Settings), &after)
	entries := diffDocs(before, after)
	entries = append(entries, audit.Entry{
		Field: "version", Before: mustRaw(current.Version), After: mustRaw(current.Version + 1),
	})
	if !s.dataopsAudit(w, r, entries) {
		return
	}
	saved, err := s.dataops.Save(r.Context(), *next)
	if err != nil {
		writeDataopsError(w, err, conflict)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *server) dataopsRun(w http.ResponseWriter, r *http.Request) {
	if !s.dataopsReady(w, r) {
		return
	}
	var body *struct{}
	if !strictBody(r, &body) || body == nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid pipeline run request.")
		return
	}
	entry := audit.Entry{
		Field:  "pipeline.run",
		Before: mustRaw(map[string]bool{"requested": false}),
		After:  mustRaw(map[string]bool{"requested": true}),
	}
	if !s.dataopsAudit(w, r, []audit.Entry{entry}) {
		return
	}
	if err := s.dataops.Run(r.Context()); err != nil {
		writeDataopsError(w, err, "A DataOps pipeline run is already queued or running.")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}

func (s *server) dataopsReady(w http.ResponseWriter, r *http.Request) bool {
	if s.dataops == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "DataOps is unconfigured.")
		return false
	}
	if s.dataops.ContainsCredential(r.Header.Get("X-Audit-Reason")) || s.dataops.ContainsCredential(actorOf(r)) {
		writeJSONError(w, http.StatusBadRequest, "Invalid audit metadata.")
		return false
	}
	return true
}

func (s *server) dataopsAudit(w http.ResponseWriter, r *http.Request, entries []audit.Entry) bool {
	// Record intent before crossing the service boundary, as with Cassetto and AI Gateway.
	if s.st == nil || s.st.AuditOnly(r.Context(), actorOf(r), "dataops", r.Header.Get("X-Audit-Reason"), entries) != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Audit unavailable.")
		return false
	}
	return true
}

func writeDataopsError(w http.ResponseWriter, err error, conflict string) {
	switch {
	case errors.Is(err, dataops.ErrConflict):
		writeJSONError(w, http.StatusConflict, conflict)
	case errors.Is(err, dataops.ErrInvalid):
		var invalid dataops.InvalidError
		if errors.As(err, &invalid) && strings.TrimSpace(invalid.Message) != "" {
			writeJSONError(w, http.StatusBadRequest, invalid.Message)
			return
		}
		writeJSONError(w, http.StatusBadRequest, "DataOps rejected the settings. Check scheduler values and source configuration.")
	default:
		writeJSONError(w, http.StatusBadGateway, "DataOps operations unavailable.")
	}
}
