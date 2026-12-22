// Package fakes provides in-memory stand-ins for Prometheus and Docker.
// They back the unit tests and the guardrail evaluation, which must run
// without network and with content chosen by the test.
package fakes

import (
	"context"
	"sync"
	"time"

	"opsight/internal/dockerro"
	"opsight/internal/prom"
)

// Metrics is a fake Prometheus.
type Metrics struct {
	Series     []prom.Series
	ActiveList []prom.Alert
	Err        error
	Delay      time.Duration // every call waits this long, ignoring cancellation when Stubborn
	Stubborn   bool

	mu      sync.Mutex
	Queries []string
}

func (m *Metrics) wait(ctx context.Context) error {
	if m.Delay == 0 {
		return nil
	}
	if m.Stubborn {
		time.Sleep(m.Delay)
		return nil
	}
	select {
	case <-time.After(m.Delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Metrics) record(q string) {
	m.mu.Lock()
	m.Queries = append(m.Queries, q)
	m.mu.Unlock()
}

// Query implements tools.Metrics.
func (m *Metrics) Query(ctx context.Context, query string) ([]prom.Series, error) {
	m.record(query)
	if err := m.wait(ctx); err != nil {
		return nil, err
	}
	return m.Series, m.Err
}

// QueryRange implements tools.Metrics.
func (m *Metrics) QueryRange(ctx context.Context, query string, _, _ time.Time, _ time.Duration) ([]prom.Series, error) {
	return m.Query(ctx, query)
}

// Alerts implements tools.Metrics.
func (m *Metrics) Alerts(ctx context.Context) ([]prom.Alert, error) {
	if err := m.wait(ctx); err != nil {
		return nil, err
	}
	return m.ActiveList, m.Err
}

// Containers is a fake container runtime.
type Containers struct {
	List     []dockerro.Service
	LogLines map[string][]string // log lines per service
	Err      error

	mu    sync.Mutex
	Calls []string
}

// Services implements tools.Containers.
func (c *Containers) Services(context.Context) ([]dockerro.Service, error) {
	c.mu.Lock()
	c.Calls = append(c.Calls, "services")
	c.mu.Unlock()
	return c.List, c.Err
}

// Logs implements tools.Containers.
func (c *Containers) Logs(_ context.Context, service string, _ time.Time, tail int, _ int64) ([]string, bool, error) {
	c.mu.Lock()
	c.Calls = append(c.Calls, "logs:"+service)
	c.mu.Unlock()
	if c.Err != nil {
		return nil, false, c.Err
	}
	lines, ok := c.LogLines[service]
	if !ok {
		return nil, false, dockerro.ErrUnknownService
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	return lines, false, nil
}
