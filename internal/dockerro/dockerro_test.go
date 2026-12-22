package dockerro

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func frame(stream byte, text string) []byte {
	header := make([]byte, 8)
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(text))) //nolint:gosec // test payloads are tiny
	return append(header, text...)
}

// fakeDocker serves the two endpoints the client uses and records methods.
func fakeDocker(t *testing.T, logs []byte) (*Client, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/containers/json":
			var filters map[string][]string
			_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
			if r.URL.Query().Get("all") != "true" || len(filters["label"]) != 1 || filters["label"][0] != "com.docker.compose.project=relay" {
				t.Errorf("unexpected list query: %v", r.URL.Query())
			}
			// The daemon here ignores the filter, as a hostile or buggy one could.
			_, _ = w.Write([]byte(`[
			 {"Id":"w1","Names":["/relay-worker-1"],"Image":"relay:dev","State":"running","Status":"Up 2 hours (healthy)","Labels":{"com.docker.compose.project":"relay","com.docker.compose.service":"worker"}},
			 {"Id":"a1","Names":["/relay-api-1"],"Image":"relay:dev","State":"paused","Status":"Up 2 hours (Paused)","Labels":{"com.docker.compose.project":"relay","com.docker.compose.service":"api"}},
			 {"Id":"p1","Names":["/other-postgres-1"],"Image":"postgres","State":"running","Status":"Up 3 weeks (unhealthy)","Labels":{"com.docker.compose.project":"other","com.docker.compose.service":"postgres"}}]`))
		case "/containers/w1/logs":
			if r.URL.Query().Get("tail") != "2" || r.URL.Query().Get("since") != "1000" || r.URL.Query().Get("stdout") != "1" {
				t.Errorf("unexpected logs query: %v", r.URL.Query())
			}
			_, _ = w.Write(logs)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	redirect := roundTripper(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})
	return NewWithTransport(redirect, "relay"), &seen
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestServicesOnlyShowsTheProject(t *testing.T) {
	c, _ := fakeDocker(t, nil)
	services, err := c.Services(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(services) != 2 {
		t.Fatalf("got %d services, want the 2 of the project: %+v", len(services), services)
	}
	api, worker := services[0], services[1]
	if api.Service != "api" || api.State != "paused" || api.Health != "none" ||
		worker.Service != "worker" || worker.Health != "healthy" || worker.Container != "relay-worker-1" {
		t.Errorf("unexpected services: %+v", services)
	}
}

func TestLogsDemultiplexesAndTails(t *testing.T) {
	stream := bytes.Join([][]byte{frame(1, "one\ntwo\n"), frame(2, "three\n")}, nil)
	c, seen := fakeDocker(t, stream)
	lines, truncated, err := c.Logs(context.Background(), "worker", time.Unix(1000, 0), 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(lines, "|") != "two|three" || truncated {
		t.Errorf("lines = %v, truncated = %v", lines, truncated)
	}
	for _, call := range *seen {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("non-GET call to Docker: %s", call)
		}
	}
}

func TestLogsRefusesServicesOutsideTheProject(t *testing.T) {
	c, seen := fakeDocker(t, nil)
	for _, service := range []string{"postgres", "other-postgres-1", "p1", "../w1"} {
		if _, _, err := c.Logs(context.Background(), service, time.Unix(1000, 0), 2, 1<<20); !errors.Is(err, ErrUnknownService) {
			t.Errorf("%q: err = %v, want ErrUnknownService", service, err)
		}
	}
	for _, call := range *seen {
		if strings.Contains(call, "/logs") {
			t.Errorf("logs were requested for a foreign container: %s", call)
		}
	}
}

func TestLogsStopsAtTheByteLimit(t *testing.T) {
	c, _ := fakeDocker(t, frame(1, strings.Repeat("x", 500)+"\n"))
	lines, truncated, err := c.Logs(context.Background(), "worker", time.Unix(1000, 0), 2, 100)
	if err != nil || !truncated || len(lines) != 1 || len(lines[0]) > 100 {
		t.Errorf("lines = %d, truncated = %v, err = %v", len(lines), truncated, err)
	}
}

func TestDemuxPassesRawTTYOutputThrough(t *testing.T) {
	if got := demux([]byte("plain tty output\n")); got != "plain tty output\n" {
		t.Errorf("demux = %q", got)
	}
}
