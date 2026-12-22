// Package dockerro is a minimal read-only client of the Docker Engine API,
// scoped to the containers of one Compose project. It only issues GET
// requests on the local Unix socket.
package dockerro

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"opsight/internal/readonly"
)

const projectLabel = "com.docker.compose.project"
const serviceLabel = "com.docker.compose.service"

// Client reads the state and logs of the containers of one Compose project.
type Client struct {
	project string
	hc      *http.Client
}

// SocketPath returns the Docker socket to use: the override if set, a
// unix:// DOCKER_HOST, or the first of the usual locations that exists.
func SocketPath(override string) string {
	if override != "" {
		return override
	}
	if host := os.Getenv("DOCKER_HOST"); strings.HasPrefix(host, "unix://") {
		return strings.TrimPrefix(host, "unix://")
	}
	candidates := []string{"/var/run/docker.sock"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".docker", "run", "docker.sock"))
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return candidates[0]
}

// New returns a client for the Compose project, talking to the Docker
// socket at socket.
func New(socket, project string) *Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}
	return NewWithTransport(&http.Transport{DialContext: dial}, project)
}

// NewWithTransport is New with a caller-supplied transport (tests).
func NewWithTransport(base http.RoundTripper, project string) *Client {
	return &Client{project: project, hc: &http.Client{Transport: readonly.Transport{Base: base}}}
}

// Service is one container of the project.
type Service struct {
	Service   string `json:"service"`
	Container string `json:"container"`
	Image     string `json:"image"`
	State     string `json:"state"`  // running, paused, exited, restarting...
	Health    string `json:"health"` // healthy, unhealthy, starting or none
	Status    string `json:"status"` // human-readable, e.g. "Up 2 hours (healthy)"
	id        string
}

func (c *Client) get(ctx context.Context, path string, query url.Values) (*http.Response, error) {
	u := "http://docker" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker unreachable: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("docker answered HTTP %d", res.StatusCode)
	}
	return res, nil
}

// Services lists the containers of the project, running or not.
func (c *Client) Services(ctx context.Context) ([]Service, error) {
	filters, _ := json.Marshal(map[string][]string{"label": {projectLabel + "=" + c.project}})
	res, err := c.get(ctx, "/containers/json", url.Values{"all": {"true"}, "filters": {string(filters)}})
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := readonly.ReadAll(res.Body, 1<<20)
	if err != nil {
		return nil, err
	}
	var containers []struct {
		ID     string            `json:"Id"`
		Names  []string          `json:"Names"`
		Image  string            `json:"Image"`
		State  string            `json:"State"`
		Status string            `json:"Status"`
		Labels map[string]string `json:"Labels"`
	}
	if err := json.Unmarshal(body, &containers); err != nil {
		return nil, err
	}
	services := make([]Service, 0, len(containers))
	for _, ct := range containers {
		// The filter is applied by Docker; it is checked again here so the
		// project boundary does not rest on the daemon alone.
		if ct.Labels[projectLabel] != c.project {
			continue
		}
		name := ""
		if len(ct.Names) > 0 {
			name = strings.TrimPrefix(ct.Names[0], "/")
		}
		services = append(services, Service{
			Service: ct.Labels[serviceLabel], Container: name, Image: ct.Image,
			State: ct.State, Health: health(ct.Status), Status: ct.Status, id: ct.ID,
		})
	}
	sort.Slice(services, func(i, j int) bool { return services[i].Container < services[j].Container })
	return services, nil
}

func health(status string) string {
	switch {
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	}
	return "none"
}

// ErrUnknownService reports a service that is not part of the project.
var ErrUnknownService = errors.New("unknown service")

// Logs returns the last lines (at most tail) written by a service since the
// given time, stdout and stderr merged in arrival order. It reads at most
// maxBytes from Docker; truncated reports that the output was cut there.
func (c *Client) Logs(ctx context.Context, service string, since time.Time, tail int, maxBytes int64) (lines []string, truncated bool, err error) {
	services, err := c.Services(ctx)
	if err != nil {
		return nil, false, err
	}
	var ids []string
	for _, s := range services {
		if s.Service == service {
			ids = append(ids, s.id)
		}
	}
	if len(ids) == 0 {
		return nil, false, ErrUnknownService
	}
	for _, id := range ids {
		res, err := c.get(ctx, "/containers/"+url.PathEscape(id)+"/logs", url.Values{
			"stdout": {"1"}, "stderr": {"1"}, "tail": {strconv.Itoa(tail)},
			"since": {strconv.FormatInt(since.Unix(), 10)},
		})
		if err != nil {
			return nil, false, err
		}
		raw, readErr := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
		_ = res.Body.Close()
		if readErr != nil {
			return nil, false, readErr
		}
		if int64(len(raw)) > maxBytes {
			raw, truncated = raw[:maxBytes], true
		}
		text := demux(raw)
		for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
			if line != "" {
				lines = append(lines, strings.TrimRight(line, "\r"))
			}
		}
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	return lines, truncated, nil
}

// demux decodes Docker's multiplexed log stream: frames of an 8-byte header
// (stream type, three zero bytes, big-endian payload size) and a payload.
// Containers started with a TTY send raw text, which is returned as is.
func demux(raw []byte) string {
	var out bytes.Buffer
	rest := raw
	for len(rest) >= 8 {
		if rest[0] > 2 || rest[1] != 0 || rest[2] != 0 || rest[3] != 0 {
			return string(raw) // not multiplexed
		}
		size := int(binary.BigEndian.Uint32(rest[4:8]))
		rest = rest[8:]
		if size > len(rest) {
			size = len(rest) // frame cut by the size limit
		}
		out.Write(rest[:size])
		rest = rest[size:]
	}
	return out.String()
}
