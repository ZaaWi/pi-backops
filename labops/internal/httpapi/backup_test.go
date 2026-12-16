package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"labops/internal/backups"
	"labops/internal/db"
	"labops/internal/k8s"
	alarm "labops/internal/watchdog"

	"github.com/jackc/pgx/v5"
)

func TestBackupGuards(t *testing.T) {
	p := backups.Settings{Zone: "UTC", Window: true, Start: "23:45", End: "00:15"}
	for stamp, want := range map[string]bool{"23:44": false, "23:45": true, "00:15": true, "00:16": false} {
		now, _ := time.Parse("15:04", stamp)
		if p.Allowed("scheduled", now) != want || !p.Allowed("manual", now) {
			t.Fatal(stamp)
		}
	}
	p.Zone = "invalid"
	if p.Allowed("scheduled", time.Now()) {
		t.Fatal("bad zone")
	}
	avg := float64(10)
	if backups.DeltaSpike(20, &avg, 2) || !backups.DeltaSpike(21, &avg, 2) || backups.DeltaSpike(21, nil, 2) {
		t.Fatal("delta boundary")
	}
	if backups.Headroom(t.TempDir(), 1<<30) == nil {
		t.Fatal("disk margin bypassed")
	}
	target := backups.Target{Tier: "telemetry", Enabled: true, Schedule: "weekly_sunday"}
	if !target.Due("full", "scheduled", time.Sunday, nil) || target.Due("critical_only", "manual", time.Sunday, nil) || target.Due("full", "scheduled", time.Monday, nil) {
		t.Fatal("schedule")
	}
	target.Schedule = "manual"
	if target.Due("full", "scheduled", time.Sunday, nil) {
		t.Fatal("manual target scheduled")
	}
	for _, tc := range []struct {
		task backups.Task
		want string
	}{
		{backups.Task{Target: backups.Target{ID: "postgres-cluster"}}, "postgres-cluster"},
		{backups.Task{Probe: "gdrive"}, "gdrive"},
		{backups.Task{}, "finalize"},
	} {
		if got := backupTaskLabel(tc.task); got != tc.want {
			t.Fatalf("backupTaskLabel(%+v) = %q, want %q", tc.task, got, tc.want)
		}
	}
}

func TestBackupAPIGates(t *testing.T) {
	t.Setenv("LABOPS_MUTATIONS", "true")
	s := (&server{mutations: true}).routes()
	for _, tc := range []struct {
		path, user string
		want       int
	}{{"overview", "", 401}, {"run", "", 401}, {"run", "operator", 400}} {
		method := "POST"
		if tc.path == "overview" {
			method = "GET"
		}
		r := httptest.NewRequest(method, "/api/backups/"+tc.path, nil)
		r.Header.Set("X-LabOps-User", tc.user)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatal(w.Code)
		}
	}
	for _, bad := range []string{`{"mode":"full","password":"unsafe"}`, `{}{}`} {
		if strictBody(httptest.NewRequest("POST", "/", strings.NewReader(bad)), &backups.Request{}) {
			t.Fatal("accepted invalid body")
		}
	}
}

func TestWatchdogV3ToV4Backups(t *testing.T) {
	p := alarm.DefaultPolicy()
	p.SchemaVersion = 3
	p.MutedUntil = 123
	delete(p.Rules, "cassetto_sync_health")
	delete(p.Rules, "cassetto_storage_budget")
	delete(p.Rules, "cloud_backup_health")
	delete(p.Rules, "cloud_backup_freshness")
	raw, _ := json.Marshal(p)
	p, changed, err := alarm.Migrate(raw)
	if err != nil || !changed || p.SchemaVersion != alarm.Schema || p.MutedUntil != 123 {
		t.Fatal(err, p.SchemaVersion)
	}
	raw, _ = json.Marshal(p)
	if _, again, err := alarm.Migrate(raw); err != nil || again {
		t.Fatal("not idempotent", err)
	}
	w := newWatchdog(nil, nil, "")
	for id, severity := range map[string]string{"cloud_backup_health": "critical", "cloud_backup_freshness": "major"} {
		rule := p.Rules[id]
		if rule.Conditions[0].Severity != severity {
			t.Fatal(id)
		}
		for _, state := range []string{"failed", "paused_delta", "succeeded", "partial"} {
			fault := state == "failed" || state == "paused_delta"
			m := w.samples(0, p, rule, watchdogInput{BackupStatus: state, BackupStale: fault})
			if len(m) != 1 || m[0].Fault != (fault || id == "cloud_backup_health" && state == "partial") {
				t.Fatal(state)
			}
		}
	}
}

