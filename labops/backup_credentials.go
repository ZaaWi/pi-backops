package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	remoteTypeLabel = "backops.io/remote-type"
	primaryRemote   = "primary-crypt:"
	driveRedirect   = "http://127.0.0.1:53682/"
	verifierCookie  = "__Host-labops-drive"
)

var (
	clientIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+\.apps\.googleusercontent\.com$`)
	bucketPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	folderPattern   = regexp.MustCompile(`^[\pL\pN_-][\pL\pN ._-]*(/[\pL\pN_-][\pL\pN ._-]*)*$`)
	errGoogle       = errors.New("Google authorization failed. Start sign-in again")
)

type credentialRequest struct {
	Mode         string `json:"mode"`
	Code         string `json:"auth_code"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	Folder       string `json:"folder_name"`
	Endpoint     string `json:"endpoint"`
	Bucket       string `json:"bucket"`
	Region       string `json:"region"`
	AccessKey    string `json:"access_key_id"`
	SecretKey    string `json:"secret_access_key"`
	Prefix       string `json:"folder_prefix"`
	Config       string `json:"rclone_conf"`
	Remote       string `json:"rclone_remote"`
	Password     string `json:"restic_password"`
	Init         bool   `json:"init_repo"`
	Reason       string `json:"reason"`
	Replace      string `json:"replace_checksum"`
}

// Accept either an explicit mode or a single unambiguous provider payload.
func (req *credentialRequest) selectMode() bool {
	drive := req.Mode == "google_drive" || req.Code != "" || req.ClientID != "" || req.ClientSecret != "" || req.Folder != ""
	s3 := req.Endpoint != "" || req.Bucket != "" || req.Region != "" || req.AccessKey != "" || req.SecretKey != "" || req.Prefix != ""
	custom := req.Config != "" || req.Remote != ""
	var mode string
	switch {
	case drive && !s3 && !custom:
		mode = "google_drive"
	case s3 && !drive && !custom:
		mode = "s3"
	case custom && !drive && !s3:
		mode = "custom_rclone"
	default:
		return false
	}
	if req.Mode != "" && req.Mode != mode {
		return false
	}
	req.Mode = mode
	return true
}

func credentialMode(mode string) bool {
	return mode == "google_drive" || mode == "s3" || mode == "custom_rclone"
}

func maskedDigest(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("sha256:%x…", sum[:6])
}

type credentialStatus struct {
	Exists       bool   `json:"exists"`
	HasConfig    bool   `json:"has_rclone_conf"`
	HasPassword  bool   `json:"has_restic_password"`
	ConfigHash   string `json:"rclone_conf_checksum"`
	PasswordHash string `json:"restic_password_checksum"`
	Checksum     string `json:"checksum"`
	RemoteType   string `json:"remote_type"`
}

func statusOf(doc *backupSecret) credentialStatus {
	if doc == nil {
		return credentialStatus{}
	}
	conf, pass := doc.Data["rclone.conf"], doc.Data["RESTIC_PASSWORD"]
	mode := doc.Metadata.Labels[remoteTypeLabel]
	if !credentialMode(mode) {
		mode = "unknown"
	}
	return credentialStatus{Exists: true, HasConfig: len(conf) > 0, HasPassword: len(pass) > 0,
		ConfigHash: maskedDigest(conf), PasswordHash: maskedDigest(pass),
		Checksum: maskedDigest(fmt.Appendf(nil, "%x:%x", sha256.Sum256(conf), sha256.Sum256(pass))), RemoteType: mode}
}

// The rclone obscure format is reversible AES-CTR with a public key and
// random IV. The resulting configuration is still secret material.
func rcloneCTR(iv, data []byte) {
	block, _ := aes.NewCipher([]byte{
		0x9c, 0x93, 0x5b, 0x48, 0x73, 0x0a, 0x55, 0x4d, 0x6b, 0xfd, 0x7c, 0x63, 0xc8, 0x86, 0xa9, 0x2b,
		0xd3, 0x90, 0x19, 0x8e, 0xb8, 0x12, 0x8a, 0xfb, 0xf4, 0xde, 0x16, 0x2b, 0x8b, 0x95, 0xf6, 0x38})
	cipher.NewCTR(block, iv).XORKeyStream(data, data)
}

