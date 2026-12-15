package db

import (
	"strings"
	"testing"
)

func TestBackupSchema(t *testing.T) {
	raw, err := migrations.ReadFile("migrations/002_backup.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(raw)
	for _, table := range []string{"backup_settings", "backup_remotes", "backup_runs", "backup_snapshots", "backup_targets"} {
		if !strings.Contains(sql, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Fatal(table)
		}
	}
	if !strings.Contains(sql, "WHERE NOT EXISTS (SELECT FROM backup_targets)") {
		t.Fatal("target reseed")
	}
}
