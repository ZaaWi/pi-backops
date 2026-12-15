package k8s

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestRotationAndCAS(t *testing.T) {
	file := filepath.Join(t.TempDir(), "projected")
	token := rand.Text()
	if err := os.WriteFile(file, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	k := Client{BaseURL: "https://test.invalid", TokenPath: file, HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != "PUT" {
			t.Fatal("unexpected precondition read or stale token")
		}
		var doc struct{ Metadata Metadata }
		if json.NewDecoder(r.Body).Decode(&doc) != nil || doc.Metadata.ResourceVersion != "17" {
			t.Fatal("resource version lost")
		}
		return &http.Response{StatusCode: 409, Body: io.NopCloser(strings.NewReader(token))}, nil
	})}}
	for i := range 2 {
		var e error
		if i == 0 {
			e = k.UpdateSecretVersion(t.Context(), "ns", "secret", map[string][]byte{"k": {1}}, "17")
		} else {
			e = k.UpdateConfigMap(t.Context(), "ns", "cm", map[string]string{"a": "b"}, "17")
		}
		var status *StatusError
		if !errors.As(e, &status) || status.Code != 409 || strings.Contains(e.Error(), token) || time.Until(k.expires) > time.Minute {
			t.Fatal("invalid conflict handling")
		}
		token = rand.Text()
		if err := os.WriteFile(file, []byte(token), 0600); err != nil {
			t.Fatal(err)
		}
		k.expires = time.Time{}
	}
	if k.UpdateConfigMap(t.Context(), "ns", "cm", map[string]string{"a": "b"}, "") == nil || calls != 2 {
		t.Fatal("missing CAS accepted")
	}
}
func TestNamedPatches(t *testing.T) {
	paths := []string{"/apis/batch/v1/namespaces/ns/cronjobs/task", "/apis/batch/v1/namespaces/ns/cronjobs/task", "/apis/apps/v1/namespaces/ns/statefulsets/work"}
	k := Client{BaseURL: "https://test.invalid", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "PATCH" || r.URL.Path != paths[0] {
			t.Fatal("incorrect patch target")
		}
		paths = paths[1:]
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), []string{"restartedAt", "\"suspend\":false", "\"suspend\":true"}[len(paths)]) {
			t.Fatal("incorrect patch")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})}}
	ctx := t.Context()
	if k.Suspend(ctx, "ns", "task") != nil || k.Resume(ctx, "ns", "task") != nil || k.Restart(ctx, "ns", "statefulsets", "work") != nil || k.Suspend(ctx, "ns", "../task") == nil || len(paths) != 0 {
		t.Fatal("patch failed")
	}
}
