package backups

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"labops/internal/k8s"
)

const (
	sourceDir     = "/source"
	stageDir      = "/tmp/backup-stage"
	privateDir    = "/private"
	credentialDir = "/credentials"
)

func Headroom(path string, mb int) error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return err
	}
	if stat.Bavail*uint64(stat.Bsize)>>20 < uint64(mb) {
		return errors.New("disk margin exceeded")
	}
	return nil
}

func (t Task) collect(ctx context.Context, archive func(string) error) error {
	stage := stageDir
	if t.Target.Collector == "sealed_secrets" {
		stage = privateDir + "/keys"
	}
	if err := os.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := Headroom("/tmp", t.Policy.Margin); err != nil {
		return err
	}
	if t.Target.Source.Claim != "" {
		if err := Headroom(sourceDir, t.Policy.Margin); err != nil {
			return err
		}
	}
	var err error
	switch t.Target.Collector {
	case "postgres":
		err = StagePostgres(ctx, sourceDir, stage, time.Now(), t.Policy.Freshness)
	case "sealed_secrets":
		k, e := k8s.New()
		if e != nil {
			return e
		}
		err = ExportKeys(ctx, k, stage)
	case "k3s_state", "sqlite_bundle", "host_bundle":
		err = StageFiles(ctx, sourceDir, stage, t.Target.Source.Paths)
	case "prometheus_tsdb":
		return PrometheusSnapshot(ctx, os.Getenv("PROMETHEUS_URL"), sourceDir, archive)
	default:
		return ErrInvalid
	}
	if err != nil {
		return err
	}
	if err = Headroom("/tmp", t.Policy.Margin); err != nil {
		return err
	}
	return archive(stage)
}

var ErrPostgresDump = errors.New("no recent, valid PostgreSQL daily dump")

func StagePostgres(ctx context.Context, source, stage string, now time.Time, hours int) error {
	// postgres-backup atomically renames gzip-tested files. Ignore .partial files.
	const layout = "cluster-20060102T150405Z.sql.gz"
	entries, err := os.ReadDir(source)
	if err != nil {
		return ErrPostgresDump
	}
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		stamp, err := time.Parse(layout, entry.Name())
		if err != nil || !entry.Type().IsRegular() || stamp.After(now) || now.Sub(stamp).Hours() > float64(hours) {
			continue
		}
		if err = StageFiles(ctx, source, stage, []string{entry.Name()}); err != nil {
			return err
		}
		f, err := os.Open(filepath.Join(stage, entry.Name()))
		if err != nil {
			return err
		}
		defer f.Close()
		z, err := gzip.NewReader(f)
		if err != nil {
			return ErrPostgresDump
		}
		defer z.Close()
		if n, err := io.Copy(io.Discard, z); err != nil || n == 0 {
			return ErrPostgresDump
		}
		return nil
	}
	return ErrPostgresDump
}

func ExportKeys(ctx context.Context, k k8s.Reader, stage string) error {
	var role struct {
		Rules []struct{ Resources, ResourceNames []string }
	}
	if err := k.Get(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/kube-system/roles/backops-sealing-keys", &role); err != nil {
		return err
	}
	const selector = "sealedsecrets.bitnami.com/sealed-secrets-key"
	var items []JobObject
	for _, rule := range role.Rules {
		if len(rule.Resources) != 1 || rule.Resources[0] != "secrets" {
			continue
		}
		for _, name := range rule.ResourceNames {
			if !strings.HasPrefix(name, "sealed-secrets-key") || !k8s.Name.MatchString(name) {
				return errors.New("invalid key allowlist")
			}
			var s struct {
				Metadata struct {
					Name   string
					Labels map[string]string
				}
				Type string
				Data map[string][]byte
			}
			if err := k.Get(ctx, "/api/v1/namespaces/kube-system/secrets/"+name, &s); err != nil {
				return err
			}
			if s.Type != "kubernetes.io/tls" || s.Metadata.Labels[selector] != "active" {
				continue
			}
			if len(s.Data["tls.crt"]) == 0 || len(s.Data["tls.key"]) == 0 {
				return errors.New("incomplete sealing key")
			}
			items = append(items, JobObject{"apiVersion": "v1", "kind": "Secret", "metadata": JobObject{"name": s.Metadata.Name, "namespace": "kube-system", "labels": map[string]string{selector: "active"}}, "type": s.Type, "data": s.Data})
		}
	}
	if len(items) == 0 {
		return errors.New("no active sealing keys")
	}
	raw, err := json.Marshal(JobObject{"apiVersion": "v1", "kind": "List", "items": items})
	if err != nil {
		return err
	}
	return os.WriteFile(stage+"/keys.json", raw, 0600)
}

// Never follow links out of an approved mount or copy a live SQLite journal.
func StageFiles(ctx context.Context, source, dest string, paths []string) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	if len(paths) == 0 {
		paths = []string{"."}
	}
	files := 0
	for _, path := range paths {
		err = fs.WalkDir(root.FS(), path, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() || strings.HasSuffix(name, "-wal") || strings.HasSuffix(name, "-shm") || strings.HasSuffix(name, "-journal") {
				return nil
			}
			if !filepath.IsLocal(name) || strings.ContainsAny(name, "'\r\n") {
				return errors.New("unsafe filename")
			}
			target := filepath.Join(dest, name)
			if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			f, err := root.Open(name)
			if err != nil {
				return err
			}
			defer f.Close()
			header := make([]byte, 16)
			n, err := io.ReadFull(f, header)
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return err
			}
			files++
			ext := strings.ToLower(filepath.Ext(name))
			if string(header) == "SQLite format 3\x00" || ext == ".db" || ext == ".sqlite" || ext == ".sqlite3" {
				// The mount is read-only. SQLite reads the WAL under its online backup lock.
				cmd := exec.CommandContext(ctx, "sqlite3", "-readonly", filepath.Join(source, name), ".timeout 10000", ".backup '"+target+"'")
				return cmd.Run()
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, err = out.Write(header[:n])
			if err == nil {
				_, err = io.Copy(out, f)
			}
			return errors.Join(err, out.Close())
		})
		if err != nil {
			return err
		}
	}
	if files == 0 {
		return errors.New("empty source")
	}
	return nil
}

var snapshotDirName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func PrometheusSnapshot(ctx context.Context, base, dir string, archive func(string) error) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/admin/tsdb/snapshot", nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result struct {
		Status string
		Data   struct{ Name string }
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || result.Status != "success" || !snapshotDirName.MatchString(result.Data.Name) {
		return errors.New("invalid snapshot response")
	}
	path := filepath.Join(dir, result.Data.Name)
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("missing snapshot directory")
	}
	defer func() { err = errors.Join(err, os.RemoveAll(path)) }()
	return archive(path)
}
