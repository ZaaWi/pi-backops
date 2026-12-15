package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"labops/internal/k8s"
	"labops/internal/runtimes"
)

type controlFakeReader struct{}

func (controlFakeReader) Get(_ context.Context, _ string, _ any) error { return nil }

type controlFakeWriter struct{}

func (controlFakeWriter) GetConfigMap(_ context.Context, _, _ string) (map[string]string, string, error) {
	return nil, "", nil
}
func (controlFakeWriter) UpdateConfigMap(_ context.Context, _, _ string, _ map[string]string, _ string) error {
	return nil
}
func (controlFakeWriter) RolloutRestart(_ context.Context, _, _ string) error { return nil }
func (controlFakeWriter) WaitRollout(_ context.Context, _, _ string, _ time.Duration) error {
	return nil
}
func (controlFakeWriter) GetSecret(_ context.Context, _, _ string) (map[string][]byte, string, error) {
	return map[string][]byte{"X": []byte("test-key-value")}, "", nil
}
func (controlFakeWriter) UpdateSecret(_ context.Context, _, _ string, _ map[string][]byte) error {
	return nil
}
func (controlFakeWriter) UpdateSecretVersion(_ context.Context, _, _ string, _ map[string][]byte, _ string) error {
	return nil
}
func (controlFakeWriter) CreateSecret(_ context.Context, _, _ string, _ map[string][]byte) error {
	return nil
}

func newControlServer(mutations bool) *server {
	return &server{
		api:       controlFakeReader{},
		writer:    controlFakeWriter{},
		reg:       newRegistry(),
		mutations: mutations,
	}
}

func TestControlCatalogListsScopes(t *testing.T) {
	s := newControlServer(true)
	req := httptest.NewRequest(http.MethodGet, "/api/control", nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET catalog status = %d", rec.Code)
	}
	var cat controlCatalog
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}
	if len(cat.Scopes) != 5 {
		t.Fatalf("expected 5 scopes, got %d", len(cat.Scopes))
	}
	if !cat.Mutations || cat.ReadOnly {
		t.Error("mutations=true should have mutations=true readOnly=false")
	}
	byName := map[string]scopeView{}
	for _, sv := range cat.Scopes {
		byName[sv.Name] = sv
	}
	if !byName["litellm"].AliasSchema || len(byName["litellm"].Fields) == 0 {
		t.Error("litellm must have aliasSchema and fields")
	}
	if !byName["keys.openrouter"].Masked || byName["keys.openrouter"].Secret == nil {
		t.Error("keys.openrouter must be masked with a secret ref")
	}
	if byName["signal-bot"].ConfigMap == nil || byName["signal-bot"].ApplyMode != "hot-reload" {
		t.Error("signal-bot must be a hot-reload ConfigMap scope")
	}
}

func TestControlCatalogReadOnlyFlag(t *testing.T) {
	s := newControlServer(false)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/control", nil))
	var cat controlCatalog
	json.Unmarshal(rec.Body.Bytes(), &cat)
	if !cat.ReadOnly {
		t.Error("mutations=false should set readOnly=true")
	}
}

func TestControlUnknownScope404(t *testing.T) {
	s := newControlServer(true)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		req := httptest.NewRequest(method, "/api/control/bogus", nil)
		if method == http.MethodPut {
			req.Body = http.NoBody
		}
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s /bogus status = %d, want 404", method, rec.Code)
		}
	}
}

func TestControlMethodNotAllowed(t *testing.T) {
	s := newControlServer(true)
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/api/control/litellm", nil)
		req.SetPathValue("scope", "litellm")
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s status = %d, want 405", method, rec.Code)
		}
	}
}

func TestControlPutRequiresReason(t *testing.T) {
	s := newControlServer(true)
	body := `{"reason":"abc","doc":{"aliases":{}}}`
	req := httptest.NewRequest(http.MethodPut, "/api/control/litellm",
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short reason status = %d, want 400: %s", rec.Code, rec.Body)
	}
}

