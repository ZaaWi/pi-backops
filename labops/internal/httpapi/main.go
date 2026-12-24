// LabOps serves the control-plane UI and API behind authenticated ingress.
// It collects cluster and device telemetry, evaluates Watchdog alarms, and
// supports audited operator changes when mutations are enabled.
package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	assets "labops"
	"labops/internal/cassetto"
	"labops/internal/compute"
	"labops/internal/dataops"
	"labops/internal/db"
	"labops/internal/k8s"
	alarm "labops/internal/watchdog"
)

const (
	cacheTTL = 5 * time.Second
	// uiVersion is reported as X-LabOps-Build on every response so a browser
	// can never silently pin an old UI shell (no-cache forces revalidation).
	uiVersion = "2026-12-backups"
)

func watchdogNamespaces() []string {
	var namespaces []string
	for part := range strings.SplitSeq(os.Getenv("WATCHDOG_NAMESPACES"), ",") {
		if namespace := strings.TrimSpace(part); alarm.NamespaceRE.MatchString(namespace) {
			namespaces = append(namespaces, namespace)
		}
	}
	return namespaces
}

func integrationsNamespace() string { return os.Getenv("INTEGRATIONS_NAMESPACE") }
func databaseNamespace() string     { return os.Getenv("DATABASE_NAMESPACE") }

type server struct {
	root              context.Context
	background        sync.WaitGroup
	cassetto          *cassetto.Client
	dataops           *dataops.Client
	dataopsStore      dataops.Store
	dataopsMutations  bool
	cassettoMu        sync.Mutex
	verifying         atomic.Bool
	backups           *db.Store
	api               k8s.Reader
	logs              *k8s.Client
	writer            k8s.Writer
	st                db.RuntimeStore
	watchdog          *watchdog
	watchdogControlMu sync.Mutex
	reg               *registry
	mutations         bool
	mu                sync.Mutex
	cached            overview
	cacheAt           time.Time
	http              *http.Client
	signalURL         string
}

func newServer(api *k8s.Client, runtime *db.Store, mutations bool) *server {

	server := &server{
		api: api, logs: api, writer: api, mutations: mutations, backups: runtime, st: runtime, reg: newRegistry(),
		http:      &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		signalURL: strings.TrimRight(os.Getenv("SIGNAL_API_URL"), "/"),
	}
	server.watchdog = newWatchdog(api, runtime.Redis, os.Getenv("IOT_API_URL"))
	server.cassetto = cassetto.New()
	server.watchdog.cassetto = server.cassetto
	server.watchdog.backups = runtime
	server.watchdog.initializing = true
	return server
}

func (s *server) collect(ctx context.Context) overview {
	s.mu.Lock()
	if time.Since(s.cacheAt) < cacheTTL && !s.cacheAt.IsZero() {
		cached := s.cached
		s.mu.Unlock()
		return cached
	}
	s.mu.Unlock()

	o := overview{GeneratedAt: time.Now().UTC(), ReadOnly: !s.mutations,
		Nodes: []compute.NodeSummary{}, Workloads: []compute.WorkloadSummary{},
		Pods: []compute.PodSummary{}, Services: []compute.ServiceSummary{}, Automations: []compute.AutomationSummary{},
		Runtime: []compute.RuntimeSummary{}, Warnings: []compute.WarningSummary{}}
	var nodes k8s.NodeList
	if err := s.api.Get(ctx, "/api/v1/nodes", &nodes); err != nil {
		o.Warnings = append(o.Warnings, compute.WarningSummary{Namespace: "cluster", Message: "nodes: " + safeError(err)})
	} else {
		for _, n := range nodes.Items {
			ready := false
			for _, condition := range n.Status.Conditions {
				if condition.Type == "Ready" {
					ready = condition.Status == "True"
				}
			}
			o.Nodes = append(o.Nodes, compute.NodeSummary{Name: n.Metadata.Name, Ready: ready, Version: n.Status.NodeInfo.KubeletVersion, Arch: n.Status.NodeInfo.Architecture, OS: n.Status.NodeInfo.OperatingSystem, Capacity: n.Status.Capacity})
		}
	}

	for _, namespace := range watchdogNamespaces() {
		compute.Collect(ctx, s.api, &o, namespace)
		if slices.Contains(podLogNamespaces, namespace) {
			compute.CollectDiagnostics(ctx, s.api, &o, namespace)
		}
	}
	compute.ConfigSummary(ctx, s.api, &o, integrationsNamespace(), "signal-bot-config")
	sort.Slice(o.Nodes, func(i, j int) bool { return o.Nodes[i].Name < o.Nodes[j].Name })
	sort.Slice(o.Workloads, func(i, j int) bool {
		return o.Workloads[i].Namespace+o.Workloads[i].Name < o.Workloads[j].Namespace+o.Workloads[j].Name
	})
	sort.Slice(o.Services, func(i, j int) bool {
		return o.Services[i].Namespace+o.Services[i].Name < o.Services[j].Namespace+o.Services[j].Name
	})
	sort.Slice(o.Automations, func(i, j int) bool {
		return o.Automations[i].Namespace+o.Automations[i].Name < o.Automations[j].Namespace+o.Automations[j].Name
	})

	s.mu.Lock()
	s.cached, s.cacheAt = o, time.Now()
	s.mu.Unlock()
	return o
}

