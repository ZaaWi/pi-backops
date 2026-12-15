package jobs

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"labops/internal/k8s"
)

func TestCancellationPreconditions(t *testing.T) {
	for _, owned := range []bool{false, true} {
		deleted := atomic.Bool{}
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != BackupJobsPath+"/task" {
				t.Error("unexpected path")
			}
			if r.Method == "GET" {
				if owned {
					io.WriteString(w, `{"metadata":{"uid":"one","labels":{"app.kubernetes.io/name":"backup-worker","app.kubernetes.io/part-of":"backops"}}}`)
				} else {
					io.WriteString(w, `{"metadata":{"uid":"two"}}`)
				}
				return
			}
			raw, _ := io.ReadAll(r.Body)
			if r.Method != "DELETE" || !strings.Contains(string(raw), `"uid":"one"`) {
				t.Error("deletion not UID guarded")
			}
			deleted.Store(true)
		}))
		defer api.Close()
		err := DeleteWorker(t.Context(), &k8s.Client{HTTP: api.Client(), BaseURL: api.URL}, "task")
		if (err == nil) != owned || deleted.Load() != owned {
			t.Fatal("ownership guard")
		}
	}
}
