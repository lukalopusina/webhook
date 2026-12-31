package live

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Container is one container of the Compose project.
type Container struct {
	ID      string
	Service string
	Number  int
	State   string // Docker's state: running, exited, ...
	Status  string // e.g. "Up 3 minutes (healthy)", "Exited (137) 2 seconds ago"
}

// Docker is a minimal client of the Docker API on a Unix socket.
type Docker struct {
	project string
	client  *http.Client
}

func NewDocker(socket, project string) *Docker {
	return &Docker{project: project, client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

// List returns the service containers of the project, without one-off
// `compose run` containers.
func (d *Docker) List(ctx context.Context) ([]Container, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	filters, err := json.Marshal(map[string][]string{"label": {
		"com.docker.compose.project=" + d.project,
		"com.docker.compose.oneoff=False",
	}})
	if err != nil {
		return nil, err
	}
	body, err := d.do(ctx, http.MethodGet, "/containers/json?all=1&filters="+url.QueryEscape(string(filters)))
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID     string `json:"Id"`
		State  string
		Status string
		Labels map[string]string
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode container list: %w", err)
	}
	out := make([]Container, 0, len(raw))
	for _, c := range raw {
		n, err := strconv.Atoi(c.Labels["com.docker.compose.container-number"])
		if err != nil {
			continue
		}
		out = append(out, Container{
			ID: c.ID, Service: c.Labels["com.docker.compose.service"], Number: n,
			State: c.State, Status: c.Status,
		})
	}
	return out, nil
}

func (d *Docker) Start(ctx context.Context, containerID string) error {
	_, err := d.do(ctx, http.MethodPost, "/containers/"+containerID+"/start")
	return err
}

// Stop sends SIGTERM and waits for the container's own grace period.
func (d *Docker) Stop(ctx context.Context, containerID string) error {
	_, err := d.do(ctx, http.MethodPost, "/containers/"+containerID+"/stop")
	return err
}

func (d *Docker) Kill(ctx context.Context, containerID string) error {
	_, err := d.do(ctx, http.MethodPost, "/containers/"+containerID+"/kill?signal=SIGKILL")
	return err
}

func (d *Docker) do(ctx context.Context, method, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	// 304: the container is already in the requested state.
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		return nil, fmt.Errorf("docker: %s %s: %s", method, strings.SplitN(path, "?", 2)[0], strings.TrimSpace(string(body)))
	}
	return body, nil
}