func TestControlPutReadOnly(t *testing.T) {
	s := newControlServer(false)
	body := `{"reason":"valid reason","doc":{"aliases":{}}}`
	req := httptest.NewRequest(http.MethodPut, "/api/control/litellm",
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("read-only status = %d, want 403: %s", rec.Code, rec.Body)
	}
}

func TestMaskedKeyScopeRequiresValue(t *testing.T) {
	s := newControlServer(true)
	body := `{"reason":"valid reason without value"}`
	req := httptest.NewRequest(http.MethodPut, "/api/control/keys.openrouter",
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty value status = %d, want 400: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "write-only") {
		t.Error("error should mention value is write-only")
	}
}

func TestMaskedKeyScopeFailsWithoutStore(t *testing.T) {
	s := &server{api: controlFakeReader{}, reg: newRegistry(), mutations: true}
	body := `{"reason":"valid reason","value":"sk-123"}`
	req := httptest.NewRequest(http.MethodPut, "/api/control/keys.openrouter",
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil store status = %d, want 503: %s", rec.Code, rec.Body)
	}
}

func TestMaskedReadWithoutWriter(t *testing.T) {
	s := &server{api: controlFakeReader{}, reg: newRegistry(), mutations: true}
	req := httptest.NewRequest(http.MethodGet, "/api/control/keys.openrouter", nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("nil writer GET status = %d, want 200: %s", rec.Code, rec.Body)
	}
	var state scopeState
	json.Unmarshal(rec.Body.Bytes(), &state)
	if state.Note == "" || !strings.Contains(state.Note, "unavailable") {
		t.Error("nil writer should set note about unavailability")
	}
}

func TestChecksumAndLast4(t *testing.T) {
	data := []byte("my-secret-value")
	check := checksumOf(data)
	if len(check) != 12 {
		t.Errorf("sha256 hex len = %d, want 12", len(check))
	}
	last := last4Of(data)
	if last != "…alue" {
		t.Errorf("last4Of = %s, want …alue", last)
	}
}

func TestSecretDataSet(t *testing.T) {
	if k8s.SecretDataIsSet(nil, "x") {
		t.Error("nil data")
	}
	if k8s.SecretDataIsSet(map[string][]byte{}, "x") {
		t.Error("empty map")
	}
	if k8s.SecretDataIsSet(map[string][]byte{"x": []byte{}}, "x") {
		t.Error("empty value")
	}
	if k8s.SecretDataIsSet(map[string][]byte{"x": []byte("unused")}, "x") {
		t.Error("unused sentinel")
	}
	if !k8s.SecretDataIsSet(map[string][]byte{"x": []byte("ok")}, "x") {
		t.Error("valid value should be set")
	}
}

const gatewayFixture = `model_list:
  - model_name: local-private
    litellm_params:
      model: ollama/qwen3:2b
  - model_name: test-1
    litellm_params:
      model: nvidia/nemotron-3.5-lightning:free
model_group_alias:
  local-handler: local-handler
  local-stress: local-stress
`

type statefulControlWriter struct {
	configmaps map[string]map[string]string
	secrets    map[string]map[string][]byte
	restarts   []string
}

func newStatefulControlWriter() *statefulControlWriter {
	return &statefulControlWriter{
		configmaps: map[string]map[string]string{},
		secrets:    map[string]map[string][]byte{},
	}
}

