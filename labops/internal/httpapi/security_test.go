package httpapi

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"labops/internal/k8s"
)

func TestListenerBoundaries(t *testing.T) {
	s := &server{mutations: true}
	for _, tc := range []struct {
		method, path                string
		internal                    bool
		actor, reason, origin, site string
		status                      int
	}{
		{"GET", "/api/jobs", false, "", "", "", "", 401},
		{"GET", "/api/overview", true, "spoof", "", "", "", 204},
		{"POST", "/api/overview", true, "spoof", "", "", "", 403},
		{"POST", podLogsPath, true, "spoof", "", "", "", 403},
		{"GET", "/api/alerts", true, "spoof", "", "", "", 204},
		{"HEAD", "/api/status/summary", true, "spoof", "", "", "", 204},
		{"GET", "/api/v2/jobs", true, "spoof", "", "", "", 403},
		{"GET", "/api/control", true, "spoof", "", "", "", 403},
		{"POST", "/api/alerts/mute", true, "spoof", "mute alerts", "", "", 204},
		{"POST", "/api/alerts/mute", true, "spoof", "", "", "", 400},
		{"POST", "/api/alerts/test", true, "spoof", "test", "", "", 403},
		{"POST", "/api/v2/backups/run", false, "op", "abc", "", "", 400},
		{"POST", "/api/v2/backups/run", false, "op", "test", "https://other.invalid", "", 403},
		{"POST", "/api/v2/backups/run", false, "op", "test", "", "same-site", 403},
		{"POST", "/api/v2/backups/run", false, "op", "test", "https://lab.invalid", "same-origin", 204},
	} {
		r := httptest.NewRequest(tc.method, "https://lab.invalid"+tc.path, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-LabOps-User", tc.actor)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		r.Header.Set("X-Audit-Reason", tc.reason)
		rec := httptest.NewRecorder()
		s.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.Header.Get("X-LabOps-User") == "") != tc.internal {
				t.Error("incorrect identity boundary")
			}
			w.WriteHeader(204)
		}), tc.internal).ServeHTTP(rec, r)
		if rec.Code != tc.status {
			t.Errorf("%s %s got %d want %d", tc.method, tc.path, rec.Code, tc.status)
		}
	}
}
func TestDomainMutationLedger(t *testing.T) {
	s := policyServer()
	st := s.st.(*watchdogMemoryStore)
	h := s.guard(s.routes(), false)
	send := func(method, path, body string, want int) {
		r := httptest.NewRequest(method, "https://test.invalid/api/v2/"+path, strings.NewReader(body))
		r.Header.Set("X-LabOps-User", "admin")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d", method, path, w.Code, want)
		}
	}
	send("GET", "watchdog", "", 200)
	send("HEAD", "audit", "", 200)
	send("POST", "network/devices", `{"mac":"bad","reason":"approved"}`, 400)
	send("POST", "network/devices", `{"mac":"02:00:00:00:00:01","name":"office"}`, 400)
	if len(st.rows) != 0 {
		t.Fatal("read or failed validation audited")
	}
	send("POST", "network/devices", `{"mac":"02:00:00:00:00:01","name":"office","reason":"trust device"}`, 200)
	send("DELETE", "network/devices/02:00:00:00:00:01", `{"reason":"remove device"}`, 200)
	if len(st.rows) == 0 || st.rows[0].Actor != "admin" || st.rows[0].Reason != "trust device" {
		t.Fatal("audit identity or reason lost")
	}
	s.mutations = false
	send("POST", "alerts/test", `{"reason":"test"}`, 403)
}
func TestBotReviewRequiresAudienceAndIdentity(t *testing.T) {
	for _, valid := range []bool{false, true} {
		s := server{api: &k8s.Client{BaseURL: "https://test.invalid", HTTP: &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "POST" || r.URL.Path != "/apis/authentication.k8s.io/v1/tokenreviews" {
				t.Fatal("wrong review")
			}
			audience := "other"
			if valid {
				audience = "labops-backups"
			}
			return jsonResponse(200, `{"status":{"authenticated":true,"audiences":["`+audience+`"],"user":{"username":"system:serviceaccount:backops:signal-bot"}}}`), nil
		})}}}
		if s.backupBot(t.Context(), "Bearer "+rand.Text()) != valid {
			t.Fatal("incorrect token review result")
		}
	}
}
