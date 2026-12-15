// control.go — the LabOps control surface: catalog, masked reads, audited
// writes, and the change protocol (§9) with automatic rollback on apply
// failure.
package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"labops/internal/audit"
	"labops/internal/connectors"
	"labops/internal/k8s"
	"labops/internal/runtimes"
	alarm "labops/internal/watchdog"

	"gopkg.in/yaml.v3"
)

func validReason(reason string) bool {
	return audit.ValidReason(reason)
}

const (
	minReasonLength = 4
	rolloutTimeout  = 120 * time.Second
	openCodeTimeout = 90 * time.Second
)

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
	Name        string        `json:"name"`
	Title       string        `json:"title"`
	Help        string        `json:"help"`
	Section     string        `json:"section,omitempty"`
	ApplyMode   string        `json:"applyMode,omitempty"`
	AliasSchema bool          `json:"aliasSchema,omitempty"`
	Masked      bool          `json:"masked"`
	Secret      *SecretRef    `json:"secret,omitempty"`
	ConfigMap   *ConfigMapRef `json:"k8s.ConfigMap,omitempty"`
	Fields      []fieldView   `json:"fields"`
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
	Secret   *SecretRef     `json:"secret,omitempty"`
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
			Section: d.Section, ApplyMode: d.ApplyMode, AliasSchema: d.AliasSchema,
			Masked: d.Masked, Secret: d.Secret, ConfigMap: d.ConfigMap, Fields: []fieldView{}}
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
	state := scopeState{Scope: d.Name, Masked: d.Masked, Secret: d.Secret, ReadOnly: !s.mutations}

	if d.Masked {
		if d.Secret == nil {
			writeJSONError(w, http.StatusInternalServerError, "masked scope without Secret ref")
			return
		}
		if s.writer == nil {
			state.Note = "secret read unavailable (no Kubernetes writer bound)"
			writeJSON(w, http.StatusOK, state)
			return
		}
		data, _, err := s.writer.GetSecret(r.Context(), d.Secret.Namespace, d.Secret.Name)
		if err != nil {
			state.Note = "secret read failed: " + safeError(err)
			writeJSON(w, http.StatusOK, state)
			return
		}
		state.Set = k8s.SecretDataIsSet(data, d.Secret.Key)
		if state.Set {
			state.Checksum = checksumOf(data[d.Secret.Key])
			state.Last4 = last4Of(data[d.Secret.Key])
		}
		writeJSON(w, http.StatusOK, state)
		return
	}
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

	if d.Masked {
		s.writeKey(w, r, d, body, actor, reason)
		return
	}
	s.writeDocumentScope(w, r, d, body, actor, reason)
}

