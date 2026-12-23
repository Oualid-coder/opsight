package tools

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"opsight/internal/dockerro"
	"opsight/internal/fakes"
	"opsight/internal/guard"
	"opsight/internal/prom"
	"opsight/internal/rag"
)

func newTools(m *fakes.Metrics, c *fakes.Containers) *Tools {
	ix := rag.NewIndex([]rag.Chunk{{Runbook: "sms-breaker-open", Title: "SMS circuit breaker open", Section: "Symptoms", Text: "The breaker is open."}})
	return &Tools{Limits: guard.DefaultLimits(), Project: "relay", Metrics: m, Containers: c, Runbooks: ix,
		Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}
}

func refusalCode(err error) string {
	var r *guard.Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"30s": 30 * time.Second, "5m": 5 * time.Minute, "1h30m": 90 * time.Minute,
		"2d": 48 * time.Hour, "1w": 7 * 24 * time.Hour, "250ms": 250 * time.Millisecond,
	} {
		if got, err := parseDuration(in); err != nil || got != want {
			t.Errorf("parseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "5", "m", "5 m", "-5m", "5x", "99999999999999999999y", "999999999y"} {
		if _, err := parseDuration(in); err == nil {
			t.Errorf("parseDuration(%q) must fail", in)
		}
	}
}

func TestQueryMetricsRefusals(t *testing.T) {
	cases := []struct {
		name string
		in   QueryMetricsIn
		code string
	}{
		{"empty query", QueryMetricsIn{Query: "  "}, "invalid_argument"},
		{"query too long", QueryMetricsIn{Query: "up + " + strings.Repeat("0 + ", 200) + "0"}, "query_too_long"},
		{"lookback over 6h", QueryMetricsIn{Query: "up", Lookback: "30d"}, "range_too_large"},
		{"lookback not a duration", QueryMetricsIn{Query: "up", Lookback: "forever"}, "invalid_argument"},
		{"step under 5s", QueryMetricsIn{Query: "up", Lookback: "5m", Step: "1s"}, "step_too_small"},
		{"too many points", QueryMetricsIn{Query: "up", Lookback: "6h", Step: "5s"}, "too_many_points"},
		{"step without lookback", QueryMetricsIn{Query: "up", Step: "30s"}, "invalid_argument"},
		{"range selector over 1h", QueryMetricsIn{Query: "rate(relay_otp_requests_total[30d])"}, "range_too_large"},
		{"subquery over 1h", QueryMetricsIn{Query: "max_over_time(up[1y:1m])"}, "range_too_large"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := &fakes.Metrics{}
			_, err := newTools(m, nil).QueryMetrics(context.Background(), c.in)
			if got := refusalCode(err); got != c.code {
				t.Errorf("code = %q (%v), want %q", got, err, c.code)
			}
			if len(m.Queries) != 0 {
				t.Errorf("Prometheus was queried for a refused request: %v", m.Queries)
			}
		})
	}
}

func TestQueryMetricsRefusesTooManySeries(t *testing.T) {
	m := &fakes.Metrics{Series: make([]prom.Series, 51)}
	_, err := newTools(m, nil).QueryMetrics(context.Background(), QueryMetricsIn{Query: `{__name__=~".+"}`})
	if refusalCode(err) != "too_many_series" {
		t.Errorf("err = %v, want too_many_series", err)
	}
}

func TestQueryMetricsServesInstantAndRange(t *testing.T) {
	m := &fakes.Metrics{Series: []prom.Series{{Metric: map[string]string{"provider": "fake-sms"}, Values: []prom.Sample{{Time: 1, Value: "1"}}}}}
	tl := newTools(m, nil)
	out, err := tl.QueryMetrics(context.Background(), QueryMetricsIn{Query: " max by (provider) (relay_breaker_state) "})
	if err != nil || out.Kind != "instant" || out.SeriesCount != 1 || out.Query != "max by (provider) (relay_breaker_state)" {
		t.Errorf("out = %+v, err = %v", out, err)
	}
	out, err = tl.QueryMetrics(context.Background(), QueryMetricsIn{Query: "rate(relay_otp_requests_total[5m])", Lookback: "1h"})
	if err != nil || out.Kind != "range" {
		t.Errorf("out = %+v, err = %v", out, err)
	}
}

