// kubeops.go — the mutating surface of the LabOps Kubernetes client.
//
// The control panel uses resource-scoped RBAC. The backup reconciler also
// creates batch Jobs under a separate namespaced Role. Its queue and policy
// checks live in backup_jobs.go.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// kubeWriter is the narrow mutating surface LabOps needs for the control
// panel. It intentionally exposes no generic resource write.
type kubeWriter interface {
	GetConfigMap(context.Context, string, string) (map[string]string, string, error)
	UpdateConfigMap(context.Context, string, string, map[string]string) error
	RolloutRestart(context.Context, string, string) error
	WaitRollout(context.Context, string, string, time.Duration) error
	GetSecret(context.Context, string, string) (map[string][]byte, string, error)
	UpdateSecret(context.Context, string, string, map[string][]byte) error
	UpdateSecretVersion(context.Context, string, string, map[string][]byte, string) error
	CreateSecret(context.Context, string, string, map[string][]byte) error
}

func secretDataIsSet(data map[string][]byte, key string) bool {
	v, ok := data[key]
	return ok && len(v) > 0 && string(v) != "" && string(v) != "unused"
}

type kubeStatusError struct {
	code    int
	message string
}

func (e *kubeStatusError) Error() string { return e.message }

func (k *kubeClient) do(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, k.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+k.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return &kubeStatusError{resp.StatusCode, fmt.Sprintf("kubernetes %s %s: status=%d: %s", method, path, resp.StatusCode, string(respBody))}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

type secretDoc struct {
	Metadata metadata          `json:"metadata"`
	Data     map[string][]byte `json:"data"`
	Type     string            `json:"type"`
}

func (k *kubeClient) GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, string, error) {
	var s struct {
		Metadata metadata          `json:"metadata"`
		Data     map[string][]byte `json:"data"`
	}
	if err := k.Get(ctx, "/api/v1/namespaces/"+namespace+"/secrets/"+name, &s); err != nil {
		return nil, "", err
	}
	return s.Data, s.Metadata.ResourceVersion, nil
}

func (k *kubeClient) UpdateSecret(ctx context.Context, namespace, name string, data map[string][]byte) error {
	if len(data) == 0 {
		return fmt.Errorf("refusing empty secret update for %s/%s", namespace, name)
	}
	_, rv, err := k.GetSecret(ctx, namespace, name)
	if err != nil {
		return fmt.Errorf("secret precondition read: %w", err)
	}
	return k.UpdateSecretVersion(ctx, namespace, name, data, rv)
}

// UpdateSecretVersion applies a compare-and-swap update. Callers that build a
// structured document from an earlier read pass that resourceVersion so a
// concurrent operator edit returns 409 instead of being silently overwritten.
func (k *kubeClient) UpdateSecretVersion(ctx context.Context, namespace, name string, data map[string][]byte, rv string) error {
	if len(data) == 0 {
		return fmt.Errorf("refusing empty secret update for %s/%s", namespace, name)
	}
	if rv == "" {
		return fmt.Errorf("secret resourceVersion is required for %s/%s", namespace, name)
	}
	body, err := json.Marshal(secretDoc{
		Metadata: metadata{Name: name, Namespace: namespace, ResourceVersion: rv},
		Data:     data,
		Type:     "Opaque",
	})
	if err != nil {
		return fmt.Errorf("marshal secret: %w", err)
	}
	return k.do(ctx, http.MethodPut,
		"/api/v1/namespaces/"+namespace+"/secrets/"+name,
		"application/json", bytes.NewReader(body), nil)
}

func (k *kubeClient) CreateSecret(ctx context.Context, namespace, name string, data map[string][]byte) error {
	if len(data) == 0 {
		return fmt.Errorf("refusing empty secret create for %s/%s", namespace, name)
	}
	body, err := json.Marshal(secretDoc{
		Metadata: metadata{Name: name, Namespace: namespace},
		Data:     data,
		Type:     "Opaque",
	})
	if err != nil {
		return fmt.Errorf("marshal secret: %w", err)
	}
	return k.do(ctx, http.MethodPost,
		"/api/v1/namespaces/"+namespace+"/secrets",
		"application/json", bytes.NewReader(body), nil)
}

func (k *kubeClient) GetConfigMap(ctx context.Context, namespace, name string) (map[string]string, string, error) {
	var cm configMap
	if err := k.Get(ctx, "/api/v1/namespaces/"+namespace+"/configmaps/"+name, &cm); err != nil {
		return nil, "", err
	}
	return cm.Data, cm.Metadata.ResourceVersion, nil
}