func (f *statefulControlWriter) GetConfigMap(_ context.Context, ns, name string) (map[string]string, string, error) {
	cm, ok := f.configmaps[ns+"/"+name]
	if !ok {
		return nil, "", fmt.Errorf("configmap %s/%s not found", ns, name)
	}
	return cm, "1", nil
}
func (f *statefulControlWriter) UpdateConfigMap(_ context.Context, ns, name string, data map[string]string, _ string) error {
	f.configmaps[ns+"/"+name] = data
	return nil
}
func (f *statefulControlWriter) RolloutRestart(_ context.Context, ns, name string) error {
	f.restarts = append(f.restarts, ns+"/"+name)
	return nil
}
func (f *statefulControlWriter) WaitRollout(_ context.Context, _, _ string, _ time.Duration) error {
	return nil
}
func (f *statefulControlWriter) GetSecret(_ context.Context, ns, name string) (map[string][]byte, string, error) {
	s, ok := f.secrets[ns+"/"+name]
	if !ok {
		return nil, "", fmt.Errorf("secret %s/%s not found", ns, name)
	}
	return s, "2", nil
}
func (f *statefulControlWriter) UpdateSecret(_ context.Context, ns, name string, data map[string][]byte) error {
	f.secrets[ns+"/"+name] = data
	return nil
}
func (f *statefulControlWriter) UpdateSecretVersion(_ context.Context, ns, name string, data map[string][]byte, _ string) error {
	f.secrets[ns+"/"+name] = data
	return nil
}
func (f *statefulControlWriter) CreateSecret(_ context.Context, ns, name string, data map[string][]byte) error {
	f.secrets[ns+"/"+name] = data
	return nil
}