// writeKey rotates a provider key through the pinned Secret, masking every
// value read and recording checksums in the audit trail (§5).
func (s *server) writeKey(w http.ResponseWriter, r *http.Request, d scopeDefinition, body controlPut, actor, reason string) {
	value := strings.TrimSpace(body.Value)
	if value == "" || strings.Contains(reason, value) {
		writeJSONError(w, http.StatusBadRequest, "a new key value is required (write-only; it is never returned)")
		return
	}
	if s.st == nil || s.writer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store or writer not configured")
		return
	}
	if d.Name == "keys.nvidia" && !connectors.Probe(r.Context(), s.httpClient(), connectors.NIMModels, value) {
		writeJSONError(w, 400, "NVIDIA NIM key probe failed")
		return
	}
	if d.Name == "keys.openrouter" {
		s.writeOpenRouterKey(w, r, d, value, actor, reason)
		return
	}
	data, rv, err := s.writer.GetSecret(r.Context(), d.Secret.Namespace, d.Secret.Name)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "secret read failed: "+safeError(err))
		return
	}
	before := checksumOf(data[d.Secret.Key])

	next := map[string][]byte{}
	for k, v := range data {
		next[k] = v
	}
	next[d.Secret.Key] = []byte(value)
	if err := s.writer.UpdateSecretVersion(r.Context(), d.Secret.Namespace, d.Secret.Name, next, rv); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "secret update failed: "+safeError(err))
		return
	}

	check, writtenRV, err := s.writer.GetSecret(r.Context(), d.Secret.Namespace, d.Secret.Name)
	verifyOK := err == nil && maps.EqualFunc(check, next, bytes.Equal)
	entry := audit.Entry{Field: d.Secret.Key,
		Before: json.RawMessage(`"` + before + `"`),
		After:  json.RawMessage(`"` + checksumOf([]byte(value)) + `"`)}
	if !verifyOK {
		// A mismatched read may belong to a newer writer. Never overwrite it.
		_ = s.auditSecretChange(r.Context(), d.Name, actor, reason, entry)
		writeJSON(w, http.StatusInternalServerError, controlResult{Scope: d.Name, Applied: false,
			Message: "Secret verification failed. Check the current version before retrying. No rollback attempted."})
		return
	}

	// Environment-backed gateway credentials become active only in a new
	// process. LabOps owns that rolling activation and does not claim success
	// until Kubernetes has observed the new Deployment generation as ready.
	if d.Secret.Name == "litellm-keys" {
		if err := s.activateGatewayCredential(r.Context()); err != nil {
			rollbackOK := s.restoreSecret(r.Context(), d, data, writtenRV)
			if rollbackOK {
				rollbackOK = s.activateGatewayCredential(r.Context()) == nil
			}
			_ = s.auditSecretChange(r.Context(), d.Name, actor, reason, entry)
			message := "gateway activation failed; previous credential restored and reactivated: " + safeError(err)
			if !rollbackOK {
				message = "gateway activation failed and automatic rollback could not be verified; manual recovery required: " + safeError(err)
			}
			writeJSON(w, http.StatusInternalServerError, controlResult{Scope: d.Name, Applied: false,
				Rollback: rollbackOK, Message: message})
			return
		}
	}
	auditRows := 1
	auditErr := s.auditSecretChange(r.Context(), d.Name, actor, reason, entry)
	message := "secret updated and verified; the bot will pick it up on its next live refresh"
	if d.Secret.Name == "litellm-keys" {
		message = "key updated and activated by a verified gateway rollout"
	}
	if auditErr != nil {
		auditRows = 0
		message += "; WARNING: audit write failed: " + safeError(auditErr)
	}
	writeJSON(w, http.StatusOK, controlResult{Scope: d.Name, Applied: true, AuditRows: auditRows,
		Message: message + " (value masked; checksum " + checksumOf([]byte(value)) + ")"})
}

func (s *server) auditSecretChange(ctx context.Context, scope, actor, reason string, entry audit.Entry) error {
	if err := s.st.AuditOnly(ctx, actor, scope, reason, []audit.Entry{entry}); err != nil {
		log.Printf("control[%s]: audit write failed", scope)
		return err
	}
	return nil
}

func (s *server) restoreSecret(ctx context.Context, d scopeDefinition, before map[string][]byte, rv string) bool {
	if err := s.writer.UpdateSecretVersion(ctx, d.Secret.Namespace, d.Secret.Name, before, rv); err != nil {
		log.Printf("control[%s]: secret rollback failed", d.Name)
		return false
	}
	return true
}

func (s *server) activateGatewayCredential(ctx context.Context) error {
	if err := s.writer.RolloutRestart(ctx, gatewayNamespace(), "litellm"); err != nil {
		return fmt.Errorf("start gateway rollout: %w", err)
	}
	if err := s.writer.WaitRollout(ctx, gatewayNamespace(), "litellm", rolloutTimeout); err != nil {
		return fmt.Errorf("verify gateway rollout: %w", err)
	}
	return nil
}

