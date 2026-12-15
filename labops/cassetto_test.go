package main

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCassettoPolicy(t *testing.T) {
	base := cassettoPolicy{true, "Africa/Tripoli", "02:15", "07:00", 1500, 28}
	if !base.valid() {
		t.Fatal("invalid defaults")
	}
	for _, bad := range []string{`{"timezone":"Mars/Tripoli"}`, `{"timezone":""}`, `{"window_start":"7:00"}`, `{"window_end":"24:00"}`, `{"window_end":"02:15"}`, `{"bwlimit_kbps":0}`, `{"bwlimit_kbps":1000001}`, `{"hot_cache_cap_gb":-1}`, `{"hot_cache_cap_gb":41}`} {
		p := base
		if json.Unmarshal([]byte(bad), &p) != nil || p.valid() {
			t.Fatal(bad)
		}
	}
	base.Start = "23:59"
	base.Cap = 0
	if !base.valid() {
		t.Fatal("overnight window and zero cap should be allowed")
	}
}

func TestCassettoCrypt(t *testing.T) {
	req := testS3Request()
	req.Init, req.Reason = false, ""
	custom := credentialRequest{Mode: "custom_rclone", Config: "[cloud]\ntype = drive", Remote: "cloud:"}
	seen := map[string]bool{}
	for _, r := range []credentialRequest{req, req, custom} {
		conf, err := r.vaultConfig(t.Context(), nil, "")
		if err != nil || !validCustom(conf, "cassetto-crypt:") || !strings.Contains(conf, "[cassetto-crypt]\ntype = crypt\nremote = ") || !strings.Contains(conf, "dimora-cassetto\n") {
			t.Fatal("invalid vault configuration")
		}
		if r.Mode == "s3" && !strings.Contains(conf, "primary-base:archive/dimora-cassetto") {
			t.Fatal("missing bucket")
		}
		for line := range strings.SplitSeq(conf, "\n") {
			if strings.HasPrefix(line, "password") {
				_, v, _ := strings.Cut(line, " = ")
				if len(v) < 64 || seen[v] {
					t.Fatal("weak or repeated crypt material")
				}
				seen[v] = true
			}
		}
	}
	if len(seen) != 6 {
		t.Fatal("expected independent password and password2")
	}
	for _, bad := range []string{"[cloud]\ntype=local", custom.Config + "\n[cassetto-crypt]\ntype=drive", custom.Config + "\ncommand=unsafe"} {
		custom.Config = bad
		if _, err := custom.vaultConfig(t.Context(), nil, ""); err == nil {
			t.Fatal("unsafe config accepted")
		}
	}
}