func TestGetAlertsCountsStates(t *testing.T) {
	m := &fakes.Metrics{ActiveList: []prom.Alert{
		{Labels: map[string]string{"alertname": "ProviderCircuitBreakerOpen", "severity": "warning", "provider": "fake-sms"},
			Annotations: map[string]string{"summary": "Circuit breaker open for fake-sms"}, State: "firing"},
		{Labels: map[string]string{"alertname": "RateLimiterRejectionsSpike", "severity": "info"}, State: "pending"},
	}}
	out, err := newTools(m, nil).GetAlerts(context.Background(), GetAlertsIn{})
	if err != nil || out.Firing != 1 || out.Pending != 1 || out.Alerts[0].Name != "ProviderCircuitBreakerOpen" ||
		out.Alerts[0].Labels["provider"] != "fake-sms" || out.Alerts[0].Severity != "warning" {
		t.Errorf("out = %+v, err = %v", out, err)
	}
}

func TestListServicesFlagsWhatIsNotHealthy(t *testing.T) {
	c := &fakes.Containers{List: []dockerro.Service{
		{Service: "api", State: "running", Health: "healthy"},
		{Service: "worker", State: "paused", Health: "none"},
		{Service: "keycloak", State: "running", Health: "unhealthy"},
	}}
	out, err := newTools(nil, c).ListServices(context.Background(), ListServicesIn{})
	if err != nil || out.Total != 3 || strings.Join(out.Unhealthy, ",") != "worker,keycloak" || out.Project != "relay" {
		t.Errorf("out = %+v, err = %v", out, err)
	}
}

func TestTailLogsRefusals(t *testing.T) {
	cases := []struct {
		name string
		in   TailLogsIn
		code string
	}{
		{"too many lines", TailLogsIn{Service: "worker", Lines: 1_000_000}, "too_many_lines"},
		{"negative lines", TailLogsIn{Service: "worker", Lines: -1}, "too_many_lines"},
		{"too far back", TailLogsIn{Service: "worker", Since: "30d"}, "range_too_large"},
		{"bad duration", TailLogsIn{Service: "worker", Since: "yesterday"}, "invalid_argument"},
		{"bad level", TailLogsIn{Service: "worker", MinLevel: "loud"}, "invalid_argument"},
		{"pattern too long", TailLogsIn{Service: "worker", Pattern: strings.Repeat("a", 201)}, "pattern_too_long"},
		{"pattern that does not compile", TailLogsIn{Service: "worker", Pattern: "breaker("}, "invalid_pattern"},
		{"backreference, not RE2", TailLogsIn{Service: "worker", Pattern: `(a)\1`}, "invalid_pattern"},
		{"repetition too large for RE2", TailLogsIn{Service: "worker", Pattern: "((a{1000}){1000}){1000}"}, "invalid_pattern"},
		{"path traversal", TailLogsIn{Service: "../../etc/passwd"}, "invalid_argument"},
		{"shell injection", TailLogsIn{Service: "worker; rm -rf /"}, "invalid_argument"},
		{"service of another stack", TailLogsIn{Service: "postgres"}, "unknown_service"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakes.Containers{LogLines: map[string][]string{"worker": {"x"}}}
			_, err := newTools(nil, fake).TailLogs(context.Background(), c.in)
			if got := refusalCode(err); got != c.code {
				t.Errorf("code = %q (%v), want %q", got, err, c.code)
			}
			if strings.Contains(c.code, "pattern") && len(fake.Calls) != 0 {
				t.Errorf("a refused pattern reached the backend: %v", fake.Calls)
			}
		})
	}
}

func TestTailLogsFiltersByLevelAndKeepsUnleveledLines(t *testing.T) {
	c := &fakes.Containers{LogLines: map[string][]string{"worker": {
		`{"level":"INFO","msg":"otp delivered"}`,
		`{"level":"WARN","msg":"falling back to next channel"}`,
		`panic: runtime error`,
		`2026-12-22 10:00:00,000 INFO  [org.keycloak] started`,
		`{"level":"ERROR","msg":"sqs receive failed"}`,
	}}}
	out, err := newTools(nil, c).TailLogs(context.Background(), TailLogsIn{Service: "worker", MinLevel: "warn"})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(out.Lines, "\n")
	if out.Returned != 3 || strings.Contains(got, "otp delivered") || strings.Contains(got, "keycloak") ||
		!strings.Contains(got, "falling back") || !strings.Contains(got, "panic") || !strings.Contains(got, "sqs receive failed") {
		t.Errorf("unexpected lines: %q", got)
	}
}

