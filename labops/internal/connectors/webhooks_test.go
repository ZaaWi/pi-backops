package connectors

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestNoPayloads(t *testing.T) {
	payload := rand.Text()
	c := &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Fatalf("unexpected method %s", r.Method)
		}
		var body string
		switch r.URL.RequestURI() {
		case "/healthz":
			body = `{"ok":true}`
		case "/events?count=20":
			body = fmt.Sprintf(`{"events":[{"id":"1-1","payload":%q}]}`, payload)
		default:
			t.Fatalf("unexpected endpoint %s", r.URL.RequestURI())
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	v := Webhooks(t.Context(), c, "https://test.invalid", true)
	raw, _ := json.Marshal(v)
	if !v.Healthy || !v.Available || !v.Configured || len(v.IDs) != 1 || v.IDs[0] != "1-1" || bytes.Contains(raw, []byte(payload)) {
		t.Fatal("invalid stream summary")
	}
}
