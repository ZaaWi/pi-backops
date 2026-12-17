package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"

	"labops/internal/audit"
	alarm "labops/internal/watchdog"
)

func validReason(reason string) bool {
	return audit.ValidReason(reason)
}

const minReasonLength = 4

type fieldView struct {
	Name     string    `json:"name"`
	Label    string    `json:"label"`
	Help     string    `json:"help,omitempty"`
	Type     FieldType `json:"type"`
	Options  []string  `json:"options,omitempty"`
	Unit     string    `json:"unit,omitempty"`
	Class    string    `json:"class,omitempty"`
	Default  any       `json:"default,omitempty"`
	Required bool      `json:"required,omitempty"`
	Min      *float64  `json:"min,omitempty"`
	Max      *float64  `json:"max,omitempty"`
	Step     *float64  `json:"step,omitempty"`
}

type scopeView struct {
	Name      string        `json:"name"`
	Title     string        `json:"title"`
	Help      string        `json:"help"`
	Section   string        `json:"section,omitempty"`
	ApplyMode string        `json:"applyMode,omitempty"`
	ConfigMap *ConfigMapRef `json:"k8s.ConfigMap,omitempty"`
	Fields    []fieldView   `json:"fields"`
}

type controlCatalog struct {
	ReadOnly  bool        `json:"readOnly"`
	Mutations bool        `json:"mutations"`
	Actor     string      `json:"actor"`
	Scopes    []scopeView `json:"scopes"`
}

type scopeState struct {
	Scope    string         `json:"scope"`
	Masked   bool           `json:"masked"`
	ReadOnly bool           `json:"readOnly"`
	Version  int64          `json:"version"`
	Source   string         `json:"source"`
	Doc      map[string]any `json:"doc,omitempty"`
	Set      bool           `json:"set,omitempty"`
	Checksum string         `json:"checksum,omitempty"`
	Last4    string         `json:"last4,omitempty"`
	Note     string         `json:"note,omitempty"`
}

type controlPut struct {
	Reason string         `json:"reason"`
	Actor  string         `json:"actor"`
	Doc    map[string]any `json:"doc,omitempty"`
	Value  string         `json:"value,omitempty"`
}

type controlResult struct {
	Scope     string `json:"scope"`
	Version   int64  `json:"version,omitempty"`
	Applied   bool   `json:"applied"`
	AuditRows int    `json:"auditRows"`
	Rollback  bool   `json:"rollback,omitempty"`
	Message   string `json:"message,omitempty"`
}

func (s *server) controlCatalogHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	if s.reg == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "catalog not configured")
		return
	}
	scopes := make([]scopeView, 0, len(s.reg.list()))
	for _, d := range s.reg.list() {
		sv := scopeView{Name: d.Name, Title: d.Title, Help: d.Help,
			Section: d.Section, ApplyMode: d.ApplyMode,
			ConfigMap: d.ConfigMap, Fields: []fieldView{}}
		for _, f := range d.Fields {
			sv.Fields = append(sv.Fields, fieldView(f))
		}
		scopes = append(scopes, sv)
	}
	writeJSON(w, http.StatusOK, controlCatalog{
		ReadOnly:  !s.mutations,
		Mutations: s.mutations,
		Actor:     actorOf(r),
		Scopes:    scopes,
	})
}

// controlScopeHandler serves GET (masked read) and PUT (audited change).
func (s *server) controlScopeHandler(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	definition, ok := s.reg.get(scope)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "unknown scope")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.readScope(w, r, definition)
	case http.MethodPut:
		s.writeScope(w, r, definition)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET or PUT only")
	}
}

