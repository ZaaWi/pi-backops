package httpapi

import (
	"encoding/json"
	"net/http"
	"time"
	_ "time/tzdata"

	"labops/internal/config"
)

const bytesPerGiB = 1 << 30

var cudyLocation = func() *time.Location {
	loc, err := time.LoadLocation(config.Timezone())
	if err != nil {
		return time.UTC
	}
	return loc
}()

type CudyCycle struct {
	ID             string `json:"id"`
	StartTS        int64  `json:"start_ts"`
	AllowanceBytes int64  `json:"allowance_bytes"`
	NightWindow    struct {
		Enabled bool   `json:"enabled"`
		Mode    string `json:"mode"`
	} `json:"night_window"`
}

func (cycle *CudyCycle) zeroRated() bool {
	return cycle != nil && cycle.NightWindow.Enabled && cycle.NightWindow.Mode == "zero_rated"
}

const cudyCyclesPath = "/api/cudy/cycles"

func (s *server) cudyCyclesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSONError(w, http.StatusMethodNotAllowed, "Manage billing cycles in pi-mix")
		return
	}
	var ledger json.RawMessage
	if err := s.watchdog.getJSON(r.Context(), cudyCyclesPath, &ledger); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pi-mix cycle ledger unavailable: "+safeError(err))
		return
	}
	writeJSON(w, http.StatusOK, ledger)
}
