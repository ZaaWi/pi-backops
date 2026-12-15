package connectors

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type credentialTransport func(*http.Request) (*http.Response, error)

func (f credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDriveExchange(t *testing.T) {
	id := rand.Text() + ".apps.googleusercontent.com"
	req := Credentials{Mode: "google_drive", Code: rand.Text(), ClientID: id, ClientSecret: rand.Text()}
	verifier := rand.Text() + rand.Text()
	u, err := url.Parse(DriveURL(req.ClientID, verifier))
	if err != nil || u.Scheme != "https" || u.Host != "accounts.google.com" || u.Path != "/o/oauth2/v2/auth" {
		t.Fatal("unexpected authorization URL")
	}
	q := u.Query()
	if q.Get("scope") != "https://www.googleapis.com/auth/drive.file" || q.Get("client_id") != id || q.Get("prompt") != "consent" || q.Get("access_type") != "offline" || q.Get("redirect_uri") != DriveRedirect || q.Has("client_secret") || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatal("bad OAuth parameters")
	}
	access, refresh := rand.Text(), rand.Text()
	client := &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://oauth2.googleapis.com/token" || r.ParseForm() != nil ||
			r.Form.Get("client_id") != id || r.Form.Get("client_secret") == "" || r.Form.Get("client_secret") != req.ClientSecret ||
			r.Form.Get("code_verifier") != verifier || r.Form.Get("code") != req.Code || r.Form.Get("redirect_uri") != DriveRedirect {
			t.Fatal("incorrect token exchange")
		}
		body, _ := json.Marshal(map[string]any{"access_token": access, "refresh_token": refresh, "expires_in": 3600})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	data, remote, err := req.Build(t.Context(), client, verifier)
	conf := string(data["rclone.conf"])
	if err != nil || !ValidCustom(conf, remote) || !strings.Contains(conf, access) || !strings.Contains(conf, refresh) || !strings.Contains(conf, `"expiry":`) || strings.Contains(conf, req.Code) || !strings.Contains(conf, "client_secret = "+req.ClientSecret) || !strings.Contains(conf, "remote = primary-base:backops-restic") {
		t.Fatal("bad Drive configuration")
	}
	client.Transport = credentialTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(refresh))}, nil
	})
	if _, _, err = req.Build(t.Context(), client, verifier); !errors.Is(err, ErrGoogle) || strings.Contains(err.Error(), refresh) {
		t.Fatal("unsafe exchange error")
	}
}

func testS3Request() Credentials {
	return Credentials{Mode: "s3", Bucket: "archive", Endpoint: "https://example.invalid", Region: "auto", AccessKey: rand.Text(), SecretKey: rand.Text(), Reason: "Provision cloud storage", Init: true}
}

func TestCredentialGenerationAndImport(t *testing.T) {
	req := testS3Request()
	data, remote, err := req.Build(t.Context(), nil, "")
	conf := string(data["rclone.conf"])
	if err != nil || remote != PrimaryRemote || !strings.Contains(conf, "type = s3") || !strings.Contains(conf, "remote = primary-base:archive/backops-restic") || len(data["RESTIC_PASSWORD"]) < 32 {
		t.Fatal("invalid s3 configuration")
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(conf, "\n") {
		if strings.HasPrefix(line, "password") {
			_, v, _ := strings.Cut(line, " = ")
			raw, err := base64.RawURLEncoding.DecodeString(v)
			if err != nil || len(raw) < 48 {
				t.Fatal("invalid obscured key")
			}
			RcloneCTR(raw[:16], raw[16:])
			seen[string(raw[16:])] = true
		}
	}
	if len(seen) != 2 {
		t.Fatal("independent crypt keys required")
	}
	imported := Credentials{Mode: "custom_rclone", Config: conf, Remote: "primary-crypt:weekly", Password: rand.Text()}
	saved, path, err := imported.Build(t.Context(), nil, "")
	if err != nil || path != imported.Remote || string(saved["rclone.conf"]) != conf || string(saved["RESTIC_PASSWORD"]) != imported.Password {
		t.Fatal("custom import failed")
	}
	for _, bad := range []string{"", conf + "\npassword_command = unexpected", conf + conf, strings.Replace(conf, "type = s3", "type = local", 1), strings.Replace(conf, "primary-base:", "missing:", 1)} {
		if ValidCustom(bad, PrimaryRemote) {
			t.Fatal("unsafe configuration accepted")
		}
	}
	req.SecretKey += "\n[invalid]"
	if _, _, err = req.Build(t.Context(), nil, ""); err == nil {
		t.Fatal("newline injection accepted")
	}
	req = testS3Request()
	req.Reason += req.SecretKey
	if req.AuditSafe() {
		t.Fatal("credential in audit reason")
	}
}
