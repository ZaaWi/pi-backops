package connectors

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
	"regexp"
	"strings"
	"time"

	"labops/internal/audit"
	"labops/internal/backups"
	"labops/internal/k8s"
)

const (
	RemoteTypeLabel = "backops.io/remote-type"
	PrimaryRemote   = "primary-crypt:"
	DriveRedirect   = "http://127.0.0.1:53682/"
	VerifierCookie  = "__Host-labops-drive"
)

var (
	clientIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+\.apps\.googleusercontent\.com$`)
	bucketPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	FolderPattern   = regexp.MustCompile(`^[\pL\pN_-][\pL\pN ._-]*(/[\pL\pN_-][\pL\pN ._-]*)*$`)
	ErrGoogle       = errors.New("Google authorization failed. Start sign-in again")
)

type Credentials struct {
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
func (req *Credentials) SelectMode() bool {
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

func CredentialMode(mode string) bool {
	return mode == "google_drive" || mode == "s3" || mode == "custom_rclone"
}

func MaskedDigest(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("sha256:%x…", sum[:6])
}

type CredentialStatus struct {
	Exists       bool   `json:"exists"`
	HasConfig    bool   `json:"has_rclone_conf"`
	HasPassword  bool   `json:"has_restic_password"`
	ConfigHash   string `json:"rclone_conf_checksum"`
	PasswordHash string `json:"restic_password_checksum"`
	Checksum     string `json:"checksum"`
	RemoteType   string `json:"remote_type"`
}

func StatusOf(doc *k8s.BackupSecret) CredentialStatus {
	if doc == nil {
		return CredentialStatus{}
	}
	conf, pass := doc.Data["rclone.conf"], doc.Data["RESTIC_PASSWORD"]
	mode := doc.Metadata.Labels[RemoteTypeLabel]
	if !CredentialMode(mode) {
		mode = "unknown"
	}
	return CredentialStatus{Exists: true, HasConfig: len(conf) > 0, HasPassword: len(pass) > 0,
		ConfigHash: MaskedDigest(conf), PasswordHash: MaskedDigest(pass),
		Checksum: MaskedDigest(fmt.Appendf(nil, "%x:%x", sha256.Sum256(conf), sha256.Sum256(pass))), RemoteType: mode}
}

// The rclone obscure format is reversible AES-CTR with a public key and
// random IV. The resulting configuration is still secret material.
func RcloneCTR(iv, data []byte) {
	block, _ := aes.NewCipher([]byte{
		0x9c, 0x93, 0x5b, 0x48, 0x73, 0x0a, 0x55, 0x4d, 0x6b, 0xfd, 0x7c, 0x63, 0xc8, 0x86, 0xa9, 0x2b,
		0xd3, 0x90, 0x19, 0x8e, 0xb8, 0x12, 0x8a, 0xfb, 0xf4, 0xde, 0x16, 0x2b, 0x8b, 0x95, 0xf6, 0x38})
	cipher.NewCTR(block, iv).XORKeyStream(data, data)
}

func CryptPassword() string {
	buf := make([]byte, aes.BlockSize)
	rand.Read(buf)
	buf = append(buf, rand.Text()+rand.Text()...)
	RcloneCTR(buf[:aes.BlockSize], buf[aes.BlockSize:])
	return base64.RawURLEncoding.EncodeToString(buf)
}

func DriveURL(clientID, verifier string) string {
	hash := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {clientID}, "redirect_uri": {DriveRedirect}, "response_type": {"code"},
		"access_type": {"offline"}, "prompt": {"consent"}, "scope": {"https://www.googleapis.com/auth/drive.file"},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])},
	}
	return "https://accounts.google.com/o/oauth2/v2/auth?" + q.Encode()
}

func (req Credentials) ValidDriveClient() bool {
	return clientIDPattern.MatchString(req.ClientID) && req.ClientSecret != "" &&
		strings.TrimSpace(req.ClientSecret) == req.ClientSecret && !strings.ContainsAny(req.ClientSecret, "\x00\r\n")
}

func (req Credentials) DriveConfig(ctx context.Context, client *http.Client, verifier string) (string, error) {
	if client == nil || req.Code == "" || len(verifier) < 43 || !req.ValidDriveClient() {
		return "", backups.ErrInvalid
	}
	id, secret := req.ClientID, req.ClientSecret
	base := "type = drive\nscope = drive.file\nclient_id = " + id + "\nclient_secret = " + secret + "\n"
	values := url.Values{"grant_type": {"authorization_code"}, "code": {req.Code}, "client_id": {id},
		"client_secret": {secret}, "redirect_uri": {DriveRedirect}, "code_verifier": {verifier}}
	post, err := http.NewRequestWithContext(ctx, "POST", "https://oauth2.googleapis.com/token", strings.NewReader(values.Encode()))
	if err != nil {
		return "", ErrGoogle
	}
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Never forward an authorization code or client secret across redirects.
	exchange := &http.Client{Transport: client.Transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := exchange.Do(post)
	if err != nil {
		return "", ErrGoogle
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
		return "", ErrGoogle
	}
	token.Expiry = time.Now().UTC().Add(time.Duration(token.Expires) * time.Second)
	token.Expires = 0
	token.Type = "Bearer"
	raw, _ := json.Marshal(token)
	return base + "token = " + string(raw) + "\n", nil
}

func ValidEndpoint(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		(u.Port() == "" || u.Port() == "443") && (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == ""
}

func CryptSection(name, target string) string {
	return fmt.Sprintf("\n[%s]\ntype = crypt\nremote = %s\npassword = %s\npassword2 = %s\n", name, target, CryptPassword(), CryptPassword())
}

func (req Credentials) RcloneConfig(ctx context.Context, client *http.Client, verifier, defaultFolder, cryptName string) (string, string, error) {
	for _, v := range []string{req.Password, req.ClientSecret, req.AccessKey, req.SecretKey, req.Region, req.Endpoint, req.Code} {
		if strings.TrimSpace(v) != v || strings.ContainsAny(v, "\x00\r\n") {
			return "", "", backups.ErrInvalid
		}
	}
	folder := req.Folder
	if req.Mode == "s3" {
		folder = req.Prefix
	}
	if folder == "" {
		folder = defaultFolder
	}
	if !FolderPattern.MatchString(folder) || strings.TrimSpace(folder) != folder {
		return "", "", backups.ErrInvalid
	}
	var base, config string
	remote := PrimaryRemote
	switch req.Mode {
	case "google_drive":
		var err error
		base, err = req.DriveConfig(ctx, client, verifier)
		if err != nil {
			return "", "", err
		}
	case "s3":
		if !bucketPattern.MatchString(req.Bucket) || strings.Contains(req.Bucket, "..") || req.Region == "" || req.AccessKey == "" || req.SecretKey == "" || !ValidEndpoint(req.Endpoint) {
			return "", "", backups.ErrInvalid
		}
		base = fmt.Sprintf("type = s3\nprovider = Other\nenv_auth = false\nendpoint = %s\nregion = %s\naccess_key_id = %s\nsecret_access_key = %s\nno_check_bucket = true\n", req.Endpoint, req.Region, req.AccessKey, req.SecretKey)
		folder = req.Bucket + "/" + folder
	case "custom_rclone":
		if req.Remote != "" {
			remote = req.Remote
		}
		config = req.Config
		if !ValidCustom(config, remote) {
			return "", "", backups.ErrInvalid
		}
	default:
		return "", "", backups.ErrInvalid
	}
	if base != "" {
		config = "[primary-base]\n" + base + CryptSection(cryptName, "primary-base:"+folder)
		remote = cryptName + ":"
	}
	return config, remote, nil
}

func (req Credentials) Build(ctx context.Context, client *http.Client, verifier string) (map[string][]byte, string, error) {
	if IsVaultPath(req.Folder) || IsVaultPath(req.Prefix) {
		return nil, "", backups.ErrInvalid
	}
	if req.Mode == "custom_rclone" {
		remote := req.Remote
		if remote == "" {
			remote = PrimaryRemote
		}
		if !validBackupDestination(req.Config, remote) {
			return nil, "", backups.ErrInvalid
		}
	}
	config, remote, err := req.RcloneConfig(ctx, client, verifier, "backops-restic", "primary-crypt")
	if err != nil {
		return nil, "", err
	}
	if req.Password == "" {
		req.Password = rand.Text() + rand.Text()
	}
	return map[string][]byte{"rclone.conf": []byte(config), "RESTIC_PASSWORD": []byte(req.Password)}, remote, nil
}

func IsVaultPath(path string) bool {
	for part := range strings.SplitSeq(path, "/") {
		if strings.EqualFold(strings.TrimSpace(part), VaultFolder) {
			return true
		}
	}
	return false
}

func validBackupDestination(config, remote string) bool {
	name, path, _ := strings.Cut(remote, ":")
	section := CloudSections(config)[name]
	_, target, _ := strings.Cut(section["remote"], ":")
	return backups.RemotePath.MatchString(remote) && section != nil && !IsVaultPath(path) && !IsVaultPath(target)
}

func (req Credentials) RefreshDrive(ctx context.Context, client *http.Client, verifier string, doc *k8s.BackupSecret, remote string) (map[string][]byte, error) {
	config, password := string(doc.Data["rclone.conf"]), doc.Data["RESTIC_PASSWORD"]
	sections := CloudSections(config)
	base, crypt := sections["primary-base"], sections["primary-crypt"]
	name, _, _ := strings.Cut(remote, ":")
	target, folder, _ := strings.Cut(crypt["remote"], ":")
	if name != "primary-crypt" || target != "primary-base" || base["type"] != "drive" ||
		crypt["type"] != "crypt" || len(password) == 0 ||
		!validBackupDestination(config, remote) || req.Folder != "" && req.Folder != folder ||
		req.Password != "" && req.Password != string(password) {
		return nil, backups.ErrInvalid
	}
	drive, err := req.DriveConfig(ctx, client, verifier)
	if err != nil {
		return nil, err
	}
	updates := CloudSections("[primary-base]\n" + drive)["primary-base"]
	if updates == nil {
		return nil, backups.ErrInvalid
	}
	values := map[string]string{"client_id": updates["client_id"], "client_secret": updates["client_secret"], "token": updates["token"]}
	lines := strings.Split(config, "\n")
	inBase := false
	for i, line := range lines {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
			inBase = text == "[primary-base]"
		}
		key, _, assignment := strings.Cut(text, "=")
		if key = strings.TrimSpace(key); inBase && assignment {
			if value, ok := values[key]; ok {
				lines[i] = key + " = " + value
				delete(values, key)
			}
		}
	}
	if len(values) != 0 {
		return nil, backups.ErrInvalid
	}
	return map[string][]byte{"rclone.conf": []byte(strings.Join(lines, "\n")), "RESTIC_PASSWORD": password}, nil
}

// Restrict imports to self-contained cloud remotes. A worker can read
// mounted sources, so local paths, executable helpers and arbitrary backend
// overrides must never be selectable from the UI.
func ValidCustom(config, remote string) bool {
	name, _, _ := strings.Cut(remote, ":")
	return backups.RemotePath.MatchString(remote) && CloudSections(config)[name] != nil
}

func CloudSections(config string) map[string]map[string]string {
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
			if !backups.RemotePath.MatchString(name+":") || sections[name] != nil {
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
			if !ValidEndpoint(v) {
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
func (req Credentials) AuditSafe() bool {
	if !audit.ValidReason(req.Reason) || len(req.Reason) > 512 || strings.ContainsAny(req.Reason, "\n\r\x00") {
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

func (req Credentials) VaultConfig(ctx context.Context, client *http.Client, verifier string) (string, error) {
	if !req.SelectMode() || req.Password != "" || req.Init || req.Replace != "" || req.Reason != "" {
		return "", backups.ErrInvalid
	}
	config, remote, err := req.RcloneConfig(ctx, client, verifier, VaultFolder, "cassetto-crypt")
	if err != nil {
		return "", err
	}
	if req.Mode == "custom_rclone" {
		if req.Remote == "" || strings.Contains(strings.ToLower(config), "[cassetto-crypt]") {
			return "", backups.ErrInvalid
		}
		if strings.HasSuffix(remote, ":") {
			remote += VaultFolder
		}
		config += CryptSection("cassetto-crypt", remote)
		if !ValidCustom(config, "cassetto-crypt:") {
			return "", backups.ErrInvalid
		}
	}
	return config, nil
}

const VaultFolder = "dimora-cassetto"