func safeError(err error) string {
	if err == nil {
		return "verification mismatch"
	}
	message := err.Error()
	if len(message) > 240 {
		message = message[:240] + "…"
	}
	return message
}

func (s *server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `{"status":"ok","read_only":%t,"mutations":%t}`, !s.mutations, s.mutations)
}

func (s *server) overview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "read-only endpoint")
		return
	}
	o := s.collect(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(o)
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	s.domains(mux)
	mux.HandleFunc("GET "+dataopsPath, s.dataopsStatus)
	mux.HandleFunc("PUT "+dataopsPath, s.dataopsUpdate)
	mux.HandleFunc("POST "+dataopsPath+"/run", s.dataopsRun)
	backupRoutes(mux, s)
	mux.HandleFunc("GET /api/jobs", s.jobsHandler)
	mux.HandleFunc("GET /api/jobs/{id}", s.jobDetails)
	mux.HandleFunc("POST /api/jobs/{id}/cancel", s.cancelJobHandler)
	for _, route := range []string{"GET /api/cassetto/status", "POST /api/cassetto/connect", "PUT /api/cassetto/policy", "POST /api/cassetto/actions", "POST /api/cassetto/verify"} {
		mux.HandleFunc(route, s.cassettoHandler)
	}
	mux.HandleFunc("/healthz", s.healthz)
	mux.HandleFunc("/readyz", s.healthz)
	mux.HandleFunc("/api/overview", s.overview)
	mux.HandleFunc("GET "+podLogsPath, s.podLogs)
	mux.HandleFunc("/api/status/summary", s.statusSummaryHandler)
	mux.HandleFunc("/api/watchdog", s.watchdogHandler)
	mux.HandleFunc("/api/watchdog/policy", s.watchdogHandler)
	mux.HandleFunc("/api/alerts/test", s.alertsTestHandler)
	mux.HandleFunc("/api/alerts", s.alertsHandler)
	mux.HandleFunc("/api/alerts/mute", s.alertsMuteHandler)
	mux.HandleFunc("/api/control", s.controlCatalogHandler)
	mux.HandleFunc("/api/control/audit", s.controlAuditHandler)
	mux.HandleFunc("/api/control/cudy-cycles", s.cudyCyclesHandler)
	mux.HandleFunc("/api/control/{scope}", s.controlScopeHandler)
	mux.HandleFunc("/api/signal/senders", s.signalSendersHandler)
	mux.HandleFunc("/api/signal/senders/{id}", s.signalSenderHandler)
	mux.HandleFunc("/api/signal/account", s.signalAccountHandler)
	mux.HandleFunc("/api/signal/account/link", s.signalAccountLinkHandler)
	mux.HandleFunc("/api/signal/account/activate", s.signalAccountActivateHandler)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hostPath := strings.TrimPrefix(r.URL.Path, "/")
		if hostPath == "" {
			hostPath = "index.html"
		}
		if hostPath != "index.html" && !strings.HasPrefix(hostPath, "assets/") {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		data, err := assets.UI.ReadFile("ui/dist/" + hostPath)
		if err != nil {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		switch {
		case strings.HasSuffix(hostPath, ".js"):
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case strings.HasSuffix(hostPath, ".css"):
			w.Header().Set("Content-Type", "text/css")
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			// The shell must never be pinned stale: hashed assets force a new
			// bundle on every deploy, and no-cache lets revalidation pick it up.
			w.Header().Set("Cache-Control", "no-cache")
		}
		_, _ = w.Write(data)
	})
	return withBuildHeader(http.MaxBytesHandler(mux, 1<<20))
}

func withBuildHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-LabOps-Build", uiVersion)
		next.ServeHTTP(w, r)
	})
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// env returns the environment variable value or the default.

type overview = compute.Overview
