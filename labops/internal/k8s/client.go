package k8s

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	serviceAccountToken = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	serviceAccountCA    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

type Reader interface {
	Get(context.Context, string, any) error
}

type Client struct {
	BaseURL   string
	TokenPath string
	mu        sync.Mutex
	token     string
	expires   time.Time
	HTTP      *http.Client
}

func New() (*Client, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")
	if host == "" || port == "" {
		return nil, errors.New("missing Kubernetes service address")
	}
	kubernetesURL := "https://" + net.JoinHostPort(host, port)
	caBytes, err := os.ReadFile(serviceAccountCA)
	if err != nil {
		return nil, fmt.Errorf("read service-account CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caBytes) {
		return nil, errors.New("append service-account CA: no certificate found")
	}
	return &Client{
		BaseURL:   kubernetesURL,
		TokenPath: serviceAccountToken,
		HTTP: &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		}, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func (k *Client) Get(ctx context.Context, path string, out any) error {
	return k.Do(ctx, http.MethodGet, path, "", nil, out)
}

type Metadata struct {
	Name            string `json:"name"`
	Namespace       string `json:"namespace"`
	ResourceVersion string `json:"resourceVersion"`
}

type NodeList struct {
	Items []struct {
		Metadata Metadata `json:"metadata"`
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

type ContainerSpec struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

type DeploymentList struct {
	Items []struct {
		Metadata Metadata `json:"metadata"`
		Spec     struct {
			Replicas *int `json:"replicas"`
			Template struct {
				Spec struct {
					Containers []ContainerSpec `json:"containers"`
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

type PodList struct {
	Items []struct {
		Metadata Metadata `json:"metadata"`
		Spec     struct {
			Containers []ContainerSpec `json:"containers"`
		} `json:"spec"`
		Status struct {
			Phase             string `json:"phase"`
			ContainerStatuses []struct {
				Ready        bool `json:"ready"`
				RestartCount int  `json:"restartCount"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

type ServiceList struct {
	Items []struct {
		Metadata Metadata `json:"metadata"`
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

type CronJobList struct {
	Items []struct {
		Metadata Metadata `json:"metadata"`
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

type ConfigMap struct {
	Metadata Metadata          `json:"metadata"`
	Data     map[string]string `json:"data"`
}

// Writer is the narrow mutating surface LabOps needs for the control
// panel. It intentionally exposes no generic resource write.
type Writer interface {
	GetConfigMap(context.Context, string, string) (map[string]string, string, error)
	UpdateConfigMap(context.Context, string, string, map[string]string, string) error
	RolloutRestart(context.Context, string, string) error
	WaitRollout(context.Context, string, string, time.Duration) error
	GetSecret(context.Context, string, string) (map[string][]byte, string, error)

	UpdateSecretVersion(context.Context, string, string, map[string][]byte, string) error
}

func SecretDataIsSet(data map[string][]byte, key string) bool {
	v, ok := data[key]
	return ok && len(v) > 0 && string(v) != "" && string(v) != "unused"
}

type StatusError struct {
	Code    int
	message string
}

func (e *StatusError) Error() string { return e.message }

func (k *Client) Do(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	resp, err := k.request(ctx, method, path, contentType, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

func (k *Client) request(ctx context.Context, method, path, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, k.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	if k.TokenPath != "" {
		token, err := k.bearer()
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := k.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, &StatusError{resp.StatusCode, fmt.Sprintf("kubernetes %s: status=%d", method, resp.StatusCode)}
	}
	return resp, nil
}

type SecretDoc struct {
	Metadata Metadata          `json:"metadata"`
	Data     map[string][]byte `json:"data"`
	Type     string            `json:"type"`
}

func (k *Client) GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, string, error) {
	var s struct {
		Metadata Metadata          `json:"metadata"`
		Data     map[string][]byte `json:"data"`
	}
	if err := k.Get(ctx, "/api/v1/namespaces/"+namespace+"/secrets/"+name, &s); err != nil {
		return nil, "", err
	}
	return s.Data, s.Metadata.ResourceVersion, nil
}

// UpdateSecretVersion applies a compare-and-swap update. Callers that build a
// structured document from an earlier read pass that resourceVersion so a
// concurrent operator edit returns 409 instead of being silently overwritten.
func (k *Client) UpdateSecretVersion(ctx context.Context, namespace, name string, data map[string][]byte, rv string) error {
	if len(data) == 0 {
		return fmt.Errorf("refusing empty secret update for %s/%s", namespace, name)
	}
	if rv == "" {
		return fmt.Errorf("secret resourceVersion is required for %s/%s", namespace, name)
	}
	body, err := json.Marshal(SecretDoc{
		Metadata: Metadata{Name: name, Namespace: namespace, ResourceVersion: rv},
		Data:     data,
		Type:     "Opaque",
	})
	if err != nil {
		return fmt.Errorf("marshal secret: %w", err)
	}
	return k.Do(ctx, http.MethodPut,
		"/api/v1/namespaces/"+namespace+"/secrets/"+name,
		"application/json", bytes.NewReader(body), nil)
}

func (k *Client) GetConfigMap(ctx context.Context, namespace, name string) (map[string]string, string, error) {
	var cm ConfigMap
	if err := k.Get(ctx, "/api/v1/namespaces/"+namespace+"/configmaps/"+name, &cm); err != nil {
		return nil, "", err
	}
	return cm.Data, cm.Metadata.ResourceVersion, nil
}

func (k *Client) UpdateConfigMap(ctx context.Context, namespace, name string, data map[string]string, rv string) error {
	if rv == "" {
		return errors.New("missing resourceVersion")
	}
	if len(data) == 0 {
		return fmt.Errorf("refusing empty configmap update for %s/%s", namespace, name)
	}
	body, err := json.Marshal(ConfigMap{
		Metadata: Metadata{Name: name, Namespace: namespace, ResourceVersion: rv},
		Data:     data,
	})
	if err != nil {
		return fmt.Errorf("marshal configmap: %w", err)
	}
	return k.Do(ctx, http.MethodPut,
		"/api/v1/namespaces/"+namespace+"/configmaps/"+name,
		"application/json", bytes.NewReader(body), nil)
}

// RolloutRestart touches the deployment's pod template so a config change is
// picked up by the running proxy.
func (k *Client) RolloutRestart(ctx context.Context, namespace, name string) error {
	return k.Restart(ctx, namespace, "deployments", name)
}
func (k *Client) Restart(ctx context.Context, namespace, kind, name string) error {
	if !Name.MatchString(name) || !Name.MatchString(namespace) || (kind != "deployments" && kind != "statefulsets") {
		return errors.New("invalid workload identity")
	}
	patch := map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": map[string]string{"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339Nano)},
				},
			},
		},
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("marshal restart patch: %w", err)
	}
	return k.Do(ctx, http.MethodPatch,
		"/apis/apps/v1/namespaces/"+namespace+"/"+kind+"/"+name,
		"application/strategic-merge-patch+json", bytes.NewReader(body), nil)
}

// WaitRollout blocks until the deployment reaches its desired replica count or
// returns an error on timeout. This is the "Verify" step of the change protocol.
func (k *Client) WaitRollout(ctx context.Context, namespace, name string, timeout time.Duration) error {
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

const BackupSecretPath = "/api/v1/namespaces/backops/secrets/backup-credentials"

type BackupSecret struct {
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

func (k *Client) BackupCredentials(ctx context.Context) (*BackupSecret, error) {
	var doc BackupSecret
	err := k.Do(ctx, http.MethodGet, BackupSecretPath, "", nil, &doc)
	if status, ok := err.(*StatusError); ok && status.Code == http.StatusNotFound {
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
func (k *Client) CreateOrUpdateSecret(ctx context.Context, mode, rv string, config, password []byte) error {
	if mode != "google_drive" && mode != "s3" && mode != "custom_rclone" || len(config) == 0 || len(password) == 0 {
		return errors.New("invalid backup credentials")
	}
	doc := BackupSecret{APIVersion: "v1", Kind: "Secret", Type: "Opaque", Data: map[string][]byte{
		"rclone.conf": config, "RESTIC_PASSWORD": password,
	}}
	doc.Metadata.Name, doc.Metadata.Namespace = "backup-credentials", "backops"
	doc.Metadata.Labels = map[string]string{"backops.io/remote-type": mode}
	doc.Metadata.ResourceVersion = rv
	body, err := json.Marshal(doc)
	if err != nil {
		return errors.New("invalid backup credentials")
	}
	if rv == "" {
		err = k.Do(ctx, http.MethodPatch, BackupSecretPath+"?fieldManager=labops-backups", "application/apply-patch+yaml", bytes.NewReader(body), nil)
	} else {
		err = k.Do(ctx, http.MethodPut, BackupSecretPath, "application/json", bytes.NewReader(body), nil)
	}
	// Kubernetes admission failures may echo the request.
	if err != nil {
		return fmt.Errorf("cannot save backup credentials")
	}
	return nil
}

func (k *Client) bearer() (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if time.Now().Before(k.expires) {
		return k.token, nil
	}
	b, e := os.ReadFile(k.TokenPath)
	if e != nil || len(bytes.TrimSpace(b)) == 0 {
		return "", errors.New("service account token unavailable")
	}
	k.token = strings.TrimSpace(string(b))
	k.expires = time.Now().Add(30 * time.Second)
	return k.token, nil
}

var Name = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
