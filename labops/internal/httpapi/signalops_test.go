package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"labops/internal/runtimes"
)

func TestAllowedSendersLegacyMigrationIsWriteOnly(t *testing.T) {
	const number = "+218911234567"
	doc, err := runtimes.ParseAllowedSenders(map[string][]byte{"allowed-numbers": []byte(number)})
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Senders) != 1 || doc.Senders[0].Number != number || !doc.Senders[0].Enabled {
		t.Fatalf("unexpected migrated document: %#v", doc)
	}
	views := runtimes.SenderViews(doc)
	if strings.Contains(views[0].Masked, number) || !strings.HasSuffix(views[0].Masked, "4567") {
		t.Fatalf("number was not safely masked: %q", views[0].Masked)
	}
	encoded, err := runtimes.EncodeAllowedSenders(map[string][]byte{"allowed-numbers": []byte(number)}, doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded["allowed-numbers"]) != 0 || !strings.Contains(string(encoded[runtimes.AllowedSendersKey]), number) {
		t.Fatal("structured document must become the only source of truth")
	}
}

func TestSignalAccountHandlerReturnsOnlyMaskedOpaqueAccounts(t *testing.T) {
	const number = "+218911234567"
	w := newStatefulControlWriter()
	w.secrets["integrations/signal-bot-runtime"] = map[string][]byte{"signal-account": []byte(number)}
	s := &server{
		writer:    w,
		signalURL: "http://signal.internal",
		http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "http://signal.internal/v1/accounts" {
				t.Fatalf("unexpected Signal API URL: %s", r.URL)
			}
			return jsonResponse(http.StatusOK, `["`+number+`"]`), nil
		})},
	}
	recorder := httptest.NewRecorder()
	s.signalAccountHandler(recorder, httptest.NewRequest(http.MethodGet, "/api/signal/account", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if strings.Contains(body, number) || !strings.Contains(body, `"active":true`) || !strings.Contains(body, accountID(number)) {
		t.Fatalf("account response was not masked/opaque: %s", body)
	}
}

func TestSignalQRProxyDisablesCaching(t *testing.T) {
	s := &server{
		mutations: true,
		signalURL: "http://signal.internal",
		http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			response := jsonResponse(http.StatusOK, "png")
			response.Header.Set("Content-Type", "image/png")
			return response, nil
		})},
	}
	recorder := httptest.NewRecorder()
	s.signalAccountLinkHandler(recorder, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/signal/account/link", nil))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Cache-Control") != "no-store" || recorder.Body.String() != "png" {
		t.Fatalf("unexpected QR response: code=%d headers=%v body=%q", recorder.Code, recorder.Header(), recorder.Body.String())
	}
}
