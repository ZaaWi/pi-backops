package main

// Provider credential operations are intentionally separate from Kubernetes
// environment injection. Candidate OpenRouter keys are validated against the
// provider metadata endpoint, written into LiteLLM's reusable-credential API,
// and then mirrored into the pinned Secret as a recovery source. No Deployment
// patch or inference request is involved in a normal rotation.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var errLiteLLMUnreachable = errors.New("LiteLLM activation endpoint is unreachable")

const (
	openRouterKeyURL       = "https://openrouter.ai/api/v1/key"
	defaultLiteLLMURL      = "http://litellm:4000"
	openRouterCredential   = "openrouter-labops"
	providerResponseMaxLen = 256 << 10
)

type openRouterMetadata struct {
	Data struct {
		Label          string   `json:"label"`
		ExpiresAt      *string  `json:"expires_at"`
		Limit          *float64 `json:"limit"`
		LimitRemaining *float64 `json:"limit_remaining"`
		UsageDaily     float64  `json:"usage_daily"`
		UsageWeekly    float64  `json:"usage_weekly"`
		UsageMonthly   float64  `json:"usage_monthly"`
		IsFreeTier     bool     `json:"is_free_tier"`
	} `json:"data"`
}

type providerStatus struct {
	State             string   `json:"state"`
	CheckedAt         string   `json:"checkedAt"`
	ExpiresAt         *string  `json:"expiresAt,omitempty"`
	Limit             *float64 `json:"limit,omitempty"`
	LimitRemaining    *float64 `json:"limitRemaining,omitempty"`
	UsageDaily        float64  `json:"usageDaily,omitempty"`
	UsageWeekly       float64  `json:"usageWeekly,omitempty"`
	UsageMonthly      float64  `json:"usageMonthly,omitempty"`
	FreeTier          bool     `json:"freeTier"`
	Message           string   `json:"message"`
	ActivationState   string   `json:"activationState"`
	ActivationMessage string   `json:"activationMessage"`
}

func (s *server) validateOpenRouterKey(ctx context.Context, key string) (providerStatus, error) {
	status := providerStatus{State: "unknown", CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterKeyURL, nil)
	if err != nil {
		return status, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		status.State = "unreachable"
		status.Message = "OpenRouter could not be reached"
		return status, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		status.State = "invalid"
		status.Message = "OpenRouter rejected this key"
		return status, fmt.Errorf("OpenRouter rejected the key (HTTP %d)", resp.StatusCode)
	case http.StatusTooManyRequests:
		status.State = "rate_limited"
		status.Message = "OpenRouter metadata API is rate limited"
		return status, fmt.Errorf("OpenRouter metadata API returned HTTP 429")
	case http.StatusOK:
	default:
		status.State = "provider_error"
		status.Message = fmt.Sprintf("OpenRouter metadata API returned HTTP %d", resp.StatusCode)
		return status, fmt.Errorf("%s", status.Message)
	}
	var metadata openRouterMetadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, providerResponseMaxLen)).Decode(&metadata); err != nil {
		return status, fmt.Errorf("decode OpenRouter metadata: %w", err)
	}
	status.State = "healthy"
	status.Message = "Key accepted by OpenRouter"
	status.ExpiresAt = metadata.Data.ExpiresAt
	status.Limit = metadata.Data.Limit
	status.LimitRemaining = metadata.Data.LimitRemaining
	status.UsageDaily = metadata.Data.UsageDaily
	status.UsageWeekly = metadata.Data.UsageWeekly
	status.UsageMonthly = metadata.Data.UsageMonthly
	status.FreeTier = metadata.Data.IsFreeTier
	if metadata.Data.ExpiresAt != nil {
		if expiry, err := time.Parse(time.RFC3339, *metadata.Data.ExpiresAt); err == nil && !expiry.After(time.Now()) {
			status.State = "expired"
			status.Message = "Key has expired"
			return status, fmt.Errorf("OpenRouter key has expired")
		}
	}
	return status, nil
}

func (s *server) openRouterStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.writer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "credential storage unavailable")
		return
	}
	data, _, err := s.writer.GetSecret(r.Context(), gatewayNamespace(), "litellm-keys")
	if err != nil || !secretDataIsSet(data, "OPENROUTER_API_KEY") {
		writeJSON(w, http.StatusOK, providerStatus{State: "not_configured", CheckedAt: time.Now().UTC().Format(time.RFC3339), Message: "No OpenRouter key is configured"})
		return
	}
	status, validationErr := s.validateOpenRouterKey(r.Context(), string(data["OPENROUTER_API_KEY"]))
	status.ActivationState, status.ActivationMessage = s.openRouterActivationStatus(r.Context(), data)
	// Provider health is data, not an HTTP failure. Returning 200 lets the UI
	// distinguish an invalid key from LabOps itself being unavailable.
	if validationErr != nil && status.Message == "" {
		status.Message = "Key validation failed"
	}
	writeJSON(w, http.StatusOK, status)
}

type liteLLMCredential struct {
	CredentialName   string         `json:"credential_name"`
	CredentialValues map[string]any `json:"credential_values"`
	CredentialInfo   map[string]any `json:"credential_info"`
}

