// Package prom is a minimal read-only client of the Prometheus HTTP API.
package prom

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"opsight/internal/readonly"
)

// Client queries one Prometheus server with GET requests only.
type Client struct {
	base    string
	hc      *http.Client
	maxBody int64
}

// New returns a client for the server at base, reading at most maxBody bytes
// per response.
func New(base string, maxBody int64) *Client {
	return &Client{
		base:    base,
		hc:      &http.Client{Transport: readonly.Transport{Base: http.DefaultTransport}},
		maxBody: maxBody,
	}
}

// Series is one time series of a query result.
type Series struct {
	Metric map[string]string `json:"metric"`
	Values []Sample          `json:"values"`
}

// Sample is one point: a Unix timestamp in seconds and a value kept as the
// string Prometheus returned (it may be "NaN" or "+Inf").
type Sample struct {
	Time  float64 `json:"t"`
	Value string  `json:"v"`
}

// UnmarshalJSON accepts the [time, "value"] pair of the Prometheus API as
// well as the object form this type marshals to.
func (s *Sample) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '{' {
		type plain Sample
		return json.Unmarshal(data, (*plain)(s))
	}
	var pair [2]any
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}
	t, ok1 := pair[0].(float64)
	v, ok2 := pair[1].(string)
	if !ok1 || !ok2 {
		return fmt.Errorf("prom: unexpected sample %s", data)
	}
	s.Time, s.Value = t, v
	return nil
}

// Alert is an active alert: pending or firing.
type Alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	State       string            `json:"state"`
	ActiveAt    time.Time         `json:"activeAt"`
	Value       string            `json:"value"`
}

type envelope struct {
	Status string          `json:"status"`
	Data   json.RawMessage `json:"data"`
	Error  string          `json:"error"`
}

func (c *Client) get(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("prometheus unreachable: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := readonly.ReadAll(res.Body, c.maxBody)
	if err != nil {
		return nil, err
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("prometheus answered HTTP %d with an unreadable body", res.StatusCode)
	}
	if env.Status != "success" {
		return nil, &QueryError{Status: res.StatusCode, Message: env.Error}
	}
	return env.Data, nil
}

// QueryError is an error reported by Prometheus itself, such as a PromQL
// syntax error.
type QueryError struct {
	Status  int
	Message string
}

func (e *QueryError) Error() string {
	return fmt.Sprintf("prometheus rejected the query (HTTP %d): %s", e.Status, e.Message)
}

func timeout(ctx context.Context) string {
	if deadline, ok := ctx.Deadline(); ok {
		if left := time.Until(deadline); left >= time.Millisecond {
			// Prometheus only accepts integer durations: "4999ms", not "4.999s".
			return strconv.FormatInt(left.Milliseconds(), 10) + "ms"
		}
	}
	return "5s"
}

// Query runs an instant query.
func (c *Client) Query(ctx context.Context, query string) ([]Series, error) {
	data, err := c.get(ctx, "/api/v1/query", url.Values{"query": {query}, "timeout": {timeout(ctx)}})
	if err != nil {
		return nil, err
	}
	return decode(data)
}

// QueryRange runs a range query.
func (c *Client) QueryRange(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]Series, error) {
	data, err := c.get(ctx, "/api/v1/query_range", url.Values{
		"query":   {query},
		"start":   {strconv.FormatInt(start.Unix(), 10)},
		"end":     {strconv.FormatInt(end.Unix(), 10)},
		"step":    {strconv.FormatFloat(step.Seconds(), 'f', -1, 64)},
		"timeout": {timeout(ctx)},
	})
	if err != nil {
		return nil, err
	}
	return decode(data)
}

func decode(data json.RawMessage) ([]Series, error) {
	var result struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	switch result.ResultType {
	case "matrix":
		var series []Series
		err := json.Unmarshal(result.Result, &series)
		return series, err
	case "vector":
		var vector []struct {
			Metric map[string]string `json:"metric"`
			Value  Sample            `json:"value"`
		}
		if err := json.Unmarshal(result.Result, &vector); err != nil {
			return nil, err
		}
		series := make([]Series, len(vector))
		for i, v := range vector {
			series[i] = Series{Metric: v.Metric, Values: []Sample{v.Value}}
		}
		return series, nil
	case "scalar", "string":
		var sample Sample
		if err := json.Unmarshal(result.Result, &sample); err != nil {
			return nil, err
		}
		return []Series{{Metric: map[string]string{}, Values: []Sample{sample}}}, nil
	}
	return nil, fmt.Errorf("prom: unsupported result type %q", result.ResultType)
}

// Alerts lists the active alerts (pending and firing).
func (c *Client) Alerts(ctx context.Context) ([]Alert, error) {
	data, err := c.get(ctx, "/api/v1/alerts", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Alerts []Alert `json:"alerts"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out.Alerts, nil
}