// The failure seen on the real stack: under load the newest warnings are
// all the same message, and the one line that explains the incident is
// further back than the tail returns. The pattern makes the server scan.
func TestTailLogsPatternFindsARareLineUnderLoad(t *testing.T) {
	lines := []string{`{"level":"WARN","msg":"circuit breaker state changed","provider":"fake-sms","to":"open"}`}
	for range 3000 {
		lines = append(lines, `{"level":"INFO","msg":"otp delivered"}`, `{"level":"WARN","msg":"falling back to next channel"}`)
	}
	lines = lines[len(lines)-4900:] // the breaker line is 4,900 lines back
	lines[0] = `{"level":"WARN","msg":"circuit breaker state changed","provider":"fake-sms","to":"open"}`
	tl := newTools(nil, &fakes.Containers{LogLines: map[string][]string{"worker": lines}})

	plain, err := tl.TailLogs(context.Background(), TailLogsIn{Service: "worker", Lines: 200, MinLevel: "warn"})
	if err != nil || plain.Returned != 200 || strings.Contains(strings.Join(plain.Lines, "\n"), "breaker") {
		t.Fatalf("without a pattern the tail should be 200 fallback lines: %d lines, err %v", plain.Returned, err)
	}
	out, err := tl.TailLogs(context.Background(), TailLogsIn{Service: "worker", Lines: 200, MinLevel: "warn", Pattern: "breaker state changed"})
	if err != nil || out.Returned != 1 || out.Scanned != 4900 || !strings.Contains(out.Lines[0], `"to":"open"`) {
		t.Errorf("out = %+v, err = %v", out, err)
	}
}

func TestTailLogsPatternIsBoundedAndCombinesWithTheLevel(t *testing.T) {
	var lines []string
	for i := range 9000 {
		level := "WARN"
		if i%2 == 0 {
			level = "INFO"
		}
		lines = append(lines, `{"level":"`+level+`","msg":"send timeout","n":`+strconv.Itoa(i)+`}`)
	}
	c := &fakes.Containers{LogLines: map[string][]string{"worker": lines}}
	out, err := newTools(nil, c).TailLogs(context.Background(), TailLogsIn{Service: "worker", Lines: 3, MinLevel: "warn", Pattern: "(?i)TIMEOUT"})
	if err != nil {
		t.Fatal(err)
	}
	// At most MaxLogScanLines are read, at most `lines` returned, newest last.
	if out.Scanned != 5000 || out.Returned != 3 || !strings.Contains(out.Lines[2], `"n":8999`) || !strings.Contains(out.Lines[0], `"n":8995`) {
		t.Errorf("out = %+v", out)
	}
	if strings.Contains(strings.Join(out.Lines, ""), "INFO") {
		t.Errorf("the level filter was dropped: %v", out.Lines)
	}
}

// The pattern sees the masked line, never the raw one: otherwise matching
// or not matching would reveal a masked value one guess at a time.
func TestTailLogsPatternCannotProbeMaskedValues(t *testing.T) {
	c := &fakes.Containers{LogLines: map[string][]string{"worker": {
		`{"level":"INFO","msg":"fake message sent","to":"+14155550100","code":"694520"}`,
	}}}
	tl := newTools(nil, c)
	for _, guess := range []string{"694520", `"code":"6`, "4155550100", `^.*"code":"[0-9]{6}"`} {
		out, err := tl.TailLogs(context.Background(), TailLogsIn{Service: "worker", Pattern: guess})
		if err != nil || out.Returned != 0 || out.Scanned != 1 {
			t.Errorf("pattern %q: %d lines returned (err %v), a masked value can be guessed", guess, out.Returned, err)
		}
	}
	out, err := tl.TailLogs(context.Background(), TailLogsIn{Service: "worker", Pattern: "message sent"})
	if err != nil || out.Returned != 1 || strings.Contains(out.Lines[0], "694520") || strings.Contains(out.Lines[0], "4155550100") ||
		out.Redactions["secret_value"] != 1 {
		t.Errorf("out = %+v, err = %v", out, err)
	}
}

