package compute

import (
	"context"

	"labops/internal/k8s"
	"labops/internal/sanitize"
)

type PodSummary struct {
	Namespace  string   `json:"namespace"`
	Name       string   `json:"name"`
	Phase      string   `json:"phase"`
	Containers []string `json:"containers"`
	Restarts   int      `json:"restarts"`
}

func CollectDiagnostics(ctx context.Context, api k8s.Reader, o *Overview, namespace string) {
	base := "/api/v1/namespaces/" + namespace
	var pods k8s.PodList
	if err := api.Get(ctx, base+"/pods", &pods); err != nil {
		o.Warnings = append(o.Warnings, WarningSummary{Namespace: namespace, Message: "pod inventory unavailable"})
	}
	for _, pod := range pods.Items {
		summary := PodSummary{Namespace: namespace, Name: pod.Metadata.Name, Phase: pod.Status.Phase}
		for _, container := range pod.Spec.Containers {
			summary.Containers = append(summary.Containers, container.Name)
		}
		for _, status := range pod.Status.ContainerStatuses {
			summary.Restarts += status.RestartCount
		}
		o.Pods = append(o.Pods, summary)
	}
	var events struct {
		Metadata struct {
			Continue string `json:"continue"`
		} `json:"metadata"`
		Items []struct {
			Type           string `json:"type"`
			Reason         string `json:"reason"`
			Message        string `json:"message"`
			InvolvedObject struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"involvedObject"`
		} `json:"items"`
	}
	if err := api.Get(ctx, base+"/events?fieldSelector=type%3DWarning&limit=20", &events); err != nil {
		o.Warnings = append(o.Warnings, WarningSummary{Namespace: namespace, Message: "warning events unavailable"})
		return
	}
	for _, event := range events.Items {
		if event.Type == "Warning" {
			o.Warnings = append(o.Warnings, WarningSummary{
				Namespace: namespace, Message: sanitize.Text(event.Message), Reason: event.Reason,
				Kind: event.InvolvedObject.Kind, Name: event.InvolvedObject.Name,
			})
		}
	}
	if events.Metadata.Continue != "" {
		o.Warnings = append(o.Warnings, WarningSummary{Namespace: namespace, Message: "warning events limited to 20 per namespace"})
	}
}
