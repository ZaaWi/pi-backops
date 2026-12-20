package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"labops/internal/cassetto"
	"labops/internal/db"
	"labops/internal/jobs"
	"labops/internal/k8s"

	"github.com/jackc/pgx/v5"
)

func jobsRequest(t *testing.T, h http.Handler, path string, want int) jobs.Page {
	t.Helper()
	method := "GET"
	if strings.HasSuffix(path, "/cancel") {
		method = "POST"
	}
	r := httptest.NewRequest(method, "https://labops.pi/api/jobs"+path, strings.NewReader("{}"))
	r.Header.Set("X-LabOps-User", "operator")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	var p jobs.Page
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestJobsGuards(t *testing.T) {
	h := (&server{}).routes()
	for _, q := range []string{"?page=0", "?page_size=-1", "?page=x", "?status=bogus", "?source=unknown"} {
		jobsRequest(t, h, q, 400)
	}
	jobsRequest(t, h, "/a/cancel", 403)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/jobs", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}

// Use a fresh schema in a disposable PostgreSQL database. Exercise the real
// migrations, JSON timestamp conversions, queue locks and audit inserts.
func TestJobsLedger(t *testing.T) {
	dsn := os.Getenv("JOBS_TEST_DSN")
	if dsn == "" {
		t.Skip("set JOBS_TEST_DSN for PostgreSQL integration")
	}
	ctx := context.Background()
	schema := "test_" + strings.ToLower(rand.Text())
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer exec("DROP SCHEMA " + schema + " CASCADE")
	exec("SET search_path=" + schema)
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		t.Fatal("use a PostgreSQL keyword/value DSN")
	}
	st := testStore(t, dsn+" search_path="+schema)
	for range 2 {
		if err = db.Migrate(ctx, c, "UTC"); err != nil {
			t.Fatal(err)
		}
	}
	exec(`
 INSERT INTO backup_runs(run_id,trigger,mode,status,remote_name,started_at,finished_at) VALUES
 ('old','scheduled','full','failed','primary',now()-interval '2 days',now()-interval '1 day 23 hours'),
 ('recent','manual','critical_only','succeeded','primary',now()-interval '1 hour',now()-interval '59 minutes'),
 ('current','verify_only','verify_only','running','primary',now(),null);
 UPDATE backup_runs SET added_bytes=9876543210;
 INSERT INTO backup_tasks(job_name,run_id) VALUES('backup-active','current'),('backup-next','current')`)
	var deleted int
	k := &k8s.Client{BaseURL: "https://cluster.invalid", HTTP: &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			w := httptest.NewRecorder()
			w.WriteString(testWorker)
			return w.Result(), nil
		}
		if r.Method != "DELETE" || r.URL.Path != jobs.BackupJobsPath+"/backup-active" {
			t.Fatal(r.Method, r.URL)
		}
		deleted++
		return httptest.NewRecorder().Result(), nil
	})}}
	t.Setenv("LABOPS_MUTATIONS", "1")
	s := &server{backups: st, st: st, api: k, mutations: true}
	h := s.routes()
	start := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Minute)
	end := start.Add(68 * time.Second)
	remote := cassetto.Status{Started: &start, Result: "running"}
	observe := func() {
		t.Helper()
		if err := s.observeCassetto(ctx, remote); err != nil {
			t.Fatal(err)
		}
	}
	observe()
	p := jobsRequest(t, h, "?status=running", 200)
	if len(p.Active) != 2 || p.Active[0].SizeBytes != nil || p.Active[0].Worker == nil || p.Active[0].EndedAt != nil || p.Active[0].Trigger != "manual" || p.Total != 0 {
		t.Fatalf("%+v", p)
	}
	remote.Finished, remote.Result = &end, "error"
	remote.RecentRuns = []cassetto.Run{{Started: start, Ended: &end, Status: "error", Error: "Verification failed"}}
	observe()
	observe()
	p = jobsRequest(t, h, "?source=cassetto&status=failed&page_size=500", 200)
	if p.Size != 100 || p.Total != 1 || p.Summary.Failed != 1 || p.Summary.Succeeded != 1 || p.Summary.Running != 1 {
		t.Fatalf("%+v", p)
	}
	j := p.History[0]
	if j.Error != "Verification failed" || j.Trigger != "scheduled" || !j.StartedAt.Equal(start) || !j.EndedAt.Equal(end) || j.DurationMS != 68000 {
		t.Fatalf("%+v", j)
	}
	p = jobsRequest(t, h, "?page_size=1&page=2", 200)
	if p.Pages != 3 || len(p.History) != 1 || p.History[0].ID != "recent" || p.History[0].DurationMS != 60000 || p.History[0].SizeBytes == nil || *p.History[0].SizeBytes != 9876543210 || p.History[0].Summary != "" {
		t.Fatalf("%+v", p)
	}
	t.Setenv("AI_CONTROL_URL", "http://control.test")
	t.Setenv("AI_CONTROL_TOKEN", "test-token")
	previousClient := s.http
	s.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.RequestURI() != "/api/v1/runs?summary=true" {
			t.Errorf("unexpected AI run request %s", r.URL)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		return jsonResponse(200, fmt.Sprintf(`[{"id":5,"status":"queued","created_at":%q},{"id":6,"status":"interrupted","created_at":%q,"finished_at":%q,"tokens_in":19,"execution_mode":"chat"}]`, now, now, now)), nil
	})}
	p = jobsRequest(t, h, "?source=all&page_size=1", 200)
	if p.Total != 4 || len(p.Active) != 2 || len(p.History) != 1 || p.History[0].ID != "ai:6" ||
		p.History[0].TokensIn == nil || *p.History[0].TokensIn != 19 || p.History[0].ExecutionMode != "chat" {
		t.Fatalf("mixed ledger failed: %+v", p)
	}
	s.http = previousClient
	t.Setenv("AI_CONTROL_URL", "")
	t.Setenv("AI_CONTROL_TOKEN", "")
	jobsRequest(t, h, "/"+j.ID+"/cancel", 409)
	jobsRequest(t, h, "/current/cancel", 200)
	jobsRequest(t, h, "/current/cancel", 409)
	p = jobsRequest(t, h, "?source=backups&status=cancelled", 200)
	if deleted != 1 || p.Total != 1 || p.History[0].EndedAt == nil || p.Summary.Running != 0 {
		t.Fatalf("%+v", p)
	}
	var ok bool
	if err = c.QueryRow(ctx, `SELECT (SELECT count(*) FROM audit_log WHERE field='cancel')=1 AND NOT EXISTS(SELECT FROM backup_tasks WHERE status='pending')`).Scan(&ok); err != nil || !ok {
		t.Fatal(err, ok)
	}
	verifyResults := make(chan string, 2)
	var actionCode = 202
	remoteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			w.Write([]byte(`{"staged":2,"staged_bytes":250,"hot_bytes":500}`))
		case "/config":
			w.Write([]byte(`{"cloud_connected":true,"timezone":"Africa/Tripoli","window_start":"02:15","window_end":"07:00","bwlimit_kbps":1500}`))
		case "/verify":
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test" {
				t.Error("invalid verification request")
			}
			w.Write([]byte(<-verifyResults))
		case "/actions":
			w.WriteHeader(actionCode)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	defer remoteAPI.Close()
	s.cassetto = &cassetto.Client{Base: remoteAPI.URL + "/", Token: "test", HTTP: remoteAPI.Client()}
	action := func(name string) {
		t.Helper()
		if code := s.runCassettoAction(ctx, name, map[string]string{"action": name}); code != actionCode {
			t.Fatalf("%s: %d", name, code)
		}
	}
	action("sync_now")
	p = jobsRequest(t, h, "?source=cassetto", 200)
	if len(p.Active) != 1 || p.Active[0].EndedAt != nil {
		t.Fatalf("%+v", p)
	}
	start = time.Now().UTC().Truncate(time.Microsecond)
	end = start.Add(time.Second)
	remote.Result = "ok"
	remote.RecentRuns = []cassetto.Run{{Started: start, Ended: &end, Status: "ok", Items: new(int64(13)), Size: new(int64(999))}}
	observe()
	p = jobsRequest(t, h, "?source=cassetto", 200)
	if p.Total != 2 || p.History[0].Trigger != "manual" || p.History[0].DurationMS != 1000 || p.History[0].Summary != "13 items synced" || p.History[0].SizeBytes == nil || *p.History[0].SizeBytes != 999 {
		t.Fatalf("%+v", p)
	}
	actionCode = 200
	action("evict_cache")
	actionCode = 503
	action("test_remote")
	p = jobsRequest(t, h, "?source=cassetto", 200)
	if p.Total != 4 || p.History[0].Status != "failed" || p.History[1].Status != "succeeded" || p.History[1].EndedAt == nil {
		t.Fatalf("%+v", p)
	}
	exec(`INSERT INTO backup_tasks(job_name,probe,status,ended_at) VALUES('probe','primary','succeeded',now())`)
	p = jobsRequest(t, h, "?source=backups", 200)
	if p.History[0].ID != "probe" || p.History[0].SizeBytes != nil {
		t.Fatal(p)
	}
	exec(`DELETE FROM schema_migrations WHERE version='003_metadata.sql'; INSERT INTO cassetto_job_runs(id,operation,trigger,status,ended_at,summary)
 VALUES('legacy','Test','manual','succeeded',now(),'Estimated 4 items / 12345678901 bytes synced')`)
	for range 2 {
		if err := db.Migrate(ctx, c, "UTC"); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.QueryRow(ctx, `SELECT size_bytes=12345678901 AND items_count=4 AND summary='Estimated 4 items synced' FROM cassetto_job_runs WHERE id='legacy'`).Scan(&ok); err != nil || !ok {
		t.Fatal(err, ok)
	}
	older := start.Add(-time.Minute)
	remote.RecentRuns = append(remote.RecentRuns, cassetto.Run{Started: older, Status: "running"})
	observe()
	observe()
	p = jobsRequest(t, h, "?source=cassetto", 200)
	if len(p.Active) != 1 || !p.Active[0].StartedAt.Equal(older) {
		t.Fatal(p)
	}
	id := p.Active[0].ID
	remote.RecentRuns = nil
	observe()
	if len(jobsRequest(t, h, "?source=cassetto", 200).Active) != 1 {
		t.Fatal("missing history failed an active run")
	}
	remote.RecentRuns = []cassetto.Run{}
	observe()
	if err := c.QueryRow(ctx, `SELECT status='failed' AND error='Completion could not be confirmed' FROM cassetto_job_runs WHERE id=$1`, id).Scan(&ok); err != nil || !ok {
		t.Fatal(err, ok)
	}
	remote.RecentRuns = []cassetto.Run{{Started: older, Status: "paused", Ended: &start, Items: new(int64(1)), Size: new(int64(0))}}
	observe()
	p = jobsRequest(t, h, "?source=cassetto&status=partial", 200)
	if p.Total != 1 || p.History[0].ID != id || p.History[0].Error != "" || p.History[0].Summary != "1 items synced" || *p.History[0].SizeBytes != 0 {
		t.Fatal(p)
	}
	remote.RecentRuns[0].Items, remote.RecentRuns[0].Size = nil, nil
	observe()
	if err := c.QueryRow(ctx, `SELECT items_count=1 AND size_bytes=0 AND summary='1 items synced' FROM cassetto_job_runs WHERE id=$1`, id).Scan(&ok); err != nil || !ok {
		t.Fatal("reconciliation erased verified metrics", err)
	}
	for _, tc := range []struct{ result, Status, summary string }{
		{`{"status":"ok","checked_items":140,"matched_items":140,"checked_bytes":6740187713,"missing_items":0,"corrupt_items":0}`, "succeeded", "140/140 items verified · 0 missing · 0 corrupt"},
		{`{"status":"error","checked_items":140,"checked_bytes":6740187713,"missing_items":2,"corrupt_items":1}`, "partial", "140 items checked · 2 missing · 1 corrupt"},
	} {
		t.Run("verify_"+tc.Status, func(t *testing.T) {
			verifyResults <- tc.result
			r := httptest.NewRequest("POST", "https://labops.pi/api/cassetto/verify", strings.NewReader("{}"))
			r.Header.Set("X-LabOps-User", "operator")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 202 {
				t.Fatal(w.Code, w.Body.String())
			}
			deadline := time.Now().Add(5 * time.Second)
			for s.verifying.Load() && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			page := jobsRequest(t, h, "?source=cassetto", 200)
			j := page.History[0]
			if j.Operation != cloudVerify || j.Trigger != "manual" || j.Status != tc.Status || j.Summary != tc.summary || j.EndedAt == nil || j.StartedAt.IsZero() || j.DurationMS < 0 || j.SizeBytes == nil || *j.SizeBytes != 6740187713 {
				t.Fatalf("%+v", j)
			}
			var items int64
			if err := c.QueryRow(ctx, `SELECT items_count FROM cassetto_job_runs WHERE id=$1`, j.ID).Scan(&items); err != nil || items != 140 {
				t.Fatal(err, items)
			}
		})
	}
	var audits int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE scope='cassetto' AND field='verify' AND actor='operator'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatal(err, audits)
	}
	exec(`INSERT INTO cassetto_job_runs(id,operation,trigger,started_at) VALUES
 ('verifying','Cassetto Cloud Verify','manual',now()-interval '6 minutes'),
 ('expired','Cassetto Cloud Sync','manual',now()-interval '6 minutes'),
 ('fresh','Cassetto Cloud Sync','manual',now()-interval '4 minutes')`)
	remote.RecentRuns = []cassetto.Run{}
	observe()
	if err := c.QueryRow(ctx, `SELECT count(*)=3 FROM cassetto_job_runs WHERE
 (id='expired' AND status='failed' AND error='Completion could not be confirmed') OR
 (id IN ('fresh','verifying') AND status='running')`).Scan(&ok); err != nil || !ok {
		t.Fatal(err, ok)
	}
	exec(`INSERT INTO cassetto_job_runs(id,operation,trigger,status,ended_at) SELECT n::text,'Test','manual','succeeded',clock_timestamp() FROM generate_series(1,201) n`)
	observe()
	if p = jobsRequest(t, h, "?source=cassetto", 200); p.Total != 200 {
		t.Fatal(p.Total)
	}
}

