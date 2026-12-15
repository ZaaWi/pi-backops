// LabOps serves the control-plane UI and API behind authenticated ingress.
// It collects cluster and device telemetry, evaluates Watchdog alarms, and
// supports audited operator changes when mutations are enabled.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	serviceAccountToken = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	serviceAccountCA    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	kubernetesURL       = "https://kubernetes.default.svc"
	cacheTTL            = 5 * time.Second
	// uiVersion is reported as X-LabOps-Build on every response so a browser
	// can never silently pin an old UI shell (no-cache forces revalidation).
	uiVersion = "2026-12-backups"
)

//go:embed ui/dist/index.html ui/dist/assets/*
var staticFiles embed.FS

func watchdogNamespaces() []string {
	var namespaces []string
	for part := range strings.SplitSeq(os.Getenv("WATCHDOG_NAMESPACES"), ",") {
		if namespace := strings.TrimSpace(part); namespaceRE.MatchString(namespace) {
			namespaces = append(namespaces, namespace)
		}
	}
	return namespaces
}

func gatewayNamespace() string      { return env("GATEWAY_NAMESPACE", "gateway") }
func integrationsNamespace() string { return env("INTEGRATIONS_NAMESPACE", "integrations") }
func opencodeNamespace() string     { return env("OPENCODE_NAMESPACE", "opencode") }
func databaseNamespace() string     { return env("DATABASE_NAMESPACE", "database") }

type kubeReader interface {
	Get(context.Context, string, any) error
}

type kubeClient struct {
	baseURL string
	token   string
	client  *http.Client
}

func newKubeClient() (*kubeClient, error) {
	tokenBytes, err := os.ReadFile(serviceAccountToken)
	if err != nil {
		return nil, fmt.Errorf("read service-account token: %w", err)
	}
	caBytes, err := os.ReadFile(serviceAccountCA)
	if err != nil {
		return nil, fmt.Errorf("read service-account CA: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(caBytes) {
		return nil, errors.New("append service-account CA: no certificate found")
	}
	return &kubeClient{
		baseURL: kubernetesURL,
		token:   strings.TrimSpace(string(tokenBytes)),
		client: &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		}, Timeout: 8 * time.Second},
	}, nil
}

func (k *kubeClient) Get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+k.token)
	resp, err := k.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("kubernetes GET %s: status=%d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("decode kubernetes GET %s: %w", path, err)
	}
	return nil
}

type metadata struct {
	Name            string `json:"name"`
	Namespace       string `json:"namespace"`
	ResourceVersion string `json:"resourceVersion"`
}

type nodeList struct {
	Items []struct {
		Metadata metadata `json:"metadata"`
		Status   struct {
			NodeInfo struct {
				KubeletVersion  string `json:"kubeletVersion"`
				Architecture    string `json:"architecture"`
				OperatingSystem string `json:"operatingSystem"`
			} `json:"nodeInfo"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			Capacity map[string]string `json:"capacity"`
		} `json:"status"`
	} `json:"items"`
}

type containerSpec struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

type deploymentList struct {
	Items []struct {
		Metadata metadata `json:"metadata"`
		Spec     struct {
			Replicas *int `json:"replicas"`
			Template struct {
				Spec struct {
					Containers []containerSpec `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			Replicas          int `json:"replicas"`
			UpdatedReplicas   int `json:"updatedReplicas"`
			AvailableReplicas int `json:"availableReplicas"`
			ReadyReplicas     int `json:"readyReplicas"`
		} `json:"status"`
	} `json:"items"`
}