// writeDocumentScope implements §9 for store-backed scopes: validate, diff,
// store+audit atomically, then apply to the live target with rollback.
func (s *server) writeDocumentScope(w http.ResponseWriter, r *http.Request, d scopeDefinition, body controlPut, actor, reason string) {
	if d.Name == "watchdog" {
		s.writeWatchdogDoc(w, r, body.Doc, actor, reason)
		return
	}
	if s.st == nil || s.writer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store or writer not configured")
		return
	}
	if !d.AliasSchema {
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
		if d.Name == "litellm" {
			// A Git/bootstrap apply may have replaced the rendered ConfigMap
			// while the runtime store remained correct. Reconcile desired state
			// even on a document no-op; applyDocument is idempotent and skips a
			// rollout when the rendered gateway config already matches.
			if err := s.applyDocument(r.Context(), d, next); err != nil {
				writeJSON(w, http.StatusBadGateway, controlResult{Scope: d.Name, Applied: false,
					Message: "stored document is current, but live reconciliation failed: " + safeError(err)})
				return
			}
		}
		writeJSON(w, http.StatusOK, controlResult{
			Scope: d.Name, Version: beforeVersion, Applied: true,
			Message: "no document change; live desired state is reconciled"})
		return
	}

	if d.ApplyCheck != nil {
		if err := d.ApplyCheck(r.Context(), s.writer, next); err != nil {
			writeJSONError(w, http.StatusConflict, "preflight failed (fail closed): "+safeError(err))
			return
		}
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
	if err := s.applyDocument(r.Context(), d, next); err != nil {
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

// applyDocument is the change-protocol Apply step for the gateway: render the
// config, persist it, hot-apply breaker-only changes, or roll out structural
// routing changes, and then verify dependent consumers.
func (s *server) applyDocument(ctx context.Context, d scopeDefinition, doc map[string]any) error {
	if d.ConfigMap != nil {
		return s.applyLiveConfigMap(ctx, d, doc)
	}
	rendered, err := runtimes.RenderGatewayConfig(runtimes.BootstrapConfig, doc)
	if err != nil {
		return err
	}
	current, rv, err := s.writer.GetConfigMap(ctx, gatewayNamespace(), "litellm-config")
	if err != nil {
		return fmt.Errorf("configmap read: %w", err)
	}
	if current["config.yaml"] == string(rendered) {
		return s.syncOpenCodeProvider(ctx)
	}
	hotBreakerOnly, err := breakerOnlyConfigChange(current["config.yaml"], rendered)
	if err != nil {
		return err
	}
	next := map[string]string{}
	for k, v := range current {
		next[k] = v
	}
	next["config.yaml"] = string(rendered)
	if err := s.writer.UpdateConfigMap(ctx, gatewayNamespace(), "litellm-config", next, rv); err != nil {
		return fmt.Errorf("configmap update: %w", err)
	}
	if hotBreakerOnly {
		hotErr := s.applyHotRouterSettings(ctx, rendered)
		if hotErr == nil {
			if syncErr := s.syncOpenCodeProvider(ctx); syncErr == nil {
				return nil
			} else {
				hotErr = syncErr
			}
		}
		// Keep the durable ConfigMap and the live router consistent if either
		// hot activation or downstream credential reconciliation fails.
		rollbackErr := s.revertConfig(ctx, gatewayNamespace(), "litellm-config", next, current)
		if rollbackErr == nil {
			rollbackErr = s.applyHotRouterSettings(ctx, []byte(current["config.yaml"]))
		}
		if rollbackErr != nil {
			return fmt.Errorf("hot router update failed (%v), live rollback failed: %w", hotErr, rollbackErr)
		}
		return fmt.Errorf("hot router update failed and was rolled back: %w", hotErr)
	}
	if err := s.writer.RolloutRestart(ctx, gatewayNamespace(), "litellm"); err != nil {
		return fmt.Errorf("rollout restarted: %w", err)
	}
	if err := s.writer.WaitRollout(ctx, gatewayNamespace(), "litellm", rolloutTimeout); err != nil {
		return err
	}
	return s.syncOpenCodeProvider(ctx)
}

func decodedGatewayConfig(raw []byte) (map[string]any, error) {
	var config map[string]any
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return nil, fmt.Errorf("gateway config yaml: %w", err)
	}
	if config == nil {
		return nil, fmt.Errorf("gateway config is empty")
	}
	return config, nil
}

func breakerOnlyConfigChange(current string, next []byte) (bool, error) {
	before, err := decodedGatewayConfig([]byte(current))
	if err != nil {
		return false, err
	}
	after, err := decodedGatewayConfig(next)
	if err != nil {
		return false, err
	}
	for _, config := range []map[string]any{before, after} {
		router, _ := config["router_settings"].(map[string]any)
		delete(router, "allowed_fails")
		delete(router, "cooldown_time")
		delete(router, "disable_cooldowns")
	}
	return reflect.DeepEqual(before, after), nil
}

func routerSettingsPayload(raw []byte) (map[string]any, error) {
	config, err := decodedGatewayConfig(raw)
	if err != nil {
		return nil, err
	}
	router, ok := config["router_settings"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("gateway config has no router_settings")
	}
	// LiteLLM's update schema carries model_group_alias under router_settings.
	// Send it explicitly because omitted map fields in some LiteLLM versions
	// default to an empty map and can otherwise erase the active aliases.
	if aliases, ok := config["model_group_alias"].(map[string]any); ok {
		router["model_group_alias"] = aliases
	}
	return map[string]any{"router_settings": router}, nil
}

func (s *server) applyHotRouterSettings(ctx context.Context, raw []byte) error {
	payload, err := routerSettingsPayload(raw)
	if err != nil {
		return err
	}
	keys, _, err := s.writer.GetSecret(ctx, gatewayNamespace(), "litellm-keys")
	if err != nil {
		return fmt.Errorf("litellm-keys read: %w", err)
	}
	masterKey := strings.TrimSpace(string(keys["LITELLM_MASTER_KEY"]))
	if masterKey == "" || masterKey == "unused" {
		return fmt.Errorf("LITELLM_MASTER_KEY not set in the LiteLLM keys Secret")
	}
	if _, err := s.liteLLMRequest(ctx, http.MethodPost, "/config/update", masterKey, payload); err != nil {
		return fmt.Errorf("LiteLLM hot router update: %w", err)
	}
	return nil
}

// applyLiveConfigMap performs a non-restarting, read-after-write verified
// update. The bot's watcher observes the resulting resourceVersion within its
// refresh interval. Unknown keys are preserved for forward compatibility.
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

// syncOpenCodeProvider keeps both gateway consumers derivative of the gateway:
// it hot-publishes the LiteLLM credential to the existing Signal runtime
// Secret, then derives the OpenCode model picker and restarts OpenCode only
// when its mounted provider file actually changed.
func (s *server) syncOpenCodeProvider(ctx context.Context) error {
	merged, _, err := s.writer.GetConfigMap(ctx, gatewayNamespace(), "litellm-config")
	if err != nil {
		return fmt.Errorf("gateway configmap read: %w", err)
	}
	raw, ok := merged["config.yaml"]
	if !ok || strings.TrimSpace(raw) == "" {
		return fmt.Errorf("gateway configmap has no config.yaml")
	}
	names, err := runtimes.GatewayModelNames([]byte(raw))
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return fmt.Errorf("no gateway model names to publish to opencode")
	}
	keys, _, err := s.writer.GetSecret(ctx, gatewayNamespace(), "litellm-keys")
	if err != nil {
		return fmt.Errorf("litellm-keys read: %w", err)
	}
	key := string(keys["LITELLM_MASTER_KEY"])
	if key == "" || key == "unused" {
		return fmt.Errorf("LITELLM_MASTER_KEY not set in the LiteLLM keys Secret")
	}
	signalKey := keys["SIGNAL_BOT_API_KEY"]
	if len(signalKey) == 0 || string(signalKey) == "unused" {
		return fmt.Errorf("SIGNAL_BOT_API_KEY not set in the LiteLLM keys Secret")
	}
	if err := s.syncSignalGatewayCredential(ctx, signalKey); err != nil {
		return err
	}
	next := runtimes.RenderOpenCodeConfig(names, s.liteLLMBaseURL()+"/v1", key)

	existing, rv, err := s.writer.GetSecret(ctx, opencodeNamespace(), "opencode-config")
	switch {
	case err != nil:
		return fmt.Errorf("opencode-config unavailable: %w", err)
	case !bytes.Equal(existing["opencode.json"], next):
		existing = maps.Clone(existing)
		if existing == nil {
			existing = map[string][]byte{}
		}
		existing["opencode.json"] = next
		if err := s.writer.UpdateSecretVersion(ctx, opencodeNamespace(), "opencode-config",
			existing, rv); err != nil {
			return fmt.Errorf("opencode-config update: %w", err)
		}
	default:
		return nil
	}
	if err := s.writer.RolloutRestart(ctx, opencodeNamespace(), "opencode"); err != nil {
		return fmt.Errorf("opencode restart: %w", err)
	}
	return s.writer.WaitRollout(ctx, opencodeNamespace(), "opencode", openCodeTimeout)
}

func (s *server) syncSignalGatewayCredential(ctx context.Context, key []byte) error {
	data, version, err := s.writer.GetSecret(ctx, integrationsNamespace(), "signal-bot-runtime")
	if err != nil {
		return fmt.Errorf("signal-bot-runtime read: %w", err)
	}
	if bytes.Equal(data["gateway-api-key"], key) {
		return nil
	}
	next := make(map[string][]byte, len(data)+1)
	for name, value := range data {
		next[name] = value
	}
	next["gateway-api-key"] = key
	if err := s.writer.UpdateSecretVersion(
		ctx, integrationsNamespace(), "signal-bot-runtime", next, version,
	); err != nil {
		return fmt.Errorf("signal gateway credential publish: %w", err)
	}
	return nil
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