func cryptPassword() string {
	buf := make([]byte, aes.BlockSize)
	rand.Read(buf)
	buf = append(buf, rand.Text()+rand.Text()...)
	rcloneCTR(buf[:aes.BlockSize], buf[aes.BlockSize:])
	return base64.RawURLEncoding.EncodeToString(buf)
}

func driveURL(clientID, verifier string) string {
	hash := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {clientID}, "redirect_uri": {driveRedirect}, "response_type": {"code"},
		"access_type": {"offline"}, "prompt": {"consent"}, "scope": {"https://www.googleapis.com/auth/drive.file"},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])},
	}
	return "https://accounts.google.com/o/oauth2/v2/auth?" + q.Encode()
}

func (req credentialRequest) validDriveClient() bool {
	return clientIDPattern.MatchString(req.ClientID) && strings.TrimSpace(req.ClientSecret) != ""
}

func (req credentialRequest) driveConfig(ctx context.Context, client *http.Client, verifier string) (string, error) {
	if client == nil || req.Code == "" || len(verifier) < 43 || !req.validDriveClient() {
		return "", errInvalidBackup
	}
	id, secret := req.ClientID, req.ClientSecret
	base := "type = drive\nscope = drive.file\nclient_id = " + id + "\nclient_secret = " + secret + "\n"
	values := url.Values{"grant_type": {"authorization_code"}, "code": {req.Code}, "client_id": {id},
		"client_secret": {secret}, "redirect_uri": {driveRedirect}, "code_verifier": {verifier}}
	post, err := http.NewRequestWithContext(ctx, "POST", "https://oauth2.googleapis.com/token", strings.NewReader(values.Encode()))
	if err != nil {
		return "", errGoogle
	}
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Never forward an authorization code or client secret across redirects.
	exchange := &http.Client{Transport: client.Transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := exchange.Do(post)
	if err != nil {
		return "", errGoogle
	}
	defer resp.Body.Close()
	var token struct {
		Access  string    `json:"access_token"`
		Refresh string    `json:"refresh_token"`
		Expires int       `json:"expires_in,omitempty"`
		Type    string    `json:"token_type"`
		Expiry  time.Time `json:"expiry"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&token) != nil ||
		token.Access == "" || token.Refresh == "" || token.Expires <= 0 || token.Expires > 86400 {
		return "", errGoogle
	}
	token.Expiry = time.Now().UTC().Add(time.Duration(token.Expires) * time.Second)
	token.Expires = 0
	token.Type = "Bearer"
	raw, _ := json.Marshal(token)
	return base + "token = " + string(raw) + "\n", nil
}

func validEndpoint(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		(u.Port() == "" || u.Port() == "443") && (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == ""
}

func cryptSection(name, target string) string {
	return fmt.Sprintf("\n[%s]\ntype = crypt\nremote = %s\npassword = %s\npassword2 = %s\n", name, target, cryptPassword(), cryptPassword())
}

func (req credentialRequest) rcloneConfig(ctx context.Context, client *http.Client, verifier, defaultFolder, cryptName string) (string, string, error) {
	for _, v := range []string{req.Password, req.ClientSecret, req.AccessKey, req.SecretKey, req.Region, req.Endpoint, req.Code} {
		if strings.TrimSpace(v) != v || strings.ContainsAny(v, "\x00\r\n") {
			return "", "", errInvalidBackup
		}
	}
	folder := req.Folder
	if req.Mode == "s3" {
		folder = req.Prefix
	}
	if folder == "" {
		folder = defaultFolder
	}
	if !folderPattern.MatchString(folder) || strings.TrimSpace(folder) != folder {
		return "", "", errInvalidBackup
	}
	var base, config string
	remote := primaryRemote
	switch req.Mode {
	case "google_drive":
		var err error
		base, err = req.driveConfig(ctx, client, verifier)
		if err != nil {
			return "", "", err
		}
	case "s3":
		if !bucketPattern.MatchString(req.Bucket) || strings.Contains(req.Bucket, "..") || req.Region == "" || req.AccessKey == "" || req.SecretKey == "" || !validEndpoint(req.Endpoint) {
			return "", "", errInvalidBackup
		}
		base = fmt.Sprintf("type = s3\nprovider = Other\nenv_auth = false\nendpoint = %s\nregion = %s\naccess_key_id = %s\nsecret_access_key = %s\nno_check_bucket = true\n", req.Endpoint, req.Region, req.AccessKey, req.SecretKey)
		folder = req.Bucket + "/" + folder
	case "custom_rclone":
		if req.Remote != "" {
			remote = req.Remote
		}
		config = req.Config
		if !validCustom(config, remote) {
			return "", "", errInvalidBackup
		}
	default:
		return "", "", errInvalidBackup
	}
	if base != "" {
		config = "[primary-base]\n" + base + cryptSection(cryptName, "primary-base:"+folder)
		remote = cryptName + ":"
	}
	return config, remote, nil
}

func (req credentialRequest) build(ctx context.Context, client *http.Client, verifier string) (map[string][]byte, string, error) {
	config, remote, err := req.rcloneConfig(ctx, client, verifier, "backops-restic", "primary-crypt")
	if err != nil {
		return nil, "", err
	}
	if req.Password == "" {
		req.Password = rand.Text() + rand.Text()
	}
	return map[string][]byte{"rclone.conf": []byte(config), "RESTIC_PASSWORD": []byte(req.Password)}, remote, nil
}

// Restrict imports to self-contained cloud remotes. A worker can read
// mounted sources, so local paths, executable helpers and arbitrary backend
// overrides must never be selectable from the UI.
func validCustom(config, remote string) bool {
	name, _, _ := strings.Cut(remote, ":")
	return remotePath.MatchString(remote) && cloudSections(config)[name] != nil
}

func cloudSections(config string) map[string]map[string]string {
	if strings.ContainsRune(config, 0) {
		return nil
	}
	sections := map[string]map[string]string{}
	var current map[string]string
	for line := range strings.SplitSeq(config, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := line[1 : len(line)-1]
			if !remotePath.MatchString(name+":") || sections[name] != nil {
				return nil
			}
			current = map[string]string{}
			sections[name] = current
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || current == nil || strings.ContainsRune(v, '\r') {
			return nil
		}
		if _, dup := current[k]; dup {
			return nil
		}
		switch k {
		case "type", "remote", "password", "password2", "filename_encryption", "directory_name_encryption", "filename_encoding", "suffix",
			"provider", "access_key_id", "secret_access_key", "region", "location_constraint", "acl", "storage_class", "force_path_style", "no_check_bucket",
			"client_id", "client_secret", "scope", "token", "root_folder_id", "team_drive", "drive_id", "drive_type", "account", "key", "hard_delete", "chunk_size":
		case "endpoint":
			if !validEndpoint(v) {
				return nil
			}
		case "env_auth":
			if v != "false" {
				return nil
			}
		default:
			return nil
		}
		current[k] = v
	}
	for _, section := range sections {
		switch section["type"] {
		case "crypt":
			target, _, ok := strings.Cut(section["remote"], ":")
			if !ok || sections[target] == nil || sections[target]["type"] == "crypt" || section["password"] == "" {
				return nil
			}
		case "b2", "s3", "drive", "onedrive", "dropbox":
		default:
			return nil
		}
	}
	return sections
}

// Reasons are public audit text. Reject credentials pasted into that field.
func (req credentialRequest) auditSafe() bool {
	if !validReason(req.Reason) || len(req.Reason) > 512 || strings.ContainsAny(req.Reason, "\n\r\x00") {
		return false
	}
	for _, v := range []string{req.Password, req.ClientSecret, req.Code, req.AccessKey, req.SecretKey, req.Config} {
		if v != "" && strings.Contains(req.Reason, v) {
			return false
		}
	}
	for line := range strings.SplitSeq(req.Config, "\n") {
		if _, v, ok := strings.Cut(line, "="); ok && len(strings.TrimSpace(v)) >= 4 && strings.Contains(req.Reason, strings.TrimSpace(v)) {
			return false
		}
	}
	return true
}

func (s *server) credentialHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	actor := strings.TrimSpace(r.Header.Get("X-LabOps-User"))
	if actor == "" {
		writeJSONError(w, 401, "operator authentication required")
		return
	}
	if !s.mutations || os.Getenv("LABOPS_MUTATIONS") != "1" {
		writeJSONError(w, 403, "mutations disabled")
		return
	}
	if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
		writeJSONError(w, 403, "HTTPS required")
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		writeJSONError(w, 403, "same origin required")
		return
	}
	var req credentialRequest
	connect := r.URL.Path == "/api/backups/credentials/connect"
	if r.Method == "GET" {
		req.Reason = r.Header.Get("X-Audit-Reason")
		if r.URL.Path == "/api/backups/oauth/google/url" {
			req.ClientID = r.URL.Query().Get("client_id")
			req.Mode = "google_drive"
			req.ClientSecret = r.Header.Get("X-OAuth-Client-Secret")
			if r.URL.Query().Has("client_secret") {
				writeJSONError(w, 400, "invalid client parameters")
				return
			}
		}
	} else if r.Method == "POST" && strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]) == "application/json" {
		if !strictBody(r, &req) || connect && !req.selectMode() || !connect && req != (credentialRequest{Reason: req.Reason}) {
			writeJSONError(w, 400, "invalid credential request")
			return
		}
	} else {
		writeJSONError(w, 400, "expected JSON")
		return
	}
	if req.Mode == "google_drive" && !req.validDriveClient() {
		writeJSONError(w, 400, "Enter a valid Google Desktop Client ID and Client Secret from your own Google Cloud project.")
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if !req.auditSafe() {
		writeJSONError(w, 400, "provide an audit reason of at least 4 characters without credentials")
		return
	}
	k, ok := s.api.(*kubeClient)
	if !ok || s.backups == nil {
		writeJSONError(w, 503, "credential service unavailable")
		return
	}
	ctx := r.Context()
	c, err := s.backups.connect(ctx)
	if err != nil {
		writeJSONError(w, 503, "backup database unavailable")
		return
	}
	defer c.Close(ctx)
	// Commit an intent before any external side effect. Only fixed field names,
	// the authenticated actor and the operator's reason enter the audit row.
	_, err = c.Exec(ctx, `INSERT INTO audit_log(actor,scope,field,after_val,reason) VALUES($1,'backups',$2,'{"requested":true}'::jsonb,$3)`, actor, r.URL.Path, req.Reason)
	if err != nil {
		writeJSONError(w, 503, "audit unavailable")
		return
	}
	if r.URL.Path == "/api/backups/oauth/google/url" {
		verifier := rand.Text() + rand.Text()
		http.SetCookie(w, &http.Cookie{Name: verifierCookie, Value: verifier, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: 600})
		writeJSON(w, 200, map[string]string{"url": driveURL(req.ClientID, verifier)})
		return
	}
	if r.Method == "GET" {
		doc, err := k.backupCredentials(ctx)
		if err != nil {
			writeJSONError(w, 503, "credential status unavailable")
			return
		}
		writeJSON(w, 200, statusOf(doc))
		return
	}
	var verifier string
	if req.Mode == "google_drive" {
		if cookie, e := r.Cookie(verifierCookie); e == nil {
			verifier = cookie.Value
		}
	}
	result, err := req.save(ctx, c, k, s.http, verifier)
	if verifier != "" && (err == nil || errors.Is(err, errGoogle)) {
		http.SetCookie(w, &http.Cookie{Name: verifierCookie, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	}
	switch {
	case errors.Is(err, errBackupBusy):
		writeJSONError(w, 409, errBackupBusy.Error())
	case errors.Is(err, errInvalidBackup):
		writeJSONError(w, 400, "invalid credentials, remote or repository selection")
	case errors.Is(err, errGoogle):
		writeJSONError(w, 400, errGoogle.Error())
	case errors.Is(err, errCredentialConflict):
		writeJSONError(w, 409, errCredentialConflict.Error())
	case err != nil:
		writeJSONError(w, 503, "credential operation failed")
	default:
		writeJSON(w, 200, result)
	}
}

var errCredentialConflict = errors.New("credentials changed or missing. Refresh status and review before continuing")

func (req credentialRequest) save(ctx context.Context, c *pgx.Conn, k *kubeClient, client *http.Client, verifier string) (map[string]any, error) {
	tx, err := c.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = backupLock(ctx, tx); err != nil {
		return nil, err
	}
	doc, err := k.backupCredentials(ctx)
	if err != nil {
		return nil, err
	}
	status := statusOf(doc)
	policy, err := loadSettings(ctx, tx)
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	var data map[string][]byte
	var remote, rv string
	if req.Mode != "" {
		if req.Replace != status.Checksum {
			return nil, errCredentialConflict
		}
		if doc != nil {
			rv = doc.Metadata.ResourceVersion
		}
		data, remote, err = req.build(ctx, client, verifier)
		if err != nil {
			return nil, err
		}
		// Do not redirect an existing snapshot catalog to a different remote.
		tag, err := tx.Exec(ctx, `UPDATE backup_remotes SET rclone_remote=$2,oauth_client_id=$3,last_tested_at=NULL,last_test_status=NULL
 WHERE name=$1 AND enabled AND (rclone_remote=$2 OR NOT EXISTS(SELECT FROM backup_runs WHERE remote_name=$1 AND status IN ('partial','succeeded','paused_delta')))
 AND NOT EXISTS(SELECT FROM backup_remotes WHERE name<>$1 AND rclone_remote=$2)`, policy.Remote, remote, req.ClientID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() != 1 {
			return nil, errInvalidBackup
		}
	} else if !status.HasPassword || !status.HasConfig {
		return nil, errCredentialConflict
	}
	if req.Init || req.Mode == "" {
		if _, err = tx.Exec(ctx, "INSERT INTO backup_tasks(job_name,probe,init_repo) VALUES($1,$2,true)", "probe-"+strings.ToLower(rand.Text()), policy.Remote); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, "UPDATE backup_remotes SET last_test_status='queued',last_tested_at=NULL WHERE name=$1", policy.Remote); err != nil {
			return nil, err
		}
		result["queued"] = true
	}
	if data != nil {
		if err = k.CreateOrUpdateSecret(ctx, req.Mode, rv, data["rclone.conf"], data["RESTIC_PASSWORD"]); err != nil {
			return nil, err
		}
		result["connected"] = true
		result["checksum"] = statusOf(&backupSecret{Data: data}).Checksum
		result["recovery_bundle"] = fmt.Sprintf("RESTIC_REPOSITORY=rclone:%s\nRESTIC_PASSWORD=%s\n\n--- rclone.conf ---\n%s", remote, data["RESTIC_PASSWORD"], data["rclone.conf"])
	}
	// An external Secret write cannot be rolled back by PostgreSQL. Preserve
	// the only recovery response even if the probe transaction fails to commit.
	if err = tx.Commit(ctx); err != nil {
		if data == nil {
			return nil, err
		}
		result["queued"] = false
		result["warning"] = "Credentials saved. Check the active remote and retry the repository test."
	}
	return result, nil
}
