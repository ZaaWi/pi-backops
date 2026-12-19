package compute

import (
	"context"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"labops/internal/k8s"
)

type NodeSummary struct {
	Name     string            `json:"name"`
	Ready    bool              `json:"ready"`
	Version  string            `json:"version"`
	Arch     string            `json:"arch"`
	OS       string            `json:"os"`
	Capacity map[string]string `json:"capacity"`
}

type WorkloadSummary struct {
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Desired   int      `json:"desired"`
	Ready     int      `json:"ready"`
	Available int      `json:"available"`
	Updated   int      `json:"updated"`
	Images    []string `json:"images"`
}

type ServiceSummary struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	ClusterIP string `json:"clusterIP"`
	Ports     []int  `json:"ports"`
}

type AutomationSummary struct {
	Namespace        string `json:"namespace"`
	Name             string `json:"name"`
	Schedule         string `json:"schedule"`
	Suspended        bool   `json:"suspended"`
	Active           int    `json:"active"`
	LastScheduleTime string `json:"lastScheduleTime,omitempty"`
}

type RuntimeSummary struct {
	Namespace       string   `json:"namespace"`
	Name            string   `json:"name"`
	ResourceVersion string   `json:"resourceVersion"`
	Fields          []string `json:"fields"`
}

type WarningSummary struct {
	Namespace string `json:"namespace"`
	Message   string `json:"message"`
	Reason    string `json:"reason,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Name      string `json:"name,omitempty"`
}

type Overview struct {
	GeneratedAt time.Time           `json:"generatedAt"`
	ReadOnly    bool                `json:"readOnly"`
	Nodes       []NodeSummary       `json:"nodes"`
	Workloads   []WorkloadSummary   `json:"workloads"`
	Pods        []PodSummary        `json:"pods"`
	Services    []ServiceSummary    `json:"services"`
	Automations []AutomationSummary `json:"automations"`
	Runtime     []RuntimeSummary    `json:"runtime"`
	Warnings    []WarningSummary    `json:"warnings"`
}

func Collect(ctx context.Context, api k8s.Reader, o *Overview, namespace string) {
	for _, kind := range []string{"deployments", "statefulsets"} {
		var deployments k8s.DeploymentList
		path := "/apis/apps/v1/namespaces/" + namespace + "/" + kind
		if err := api.Get(ctx, path, &deployments); err != nil {
			o.Warnings = append(o.Warnings, WarningSummary{Namespace: namespace, Message: "deployments: " + err.Error()})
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
				o.Workloads = append(o.Workloads, WorkloadSummary{Kind: kind, Namespace: namespace, Name: d.Metadata.Name, Desired: desired, Ready: d.Status.ReadyReplicas, Available: available, Updated: d.Status.UpdatedReplicas, Images: images})
			}
		}
	}

	var services k8s.ServiceList
	if err := api.Get(ctx, "/api/v1/namespaces/"+namespace+"/services", &services); err == nil {
		for _, svc := range services.Items {
			ports := make([]int, 0, len(svc.Spec.Ports))
			for _, port := range svc.Spec.Ports {
				ports = append(ports, port.Port)
			}
			o.Services = append(o.Services, ServiceSummary{Namespace: namespace, Name: svc.Metadata.Name, Type: svc.Spec.Type, ClusterIP: svc.Spec.ClusterIP, Ports: ports})
		}
	} else {
		o.Warnings = append(o.Warnings, WarningSummary{Namespace: namespace, Message: "services: " + err.Error()})
	}

	var jobs k8s.CronJobList
	if err := api.Get(ctx, "/apis/batch/v1/namespaces/"+namespace+"/cronjobs", &jobs); err == nil {
		for _, job := range jobs.Items {
			suspended := false
			if job.Spec.Suspend != nil {
				suspended = *job.Spec.Suspend
			}
			o.Automations = append(o.Automations, AutomationSummary{Namespace: namespace, Name: job.Metadata.Name, Schedule: job.Spec.Schedule, Suspended: suspended, Active: len(job.Status.Active), LastScheduleTime: job.Status.LastScheduleTime})
		}
	} else if slices.Contains(strings.Split(os.Getenv("CRONJOB_NAMESPACES"), ","), namespace) {
		o.Warnings = append(o.Warnings, WarningSummary{Namespace: namespace, Message: "cronjobs: " + err.Error()})
	}
}

func ConfigSummary(ctx context.Context, api k8s.Reader, o *Overview, namespace, name string) {
	var cm k8s.ConfigMap
	if err := api.Get(ctx, "/api/v1/namespaces/"+namespace+"/configmaps/"+name, &cm); err != nil {
		o.Warnings = append(o.Warnings, WarningSummary{Namespace: namespace, Message: name + ": " + err.Error()})
		return
	}
	fields := make([]string, 0, len(cm.Data))
	for key := range cm.Data {
		fields = append(fields, key)
	}
	sort.Strings(fields)
	o.Runtime = append(o.Runtime, RuntimeSummary{Namespace: namespace, Name: name, ResourceVersion: cm.Metadata.ResourceVersion, Fields: fields})
}
