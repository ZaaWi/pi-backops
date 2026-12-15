package connectors

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
)

type fakeStream struct{ event redis.XMessage }

func (s fakeStream) XRevRangeN(ctx context.Context, key, high, low string, count int64) *redis.XMessageSliceCmd {
	cmd := redis.NewXMessageSliceCmd(ctx)
	if key == "integrations:events" && high == "+" && low == "-" && count == 20 {
		cmd.SetVal([]redis.XMessage{s.event})
	}
	return cmd
}
func TestNoPayloads(t *testing.T) {
	payload := rand.Text()
	c := &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/healthz" || r.Method != "GET" {
			t.Fatal("unexpected probe")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}
	v := Webhooks(t.Context(), c, "https://test.invalid", fakeStream{redis.XMessage{ID: "1-1", Values: map[string]any{"event": payload}}}, true)
	raw, _ := json.Marshal(v)
	if !v.Healthy || !v.Available || !v.Configured || len(v.IDs) != 1 || bytes.Contains(raw, []byte(payload)) {
		t.Fatal("invalid stream summary")
	}
}
