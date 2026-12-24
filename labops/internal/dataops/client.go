// Package dataops implements the DataOps operations API contract.
package dataops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	configPath     = "/api/internal/config"
	runPath        = "/api/internal/pipelines/run"
	MaxConfigBytes = 32 << 10
)

var (
	ErrUnavailable = errors.New("DataOps operations unavailable")
	ErrInvalid     = errors.New("DataOps rejected the runtime settings")
	ErrConflict    = errors.New("DataOps operation conflicts with current state")
)

type InvalidError struct {
	Message string
}

func (e InvalidError) Error() string { return e.Message }

func (e InvalidError) Unwrap() error { return ErrInvalid }

type Source struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
}

type Sources struct {
	Prometheus Source `json:"prometheus"`
	IoTAPI     Source `json:"iot_api"`
	LabOps     Source `json:"labops"`
	Dimora     Source `json:"dimora"`
	AIControl  Source `json:"ai_control"`
}

type Settings struct {
	PipelineEnabled         bool    `json:"pipeline_enabled"`
	PipelineIntervalSeconds int     `json:"pipeline_interval_seconds"`
	RunOnStart              bool    `json:"run_on_start"`
	QueryTimeoutSeconds     int     `json:"query_timeout_seconds"`
	MaxHistoryRuns          int     `json:"max_history_runs"`
	Sources                 Sources `json:"sources"`
}

type Update struct {
	Version int64 `json:"version"`
	Settings
}

type Runtime struct {
	Update
	UpdatedAt time.Time `json:"updated_at"`
}

type Client struct {
	base        *url.URL
	token       string
	credentials []string
	http        *http.Client
}

// New returns nil when either optional setting is missing.
func New(base, token string, connectorTokens ...string) *Client {
	if strings.TrimSpace(base) == "" || strings.TrimSpace(token) == "" {
		return nil
	}
	return &Client{
		base: parseBase(base), token: token, credentials: append([]string{token}, connectorTokens...),
		http: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func parseBase(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil
	}
	return u
}

func (c *Client) ContainsCredential(text string) bool {
	for _, token := range c.credentials {
		if token != "" && strings.Contains(text, token) {
			return true
		}
	}
	return false
}

// SafeSettings checks the URL contract before settings enter the UI or audit
// ledger. DataOps owns scheduler limits and validation against its bootstrap.
func (c *Client) SafeSettings(s Settings) bool {
	for _, source := range []Source{s.Sources.Prometheus, s.Sources.IoTAPI, s.Sources.LabOps, s.Sources.Dimora, s.Sources.AIControl} {
		if !source.Enabled && source.URL == "" {
			continue
		}
		u := parseBase(source.URL)
		if u == nil || c.ContainsCredential(source.URL) || c.ContainsCredential(u.Path) {
			return false
		}
	}
	return true
}

func (c *Client) Config(ctx context.Context) (Runtime, error) {
	return c.configRequest(ctx, http.MethodGet, nil)
}

func (c *Client) Save(ctx context.Context, next Update) (Runtime, error) {
	body, err := json.Marshal(next)
	if err != nil || len(body) > MaxConfigBytes {
		return Runtime{}, ErrInvalid
	}
	return c.configRequest(ctx, http.MethodPut, body)
}

func (c *Client) Run(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, runPath, nil, http.StatusAccepted, nil)
}

func (c *Client) configRequest(ctx context.Context, method string, body []byte) (Runtime, error) {
	var cfg Runtime
	if err := c.call(ctx, method, configPath, body, http.StatusOK, &cfg); err != nil {
		return Runtime{}, err
	}
	if cfg.Version < 1 || cfg.UpdatedAt.IsZero() || !c.SafeSettings(cfg.Settings) {
		return Runtime{}, ErrUnavailable
	}
	return cfg, nil
}

func (c *Client) call(ctx context.Context, method, path string, body []byte, want int, out *Runtime) error {
	if c.base == nil {
		return ErrUnavailable
	}
	target := *c.base
	target.Path = strings.TrimRight(target.Path, "/") + path
	target.RawPath = ""
	r, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return ErrUnavailable
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Accept", "application/json")
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return ErrUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusBadRequest:
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		var detail struct {
			Error string `json:"error"`
		}
		if err == nil && json.Unmarshal(data, &detail) == nil &&
			strings.TrimSpace(detail.Error) != "" && !c.ContainsCredential(detail.Error) {
			return InvalidError{Message: detail.Error}
		}
		return ErrInvalid
	case http.StatusConflict:
		return ErrConflict
	case want:
		if out == nil {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, MaxConfigBytes+1))
		if err != nil || len(data) > MaxConfigBytes || json.Unmarshal(data, out) != nil {
			return ErrUnavailable
		}
		return nil
	default:
		return ErrUnavailable
	}
}
