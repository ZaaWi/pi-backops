package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
)

type IngressList struct {
	Items []struct {
		Metadata Metadata `json:"metadata"`
		Spec     struct {
			Rules []struct {
				Host string `json:"host"`
			} `json:"rules"`
		} `json:"spec"`
	} `json:"items"`
}
type JobList struct {
	Items []struct {
		Metadata Metadata                                `json:"metadata"`
		Status   struct{ Active, Succeeded, Failed int } `json:"status"`
	} `json:"items"`
}

func list[T any](ctx context.Context, k Reader, path string) (T, error) {
	var v T
	err := k.Get(ctx, path, &v)
	return v, err
}
func (k *Client) Nodes(ctx context.Context) (NodeList, error) {
	return list[NodeList](ctx, k, "/api/v1/nodes")
}
func (k *Client) Pods(ctx context.Context, ns string) (PodList, error) {
	return list[PodList](ctx, k, "/api/v1/namespaces/"+ns+"/pods")
}
func (k *Client) Services(ctx context.Context, ns string) (ServiceList, error) {
	return list[ServiceList](ctx, k, "/api/v1/namespaces/"+ns+"/services")
}
func (k *Client) Deployments(ctx context.Context, ns string) (DeploymentList, error) {
	return list[DeploymentList](ctx, k, "/apis/apps/v1/namespaces/"+ns+"/deployments")
}
func (k *Client) StatefulSets(ctx context.Context, ns string) (DeploymentList, error) {
	return list[DeploymentList](ctx, k, "/apis/apps/v1/namespaces/"+ns+"/statefulsets")
}
func (k *Client) Ingresses(ctx context.Context, ns string) (IngressList, error) {
	return list[IngressList](ctx, k, "/apis/networking.k8s.io/v1/namespaces/"+ns+"/ingresses")
}
func (k *Client) CronJobs(ctx context.Context, ns string) (CronJobList, error) {
	return list[CronJobList](ctx, k, "/apis/batch/v1/namespaces/"+ns+"/cronjobs")
}
func (k *Client) Jobs(ctx context.Context, ns string) (JobList, error) {
	return list[JobList](ctx, k, "/apis/batch/v1/namespaces/"+ns+"/jobs")
}
func (k *Client) Suspend(ctx context.Context, ns, name string) error {
	return k.suspend(ctx, ns, name, true)
}
func (k *Client) Resume(ctx context.Context, ns, name string) error {
	return k.suspend(ctx, ns, name, false)
}
func (k *Client) suspend(ctx context.Context, ns, name string, paused bool) error {
	if !Name.MatchString(ns) || !Name.MatchString(name) {
		return errors.New("invalid cronjob identity")
	}
	body, _ := json.Marshal(map[string]any{"spec": map[string]bool{"suspend": paused}})
	return k.Do(ctx, "PATCH", "/apis/batch/v1/namespaces/"+ns+"/cronjobs/"+name, "application/merge-patch+json", bytes.NewReader(body), nil)
}
