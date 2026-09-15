package main

import (
	"context"
	"errors"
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
