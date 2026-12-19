package k8s

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

func (k *Client) PodLogs(ctx context.Context, namespace, pod, container string, tail int, previous bool, limit int) ([]byte, error) {
	query := url.Values{
		"tailLines":  {strconv.Itoa(tail)},
		"previous":   {strconv.FormatBool(previous)},
		"limitBytes": {strconv.Itoa(limit)},
	}
	if container != "" {
		query.Set("container", container)
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods/" + url.PathEscape(pod) + "/log?" + query.Encode()
	resp, err := k.request(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, int64(limit)))
}