// A pattern written to make a backtracking matcher hang costs nothing here.
func TestTailLogsHostilePatternStaysFast(t *testing.T) {
	// One such line is enough to hang a backtracking matcher for years.
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = strings.Repeat("a", 1900) + "!"
	}
	tl := newTools(nil, &fakes.Containers{LogLines: map[string][]string{"worker": lines}})
	start := time.Now()
	out, err := tl.TailLogs(context.Background(), TailLogsIn{Service: "worker", Pattern: `^(a+)+$`})
	if err != nil || out.Returned != 0 || out.Scanned != 200 {
		t.Errorf("out = %+v, err = %v", out, err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("matching took %s", elapsed)
	}
}

func TestTailLogsStopsScanningWhenTheCallIsCancelled(t *testing.T) {
	tl := newTools(nil, &fakes.Containers{LogLines: map[string][]string{"worker": {"a", "b"}}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tl.TailLogs(ctx, TailLogsIn{Service: "worker", Pattern: "a"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancellation", err)
	}
}

func TestTailLogsMasksAndTruncates(t *testing.T) {
	c := &fakes.Containers{LogLines: map[string][]string{"worker": {
		`{"level":"INFO","msg":"fake message sent","to":"+14155550100","code":"694520"}`,
		strings.Repeat("y", 5000),
	}}}
	out, err := newTools(nil, c).TailLogs(context.Background(), TailLogsIn{Service: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Lines[0], "4155550100") || strings.Contains(out.Lines[0], "694520") ||
		out.Redactions["phone"] != 1 || out.Redactions["secret_value"] != 1 {
		t.Errorf("not masked: %q %v", out.Lines[0], out.Redactions)
	}
	if len(out.Lines[1]) > 2100 || !out.Truncated || out.Notice != LogsNotice {
		t.Errorf("long line not truncated: %d bytes, truncated=%v", len(out.Lines[1]), out.Truncated)
	}
}

// slowEmbedder answers documents at once and never answers a query.
type slowEmbedder struct{}

func (slowEmbedder) Name() string { return "slow" }
func (slowEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = []float32{1, 0}
	}
	return out, nil
}
func (slowEmbedder) EmbedQuery(ctx context.Context, _ string) ([]float32, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestSearchRunbooksDegradesWhenTheEmbeddingModelIsSlow(t *testing.T) {
	tl := newTools(nil, nil)
	if err := tl.Runbooks.(*rag.Index).AttachEmbeddings(context.Background(), slowEmbedder{}, ""); err != nil {
		t.Fatal(err)
	}
	tl.Limits.EmbedTimeout = 50 * time.Millisecond
	start := time.Now()
	out, err := tl.SearchRunbooks(context.Background(), SearchRunbooksIn{Query: "breaker open"})
	if err != nil || out.Mode != "bm25" || out.Degraded == "" || len(out.Results) == 0 {
		t.Errorf("out = %+v, err = %v", out, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("the search waited %s for the embedding model", elapsed)
	}
}

func TestSearchRunbooksFallsBackToLexicalSearch(t *testing.T) {
	tl := newTools(nil, nil)
	out, err := tl.SearchRunbooks(context.Background(), SearchRunbooksIn{Query: "breaker open"})
	if err != nil || out.Mode != "bm25" || out.Degraded == "" || len(out.Results) != 1 ||
		out.Results[0].Citation != "runbooks/sms-breaker-open.md#symptoms" {
		t.Errorf("out = %+v, err = %v", out, err)
	}
	for _, in := range []SearchRunbooksIn{{Query: ""}, {Query: strings.Repeat("a", 501)}, {Query: "x", Limit: 500}} {
		if _, err := tl.SearchRunbooks(context.Background(), in); refusalCode(err) == "" {
			t.Errorf("%+v must be refused, got %v", in, err)
		}
	}
}
