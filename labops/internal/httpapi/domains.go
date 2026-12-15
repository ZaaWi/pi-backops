package httpapi

import (
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"labops/internal/audit"
	"labops/internal/connectors"
	"labops/internal/k8s"
	"labops/internal/network"
	alarm "labops/internal/watchdog"
)

func (s *server) domains(m *http.ServeMux) {
	m.HandleFunc("GET /api/network/cycles", s.cudyCyclesHandler)
	m.HandleFunc("GET /api/network/cudy", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, s.watchdog.statusSummary(time.Now().Unix()).Cudy)
	})
	m.HandleFunc("GET /api/network/devices", s.devices)
	m.HandleFunc("POST /api/network/devices", s.devices)
	m.HandleFunc("PUT /api/network/devices/{mac}", s.devices)
	m.HandleFunc("DELETE /api/network/devices/{mac}", s.devices)
	m.HandleFunc("GET /api/connectors/webhooks", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, connectors.Webhooks(r.Context(), s.httpClient(), os.Getenv("INTEGRATIONS_URL"), s.backups.Redis, os.Getenv("TRELLO_CALLBACK_ORIGIN") != ""))
	})
	m.HandleFunc("GET /api/connectors/signal/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]bool{"healthy": connectors.Probe(r.Context(), s.httpClient(), s.signalURL+"/v1/about", "")})
	})
	m.HandleFunc("GET /api/providers/nvidia", s.nvidia)
	for _, name := range []string{"openrouter", "nvidia"} {
		m.HandleFunc("/api/providers/"+name+"/key", func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("scope", "keys."+name)
			s.controlScopeHandler(w, r)
		})
	}
	m.HandleFunc("GET /api/compute/{resource}", s.computeRead)
	m.HandleFunc("POST /api/compute/{resource}/{namespace}/{name}/{action}", s.computeChange)
}
func (s *server) nvidia(w http.ResponseWriter, r *http.Request) {
	data, _, err := s.writer.GetSecret(r.Context(), gatewayNamespace(), "litellm-keys")
	if err != nil {
		writeJSONError(w, 503, "key metadata unavailable")
		return
	}
	const name = "NVIDIA_NIM_API_KEY"
	key := data[name]
	set := k8s.SecretDataIsSet(data, name)
	writeJSON(w, 200, map[string]any{"configured": set, "checksum": checksumOf(key), "last4": last4Of(key), "healthy": set && connectors.Probe(r.Context(), s.httpClient(), connectors.NIMModels, string(key))})
}
func (s *server) devices(w http.ResponseWriter, r *http.Request) {
	snap := s.watchdog.snapshot(0, false, !s.mutations)
	p := snap["policy"].(alarm.Policy)
	if r.Method == "GET" {
		writeJSON(w, 200, map[string]any{"known_devices": p.KnownDevices, "clients": snap["clients"], "clients_error": snap["clients_error"], "version": snap["version"]})
		return
	}
	var device network.KnownDevice
	if !strictBody(r, &device) {
		writeJSONError(w, 400, "invalid device")
		return
	}
	id := r.PathValue("mac")
	if r.Method == "POST" {
		id = device.MAC
	}
	mac, err := network.NormalizeMAC(id)
	if err != nil {
		writeJSONError(w, 400, "invalid device MAC")
		return
	}
	previous, exists := p.KnownDevices[mac]
	if r.Method == "POST" && exists || r.Method != "POST" && !exists {
		writeJSONError(w, 409, "device registry changed")
		return
	}
	if r.Method == "DELETE" {
		delete(p.KnownDevices, mac)
	} else {
		device.MAC = mac
		device.AddedAt = previous.AddedAt
		if !exists {
			device.AddedAt = time.Now().Unix()
		}
		if strings.TrimSpace(device.Name) == "" {
			writeJSONError(w, 400, "device name required")
			return
		}
		p.KnownDevices[mac] = device
	}
	version := snap["version"].(int64)
	result, status, err := s.saveWatchdogPolicy(r.Context(), p, &version, actorOf(r), r.Header.Get("X-Audit-Reason"))
	if err != nil {
		writeJSONError(w, status, "device update rejected")
		return
	}
	writeJSON(w, status, result)
}
func (s *server) computeRead(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	switch r.PathValue("resource") {
	case "nodes":
		writeJSON(w, 200, map[string]any{"items": s.collect(ctx).Nodes, "metrics": s.watchdog.statusSummary(time.Now().Unix()).Nodes})
	case "services":
		writeJSON(w, 200, s.collect(ctx).Services)
	case "workloads":
		writeJSON(w, 200, s.collect(ctx).Workloads)
	case "cronjobs":
		writeJSON(w, 200, s.collect(ctx).Automations)
	case "routes":
		var routes k8s.IngressList
		for _, ns := range watchdogNamespaces() {
			var v k8s.IngressList
			if s.api.Get(ctx, "/apis/networking.k8s.io/v1/namespaces/"+ns+"/ingresses", &v) != nil {
				writeJSONError(w, 503, "routes unavailable")
				return
			}
			routes.Items = append(routes.Items, v.Items...)
		}
		writeJSON(w, 200, routes)
	default:
		writeJSONError(w, 404, "unknown compute resource")
	}
}
func (s *server) computeChange(w http.ResponseWriter, r *http.Request) {
	ns, kind, name, action := r.PathValue("namespace"), r.PathValue("resource"), r.PathValue("name"), r.PathValue("action")
	if !slices.Contains(watchdogNamespaces(), ns) || !k8s.Name.MatchString(name) || !strictBody(r, &struct{}{}) {
		writeJSONError(w, 400, "invalid resource or request")
		return
	}
	k, ok := s.api.(*k8s.Client)
	if !ok || s.st == nil {
		writeJSONError(w, 503, "compute unavailable")
		return
	}
	ctx := r.Context()
	var apply func() error
	switch {
	case (kind == "deployments" || kind == "statefulsets") && action == "restart":
		apply = func() error { return k.Restart(ctx, ns, kind, name) }
	case kind == "cronjobs" && action == "suspend":
		apply = func() error { return k.Suspend(ctx, ns, name) }
	case kind == "cronjobs" && action == "resume":
		apply = func() error { return k.Resume(ctx, ns, name) }
	default:
		writeJSONError(w, 400, "unsupported operation")
		return
	}
	field := ns + "/" + kind + "/" + name
	if s.st.AuditOnly(ctx, actorOf(r), "compute", r.Header.Get("X-Audit-Reason"), []audit.Entry{{Field: field, After: mustRaw(map[string]string{"requested": action})}}) != nil {
		writeJSONError(w, 503, "audit unavailable")
		return
	}
	if err := apply(); err != nil {
		var status *k8s.StatusError
		if errors.As(err, &status) && status.Code == 403 {
			writeJSONError(w, 403, "resource outside authorized scope")
			return
		}
		writeJSONError(w, 502, "Kubernetes update failed")
		return
	}
	s.mu.Lock()
	s.cacheAt = time.Time{}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]bool{"applied": true})
}
