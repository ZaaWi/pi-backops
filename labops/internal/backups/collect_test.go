package backups

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupJobIsolation(t *testing.T) {
	t.Setenv("BACKUP_POSTGRES_NODE", "the-bear")
	for _, collector := range []string{"sealed_secrets", "sqlite_bundle", "prometheus_tsdb"} {
		task := Task{Job: "job", Run: "run", Target: Target{ID: "target", Collector: collector}}
		if collector != "sealed_secrets" {
			task.Target.Source.Claim = "claim"
			task.Target.Node = "node"
		}
		spec := task.Manifest("image")["spec"].(JobObject)["template"].(JobObject)["spec"].(JobObject)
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
	if err := StageFiles(t.Context(), src, dst, nil); err != nil {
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
	if err := PrometheusSnapshot(t.Context(), server.URL, dir, func(string) error { return fail }); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir + "/snapshot-123"); !os.IsNotExist(err) {
		t.Fatal("snapshot left behind")
	}
}

func TestDailyPostgresDump(t *testing.T) {
	t.Setenv("BACKUP_POSTGRES_NODE", "the-bear")
	src := t.TempDir()
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	task := Task{Target: Target{Collector: "postgres"}}
	raw, _ := json.Marshal(task.Manifest("image"))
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
	if err := StagePostgres(t.Context(), src, dst, now, 36); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dst)
	if len(entries) != 1 || entries[0].Name() != name {
		t.Fatal(entries)
	}
	if err := StagePostgres(t.Context(), src, t.TempDir(), now, 12); !errors.Is(err, ErrPostgresDump) {
		t.Fatal("accepted stale dump", err)
	}
	if err := os.WriteFile(filepath.Join(src, name), buf.Bytes()[:buf.Len()-1], 0600); err != nil {
		t.Fatal(err)
	}
	if err := StagePostgres(t.Context(), src, t.TempDir(), now, 36); !errors.Is(err, ErrPostgresDump) {
		t.Fatal("accepted truncated dump", err)
	}
}