func (s *server) readScope(w http.ResponseWriter, r *http.Request, d scopeDefinition) {
	if d.Name == "watchdog" && s.watchdog != nil {
		snapshot := s.watchdog.snapshot(0, false, !s.mutations)
		writeJSON(w, 200, scopeState{Scope: "watchdog", ReadOnly: !s.mutations, Doc: alarm.PolicyDoc(snapshot["policy"].(alarm.Policy)), Version: snapshot["version"].(int64), Source: snapshot["source"].(string)})
		return
	}
	state := scopeState{Scope: d.Name, ReadOnly: !s.mutations}

	if d.ConfigMap != nil {
		if s.writer == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "Kubernetes reader not configured")
			return
		}
		data, resourceVersion, err := s.writer.GetConfigMap(r.Context(), d.ConfigMap.Namespace, d.ConfigMap.Name)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "live config read failed: "+safeError(err))
			return
		}
		state.Doc = d.docFromConfigMap(data)
		state.Source = "configmap:" + d.ConfigMap.Namespace + "/" + d.ConfigMap.Name + "@" + resourceVersion
		if s.st != nil {
			_, state.Version, _, err = s.st.Load(r.Context(), d.Name)
			if err != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "config version unavailable")
				return
			}
		}
		writeJSON(w, http.StatusOK, state)
		return
	}

	if s.st == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "runtime store not configured")
		return
	}
	payload, version, source, err := s.st.Load(r.Context(), d.Name)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store read failed: "+safeError(err))
		return
	}
	doc := d.DefaultDoc()
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &doc); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "stored document invalid: "+safeError(err))
			return
		}
	}
	state.Doc = d.normalizeDoc(doc)
	state.Version = version
	state.Source = source
	writeJSON(w, http.StatusOK, state)
}

func (s *server) writeScope(w http.ResponseWriter, r *http.Request, d scopeDefinition) {
	if !s.mutations {
		writeJSONError(w, http.StatusForbidden, "read-only mode: LABOPS_MUTATIONS is not enabled")
		return
	}
	var body controlPut
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body: "+safeError(err))
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if !validReason(reason) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("a change reason of at least %d characters is required (§7)", minReasonLength))
		return
	}
	actor := actorOf(r)

	s.writeDocumentScope(w, r, d, body, actor, reason)
}

func (s *server) auditSecretChange(ctx context.Context, scope, actor, reason string, entry audit.Entry) error {
	if err := s.st.AuditOnly(ctx, actor, scope, reason, []audit.Entry{entry}); err != nil {
		log.Printf("control[%s]: audit write failed", scope)
		return err
	}
	return nil
}