func (s *server) liteLLMBaseURL() string {
	if s.liteLLMURL != "" {
		return strings.TrimRight(s.liteLLMURL, "/")
	}
	return strings.TrimRight(env("LITELLM_URL", defaultLiteLLMURL), "/")
}

func (s *server) liteLLMRequest(ctx context.Context, method, path, masterKey string, body any) (int, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.liteLLMBaseURL()+path, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+masterKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errLiteLLMUnreachable, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, providerResponseMaxLen))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("LiteLLM API returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

func (s *server) openRouterActivationStatus(ctx context.Context, secret map[string][]byte) (string, string) {
	masterKey := strings.TrimSpace(string(secret["LITELLM_MASTER_KEY"]))
	if masterKey == "" {
		return "unavailable", "LiteLLM master key is unavailable"
	}
	status, err := s.liteLLMRequest(ctx, http.MethodGet, "/credentials/by_name/"+url.PathEscape(openRouterCredential), masterKey, nil)
	if err == nil {
		return "reachable", "LiteLLM activation endpoint is reachable"
	}
	if errors.Is(err, errLiteLLMUnreachable) {
		return "unreachable", "LiteLLM activation endpoint cannot be reached from LabOps"
	}
	if status == http.StatusNotFound {
		return "credential_missing", "LiteLLM is reachable, but the managed OpenRouter credential is missing"
	}
	return "api_error", "LiteLLM activation endpoint returned an API error"
}

func openRouterActivationFailure(err error) string {
	if errors.Is(err, errLiteLLMUnreachable) {
		return "OpenRouter key is valid, but the LiteLLM activation endpoint is unreachable. No key was changed: " + safeError(err)
	}
	return "OpenRouter key was valid, but LiteLLM rejected hot activation. No key was changed: " + safeError(err)
}

func (s *server) upsertOpenRouterCredential(ctx context.Context, key, masterKey string) error {
	credential := liteLLMCredential{
		CredentialName:   openRouterCredential,
		CredentialValues: map[string]any{"api_key": key},
		CredentialInfo: map[string]any{
			"custom_llm_provider": "openrouter",
			"description":         "Managed exclusively by LabOps",
		},
	}
	path := "/credentials/by_name/" + url.PathEscape(openRouterCredential)
	status, err := s.liteLLMRequest(ctx, http.MethodGet, path, masterKey, nil)
	if err == nil {
		_, err = s.liteLLMRequest(ctx, http.MethodPatch, "/credentials/"+url.PathEscape(openRouterCredential), masterKey, credential)
		return err
	}
	if status != http.StatusNotFound {
		return err
	}
	_, err = s.liteLLMRequest(ctx, http.MethodPost, "/credentials", masterKey, credential)
	return err
}

func (s *server) writeOpenRouterKey(w http.ResponseWriter, r *http.Request, d scopeDefinition, value, actor, reason string) {
	status, err := s.validateOpenRouterKey(r.Context(), value)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, controlResult{Scope: d.Name, Applied: false, Message: status.Message})
		return
	}
	data, rv, err := s.writer.GetSecret(r.Context(), d.Secret.Namespace, d.Secret.Name)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "secret read failed: "+safeError(err))
		return
	}
	masterKey := strings.TrimSpace(string(data["LITELLM_MASTER_KEY"]))
	if masterKey == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "LiteLLM master key is unavailable")
		return
	}
	previous := append([]byte(nil), data[d.Secret.Key]...)
	if err := s.upsertOpenRouterCredential(r.Context(), value, masterKey); err != nil {
		writeJSON(w, http.StatusBadGateway, controlResult{Scope: d.Name, Applied: false, Message: openRouterActivationFailure(err)})
		return
	}
	next := make(map[string][]byte, len(data))
	for key, item := range data {
		next[key] = item
	}
	next[d.Secret.Key] = []byte(value)
	if err := s.writer.UpdateSecretVersion(r.Context(), d.Secret.Namespace, d.Secret.Name, next, rv); err != nil {
		rollbackOK := len(previous) > 0 && s.upsertOpenRouterCredential(r.Context(), string(previous), masterKey) == nil
		writeJSON(w, http.StatusConflict, controlResult{Scope: d.Name, Applied: false, Rollback: rollbackOK, Message: "Credential recovery Secret changed concurrently; hot activation was rolled back"})
		return
	}
	entry := auditEntry{Field: d.Secret.Key, Before: mustRaw(checksumOf(previous)), After: mustRaw(checksumOf([]byte(value)))}
	auditErr := s.auditSecretChange(r.Context(), d.Name, actor, reason, entry)
	message := "Key validated by OpenRouter and activated in LiteLLM without a deployment or inference request"
	if status.ExpiresAt != nil {
		message += "; expiry " + *status.ExpiresAt
	}
	auditRows := 1
	if auditErr != nil {
		auditRows = 0
		message += "; WARNING: audit write failed"
	}
	writeJSON(w, http.StatusOK, controlResult{Scope: d.Name, Applied: true, AuditRows: auditRows, Message: message + " (value write-only; checksum " + checksumOf([]byte(value)) + ")"})
}
