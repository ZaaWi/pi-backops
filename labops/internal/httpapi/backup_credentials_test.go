package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"labops/internal/backups"
	"labops/internal/connectors"
	"labops/internal/db"
	"labops/internal/k8s"

	"github.com/jackc/pgx/v5"
)

type credentialTransport func(*http.Request) (*http.Response, error)

func (f credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testS3Request() connectors.Credentials {
	return connectors.Credentials{Mode: "s3", Bucket: "archive", Endpoint: "https://example.invalid", Region: "auto", AccessKey: rand.Text(), SecretKey: rand.Text(), Reason: "Provision cloud storage", Init: true}
}

func fakeCredentialAPI(t *testing.T) *k8s.Client {
	t.Helper()
	var doc *k8s.BackupSecret
	return &k8s.Client{BaseURL: "https://cluster.invalid", HTTP: &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != k8s.BackupSecretPath {
			t.Fatal("unexpected API path")
		}
		w := httptest.NewRecorder()
		switch r.Method {
		case "GET":
			if doc == nil {
				w.WriteHeader(404)
			} else {
				writeJSON(w, 200, doc)
			}
		case "PATCH", "PUT":
			var next k8s.BackupSecret
			if json.NewDecoder(r.Body).Decode(&next) != nil || next.Kind != "Secret" || next.Type != "Opaque" || next.Metadata.Name != "backup-credentials" || next.Metadata.Namespace != "backops" || len(next.Data) != 2 {
				t.Fatal("bad Secret contract")
			}
			if doc == nil {
				if r.Method != "PATCH" || r.Header.Get("Content-Type") != "application/apply-patch+yaml" || r.URL.Query().Get("fieldManager") == "" {
					t.Fatal("bootstrap must use named apply")
				}
			} else if r.Method != "PUT" || next.Metadata.ResourceVersion != doc.Metadata.ResourceVersion {
				t.Fatal("missing resourceVersion precondition")
			}
			next.Metadata.ResourceVersion = rand.Text()
			doc = &next
			w.WriteHeader(200)
		default:
			t.Fatal("unexpected API method")
		}
		return w.Result(), nil
	})}}
}

func TestBackupSecretWriteAndMask(t *testing.T) {
	ctx := t.Context()
	k := fakeCredentialAPI(t)
	doc, err := k.BackupCredentials(ctx)
	if err != nil || connectors.StatusOf(doc).Exists {
		t.Fatal("bad missing status")
	}
	var rv string
	for range 2 {
		conf, pass := rand.Text(), rand.Text()
		if err = k.CreateOrUpdateSecret(ctx, "s3", rv, []byte(conf), []byte(pass)); err != nil {
			t.Fatal("write failed")
		}
		doc, err = k.BackupCredentials(ctx)
		if err != nil {
			t.Fatal("read failed")
		}
		rv = doc.Metadata.ResourceVersion
		status := connectors.StatusOf(doc)
		raw, _ := json.Marshal(status)
		if !status.Exists || !status.HasConfig || !status.HasPassword || status.RemoteType != "s3" || status.ConfigHash != connectors.MaskedDigest([]byte(conf)) || status.PasswordHash != connectors.MaskedDigest([]byte(pass)) || status.Checksum == "" || bytes.Contains(raw, []byte(pass)) || bytes.Contains(raw, []byte(conf)) {
			t.Fatal("incorrect masked status")
		}
	}
}

func TestCredentialGuards(t *testing.T) {
	h := (&server{mutations: true}).routes()
	for _, test := range []struct {
		flag, actor, reason, origin string
		want                        int
	}{
		{"1", "", "operator", "same-origin", 401},
		{"1", "admin", "operator", "cross-site", 403},
	} {
		t.Setenv("LABOPS_MUTATIONS", test.flag)
		for _, path := range []string{"credentials/status", "oauth/google/url", "credentials/connect", "credentials/test"} {
			method := "GET"
			body := map[string]string{"reason": test.reason}
			if path == "credentials/connect" {
				body["mode"] = "google_drive"
				body["auth_code"] = rand.Text()
			}
			if strings.HasSuffix(path, "connect") || strings.HasSuffix(path, "test") {
				method = "POST"
			}
			raw, _ := json.Marshal(body)
			r := httptest.NewRequest(method, "https://labops.invalid/api/backups/"+path, bytes.NewReader(raw))
			r.Header.Set("X-LabOps-User", test.actor)
			r.Header.Set("Sec-Fetch-Site", test.origin)
			r.Header.Set("X-Audit-Reason", test.reason)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != test.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("gate", path, w.Code)
			}
		}
	}
}