func (k *kubeClient) UpdateConfigMap(ctx context.Context, namespace, name string, data map[string]string) error {
	if len(data) == 0 {
		return fmt.Errorf("refusing empty configmap update for %s/%s", namespace, name)
	}
	_, rv, err := k.GetConfigMap(ctx, namespace, name)
	if err != nil {
		return fmt.Errorf("configmap precondition read: %w", err)
	}
	body, err := json.Marshal(configMap{
		Metadata: metadata{Name: name, Namespace: namespace, ResourceVersion: rv},
		Data:     data,
	})
	if err != nil {
		return fmt.Errorf("marshal configmap: %w", err)
	}
	return k.do(ctx, http.MethodPut,
		"/api/v1/namespaces/"+namespace+"/configmaps/"+name,
		"application/json", bytes.NewReader(body), nil)
}

// RolloutRestart touches the deployment's pod template so a config change is
// picked up by the running proxy.
func (k *kubeClient) RolloutRestart(ctx context.Context, namespace, name string) error {
	patch := map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": map[string]string{"kubectl.kubernetes.io/restartedAt": restartedAt()},
				},
			},
		},
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("marshal restart patch: %w", err)
	}
	return k.do(ctx, http.MethodPatch,
		"/apis/apps/v1/namespaces/"+namespace+"/deployments/"+name,
		"application/strategic-merge-patch+json", bytes.NewReader(body), nil)
}

// WaitRollout blocks until the deployment reaches its desired replica count or
// returns an error on timeout. This is the "Verify" step of the change protocol.
func (k *kubeClient) WaitRollout(ctx context.Context, namespace, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		var single struct {
			Metadata struct {
				Generation int64 `json:"generation"`
			} `json:"metadata"`
			Spec struct {
				Replicas *int `json:"replicas"`
			} `json:"spec"`
			Status struct {
				ObservedGeneration int64 `json:"observedGeneration"`
				Replicas           int   `json:"replicas"`
				UpdatedReplicas    int   `json:"updatedReplicas"`
				AvailableReplicas  int   `json:"availableReplicas"`
				ReadyReplicas      int   `json:"readyReplicas"`
			} `json:"status"`
		}
		if err := k.Get(ctx, "/apis/apps/v1/namespaces/"+namespace+"/deployments/"+name, &single); err != nil {
			lastErr = err
		} else {
			desired := 0
			if single.Spec.Replicas != nil {
				desired = *single.Spec.Replicas
			}
			if desired > 0 && single.Status.ObservedGeneration >= single.Metadata.Generation &&
				single.Status.AvailableReplicas >= desired &&
				single.Status.UpdatedReplicas >= desired && single.Status.ReadyReplicas >= desired {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	if lastErr != nil {
		return fmt.Errorf("rollout verify: %w", lastErr)
	}
	return fmt.Errorf("rollout verify: deployment %s/%s not available within %s", namespace, name, timeout)
}

const backupSecretPath = "/api/v1/namespaces/backops/secrets/backup-credentials"

type backupSecret struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		CreationTimestamp *time.Time        `json:"creationTimestamp,omitempty"`
		Name              string            `json:"name"`
		Namespace         string            `json:"namespace"`
		ResourceVersion   string            `json:"resourceVersion,omitempty"`
		Labels            map[string]string `json:"labels"`
	} `json:"metadata"`
	Type string            `json:"type"`
	Data map[string][]byte `json:"data"`
}

func (k *kubeClient) backupCredentials(ctx context.Context) (*backupSecret, error) {
	var doc backupSecret
	err := k.do(ctx, http.MethodGet, backupSecretPath, "", nil, &doc)
	if status, ok := err.(*kubeStatusError); ok && status.code == http.StatusNotFound {
		return nil, nil
	}
	if err != nil || doc.Metadata.ResourceVersion == "" {
		return nil, fmt.Errorf("cannot read backup credentials")
	}
	return &doc, nil
}

// CreateOrUpdateSecret only writes the worker credential contract. A named
// apply PATCH can bootstrap it without permission to POST arbitrary Secrets.
// Subsequent edits require the resourceVersion observed under the queue lock.
func (k *kubeClient) CreateOrUpdateSecret(ctx context.Context, mode, rv string, config, password []byte) error {
	if !credentialMode(mode) || len(config) == 0 || len(password) == 0 {
		return errInvalidBackup
	}
	doc := backupSecret{APIVersion: "v1", Kind: "Secret", Type: "Opaque", Data: map[string][]byte{
		"rclone.conf": config, "RESTIC_PASSWORD": password,
	}}
	doc.Metadata.Name, doc.Metadata.Namespace = "backup-credentials", "backops"
	doc.Metadata.Labels = map[string]string{remoteTypeLabel: mode}
	doc.Metadata.ResourceVersion = rv
	body, err := json.Marshal(doc)
	if err != nil {
		return errInvalidBackup
	}
	if rv == "" {
		err = k.do(ctx, http.MethodPatch, backupSecretPath+"?fieldManager=labops-backups", "application/apply-patch+yaml", bytes.NewReader(body), nil)
	} else {
		err = k.do(ctx, http.MethodPut, backupSecretPath, "application/json", bytes.NewReader(body), nil)
	}
	// Kubernetes admission failures may echo the request.
	if err != nil {
		return fmt.Errorf("cannot save backup credentials")
	}
	return nil
}
