package main

import (
	"bytes"
	"compress/gzip"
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

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"
)

func TestBackupSchema(t *testing.T) {
	var cm configMap
	if err := yaml.Unmarshal(backupSchema, &cm); err != nil {
		t.Fatal(err)
	}
	sql := cm.Data["schema.sql"]
	for _, table := range []string{"backup_settings", "backup_remotes", "backup_runs", "backup_snapshots", "backup_targets"} {
		if !strings.Contains(sql, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Fatal(table)
		}
	}
	if !strings.Contains(sql, "WHERE NOT EXISTS (SELECT FROM backup_targets)") {
		t.Fatal("target reseed")
	}
}

func TestBackupGuards(t *testing.T) {
	p := backupSettings{Zone: "UTC", Window: true, Start: "23:45", End: "00:15"}
	for stamp, want := range map[string]bool{"23:44": false, "23:45": true, "00:15": true, "00:16": false} {
		now, _ := time.Parse("15:04", stamp)
		if p.allowed("scheduled", now) != want || !p.allowed("manual", now) {
			t.Fatal(stamp)
		}
	}
	p.Zone = "invalid"
	if p.allowed("scheduled", time.Now()) {
		t.Fatal("bad zone")
	}
	avg := float64(10)
	if deltaSpike(20, &avg, 2) || !deltaSpike(21, &avg, 2) || deltaSpike(21, nil, 2) {
		t.Fatal("delta boundary")
	}
	if headroom(t.TempDir(), 1<<30) == nil {
		t.Fatal("disk margin bypassed")
	}
	target := backupTarget{Tier: "telemetry", Enabled: true, Schedule: "weekly_sunday"}
	if !target.due("full", "scheduled", time.Sunday, nil) || target.due("critical_only", "manual", time.Sunday, nil) || target.due("full", "scheduled", time.Monday, nil) {
		t.Fatal("schedule")
	}
	target.Schedule = "manual"
	if target.due("full", "scheduled", time.Sunday, nil) {
		t.Fatal("manual target scheduled")
	}
}

func TestBackupAPIGates(t *testing.T) {
	t.Setenv("LABOPS_MUTATIONS", "true")
	s := (&server{mutations: true}).handler()
	for _, tc := range []struct {
		path, user string
		want       int
	}{{"overview", "", 401}, {"run", "", 401}, {"run", "operator", 403}} {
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
		if strictBody(httptest.NewRequest("POST", "/", strings.NewReader(bad)), &backupRequest{}) {
			t.Fatal("accepted invalid body")
		}
	}
}

func TestBackupJobIsolation(t *testing.T) {
	for _, collector := range []string{"sealed_secrets", "sqlite_bundle", "prometheus_tsdb"} {
		task := backupTask{Job: "job", Run: "run", Target: backupTarget{ID: "target", Collector: collector}}
		if collector != "sealed_secrets" {
			task.Target.Source.Claim = "claim"
			task.Target.Node = "node"
		}
		spec := task.manifest("image")["spec"].(jobObject)["template"].(jobObject)["spec"].(jobObject)
		if spec["automountServiceAccountToken"] != (collector == "sealed_secrets") {
			t.Fatal(collector)
		}
		b, _ := json.Marshal(spec)
		if !bytes.Contains(b, []byte("backup-credentials")) || bytes.Contains(b, []byte("hostPath")) {
			t.Fatal(string(b))
		}
	}
}

func TestBackupSQLiteWAL(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 unavailable")
	}
	src, dst := t.TempDir(), t.TempDir()
	db := src + "/test.db"
	if out, err := exec.Command("sqlite3", db, "pragma journal_mode=WAL;", ".filectrl persist_wal 1", "create table entries(n);insert into entries values(42)").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if _, err := os.Stat(db + "-wal"); err != nil {
		t.Fatal(err)
	}
	if err := stageFiles(t.Context(), src, dst, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dst + "/test.db-wal"); !os.IsNotExist(err) {
		t.Fatal("copied WAL")
	}
	if out, err := exec.Command("sqlite3", dst+"/test.db", "select n from entries").Output(); err != nil || string(out) != "42\n" {
		t.Fatal(err, string(out))
	}
}