func TestSyncOpenCodeProviderPopulatesProvisionedSecret(t *testing.T) {
	t.Setenv("GATEWAY_NAMESPACE", "routing")
	t.Setenv("INTEGRATIONS_NAMESPACE", "messaging")
	t.Setenv("OPENCODE_NAMESPACE", "automation")
	t.Setenv("LITELLM_URL", "http://litellm.routing:4000/")
	w := newStatefulControlWriter()
	w.secrets["automation/opencode-config"] = map[string][]byte{}
	w.configmaps["routing/litellm-config"] = map[string]string{"config.yaml": gatewayFixture}
	w.secrets["routing/litellm-keys"] = map[string][]byte{"LITELLM_MASTER_KEY": []byte("sk-master"), "SIGNAL_BOT_API_KEY": []byte("sk-signal")}
	w.secrets["messaging/signal-bot-runtime"] = map[string][]byte{"signal-account": []byte("+15550000001")}
	s := &server{writer: w}
	if err := s.syncOpenCodeProvider(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	pub, ok := w.secrets["automation/opencode-config"]
	if !ok {
		t.Fatal("opencode-config secret not created")
	}
	if !bytes.Contains(pub["opencode.json"], []byte("test-1")) {
		t.Error("generated picker must include gateway alias test-1")
	}
	if !bytes.Contains(pub["opencode.json"], []byte("http://litellm.routing:4000/v1")) {
		t.Error("generated config must use LITELLM_URL")
	}
	if !bytes.Contains(pub["opencode.json"], []byte("sk-master")) {
		t.Error("generated config must carry the gateway master key")
	}
	if got := string(w.secrets["messaging/signal-bot-runtime"]["gateway-api-key"]); got != "sk-signal" {
		t.Errorf("Signal gateway key = %q, want dedicated virtual key", got)
	}
	if got := string(w.secrets["messaging/signal-bot-runtime"]["signal-account"]); got != "+15550000001" {
		t.Error("Signal credential sync must preserve existing Secret fields")
	}
	if len(w.restarts) != 1 || w.restarts[0] != "automation/opencode" {
		t.Errorf("restarts = %v, want [automation/opencode]", w.restarts)
	}
}

func TestSyncOpenCodeProviderNoopWhenCurrent(t *testing.T) {
	t.Setenv("LITELLM_URL", "http://litellm:4000")
	w := newStatefulControlWriter()
	w.configmaps["gateway/litellm-config"] = map[string]string{"config.yaml": gatewayFixture}
	w.secrets["gateway/litellm-keys"] = map[string][]byte{"LITELLM_MASTER_KEY": []byte("sk-master"), "SIGNAL_BOT_API_KEY": []byte("sk-signal")}
	w.secrets["integrations/signal-bot-runtime"] = map[string][]byte{"gateway-api-key": []byte("sk-signal")}
	names, err := runtimes.GatewayModelNames([]byte(gatewayFixture))
	if err != nil {
		t.Fatal(err)
	}
	w.secrets["opencode/opencode-config"] = map[string][]byte{
		"opencode.json": runtimes.RenderOpenCodeConfig(names, "http://litellm:4000/v1", "sk-master"),
	}
	s := &server{writer: w}
	if err := s.syncOpenCodeProvider(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(w.restarts) != 0 {
		t.Errorf("no restart expected when opencode config is current, got %v", w.restarts)
	}
}

func TestSyncOpenCodeProviderFailsWithoutMasterKey(t *testing.T) {
	w := newStatefulControlWriter()
	w.configmaps["gateway/litellm-config"] = map[string]string{"config.yaml": gatewayFixture}
	w.secrets["gateway/litellm-keys"] = map[string][]byte{"OPENROUTER_API_KEY": []byte("x"), "SIGNAL_BOT_API_KEY": []byte("sk-signal")}
	w.secrets["integrations/signal-bot-runtime"] = map[string][]byte{}
	s := &server{writer: w}
	if err := s.syncOpenCodeProvider(context.Background()); err == nil {
		t.Fatal("missing master key must fail the reconcile")
	}
}

func TestApplyGatewayDocumentSkipsRolloutWhenRenderedConfigIsCurrent(t *testing.T) {
	t.Setenv("LITELLM_URL", "http://litellm:4000")
	w := newStatefulControlWriter()
	doc := litellmScope().DefaultDoc()
	rendered, err := runtimes.RenderGatewayConfig(runtimes.BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	w.configmaps["gateway/litellm-config"] = map[string]string{"config.yaml": string(rendered)}
	w.secrets["gateway/litellm-keys"] = map[string][]byte{"LITELLM_MASTER_KEY": []byte("sk-master"), "SIGNAL_BOT_API_KEY": []byte("sk-signal")}
	w.secrets["integrations/signal-bot-runtime"] = map[string][]byte{"gateway-api-key": []byte("sk-signal")}
	names, err := runtimes.GatewayModelNames(rendered)
	if err != nil {
		t.Fatal(err)
	}
	w.secrets["opencode/opencode-config"] = map[string][]byte{
		"opencode.json": runtimes.RenderOpenCodeConfig(names, "http://litellm:4000/v1", "sk-master"),
	}
	s := &server{writer: w}
	if err := s.applyDocument(context.Background(), litellmScope(), doc); err != nil {
		t.Fatalf("apply current gateway document: %v", err)
	}
	if len(w.restarts) != 0 {
		t.Fatalf("current desired state must not trigger a rollout, got %v", w.restarts)
	}
}

func TestApplyGatewayBreakerChangeIsHot(t *testing.T) {
	doc := litellmScope().normalizeDoc(nil)
	current, err := runtimes.RenderGatewayConfig(runtimes.BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	w := newStatefulControlWriter()
	w.configmaps["gateway/litellm-config"] = map[string]string{"config.yaml": string(current)}
	w.secrets["gateway/litellm-keys"] = map[string][]byte{
		"LITELLM_MASTER_KEY": []byte("sk-master"),
		"SIGNAL_BOT_API_KEY": []byte("sk-signal"),
	}
	w.secrets["integrations/signal-bot-runtime"] = map[string][]byte{"gateway-api-key": []byte("sk-signal")}
	names, err := runtimes.GatewayModelNames(current)
	if err != nil {
		t.Fatal(err)
	}
	w.secrets["opencode/opencode-config"] = map[string][]byte{
		"opencode.json": runtimes.RenderOpenCodeConfig(names, "http://litellm.test/v1", "sk-master"),
	}

	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.Path != "/config/update" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-master" {
			t.Error("hot update must authenticate with the master key")
		}
		var body map[string]map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		router := body["router_settings"]
		if router["allowed_fails"] != float64(0) || router["cooldown_time"] != float64(120) {
			t.Errorf("unexpected breaker payload: %#v", router)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"message":"updated"}`)),
			Header:     make(http.Header),
		}, nil
	})}

	doc["breaker_cooldown_seconds"] = float64(120)
	s := &server{writer: w, http: client, liteLLMURL: "http://litellm.test"}
	if err := s.applyDocument(context.Background(), litellmScope(), doc); err != nil {
		t.Fatalf("apply hot breaker settings: %v", err)
	}
	if requests != 1 {
		t.Fatalf("hot update requests = %d, want 1", requests)
	}
	if len(w.restarts) != 0 {
		t.Fatalf("breaker-only change must not roll the gateway, got %v", w.restarts)
	}
	if !strings.Contains(w.configmaps["gateway/litellm-config"]["config.yaml"], "cooldown_time: 120") {
		t.Error("durable ConfigMap was not updated with hot breaker policy")
	}
}

func TestApplyGatewayBreakerFailureRestoresDurableAndLiveConfig(t *testing.T) {
	doc := litellmScope().normalizeDoc(nil)
	current, err := runtimes.RenderGatewayConfig(runtimes.BootstrapConfig, doc)
	if err != nil {
		t.Fatal(err)
	}
	w := newStatefulControlWriter()
	w.configmaps["gateway/litellm-config"] = map[string]string{"config.yaml": string(current)}
	w.secrets["gateway/litellm-keys"] = map[string][]byte{
		"LITELLM_MASTER_KEY": []byte("sk-master"),
	}
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			return jsonResponse(http.StatusInternalServerError, `{}`), nil
		}
		return jsonResponse(http.StatusOK, `{}`), nil
	})}

	doc["breaker_cooldown_seconds"] = float64(120)
	s := &server{writer: w, http: client, liteLLMURL: "http://litellm.test"}
	err = s.applyDocument(context.Background(), litellmScope(), doc)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("error = %v, want original LiteLLM HTTP failure", err)
	}
	if requests != 2 {
		t.Fatalf("hot update requests = %d, want failed activation and rollback", requests)
	}
	if got := w.configmaps["gateway/litellm-config"]["config.yaml"]; got != string(current) {
		t.Error("failed hot activation must restore the previous ConfigMap")
	}
	if len(w.restarts) != 0 {
		t.Fatalf("failed breaker-only change must not roll the gateway, got %v", w.restarts)
	}
}

func TestApplySignalSettingsHotReloadsWithoutRestart(t *testing.T) {
	w := newStatefulControlWriter()
	w.configmaps["integrations/signal-bot-config"] = map[string]string{
		"mode": "single", "backend": "gateway", "gateway-model": "hybrid-general",
		"system-prompt": signalBotPrompt, "max-context": "8", "idle-nap-seconds": "300",
		"self-talk": "true", "audit-content": "false", "future-field": "preserved",
	}
	d := signalBotScope()
	doc := d.docFromConfigMap(w.configmaps["integrations/signal-bot-config"])
	doc["max-context"] = float64(12)
	s := &server{writer: w}
	if err := s.applyDocument(context.Background(), d, doc); err != nil {
		t.Fatalf("apply signal settings: %v", err)
	}
	got := w.configmaps["integrations/signal-bot-config"]
	if got["max-context"] != "12" {
		t.Errorf("max-context = %q, want 12", got["max-context"])
	}
	if got["future-field"] != "preserved" {
		t.Error("unknown ConfigMap fields must be preserved")
	}
	if len(w.restarts) != 0 {
		t.Errorf("Signal hot reload must not restart a deployment, got %v", w.restarts)
	}
}

func TestActivateGatewayCredentialWaitsForRollout(t *testing.T) {
	w := newStatefulControlWriter()
	s := &server{writer: w}
	if err := s.activateGatewayCredential(context.Background()); err != nil {
		t.Fatalf("activate gateway credential: %v", err)
	}
	if len(w.restarts) != 1 || w.restarts[0] != "gateway/litellm" {
		t.Fatalf("restarts = %v, want gateway/litellm", w.restarts)
	}
}