func TestCassettoAPI(t *testing.T) {
	t.Setenv("LABOPS_MUTATIONS", "1")
	token, private := rand.Text(), rand.Text()
	t.Setenv("CASSETTO_OPS_TOKEN", token)
	t.Setenv("DIMORA_OPS_URL", "")
	audit := &watchdogMemoryStore{}
	c := newCassettoClient()
	connected, saved := false, false
	var writes []map[string]any
	c.http.Transport = credentialTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Host != "home-keep.dimora.svc.cluster.local:8080" {
			t.Fatal("wrong ops auth or host")
		}
		code := 200
		var response any = map[string]any{"has_saved_remote": saved, "cloud_connected": connected, "sync_enabled": true, "timezone": "Africa/Tripoli", "window_start": "02:15", "window_end": "07:00", "bwlimit_kbps": 1500, "hot_cache_cap_gb": 28, "rclone_conf": private}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/internal/cassetto/config":
		case "GET /api/internal/cassetto/status":
			response = map[string]any{"has_saved_remote": saved, "cloud_connected": connected, "staged": 2, "errors": 1, "pvc_total_bytes": 100, "pvc_free_bytes": 15, "last_sync_status": "error", "last_sync_error": private, "filename": private,
				"last_verify_at": "2026-12-15T15:27:18Z", "last_verify_status": "ok", "last_verify_summary": map[string]any{"checked_items": 140, "checked_bytes": 6740187713, "issues": []string{private}},
				"recent_runs": []any{map[string]any{"started_at": "2026-01-01T01:00:00Z", "ended_at": "2026-01-01T01:00:05Z", "status": "error", "error_message": private, "items_count": 13, "size_bytes": 9876543210}}}
		case "PUT /api/internal/cassetto/config", "POST /api/internal/cassetto/actions":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Fatal("invalid payload")
			}
			writes = append(writes, body)
			if r.Method == "POST" {
				code = 202
			}
		default:
			t.Fatal("unexpected route")
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(string(mustRaw(response))))}, nil
	})
	runs := c.status(t.Context()).recentRuns
	if len(runs) != 1 || runs[0].Started.IsZero() || runs[0].Ended == nil || runs[0].Error != private || *runs[0].Items != 13 || *runs[0].Size != 9876543210 {
		t.Fatal("invalid recent runs")
	}
	k := fakeCredentialAPI(t)
	handler := (&server{api: k, st: audit, mutations: true, cassetto: c}).handler()
	call := func(method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "https://labops.pi/api/cassetto/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-LabOps-User", "operator")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d", path, w.Code)
		}
		if path != "connect" && strings.Contains(w.Body.String(), private) {
			t.Fatal("private field leaked")
		}
		return w.Body.String()
	}
	call("POST", "verify", "{}", 409)
	call("POST", "actions", `{"action":"sync_now"}`, 409)
	req := testS3Request()
	req.Init, req.Reason, req.SecretKey = false, "", private
	bundle := call("POST", "connect", string(mustRaw(req)), 200)
	var data map[string]string
	if json.Unmarshal([]byte(bundle), &data) != nil || !strings.Contains(data["recovery_bundle"], private) || !strings.HasSuffix(data["recovery_bundle"], writes[0]["rclone_conf"].(string)) {
		t.Fatal("invalid recovery bundle")
	}
	connected = true
	call("POST", "connect", string(mustRaw(req)), 409)
	var st cassettoStatus
	if json.Unmarshal([]byte(call("GET", "status", "", 200)), &st) != nil || !st.Connected || !st.Reachable || st.Usage == nil || *st.Usage != 85 || st.Queued != 3 || st.Policy.Cap != 28 {
		t.Fatal("invalid merged telemetry")
	}
	if st.VerifyAt == nil || st.VerifyStatus != "ok" || st.VerifySummary == nil || *st.VerifySummary.Checked != 140 || *st.VerifySummary.Bytes != 6740187713 {
		t.Fatal("missing verification telemetry")
	}
	t.Setenv("LABOPS_MUTATIONS", "0")
	call("POST", "verify", "{}", 403)
	t.Setenv("LABOPS_MUTATIONS", "1")
	call("PUT", "policy", "null", 400)
	call("PUT", "policy", `{"cloud_connected":false}`, 400)
	call("PUT", "policy", `{"window_end":"09:00"}`, 200)
	call("POST", "actions", `{"action":"other"}`, 400)
	call("POST", "actions", `{"action":"sync_now"}`, 202)
	call("POST", "actions", `{"action":"disconnect"}`, 200)
	if len(writes) != 4 || writes[1]["window_end"] != "09:00" || writes[1]["cloud_connected"] != nil || writes[2]["action"] != "sync_now" || writes[3]["cloud_connected"] != false || len(audit.rows) != 4 || strings.Contains(string(mustRaw(audit.rows)), private) {
		t.Fatal("incorrect forwarding or audit")
	}
	connected = false
	call("POST", "connect", `{"mode":"resume"}`, 409)
	call("POST", "connect", `{"mode":"inherit_backup"}`, 409)
	conf := "[primary-base]\ntype = drive\nscope = drive.file\ntoken = " + private + "\n[primary-crypt]\ntype = crypt\nremote = primary-base:pi-backup\npassword = original-key"
	if err := k.CreateOrUpdateSecret(t.Context(), "google_drive", "", []byte(conf), []byte("restic-secret")); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal([]byte(call("GET", "status", "", 200)), &st) != nil || !st.BackupAvailable || st.BackupType != "google_drive" || st.HasSavedRemote || st.Connected {
		t.Fatal("invalid disconnected status")
	}
	call("POST", "connect", `{"mode":"inherit_backup","auth_code":"unexpected"}`, 400)
	call("POST", "connect", `{"mode":"inherit_backup","folder_name":"pi-backup"}`, 400)
	bundle = call("POST", "connect", `{"mode":"inherit_backup"}`, 200)
	config := writes[4]["rclone_conf"].(string)
	if json.Unmarshal([]byte(bundle), &data) != nil || data["recovery_bundle"] != recoveryInstructions+config || !strings.Contains(config, private) || !strings.Contains(config, "scope = drive.file") || !strings.Contains(config, "remote = primary-base:dimora-cassetto") || strings.Contains(bundle, "original-key") || strings.Contains(bundle, "restic-secret") || strings.Contains(string(mustRaw(audit.rows)), private) {
		t.Fatal("incorrect inheritance or credential disclosure")
	}
	saved = true
	if json.Unmarshal([]byte(call("GET", "status", "", 200)), &st) != nil || !st.HasSavedRemote {
		t.Fatal("saved remote missing")
	}
	call("POST", "connect", `{"mode":"resume"}`, 200)
	if writes[5]["cloud_connected"] != true || len(writes[5]) != 1 {
		t.Fatal("resume changed config")
	}
	connected = true
	audit.fail = true
	call("POST", "actions", `{"action":"evict_cache"}`, 503)
	if len(writes) != 6 {
		t.Fatal("unaudited action")
	}
	c.token = ""
	if !strings.Contains(call("GET", "status", "", 200), `"reachable":false`) {
		t.Fatal("expected unavailable")
	}
}

