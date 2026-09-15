package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeReader struct{}

func (fakeReader) Get(_ context.Context, path string, out any) error {
	return errors.New("not configured: " + path)
}

func TestHealthIsReadOnly(t *testing.T) {
	s := &server{api: fakeReader{}}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "read_only") {
		t.Fatalf("health response = %d %q", rec.Code, rec.Body.String())
	}
}

func TestMutationsAreNotExposed(t *testing.T) {
	s := &server{api: fakeReader{}}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/overview", nil)
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d, want 405", method, rec.Code)
		}
	}
}

func TestEmbeddedUIExposesSafeOperatorSurface(t *testing.T) {
	page, err := indexHTML.ReadFile("index.html")
	if err != nil {
		t.Fatalf("read embedded UI: %v", err)
	}
	content := string(page)
	for _, marker := range []string{
		"Cluster at a glance",
		"Read-only mode",
		"id=\"searchInput\"",
		"id=\"refreshButton\"",
		"/api/overview",
		"No Secret access",
	} {
		if !strings.Contains(content, marker) {
			t.Errorf("embedded UI is missing marker %q", marker)
		}
	}
	if strings.Contains(content, "method=\"post\"") || strings.Contains(content, "method=\"put\"") {
		t.Error("embedded UI must not advertise mutating forms")
	}
}

func TestHealthResponseHasNoBodyLeak(t *testing.T) {
	s := &server{api: fakeReader{}}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("read health response: %v", err)
	}
	if strings.Contains(string(body), "token") || strings.Contains(string(body), "secret") {
		t.Fatalf("health response contains sensitive marker: %q", body)
	}
}