// The integration fixture uses a disposable schema in an explicitly supplied local database.
func TestBackupPostgres(t *testing.T) {
	dsn := os.Getenv("BACKUP_TEST_DSN")
	if dsn == "" {
		t.Skip("set BACKUP_TEST_DSN to a disposable database")
	}
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_" + strings.ToLower(rand.Text())
	cfg.RuntimeParams["search_path"] = schema
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = c.Exec(ctx, "CREATE SCHEMA "+schema)
	must(err)
	defer c.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	must(db.Migrate(ctx, c, "UTC"))
	p, err := backups.LoadSettings(ctx, c)
	must(err)
	if !p.Valid() {
		t.Fatal("invalid defaults")
	}
	p.VerifyEvery = 1
	var target backups.Target
	must(c.QueryRow(ctx, "SELECT to_jsonb(t) FROM backup_targets t WHERE tier='critical' ORDER BY id LIMIT 1").Scan(&target))
	testDSN := dsn + " search_path=" + schema
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		must(err)
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		testDSN = u.String()
	}
	database := testStore(t, testDSN)
	send := func(method, path string, body any, want int) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "/api/backups/"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-LabOps-User", "tester")
		w := httptest.NewRecorder()
		s := server{mutations: true, backups: database}
		s.routes().ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	t.Setenv("LABOPS_MUTATIONS", "1")
	checkCredentialOnboarding(t, database, c)
	send("PUT", "settings", p, 200)
	send("PUT", "targets/"+target.ID, target, 200)
	send("PUT", "remotes/another", backups.Remote{Label: "Another", Path: "scratch:", Enabled: true}, 200)
	send("PUT", "remotes/another", map[string]any{"password": "invalid"}, 400)
	must(db.Migrate(ctx, c, "UTC"))
	data, err := backups.Overview(ctx, c, false)
	must(err)
	if len(data["targets"].([]any)) != 8 || len(data["remotes"].([]any)) != 2 {
		t.Fatal("seed mismatch")
	}
	send("GET", "overview", nil, 200)
	// Make the next real cron occurrence fall outside the allowed interval.
	due, err := p.Next(time.Now())
	must(err)
	outside := due.Add(time.Minute).Format("15:04")
	_, err = c.Exec(ctx, "UPDATE backup_settings SET window_enabled=true,window_start=$1,window_end=$1", outside)
	must(err)
	tx, err := c.Begin(ctx)
	must(err)
	id, err := backups.QueueRun(ctx, tx, backups.Request{Mode: "full"}, "scheduled", due)
	must(err)
	must(tx.Commit(ctx))
	var status string
	must(c.QueryRow(ctx, "SELECT status FROM backup_runs WHERE run_id=$1", id).Scan(&status))
	if status != "deferred_window" {
		t.Fatal(status)
	}
	if _, err = backups.NextTask(ctx, c); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("deferred run queued a worker", err)
	}

	send("POST", "run", backups.Request{Mode: "full", IDs: []string{target.ID}}, 200)
	send("POST", "run", backups.Request{Mode: "full"}, 409)
	task, err := backups.NextTask(ctx, c)
	must(err)
	if task.Target.ID != target.ID || task.Policy.VerifyEvery != p.VerifyEvery {
		t.Fatal("bad task")
	}
	var created atomic.Bool
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/jobs"):
			fmt.Fprint(w, `{"items":[]}`)
		case r.Method == "GET" && r.URL.Path == k8s.BackupSecretPath:
			writeJSON(w, 200, k8s.SecretDoc{Metadata: k8s.Metadata{ResourceVersion: "1"}, Data: map[string][]byte{
				"rclone.conf": []byte(rand.Text()), "RESTIC_PASSWORD": []byte(rand.Text()),
			}})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/deployments/labops"):
			fmt.Fprint(w, `{"spec":{"template":{"spec":{"containers":[{"name":"labops","image":"fixture"}]}}}}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/jobs"):
			var job struct{ Metadata k8s.Metadata }
			if err := json.NewDecoder(r.Body).Decode(&job); err != nil || job.Metadata.Name != task.Job {
				t.Error("wrong job", err)
			}
			created.Store(true)
			w.WriteHeader(201)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cluster.Close()
	s := server{api: &k8s.Client{HTTP: cluster.Client(), BaseURL: cluster.URL}, backups: database}
	must(s.backupTick(ctx))
	if !created.Load() {
		t.Fatal("no worker job")
	}
	var count int
	must(c.QueryRow(ctx, "SELECT count(*) FROM audit_log WHERE actor='tester'").Scan(&count))
	if count != 4 {
		t.Fatal(count)
	}
	finish := func(task backups.Task, r backups.Result) {
		tx, err := c.Begin(ctx)
		must(err)
		defer tx.Rollback(ctx)
		must(task.Finish(ctx, tx, r))
		must(tx.Commit(ctx))
	}
	if _, err = exec.LookPath("restic"); err != nil {
		t.Skip("restic unavailable")
	}
	if _, err = exec.LookPath("rclone"); err != nil {
		t.Skip("rclone unavailable")
	}
	dir := t.TempDir()
	repo := backups.Repository{Policy: p, Path: "scratch:", Config: dir + "/rclone.conf", Password: dir + "/pass"}
	must(os.WriteFile(repo.Config, []byte("[scratch]\ntype = alias\nremote = "+filepath.Join(dir, "repo")+"\n"), 0600))
	must(os.WriteFile(repo.Password, []byte(rand.Text()), 0600))
	if !repo.Probe(ctx, true) || !repo.Probe(ctx, true) {
		t.Fatal("repository initialization must be idempotent")
	}
	wrong := repo
	wrong.Password = dir + "/wrong"
	must(os.WriteFile(wrong.Password, []byte(rand.Text()), 0600))
	if wrong.Probe(ctx, true) {
		t.Fatal("accepted incorrect repository passphrase")
	}
	sample := dir + "/data"
	must(os.WriteFile(sample, []byte("small"), 0600))
	result := repo.Upload(ctx, c, task, sample)
	if result.Status != "succeeded" || result.Added == 0 {
		t.Fatal(result)
	}
	finish(task, result)
	final, err := backups.NextTask(ctx, c)
	must(err)
	result = repo.Finalize(ctx, c, final)
	if result.Status != "succeeded" || result.Level != "data_subset" || len(result.Snapshots) != 1 {
		t.Fatal(result)
	}
	finish(final, result)
	must(c.QueryRow(ctx, "SELECT count(*) FROM backup_snapshots WHERE verified").Scan(&count))
	if count != 1 {
		t.Fatal("snapshot sync")
	}
	restored := dir + "/restored"
	if err = repo.Command(ctx, "restic", "restore", result.Snapshots[0].ID, "--target", restored).Run(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(restored, sample))
	must(err)
	if string(raw) != "small" {
		t.Fatal("restore mismatch")
	}
	task.Trigger = "scheduled"
	task.Policy.Window = false
	must(os.WriteFile(sample, bytes.Repeat([]byte("larger"), 1<<17), 0600))
	if result = repo.Upload(ctx, c, task, sample); result.Status != "paused_delta" {
		t.Fatal(result)
	}
	out, err := repo.Command(ctx, "restic", "snapshots", "--json").Output()
	must(err)
	var snaps []backups.ResticSnapshot
	must(json.Unmarshal(out, &snaps))
	if len(snaps) != 1 {
		t.Fatal("dry run wrote to repository")
	}
	send("POST", "remotes/another/test", map[string]any{}, 200)
	Probe, err := backups.NextTask(ctx, c)
	must(err)
	if Probe.Probe != "another" {
		t.Fatal(Probe)
	}
	finish(Probe, backups.Result{Status: "succeeded"})
	send("POST", "run", backups.Request{Mode: "verify_only"}, 200)
	verify, err := backups.NextTask(ctx, c)
	must(err)
	if verify.Target.ID != "" || verify.Mode != "verify_only" {
		t.Fatal(verify)
	}
	finish(verify, backups.Result{Status: "failed"})
	// A repository check cannot make stale data fresh.
	wd := newWatchdog(nil, nil, "")
	wd.backups = database
	policy := alarm.DefaultPolicy()
	for id := range policy.Rules {
		if !strings.HasPrefix(id, "cloud_backup_") {
			delete(policy.Rules, id)
		}
	}
	state := wd.collect(ctx, policy)
	if state.BackupStale || state.BackupStatus != "succeeded" {
		t.Fatal("backup health", state.Errors)
	}
	_, err = c.Exec(ctx, `UPDATE backup_runs SET finished_at=now()-make_interval(hours=>s.freshness_hours+1) FROM backup_settings s WHERE status='succeeded'`)
	must(err)
	if !wd.collect(ctx, policy).BackupStale {
		t.Fatal("freshness alarm missing")
	}
	_, err = c.Exec(ctx, "UPDATE backup_settings SET enabled=false")
	must(err)
	if wd.collect(ctx, policy).BackupStale {
		t.Fatal("disabled schedule alarmed")
	}
}

func TestBackupKeyAllowlist(t *testing.T) {
	k := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/rbac.authorization.k8s.io/v1/namespaces/kube-system/roles/backops-sealing-keys":
			fmt.Fprint(w, `{"rules":[{"resources":["secrets"],"resourceNames":["sealed-secrets-key-a","sealed-secrets-key-b"]}]}`)
		case "/api/v1/namespaces/kube-system/secrets/sealed-secrets-key-a", "/api/v1/namespaces/kube-system/secrets/sealed-secrets-key-b":
			label := "inactive"
			if strings.HasSuffix(r.URL.Path, "-b") {
				label = "active"
			}
			writeJSON(w, 200, backups.JobObject{"type": "kubernetes.io/tls", "metadata": backups.JobObject{"name": filepath.Base(r.URL.Path), "labels": map[string]string{"sealedsecrets.bitnami.com/sealed-secrets-key": label}}, "data": map[string][]byte{"tls.crt": []byte(rand.Text()), "tls.key": []byte(rand.Text())}})
		default:
			t.Errorf("unexpected key access %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer k.Close()
	dir := t.TempDir()
	if err := backups.ExportKeys(t.Context(), &k8s.Client{BaseURL: k.URL, HTTP: k.Client()}, dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dir + "/keys.json")
	if err != nil || bytes.Contains(raw, []byte("sealed-secrets-key-a")) || !bytes.Contains(raw, []byte("sealed-secrets-key-b")) {
		t.Fatal("key selection", err)
	}
}

func TestBackupCooldownMigrationAndFlaps(t *testing.T) {
	const id = "cloud_backup_health"
	p := alarm.DefaultPolicy()
	r := p.Rules[id]
	r.CooldownSec = 0
	r.Conditions = r.Conditions[:1]
	p.Rules[id] = r
	raw, _ := json.Marshal(p)
	Next, changed, err := alarm.Migrate(raw)
	if err != nil || !changed || Next.Rules[id].CooldownSec != 21600 || len(Next.Rules[id].Conditions) != 2 || Next.Rules["cloud_backup_freshness"].CooldownSec != 21600 {
		t.Fatal(err, Next.Rules[id])
	}
	w := isolatedWatchdog(id)
	const start = 1800000000
	step := func(dt int64, status string) {
		evalWatchdog(w, start+dt, watchdogInput{BackupStatus: status, BackupDiagnostic: "postgres-cluster failed"})
	}
	step(0, "partial")
	if len(w.alerts) != 1 || w.alerts[0].Severity != "major" || !strings.Contains(w.alerts[0].ProbableCause, "postgres-cluster") {
		t.Fatal(w.alerts)
	}
	step(30, "succeeded")
	step(90, "succeeded")
	step(120, "partial")
	if len(w.alerts) != 2 || w.states[w.alerts[0].Key].LastEmit != 0 {
		t.Fatal(w.alerts)
	}
	step(21600, "partial")
	step(21630, "paused_delta")
	if len(w.alerts) != 4 || w.alerts[3].Severity != "critical" {
		t.Fatal(w.alerts)
	}
}
