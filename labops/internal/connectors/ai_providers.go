package connectors

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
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

type ProviderStatus struct {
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

func OpenRouter(ctx context.Context, client *http.Client, key string) (ProviderStatus, error) {
	status := ProviderStatus{State: "unknown", CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterKeyURL, nil)
	if err != nil {
		return status, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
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

const openRouterKeyURL = "https://openrouter.ai/api/v1/key"
const providerResponseMaxLen = 256 << 10

// Probe discards the response body. Credentials must never follow redirects.
func Probe(ctx context.Context, client *http.Client, endpoint, key string) bool {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return false
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

const NIMModels = "https://integrate.api.nvidia.com/v1/models"
