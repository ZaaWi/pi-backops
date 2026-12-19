package cassetto

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type Policy struct {
	Enabled bool   `json:"sync_enabled"`
	Zone    string `json:"timezone"`
	Start   string `json:"window_start"`
	End     string `json:"window_end"`
	Rate    int    `json:"bwlimit_kbps"`
	Cap     int64  `json:"hot_cache_cap_gb"`
}

func (p Policy) Valid() bool {
	_, zoneErr := time.LoadLocation(p.Zone)
	_, startErr := time.Parse("15:04", p.Start)
	_, endErr := time.Parse("15:04", p.End)
	return p.Zone != "" && zoneErr == nil && len(p.Start) == 5 && len(p.End) == 5 && startErr == nil && endErr == nil && p.Start != p.End && p.Rate >= 1 && p.Rate <= 1000000 && p.Cap >= 0 && p.Cap <= 40
}

type Run struct {
	Started  time.Time  `json:"started_at"`
	Ended    *time.Time `json:"ended_at"`
	Finished *time.Time `json:"finished_at"`
	Status   string     `json:"status"`
	Items    *int64     `json:"items_synced"`
	Size     *int64     `json:"bytes_synced"`
	Error    string     `json:"error_message"`
}

func (r *Run) UnmarshalJSON(data []byte) error {
	type run Run
	var wire struct {
		run
		LegacyItems *int64 `json:"items_count"`
		LegacySize  *int64 `json:"size_bytes"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*r = Run(wire.run)
	if r.Items == nil {
		r.Items = wire.LegacyItems
	}
	if r.Size == nil {
		r.Size = wire.LegacySize
	}
	return nil
}

type Verification struct {
	Status     string     `json:"status"`
	Checked    *int64     `json:"checked_items"`
	Bytes      *int64     `json:"checked_bytes"`
	Matched    *int64     `json:"matched_items,omitempty"`
	Missing    *int64     `json:"missing_items"`
	Corrupt    *int64     `json:"corrupt_items"`
	Zero       *int64     `json:"zero_byte_items,omitempty"`
	Duration   *int64     `json:"duration_ms,omitempty"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
}

// Explicit allowlist. Never relay remote responses or diagnostic strings verbatim.
type Status struct {
	RecentRuns      []Run         `json:"-"`
	VerifyAt        *time.Time    `json:"last_verify_at"`
	VerifyStatus    string        `json:"last_verify_status"`
	VerifySummary   *Verification `json:"last_verify_summary"`
	Verifying       bool          `json:"verify_running"`
	HasSavedRemote  bool          `json:"has_saved_remote"`
	BackupAvailable bool          `json:"backup_remote_available"`
	BackupType      string        `json:"backup_remote_type"`
	Reachable       bool          `json:"reachable"`
	Connected       bool          `json:"cloud_connected"`
	Policy          Policy        `json:"policy"`
	Staged          int64         `json:"staged"`
	Errors          int64         `json:"errors"`
	Syncing         int64         `json:"syncing"`
	Queued          int64         `json:"queued"`
	StagedBytes     int64         `json:"staged_bytes"`
	HotBytes        int64         `json:"hot_bytes"`
	Total           int64         `json:"pvc_total_bytes"`
	Free            *int64        `json:"pvc_free_bytes"`
	Usage           *float64      `json:"pvc_used_pct"`
	Oldest          *time.Time    `json:"oldest_staged_at"`
	Started         *time.Time    `json:"last_sync_started_at"`
	Finished        *time.Time    `json:"last_sync_finished_at"`
	Result          string        `json:"last_sync_status"`
	Error           string        `json:"last_sync_error"`
}

type Config struct {
	HasSavedRemote bool `json:"has_saved_remote"`
	Policy
	Connected bool `json:"cloud_connected"`
}

type Client struct {
	Base, Token string
	HTTP        *http.Client
}

func New() *Client {
	return &Client{
		Base:  strings.TrimRight(os.Getenv("DIMORA_OPS_URL"), "/") + "/api/internal/cassetto/",
		Token: os.Getenv("CASSETTO_OPS_TOKEN"),
		HTTP:  &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (c *Client) Call(ctx context.Context, method, path string, body, out any) int {
	if c == nil || c.Token == "" {
		return 503
	}
	var buf bytes.Buffer
	if body != nil && (json.NewEncoder(&buf).Encode(body) != nil || buf.Len() > 32<<10) {
		return 400
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, &buf)
	if err != nil {
		return 503
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	client := *c.HTTP
	if path == "verify" {
		client.Timeout = 10 * time.Minute
	}
	res, err := client.Do(req)
	if err != nil {
		return 503
	}
	defer res.Body.Close()
	if res.StatusCode == 200 && out != nil && json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(out) != nil {
		return 502
	}
	return res.StatusCode
}

func (c *Client) Status(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var response struct {
		Status
		Runs []Run `json:"recent_runs"`
	}
	var cfg Config
	if c.Call(ctx, "GET", "status", nil, &response) != 200 || c.Call(ctx, "GET", "config", nil, &cfg) != 200 || !cfg.Valid() {
		return Status{}
	}
	st := response.Status
	st.RecentRuns = response.Runs
	st.Reachable = true
	st.HasSavedRemote = st.HasSavedRemote && cfg.HasSavedRemote
	st.BackupAvailable, st.BackupType = false, ""
	st.Connected = st.Connected && cfg.Connected
	st.Policy = cfg.Policy
	st.Queued = st.Staged + st.Errors
	st.Usage = nil
	if st.Total > 0 && st.Free != nil && *st.Free <= st.Total {
		st.Usage = new(100 * float64(st.Total-*st.Free) / float64(st.Total))
	}
	st.Error = ""
	switch st.Result {
	case "idle", "running", "paused", "ok":
	case "error":
		st.Error = "Cloud transfer or verification failed"
	default:
		st.Result = "unknown"
	}
	return st
}

func (v Verification) Analysis() (string, string) {
	if v.Checked == nil || v.Bytes == nil || v.Missing == nil || v.Corrupt == nil ||
		*v.Checked < 0 || *v.Bytes < 0 || *v.Missing < 0 || *v.Corrupt < 0 {
		return "failed", "Incomplete verification result"
	}
	counts := fmt.Sprintf("%d missing · %d corrupt", *v.Missing, *v.Corrupt)
	if *v.Missing > 0 || *v.Corrupt > 0 {
		return "partial", fmt.Sprintf("%d items checked · %s", *v.Checked, counts)
	}
	if v.Status != "ok" || (v.Matched != nil && *v.Matched != *v.Checked) {
		return "failed", fmt.Sprintf("Verification incomplete · %d items checked · %s", *v.Checked, counts)
	}
	return "succeeded", fmt.Sprintf("%d/%d items verified · %s", *v.Checked, *v.Checked, counts)
}