func (s *server) writeDocumentScope(w http.ResponseWriter, r *http.Request, d scopeDefinition, body controlPut, actor, reason string) {
	if d.Name == "watchdog" {
		s.writeWatchdogDoc(w, r, body.Doc, actor, reason)
		return
	}
	if s.st == nil || s.writer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store or writer not configured")
		return
	}
	for key, v := range body.Doc {
		if !slices.ContainsFunc(d.Fields, func(f FieldSpec) bool { return f.Name == key }) {
			writeJSONError(w, 400, "unknown setting")
			return
		}
		switch v.(type) {
		case string, bool, float64:
		default:
			writeJSONError(w, 400, "invalid setting")
			return
		}
	}
	if err := d.Validate(body.Doc); err != nil {
		writeJSONError(w, http.StatusBadRequest, "validation: "+safeError(err))
		return
	}
	next := d.normalizeDoc(body.Doc)

	beforePayload, beforeVersion, _, err := s.st.Load(r.Context(), d.Name)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store read failed: "+safeError(err))
		return
	}
	beforeDoc := d.DefaultDoc()
	if d.ConfigMap != nil {
		live, _, liveErr := s.writer.GetConfigMap(r.Context(), d.ConfigMap.Namespace, d.ConfigMap.Name)
		if liveErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "live config read failed: "+safeError(liveErr))
			return
		}
		beforeDoc = d.docFromConfigMap(live)
	} else if len(beforePayload) > 0 {
		_ = json.Unmarshal(beforePayload, &beforeDoc) // default doc on corrupt is safe
	}
	beforeDoc = d.normalizeDoc(beforeDoc)
	entries := diffDocs(beforeDoc, next)

	if (len(beforePayload) > 0 || d.ConfigMap != nil) && len(entries) == 0 {
		writeJSON(w, http.StatusOK, controlResult{
			Scope: d.Name, Version: beforeVersion, Applied: true,
			Message: "no document change; live desired state is reconciled"})
		return
	}

	nextPayload, _ := json.Marshal(next)
	version := beforeVersion + 1
	if len(beforePayload) == 0 {
		version = 1
	}
	if err := s.st.SaveWithAudit(r.Context(), d.Name, nextPayload, version, actor, reason, entries); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "store write failed: "+safeError(err))
		return
	}

	res := controlResult{Scope: d.Name, Version: version, Applied: true, AuditRows: len(entries)}
	if err := s.applyLiveConfigMap(r.Context(), d, next); err != nil {
		log.Printf("control[%s]: apply failed, rolling back", d.Name)
		rollbackOK := s.rollback(r.Context(), d, beforePayload, beforeVersion, nextPayload, actor, reason)
		if rollbackOK {
			writeJSON(w, http.StatusInternalServerError, controlResult{
				Scope: d.Name, Applied: false, Rollback: true,
				Message: "target apply failed and the store was rolled back: " + safeError(err)})
			return
		}
		writeJSON(w, http.StatusInternalServerError, controlResult{
			Scope: d.Name, Applied: false,
			Message: "target apply failed; manual rollback required: " + safeError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) applyLiveConfigMap(ctx context.Context, d scopeDefinition, doc map[string]any) error {
	current, rv, err := s.writer.GetConfigMap(ctx, d.ConfigMap.Namespace, d.ConfigMap.Name)
	if err != nil {
		return fmt.Errorf("configmap read: %w", err)
	}
	next := d.configMapDataFromDoc(current, doc)
	if err := s.writer.UpdateConfigMap(ctx, d.ConfigMap.Namespace, d.ConfigMap.Name, next, rv); err != nil {
		return fmt.Errorf("configmap update: %w", err)
	}
	observed, _, err := s.writer.GetConfigMap(ctx, d.ConfigMap.Namespace, d.ConfigMap.Name)
	if err == nil {
		observedDoc := d.docFromConfigMap(observed)
		if len(diffDocs(d.normalizeDoc(doc), observedDoc)) == 0 {
			return nil
		}
		err = fmt.Errorf("read-back did not match requested settings")
	}
	if rollbackErr := s.revertConfig(ctx, d.ConfigMap.Namespace, d.ConfigMap.Name, next, current); rollbackErr != nil {
		return fmt.Errorf("live config verification failed (%v), rollback failed: %w", err, rollbackErr)
	}
	return fmt.Errorf("live config verification failed; previous ConfigMap restored: %w", err)
}

// rollback restores the previously committed document and audits the reversal
// as an R (rollback) change (§11).
func (s *server) rollback(ctx context.Context, d scopeDefinition, beforePayload []byte, beforeVersion int64, attemptedPayload []byte, actor, reason string) bool {
	entry := audit.Entry{Field: "rollback",
		Before: json.RawMessage(attemptedPayload),
		After:  json.RawMessage(jsonOrFullPayload(beforePayload))}
	err := s.st.SaveWithAudit(ctx, d.Name,
		jsonOrFullPayload(beforePayload),
		beforeVersion+1, actor,
		"R: rollback of "+reason, []audit.Entry{entry})
	if err != nil {
		log.Printf("control[%s]: automatic rollback failed", d.Name)
		return false
	}
	return true
}

func (s *server) controlAuditHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	if s.st == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "runtime store not configured")
		return
	}
	f, err := audit.Parse(r.URL.Query())
	if err != nil {
		writeJSONError(w, 400, "invalid audit filters")
		return
	}
	items, err := s.st.RecentAudit(r.Context(), f)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "audit read failed: "+safeError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "page": f.Page, "page_size": f.Size})
}

func checksumOf(value []byte) string {
	if len(value) == 0 {
		return ""
	}
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])[:12]
}

func last4Of(value []byte) string {
	s := string(value)
	if len(s) <= 4 {
		return "****"
	}
	return "…" + s[len(s)-4:]
}

func jsonOrFullPayload(payload []byte) json.RawMessage {
	if len(payload) == 0 {
		return json.RawMessage("{}")
	}
	return json.RawMessage(payload)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		log.Printf("writeJSON marshal failed (%T)", value)
		writeJSONError(w, http.StatusInternalServerError, "encoding error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func (s *server) revertConfig(ctx context.Context, ns, name string, expected, previous map[string]string) error {
	current, rv, err := s.writer.GetConfigMap(ctx, ns, name)
	if err != nil {
		return err
	}
	if !maps.Equal(current, expected) {
		return errors.New("config changed during rollout")
	}
	return s.writer.UpdateConfigMap(ctx, ns, name, previous, rv)
}
