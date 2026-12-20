package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"labops/internal/k8s"
	"labops/internal/sanitize"
)

const (
	podLogsPath = "/api/internal/pods/logs"
	maxLogBody  = 32 << 10
)

// Keep this list in sync with the pod-log RoleBindings.
var podLogNamespaces = []string{"backops", "llm-router", "monitoring"}

type podLogResponse struct {
	Logs      string `json:"logs"`
	Truncated bool   `json:"truncated"`
}

func (s *server) podLogs(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid query")
		return
	}
	for key, values := range query {
		switch key {
		case "namespace", "pod", "container", "tail", "previous":
			if len(values) == 1 && values[0] != "" {
				continue
			}
		}
		writeJSONError(w, http.StatusBadRequest, "invalid query")
		return
	}
	namespace, pod, container := query.Get("namespace"), query.Get("pod"), query.Get("container")
	if !slices.Contains(podLogNamespaces, namespace) || !k8s.Name.MatchString(pod) ||
		(container != "" && !k8s.Name.MatchString(container)) {
		writeJSONError(w, http.StatusBadRequest, "invalid namespace, pod, or container")
		return
	}
	tail, previous := 50, false
	if value := query.Get("tail"); value != "" {
		tail, err = strconv.Atoi(value)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid tail")
			return
		}
		tail = min(max(tail, 1), 100)
	}
	if value := query.Get("previous"); value != "" {
		previous, err = strconv.ParseBool(value)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid previous")
			return
		}
	}

	raw, err := s.logs.PodLogs(r.Context(), namespace, pod, container, tail, previous, maxLogBody)
	if err != nil {
		var status *k8s.StatusError
		if errors.As(err, &status) && (status.Code == http.StatusNotFound || status.Code == http.StatusBadRequest) {
			message := "pod or container logs unavailable"
			if previous && status.Code == http.StatusBadRequest {
				message = "no previous terminated container logs available"
			}
			writeJSONError(w, status.Code, message)
		} else {
			writeJSONError(w, http.StatusBadGateway, "pod logs unavailable")
		}
		return
	}

	truncated := len(raw) == maxLogBody
	// Kubernetes can stop midway through a line when it reaches limitBytes.
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
		truncated = true
	}
	clean := sanitize.Logs(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(raw)))

	// Account for JSON escaping and the response fields before writing anything.
	empty, _ := json.Marshal(podLogResponse{})
	budget := maxLogBody - len(empty)
	var logs strings.Builder
	lines := 0
	for line := range strings.SplitAfterSeq(clean, "\n") {
		if line == "" {
			break
		}
		encoded, _ := json.Marshal(line)
		budget -= len(encoded) - 2
		if lines == tail || budget < 0 {
			truncated = true
			break
		}
		logs.WriteString(line)
		lines++
	}
	body, _ := json.Marshal(podLogResponse{Logs: logs.String(), Truncated: truncated})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