func TestBackupTSDBCleanup(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/admin/tsdb/snapshot" {
			t.Error("bad snapshot request")
		}
		fmt.Fprint(w, `{"status":"success","data":{"name":"snapshot-123"}}`)
	}))
	defer server.Close()
	if err := os.Mkdir(dir+"/snapshot-123", 0700); err != nil {
		t.Fatal(err)
	}
	fail := errors.New("upload failed")
	if err := prometheusSnapshot(t.Context(), server.URL, dir, func(string) error { return fail }); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir + "/snapshot-123"); !os.IsNotExist(err) {
		t.Fatal("snapshot left behind")
	}
}

func TestWatchdogV3ToV4Backups(t *testing.T) {
	p := defaultWatchdogPolicy()
	p.SchemaVersion = 3
	p.MutedUntil = 123
	delete(p.Rules, "cassetto_sync_health")
	delete(p.Rules, "cassetto_storage_budget")
	delete(p.Rules, "cloud_backup_health")
	delete(p.Rules, "cloud_backup_freshness")
	raw, _ := json.Marshal(p)
	p, changed, err := migrateWatchdogPolicy(raw)
	if err != nil || !changed || p.SchemaVersion != watchdogPolicySchema || p.MutedUntil != 123 {
		t.Fatal(err, p.SchemaVersion)
	}
	raw, _ = json.Marshal(p)
	if _, again, err := migrateWatchdogPolicy(raw); err != nil || again {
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
	_, err = c.Exec(ctx, `CREATE TABLE audit_log(actor text,scope text,field text,before_val jsonb,after_val jsonb,reason text)`)
	must(err)
	must(migrateBackups(ctx, c))
	p, err := loadSettings(ctx, c)
	must(err)
	if !p.valid() {
		t.Fatal("invalid defaults")
	}
	p.VerifyEvery = 1
	var target backupTarget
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
	database := &store{dsn: testDSN, pgAttempts: 1}
	send := func(method, path string, body any, want int) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "/api/backups/"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-LabOps-User", "tester")
		w := httptest.NewRecorder()
		s := server{mutations: true, backups: database}
		s.handler().ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	t.Setenv("LABOPS_MUTATIONS", "1")
	checkCredentialOnboarding(t, database, c)
	send("PUT", "settings", p, 200)
	send("PUT", "targets/"+target.ID, target, 200)
	send("PUT", "remotes/another", backupRemote{Label: "Another", Path: "scratch:", Enabled: true}, 200)
	send("PUT", "remotes/another", map[string]any{"password": "invalid"}, 400)
	must(migrateBackups(ctx, c))
	data, err := backupOverview(ctx, c, false)
	must(err)
	if len(data["targets"].([]any)) != 8 || len(data["remotes"].([]any)) != 2 {
		t.Fatal("seed mismatch")
	}
	send("GET", "overview", nil, 200)
	// Make the next real cron occurrence fall outside the allowed interval.
	due, err := p.next(time.Now())
	must(err)
	outside := due.Add(time.Minute).Format("15:04")
	_, err = c.Exec(ctx, "UPDATE backup_settings SET window_enabled=true,window_start=$1,window_end=$1", outside)
	must(err)
	tx, err := c.Begin(ctx)
	must(err)
	id, err := queueRun(ctx, tx, backupRequest{Mode: "full"}, "scheduled", due)
	must(err)
	must(tx.Commit(ctx))
	var status string
	must(c.QueryRow(ctx, "SELECT status FROM backup_runs WHERE run_id=$1", id).Scan(&status))
	if status != "deferred_window" {
		t.Fatal(status)
	}
	if _, err = nextTask(ctx, c); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("deferred run queued a worker", err)
	}

	send("POST", "run", backupRequest{Mode: "full", IDs: []string{target.ID}}, 200)
	send("POST", "run", backupRequest{Mode: "full"}, 409)
	task, err := nextTask(ctx, c)
	must(err)
	if task.Target.ID != target.ID || task.Policy.VerifyEvery != p.VerifyEvery {
		t.Fatal("bad task")
	}
	var created atomic.Bool
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/jobs"):
			fmt.Fprint(w, `{"items":[]}`)
		case r.Method == "GET" && r.URL.Path == backupSecretPath:
			writeJSON(w, 200, secretDoc{Metadata: metadata{ResourceVersion: "1"}, Data: map[string][]byte{
				"rclone.conf": []byte(rand.Text()), "RESTIC_PASSWORD": []byte(rand.Text()),
			}})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/deployments/labops"):
			fmt.Fprint(w, `{"spec":{"template":{"spec":{"containers":[{"name":"labops","image":"fixture"}]}}}}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/jobs"):
			var job struct{ Metadata metadata }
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
	s := server{api: &kubeClient{client: cluster.Client(), baseURL: cluster.URL}, backups: database}
	must(s.backupTick(ctx))
	if !created.Load() {
		t.Fatal("no worker job")
	}
	var count int
	must(c.QueryRow(ctx, "SELECT count(*) FROM audit_log WHERE actor='tester'").Scan(&count))
	if count != 4 {
		t.Fatal(count)
	}
	finish := func(task backupTask, r backupResult) {
		tx, err := c.Begin(ctx)
		must(err)
		defer tx.Rollback(ctx)
		must(task.finish(ctx, tx, r))
		must(tx.Commit(ctx))
	}
	if _, err = exec.LookPath("restic"); err != nil {
		t.Skip("restic unavailable")
	}
	if _, err = exec.LookPath("rclone"); err != nil {
		t.Skip("rclone unavailable")
	}
	dir := t.TempDir()
	repo := repository{p, "scratch:", dir + "/rclone.conf", dir + "/pass"}
	must(os.WriteFile(repo.config, []byte("[scratch]\ntype = alias\nremote = "+filepath.Join(dir, "repo")+"\n"), 0600))
	must(os.WriteFile(repo.password, []byte(rand.Text()), 0600))
	if !repo.probe(ctx, true) || !repo.probe(ctx, true) {
		t.Fatal("repository initialization must be idempotent")
	}
	wrong := repo
	wrong.password = dir + "/wrong"
	must(os.WriteFile(wrong.password, []byte(rand.Text()), 0600))
	if wrong.probe(ctx, true) {
		t.Fatal("accepted incorrect repository passphrase")
	}
	sample := dir + "/data"
	must(os.WriteFile(sample, []byte("small"), 0600))
	result := repo.upload(ctx, c, task, sample)
	if result.Status != "succeeded" || result.Added == 0 {
		t.Fatal(result)
	}
	finish(task, result)
	final, err := nextTask(ctx, c)
	must(err)
	result = repo.finalize(ctx, c, final)
	if result.Status != "succeeded" || result.Level != "data_subset" || len(result.Snapshots) != 1 {
		t.Fatal(result)
	}
	finish(final, result)
	must(c.QueryRow(ctx, "SELECT count(*) FROM backup_snapshots WHERE verified").Scan(&count))
	if count != 1 {
		t.Fatal("snapshot sync")
	}
	restored := dir + "/restored"
	if err = repo.command(ctx, "restic", "restore", result.Snapshots[0].ID, "--target", restored).Run(); err != nil {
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
	if result = repo.upload(ctx, c, task, sample); result.Status != "paused_delta" {
		t.Fatal(result)
	}
	out, err := repo.command(ctx, "restic", "snapshots", "--json").Output()
	must(err)
	var snaps []resticSnapshot
	must(json.Unmarshal(out, &snaps))
	if len(snaps) != 1 {
		t.Fatal("dry run wrote to repository")
	}
	send("POST", "remotes/another/test", map[string]any{}, 200)
	probe, err := nextTask(ctx, c)
	must(err)
	if probe.Probe != "another" {
		t.Fatal(probe)
	}
	finish(probe, backupResult{Status: "succeeded"})
	send("POST", "run", backupRequest{Mode: "verify_only"}, 200)
	verify, err := nextTask(ctx, c)
	must(err)
	if verify.Target.ID != "" || verify.Mode != "verify_only" {
		t.Fatal(verify)
	}
	finish(verify, backupResult{Status: "failed"})
	// A repository check cannot make stale data fresh.
	wd := newWatchdog(nil, nil, "")
	wd.backups = database
	policy := defaultWatchdogPolicy()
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
			writeJSON(w, 200, jobObject{"type": "kubernetes.io/tls", "metadata": jobObject{"name": filepath.Base(r.URL.Path), "labels": map[string]string{"sealedsecrets.bitnami.com/sealed-secrets-key": label}}, "data": map[string][]byte{"tls.crt": []byte(rand.Text()), "tls.key": []byte(rand.Text())}})
		default:
			t.Errorf("unexpected key access %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer k.Close()
	dir := t.TempDir()
	if err := exportKeys(t.Context(), &kubeClient{baseURL: k.URL, client: k.Client()}, dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dir + "/keys.json")
	if err != nil || bytes.Contains(raw, []byte("sealed-secrets-key-a")) || !bytes.Contains(raw, []byte("sealed-secrets-key-b")) {
		t.Fatal("key selection", err)
	}
}

func TestDailyPostgresDump(t *testing.T) {
	src := t.TempDir()
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	task := backupTask{Target: backupTarget{Collector: "postgres"}}
	raw, _ := json.Marshal(task.manifest("image"))
	for _, want := range []string{`"claimName":"backup-postgres","readOnly":true`, `"kubernetes.io/hostname":"the-bear"`, "DAC_OVERRIDE"} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Fatal(want)
		}
	}
	name := "cluster-20261212T031501Z.sql.gz"
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	z.Write([]byte("SELECT 1;"))
	z.Close()
	for _, file := range []string{name, "cluster-20261212T041501Z.sql.partial.gz"} {
		if err := os.WriteFile(filepath.Join(src, file), buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dst := t.TempDir()
	if err := stagePostgres(t.Context(), src, dst, now, 36); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dst)
	if len(entries) != 1 || entries[0].Name() != name {
		t.Fatal(entries)
	}
	if err := stagePostgres(t.Context(), src, t.TempDir(), now, 12); !errors.Is(err, errPostgresDump) {
		t.Fatal("accepted stale dump", err)
	}
	if err := os.WriteFile(filepath.Join(src, name), buf.Bytes()[:buf.Len()-1], 0600); err != nil {
		t.Fatal(err)
	}
	if err := stagePostgres(t.Context(), src, t.TempDir(), now, 36); !errors.Is(err, errPostgresDump) {
		t.Fatal("accepted truncated dump", err)
	}
}

func TestBackupCooldownMigrationAndFlaps(t *testing.T) {
	const id = "cloud_backup_health"
	p := defaultWatchdogPolicy()
	r := p.Rules[id]
	r.CooldownSec = 0
	r.Conditions = r.Conditions[:1]
	p.Rules[id] = r
	raw, _ := json.Marshal(p)
	next, changed, err := migrateWatchdogPolicy(raw)
	if err != nil || !changed || next.Rules[id].CooldownSec != 21600 || len(next.Rules[id].Conditions) != 2 || next.Rules["cloud_backup_freshness"].CooldownSec != 21600 {
		t.Fatal(err, next.Rules[id])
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
