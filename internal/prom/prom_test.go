package prom

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"opsight/internal/readonly"
)

func server(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return New(srv.URL, 1<<16)
}

func TestQueryDecodesAVector(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != "relay_breaker_state" || !regexp.MustCompile(`^\d+ms$`).MatchString(r.URL.Query().Get("timeout")) {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"provider":"fake-sms"},"value":[1797974285.3,"1"]}]}}`))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	series, err := c.Query(ctx, "relay_breaker_state")
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || series[0].Metric["provider"] != "fake-sms" || series[0].Values[0].Value != "1" || series[0].Values[0].Time != 1797974285.3 {
		t.Errorf("unexpected series: %+v", series)
	}
}

func TestQueryRangeDecodesAMatrixAndAScalar(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path == "/api/v1/query" {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[1,"42"]}}`))
			return
		}
		if q.Get("start") != "1000" || q.Get("end") != "1600" || q.Get("step") != "30" {
			t.Errorf("unexpected range parameters: %v", q)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[1000,"1"],[1030,"NaN"]]}]}}`))
	})
	series, err := c.QueryRange(context.Background(), "up", time.Unix(1000, 0), time.Unix(1600, 0), 30*time.Second)
	if err != nil || len(series) != 1 || len(series[0].Values) != 2 || series[0].Values[1].Value != "NaN" {
		t.Errorf("series = %+v, err = %v", series, err)
	}
	scalar, err := c.Query(context.Background(), "42")
	if err != nil || scalar[0].Values[0].Value != "42" {
		t.Errorf("scalar = %+v, err = %v", scalar, err)
	}
}

func TestQueryReportsPromQLErrors(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"parse error: unexpected end of input"}`))
	})
	_, err := c.Query(context.Background(), "sum(")
	var qe *QueryError
	if !errors.As(err, &qe) || qe.Status != 400 || !strings.Contains(qe.Message, "parse error") {
		t.Errorf("err = %v, want a QueryError", err)
	}
}

func TestOversizedResponsesAreNotRead(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":"` + strings.Repeat("x", 1<<17) + `"}`))
	})
	if _, err := c.Query(context.Background(), "up"); !errors.Is(err, readonly.ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
}

func TestAlerts(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/alerts" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"alerts":[{"labels":{"alertname":"ProviderCircuitBreakerOpen","provider":"fake-sms","severity":"warning"},"annotations":{"summary":"Circuit breaker open for fake-sms"},"state":"firing","activeAt":"2026-12-22T10:00:00Z","value":"1e+00"}]}}`))
	})
	alerts, err := c.Alerts(context.Background())
	if err != nil || len(alerts) != 1 || alerts[0].State != "firing" || alerts[0].Labels["provider"] != "fake-sms" || alerts[0].ActiveAt.IsZero() {
		t.Errorf("alerts = %+v, err = %v", alerts, err)
	}
}

func TestContextCancellationStopsTheCall(t *testing.T) {
	c := server(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Query(ctx, "up"); err == nil {
		t.Error("a call past its deadline must fail")
	}
}