const testWorker = `{"metadata":{"uid":"abc","labels":{"app.kubernetes.io/name":"backup-worker","app.kubernetes.io/part-of":"backops"}},"status":{"startTime":"2026-01-01T00:00:00Z"}}`

func TestCancelWorker(t *testing.T) {
	for _, Valid := range []bool{true, false} {
		deleted := false
		k := &k8s.Client{BaseURL: "https://cluster.invalid", HTTP: &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if r.URL.Path != jobs.BackupJobsPath+"/backup-123" {
				t.Fatal(r.URL)
			}
			switch r.Method {
			case "GET":
				if Valid {
					w.WriteString(testWorker)
				} else {
					w.WriteString("{}")
				}
			case "DELETE":
				var opts struct {
					PropagationPolicy string
					Preconditions     struct{ UID string }
				}
				if json.NewDecoder(r.Body).Decode(&opts) != nil || opts.Preconditions.UID != "abc" || opts.PropagationPolicy != "Foreground" {
					t.Fatal(opts)
				}
				deleted = true
			default:
				t.Fatal(r.Method)
			}
			return w.Result(), nil
		})}}
		err := jobs.DeleteWorker(t.Context(), k, "backup-123")
		if deleted != Valid || (err == nil) != Valid {
			t.Fatal(Valid, deleted, err)
		}
	}
}
func testStore(t *testing.T, dsn string) *db.Store {
	pool, err := db.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &db.Store{Pool: pool}
}
