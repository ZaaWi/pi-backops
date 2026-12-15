package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestValidateOpenRouterKeyUsesMetadataWithoutInference(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != openRouterKeyURL {
			t.Fatalf("unexpected provider request: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Fatal("candidate key was not sent as bearer authentication")
		}
		return jsonResponse(http.StatusOK, `{"data":{"expires_at":"2099-01-01T00:00:00Z","limit":50,"limit_remaining":49,"usage_daily":1,"is_free_tier":true}}`), nil
	})}
	s := &server{http: client}
	status, err := s.validateOpenRouterKey(context.Background(), "sk-test")
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "healthy" || !status.FreeTier || status.LimitRemaining == nil || *status.LimitRemaining != 49 {
		t.Fatalf("unexpected provider status: %#v", status)
	}
}

func TestValidateOpenRouterKeyClassifiesRejection(t *testing.T) {
	s := &server{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusUnauthorized, `{}`), nil
	})}}
	status, err := s.validateOpenRouterKey(context.Background(), "expired")
	if err == nil || status.State != "invalid" {
		t.Fatalf("status=%#v err=%v, want invalid error", status, err)
	}
}

func TestUpsertOpenRouterCredentialUpdatesExistingRecord(t *testing.T) {
	var methods []string
	s := &server{http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer master" {
			t.Fatal("LiteLLM master authentication missing")
		}
		if r.Method == http.MethodPatch {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"api_key":"candidate"`) || strings.Contains(string(raw), "master") {
				t.Fatalf("unexpected credential payload: %s", raw)
			}
		}
		return jsonResponse(http.StatusOK, `{}`), nil
	})}}
	if err := s.upsertOpenRouterCredential(context.Background(), "candidate", "master"); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /credentials/by_name/openrouter-labops", "PATCH /credentials/openrouter-labops"}
	if strings.Join(methods, ",") != strings.Join(want, ",") {
		t.Fatalf("requests=%v, want %v", methods, want)
	}
}

func TestLiteLLMTransportFailureIsClassifiedAsUnreachable(t *testing.T) {
	s := &server{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})}}
	_, err := s.liteLLMRequest(context.Background(), http.MethodGet, "/credentials/by_name/openrouter-labops", "master", nil)
	if !errors.Is(err, errLiteLLMUnreachable) {
		t.Fatalf("error = %v, want errLiteLLMUnreachable", err)
	}
	message := openRouterActivationFailure(err)
	if !strings.Contains(message, "endpoint is unreachable") || !strings.Contains(message, "No key was changed") || strings.Contains(message, "rejected hot activation") {
		t.Fatalf("misclassified activation message: %q", message)
	}
}

func TestLiteLLMHTTPFailureIsClassifiedAsAPIRejection(t *testing.T) {
	s := &server{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusInternalServerError, `{}`), nil
	})}}
	_, err := s.liteLLMRequest(context.Background(), http.MethodGet, "/credentials/by_name/openrouter-labops", "master", nil)
	if err == nil || errors.Is(err, errLiteLLMUnreachable) {
		t.Fatalf("error = %v, want a reachable API failure", err)
	}
	message := openRouterActivationFailure(err)
	if !strings.Contains(message, "rejected hot activation") || !strings.Contains(message, "No key was changed") {
		t.Fatalf("misclassified activation message: %q", message)
	}
}

func TestOpenRouterActivationStatusDistinguishesReachability(t *testing.T) {
	secret := map[string][]byte{"LITELLM_MASTER_KEY": []byte("master")}
	t.Run("reachable", func(t *testing.T) {
		s := &server{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, `{}`), nil
		})}}
		state, _ := s.openRouterActivationStatus(context.Background(), secret)
		if state != "reachable" {
			t.Fatalf("state = %q, want reachable", state)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		s := &server{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		})}}
		state, _ := s.openRouterActivationStatus(context.Background(), secret)
		if state != "unreachable" {
			t.Fatalf("state = %q, want unreachable", state)
		}
	})
}