func TestCassettoWatchdog(t *testing.T) {
	now := int64(1800000000)
	const syncID = "cassetto_sync_health"
	const storageID = "cassetto_storage_budget"
	p := defaultWatchdogPolicy()
	p.SchemaVersion = 4
	for _, id := range []string{syncID, storageID} {
		delete(p.Rules, id)
		w := isolatedWatchdog(id)
		for i := int64(0); i < 10; i++ {
			evalWatchdog(w, now+i*30, watchdogInput{Cassetto: cassettoStatus{Reachable: i >= 5, Result: "error", Usage: valuePtr(99)}})
			if len(w.alerts) != 0 || w.checks[id].Status != "unavailable" {
				t.Fatal("gap alarm", id)
			}
		}
	}
	next, changed, err := migrateWatchdogPolicy(mustRaw(p))
	if err != nil || !changed || next.Rules[syncID].CooldownSec < 21600 || next.Rules[storageID].CooldownSec < 21600 {
		t.Fatal("migration", err)
	}
	r := next.Rules[syncID]
	r.CooldownSec = 21599
	next.Rules[syncID] = r
	if validateWatchdogPolicy(next) == nil {
		t.Fatal("short cooldown accepted")
	}
	for pct, want := range map[float64]string{75: "", 75.1: "minor", 85: "minor", 85.1: "major", 93: "major", 93.1: "critical"} {
		w := isolatedWatchdog(storageID)
		evalWatchdog(w, now, watchdogInput{Cassetto: cassettoStatus{Reachable: true, Connected: true, Usage: valuePtr(pct)}})
		if w.checks[storageID].Severity != want {
			t.Fatal(pct, w.checks[storageID])
		}
	}
	for _, tc := range []struct {
		enabled bool
		result  string
		age     int64
		want    string
	}{
		{true, "ok", 48 * 3600, "healthy"}, {true, "ok", 48*3600 + 1, "firing"}, {false, "ok", 49 * 3600, "healthy"}, {false, "error", 0, "firing"},
	} {
		w := isolatedWatchdog(syncID)
		oldest := time.Unix(now-tc.age, 0)
		in := watchdogFixture(now)
		in.Cassetto = cassettoStatus{Reachable: true, Connected: true, Policy: cassettoPolicy{Enabled: tc.enabled}, Result: tc.result, Staged: 1, Queued: 1, Oldest: &oldest}
		evalWatchdog(w, now, in)
		if w.checks[syncID].Status != tc.want || w.statusSummary(now).Cassetto == nil {
			t.Fatal(tc, w.checks[syncID])
		}
		if tc.want == "firing" {
			evalWatchdog(w, now+21599, in)
			if len(w.alerts) != 1 || w.alerts[0].Severity != "major" {
				t.Fatal("wrong severity or repeated alarm")
			}
			in.Cassetto.Connected = false
			evalWatchdog(w, now+21600, in)
			if w.checks[syncID].Status != "unavailable" || w.checks[syncID].Severity != "" || len(w.alerts) != 1 || w.statusSummary(now+21600).Cassetto != nil {
				t.Fatal("stale alarm after disconnect")
			}
		}
	}
}

func TestSharedRemote(t *testing.T) {
	raw := "[another]\ntype=drive\ntoken=unused\n[cloud]\ntype=drive\ntoken=sample\n[primary-crypt]\ntype=crypt\nremote=cloud:pi-backup\npassword=previous-backup-key"
	remote := backupBase(raw)
	a, err := remote.vaultConfig("phone photos")
	b, err2 := remote.vaultConfig("phone photos")
	if err != nil || err2 != nil || a == b || !validCustom(a, "cassetto-crypt:") || !strings.Contains(a, "remote = primary-base:phone photos\n") || strings.Contains(a, "unused") || strings.Contains(a, "previous-backup-key") || len(cloudSections(a)) != 2 {
		t.Fatal("bad vault isolation")
	}
	for _, path := range []string{"../backup", "/absolute", "x/../y", "x//y", "x\n[evil]", " folder", "x:drive", "PI-backup/photos", "x /y"} {
		if _, err := remote.vaultConfig(path); err == nil {
			t.Fatal("accepted unsafe path", path)
		}
	}
	for _, config := range []string{"", "[primary-base]\ntype=local", "[primary-base]\ntype=drive", raw + "\ncommand=unsafe", raw + "\n[cloud]\ntype=drive"} {
		if backupBase(config).base != nil {
			t.Fatal("unsafe remote available")
		}
	}
}

func TestVerificationAnalysis(t *testing.T) {
	for _, tc := range []struct {
		status           string
		missing, corrupt int64
		want             string
	}{
		{"ok", 0, 0, "succeeded"}, {"ok", 1, 0, "partial"}, {"error", 0, 2, "partial"}, {"error", 0, 0, "failed"},
	} {
		v := verification{Status: tc.status, Checked: new(int64(3)), Bytes: new(int64(100)), Missing: &tc.missing, Corrupt: &tc.corrupt}
		if got, _ := v.analysis(); got != tc.want {
			t.Error(tc, got)
		}
	}
	if got, _ := (verification{Status: "ok"}).analysis(); got != "failed" {
		t.Fatal("incomplete result passed")
	}
}