// Called by the disposable PostgreSQL fixture so we can verify the real audit
// and worker queue, including a rejected stale replacement.
func checkCredentialOnboarding(t *testing.T, db *db.Store, c *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	h := (&server{api: fakeCredentialAPI(t), backups: db, mutations: true}).routes()
	send := func(method, path string, body any, want int) []byte {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "https://labops.invalid/api/backups/"+path, bytes.NewReader(raw))
		r.Header.Set("X-LabOps-User", "operator")
		r.Header.Set("X-Audit-Reason", "Inspect backup credentials")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal("credential endpoint", path, w.Code)
		}
		return w.Body.Bytes()
	}
	req := testS3Request()
	var response struct {
		Connected bool
		Checksum  string
		Bundle    string `json:"recovery_bundle"`
	}
	if json.Unmarshal(send("POST", "credentials/connect", req, 200), &response) != nil || !response.Connected || !strings.Contains(response.Bundle, req.SecretKey) {
		t.Fatal("missing recovery response")
	}
	raw := send("GET", "credentials/status", nil, 200)
	var status connectors.CredentialStatus
	if json.Unmarshal(raw, &status) != nil || status.Checksum != response.Checksum || bytes.Contains(raw, []byte(req.SecretKey)) {
		t.Fatal("status disclosure or mismatch")
	}
	send("POST", "credentials/test", map[string]string{"reason": "Check repository"}, 409)
	probe, err := backups.NextTask(ctx, c)
	if err != nil || probe.Probe != "primary" || !probe.InitRepo {
		t.Fatal("missing initialization probe")
	}
	if _, err = c.Exec(ctx, "UPDATE backup_tasks SET status='succeeded' WHERE job_name=$1", probe.Job); err != nil {
		t.Fatal("could not finish test task")
	}
	send("POST", "credentials/connect", req, 409)
	send("POST", "credentials/test", map[string]string{"reason": "Verify storage"}, 200)
	probe, err = backups.NextTask(ctx, c)
	if err != nil || !probe.InitRepo || probe.Probe != "primary" {
		t.Fatal("missing test-only probe")
	}
	if _, err = c.Exec(ctx, "UPDATE backup_tasks SET status='succeeded' WHERE job_name=$1", probe.Job); err != nil {
		t.Fatal("could not finish test task")
	}
	req.Init = false
	req.Replace = status.Checksum
	req.Mode = ""
	send("POST", "credentials/connect", req, 200)
	var audit string
	if err = c.QueryRow(ctx, "SELECT json_agg(a)::text FROM audit_log a WHERE actor='operator'").Scan(&audit); err != nil || !strings.Contains(audit, req.Reason) || strings.Contains(audit, req.SecretKey) || strings.Contains(audit, req.AccessKey) || strings.Contains(audit, "rclone.conf") {
		t.Fatal("audit disclosure or missing reason")
	}
}

func TestDriveClientRequired(t *testing.T) {
	t.Setenv("LABOPS_MUTATIONS", "1")
	h := (&server{mutations: true}).routes()
	id, secret := rand.Text()+".apps.googleusercontent.com", rand.Text()
	for _, pair := range [][2]string{{}, {id, ""}, {"", secret}, {id, "   "}, {"invalid", secret}, {id, secret}} {
		for _, method := range []string{"GET", "POST"} {
			req := connectors.Credentials{Mode: "google_drive", Reason: "Start Google Drive sign-in", ClientID: pair[0], ClientSecret: pair[1]}
			raw, _ := json.Marshal(req)
			r := httptest.NewRequest(method, "https://labops.invalid/api/backups/credentials/connect", bytes.NewReader(raw))
			if method == "GET" {
				r = httptest.NewRequest(method, "https://labops.invalid/api/backups/oauth/google/url?client_id="+url.QueryEscape(req.ClientID), nil)
				r.Header.Set("X-OAuth-Client-Secret", req.ClientSecret)
				r.Header.Set("X-Audit-Reason", req.Reason)
			}
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-LabOps-User", "operator")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			want := 400
			if pair[0] == id && pair[1] == secret {
				want = 503
			} // Valid credentials reach the unconfigured service.
			if w.Code != want || strings.Contains(w.Body.String(), secret) || want == 400 && !strings.Contains(w.Body.String(), "Client Secret") {
				t.Fatalf("%s: unexpected Drive validation response (status %d)", method, w.Code)
			}
		}
	}
}