type podList struct {
	Items []struct {
		Metadata metadata `json:"metadata"`
		Status   struct {
			Phase             string `json:"phase"`
			ContainerStatuses []struct {
				Ready        bool `json:"ready"`
				RestartCount int  `json:"restartCount"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

type serviceList struct {
	Items []struct {
		Metadata metadata `json:"metadata"`
		Spec     struct {
			Type      string `json:"type"`
			ClusterIP string `json:"clusterIP"`
			Ports     []struct {
				Name       string `json:"name"`
				Port       int    `json:"port"`
				TargetPort any    `json:"targetPort"`
			} `json:"ports"`
		} `json:"spec"`
	} `json:"items"`
}

type cronJobList struct {
	Items []struct {
		Metadata metadata `json:"metadata"`
		Spec     struct {
			Schedule string `json:"schedule"`
			Suspend  *bool  `json:"suspend"`
		} `json:"spec"`
		Status struct {
			Active           []any  `json:"active"`
			LastScheduleTime string `json:"lastScheduleTime"`
		} `json:"status"`
	} `json:"items"`
}

type configMap struct {
	Metadata metadata          `json:"metadata"`
	Data     map[string]string `json:"data"`
}

type nodeSummary struct {
	Name     string            `json:"name"`
	Ready    bool              `json:"ready"`
	Version  string            `json:"version"`
	Arch     string            `json:"arch"`
	OS       string            `json:"os"`
	Capacity map[string]string `json:"capacity"`
}

type workloadSummary struct {
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Desired   int      `json:"desired"`
	Ready     int      `json:"ready"`
	Available int      `json:"available"`
	Updated   int      `json:"updated"`
	Images    []string `json:"images"`
}

type serviceSummary struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	ClusterIP string `json:"clusterIP"`
	Ports     []int  `json:"ports"`
}

type automationSummary struct {
	Namespace        string `json:"namespace"`
	Name             string `json:"name"`
	Schedule         string `json:"schedule"`
	Suspended        bool   `json:"suspended"`
	Active           int    `json:"active"`
	LastScheduleTime string `json:"lastScheduleTime,omitempty"`
}

type runtimeSummary struct {
	Namespace       string   `json:"namespace"`
	Name            string   `json:"name"`
	ResourceVersion string   `json:"resourceVersion"`
	Fields          []string `json:"fields"`
}

type warningSummary struct {
	Namespace string `json:"namespace"`
	Message   string `json:"message"`
}

type overview struct {
	GeneratedAt time.Time           `json:"generatedAt"`
	ReadOnly    bool                `json:"readOnly"`
	Nodes       []nodeSummary       `json:"nodes"`
	Workloads   []workloadSummary   `json:"workloads"`
	Services    []serviceSummary    `json:"services"`
	Automations []automationSummary `json:"automations"`
	Runtime     []runtimeSummary    `json:"runtime"`
	Warnings    []warningSummary    `json:"warnings"`
}

type server struct {
	cassetto          *cassettoClient
	cassettoMu        sync.Mutex
	verifying         atomic.Bool
	backups           *store
	api               kubeReader
	writer            kubeWriter
	st                runtimeStore
	watchdog          *watchdog
	watchdogControlMu sync.Mutex
	reg               *registry
	mutations         bool
	mu                sync.Mutex
	cached            overview
	cacheAt           time.Time
	http              *http.Client
	signalURL         string
	liteLLMURL        string
}

func (s *server) operator() string {
	return env("LABOPS_OPERATOR", "operator")
}

func initControl(api kubeReader) (*server, error) {
	kube, ok := api.(*kubeClient)
	runtime := newStore()
	server := &server{
		api: api, backups: runtime, st: runtime, reg: newRegistry(),
		http:       &http.Client{Timeout: 20 * time.Second},
		signalURL:  strings.TrimRight(env("SIGNAL_API_URL", "http://signal-api:8080"), "/"),
		liteLLMURL: strings.TrimRight(env("LITELLM_URL", defaultLiteLLMURL), "/"),
	}
	if ok {
		// Reads remain available in read-only mode; every mutation is still
		// rejected by writeScope unless the explicit feature flag is enabled.
		server.writer = kube
		server.mutations = envBool("LABOPS_MUTATIONS")
	}
	server.watchdog = newWatchdog(api, runtime.rdb, env("IOT_API_URL", "http://api-server:8080"))
	server.cassetto = newCassettoClient()
	server.watchdog.cassetto = server.cassetto
	server.watchdog.backups = runtime
	server.watchdog.initializing = true
	return server, nil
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
		Nodes: []nodeSummary{}, Workloads: []workloadSummary{},
		Services: []serviceSummary{}, Automations: []automationSummary{},
		Runtime: []runtimeSummary{}, Warnings: []warningSummary{}}
	var nodes nodeList
	if err := s.api.Get(ctx, "/api/v1/nodes", &nodes); err != nil {
		o.Warnings = append(o.Warnings, warningSummary{Namespace: "cluster", Message: "nodes: " + safeError(err)})
	} else {
		for _, n := range nodes.Items {
			ready := false
			for _, condition := range n.Status.Conditions {
				if condition.Type == "Ready" {
					ready = condition.Status == "True"
				}
			}
			o.Nodes = append(o.Nodes, nodeSummary{Name: n.Metadata.Name, Ready: ready, Version: n.Status.NodeInfo.KubeletVersion, Arch: n.Status.NodeInfo.Architecture, OS: n.Status.NodeInfo.OperatingSystem, Capacity: n.Status.Capacity})
		}
	}

	for _, namespace := range watchdogNamespaces() {
		s.collectNamespace(ctx, &o, namespace)
	}
	s.collectConfigSummary(ctx, &o, integrationsNamespace(), "signal-bot-config")
	s.collectConfigSummary(ctx, &o, gatewayNamespace(), "litellm-config")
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

func (s *server) collectNamespace(ctx context.Context, o *overview, namespace string) {
	for _, kind := range []string{"deployments", "statefulsets"} {
		var deployments deploymentList
		path := "/apis/apps/v1/namespaces/" + namespace + "/" + kind
		if err := s.api.Get(ctx, path, &deployments); err != nil {
			o.Warnings = append(o.Warnings, warningSummary{Namespace: namespace, Message: "deployments: " + safeError(err)})
		} else {
			for _, d := range deployments.Items {
				desired := 0
				if d.Spec.Replicas != nil {
					desired = *d.Spec.Replicas
				}
				images := make([]string, 0, len(d.Spec.Template.Spec.Containers))
				for _, c := range d.Spec.Template.Spec.Containers {
					images = append(images, c.Image)
				}
				available := d.Status.AvailableReplicas
				if kind == "statefulsets" {
					available = d.Status.ReadyReplicas
				}
				o.Workloads = append(o.Workloads, workloadSummary{Kind: kind, Namespace: namespace, Name: d.Metadata.Name, Desired: desired, Ready: d.Status.ReadyReplicas, Available: available, Updated: d.Status.UpdatedReplicas, Images: images})
			}
		}
	}

	var services serviceList
	if err := s.api.Get(ctx, "/api/v1/namespaces/"+namespace+"/services", &services); err == nil {
		for _, svc := range services.Items {
			ports := make([]int, 0, len(svc.Spec.Ports))
			for _, port := range svc.Spec.Ports {
				ports = append(ports, port.Port)
			}
			o.Services = append(o.Services, serviceSummary{Namespace: namespace, Name: svc.Metadata.Name, Type: svc.Spec.Type, ClusterIP: svc.Spec.ClusterIP, Ports: ports})
		}
	} else {
		o.Warnings = append(o.Warnings, warningSummary{Namespace: namespace, Message: "services: " + safeError(err)})
	}

	var jobs cronJobList
	if err := s.api.Get(ctx, "/apis/batch/v1/namespaces/"+namespace+"/cronjobs", &jobs); err == nil {
		for _, job := range jobs.Items {
			suspended := false
			if job.Spec.Suspend != nil {
				suspended = *job.Spec.Suspend
			}
			o.Automations = append(o.Automations, automationSummary{Namespace: namespace, Name: job.Metadata.Name, Schedule: job.Spec.Schedule, Suspended: suspended, Active: len(job.Status.Active), LastScheduleTime: job.Status.LastScheduleTime})
		}
	} else if csvSet(os.Getenv("CRONJOB_NAMESPACES"))[namespace] {
		o.Warnings = append(o.Warnings, warningSummary{Namespace: namespace, Message: "cronjobs: " + safeError(err)})
	}
}

func (s *server) collectConfigSummary(ctx context.Context, o *overview, namespace, name string) {
	var cm configMap
	if err := s.api.Get(ctx, "/api/v1/namespaces/"+namespace+"/configmaps/"+name, &cm); err != nil {
		o.Warnings = append(o.Warnings, warningSummary{Namespace: namespace, Message: name + ": " + safeError(err)})
		return
	}
	fields := make([]string, 0, len(cm.Data))
	for key := range cm.Data {
		fields = append(fields, key)
	}
	sort.Strings(fields)
	o.Runtime = append(o.Runtime, runtimeSummary{Namespace: namespace, Name: name, ResourceVersion: cm.Metadata.ResourceVersion, Fields: fields})
}

func safeError(err error) string {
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

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	backupRoutes(mux, s)
	mux.HandleFunc("GET /api/jobs", s.jobsHandler)
	mux.HandleFunc("POST /api/jobs/{id}/cancel", s.cancelJobHandler)
	for _, route := range []string{"GET /api/cassetto/status", "POST /api/cassetto/connect", "PUT /api/cassetto/policy", "POST /api/cassetto/actions", "POST /api/cassetto/verify"} {
		mux.HandleFunc(route, s.cassettoHandler)
	}
	mux.HandleFunc("/healthz", s.healthz)
	mux.HandleFunc("/readyz", s.healthz)
	mux.HandleFunc("/api/overview", s.overview)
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
	mux.HandleFunc("/api/providers/openrouter", s.openRouterStatusHandler)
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
		data, err := staticFiles.ReadFile("ui/dist/" + hostPath)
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

func main() {
	if len(os.Args) > 1 && os.Args[1] == "backup-worker" {
		syscall.Umask(0077)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if backupWorker(ctx, os.Args[2:]) != nil {
			log.Fatal("backup worker failed")
		}
		return
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	api, err := newKubeClient()
	if err != nil {
		log.Fatal(err)
	}
	s, err := initControl(api)
	if err != nil {
		log.Fatal(err)
	}
	mode := "read-only"
	if s.mutations {
		mode = "operator (mutations enabled)"
	}
	handler := s.handler()
	// Internal clients cannot present the identity asserted by Traefik.
	internal := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-LabOps-User")
		handler.ServeHTTP(w, r)
	})
	httpServer := &http.Server{
		Addr:              ":" + port,
		Handler:           internal,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// A governed credential rotation can include a Kubernetes rollout and
		// verification. Keep the connection alive long enough to return its
		// actual result instead of a misleading client-side timeout.
		WriteTimeout: 3 * time.Minute,
		IdleTimeout:  60 * time.Second,
	}
	log.Printf("LabOps control plane listening on :%s (%s)", port, mode)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	c, err := s.backups.connect(ctx)
	if err != nil {
		log.Fatal("backup database unavailable")
	}
	if migrateBackups(ctx, c) != nil {
		log.Fatal("backup schema initialization failed")
	}
	c.Close(ctx)
	go s.runBackups(ctx)
	go s.trackCassetto(ctx)
	ingress := &http.Server{Addr: ":8081", Handler: handler, ReadHeaderTimeout: httpServer.ReadHeaderTimeout, ReadTimeout: httpServer.ReadTimeout, WriteTimeout: httpServer.WriteTimeout, IdleTimeout: httpServer.IdleTimeout}
	go func() {
		if err := ingress.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	watchdogDone := make(chan struct{})
	go func() { defer close(watchdogDone); s.runWatchdog(ctx) }()
	go func() {
		<-ctx.Done()
		shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_ = ingress.Shutdown(shutdownCtx)
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	cancel()
	<-watchdogDone
}

// env returns the environment variable value or the default.
func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envBool reads a boolean feature flag: "1", "true", "yes" enable it.
func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
