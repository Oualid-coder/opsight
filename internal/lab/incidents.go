package lab

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"opsight/internal/prom"
	"opsight/internal/tools"
)

// Bench is everything a scenario needs: the stack driver, the MCP session
// and a place to narrate.
type Bench struct {
	Relay    *Relay
	Session  *Session
	Tokens   []string
	RelayDir string // where `make chaos` is run
	Log      io.Writer
}

func (b *Bench) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(b.Log, format+"\n", args...)
}

// Check is one signal a scenario expects from the MCP tools.
type Check struct {
	Desc string
	Run  func(ctx context.Context, b *Bench, window time.Duration) (bool, string)
}

// Scenario is one real failure provoked in the observed stack.
type Scenario struct {
	Name    string
	What    string        // the failure, in one line
	Runbook string        // runbook expected in the top 3
	Settle  time.Duration // how long the failure runs before the investigation
	// Inject starts the failure and returns how to undo it. It may block
	// until the failure is actually in place.
	Inject func(ctx context.Context, b *Bench) (undo func(), err error)
	Checks []Check
}

// CheckResult is the outcome of one expected signal.
type CheckResult struct {
	Desc   string `json:"desc"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// IncidentResult is the measured outcome of one scenario.
type IncidentResult struct {
	Name          string         `json:"name"`
	What          string         `json:"what"`
	Expected      string         `json:"expected_runbook"`
	Checks        []CheckResult  `json:"checks"`
	SignalsOK     bool           `json:"signals_ok"`
	TopRunbooks   []string       `json:"top_runbooks"`
	RunbookRank   int            `json:"runbook_rank"` // 0 when absent from the results
	RunbookInTop3 bool           `json:"runbook_in_top3"`
	Passed        bool           `json:"passed"`
	Error         string         `json:"error,omitempty"`
	Investigation *Investigation `json:"investigation,omitempty"`
}

// metric expects a query to return at least one series satisfying ok.
func metric(desc, query string, ok func(v float64) bool) Check {
	return Check{Desc: desc + "  [query_metrics " + query + "]", Run: func(ctx context.Context, b *Bench, _ time.Duration) (bool, string) {
		var out tools.QueryMetricsOut
		if err := b.Session.Call(ctx, "query_metrics", tools.QueryMetricsIn{Query: query}, &out); err != nil {
			return false, err.Error()
		}
		var seen []string
		pass := false
		for _, s := range out.Series {
			v := lastValue(s)
			seen = append(seen, strings.TrimSpace(labelText(s.Metric)+" "+strconv.FormatFloat(v, 'g', 3, 64)))
			if v == v && ok(v) {
				pass = true
			}
		}
		if len(seen) == 0 {
			return false, "no series"
		}
		return pass, strings.Join(seen, ", ")
	}}
}

func lastValue(s prom.Series) float64 {
	if len(s.Values) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(s.Values[len(s.Values)-1].Value, 64)
	if err != nil {
		return 0
	}
	return v
}

// logLine expects a recent warning line of the service to contain text. It
// asks the server to filter: under load the unfiltered tail holds only the
// most frequent message.
func logLine(service, text string) Check {
	return Check{Desc: fmt.Sprintf("%s logs contain %q  [tail_logs]", service, text), Run: func(ctx context.Context, b *Bench, window time.Duration) (bool, string) {
		var out tools.TailLogsOut
		args := tools.TailLogsIn{Service: service, Lines: 200, Since: strconv.Itoa(int(window.Seconds())+1) + "s", MinLevel: "warn", Pattern: regexp.QuoteMeta(text)}
		if err := b.Session.Call(ctx, "tail_logs", args, &out); err != nil {
			return false, err.Error()
		}
		n := 0
		for _, line := range out.Lines {
			if strings.Contains(line, text) {
				n++
			}
		}
		return n > 0, fmt.Sprintf("%d matching warning lines in %d scanned", n, out.Scanned)
	}}
}

// serviceState expects list_services to report a container state.
func serviceState(service, state string) Check {
	return Check{Desc: fmt.Sprintf("%s container is %s  [list_services]", service, state), Run: func(ctx context.Context, b *Bench, _ time.Duration) (bool, string) {
		var out tools.ListServicesOut
		if err := b.Session.Call(ctx, "list_services", struct{}{}, &out); err != nil {
			return false, err.Error()
		}
		for _, s := range out.Services {
			if s.Service == service {
				return s.State == state, "state " + s.State
			}
		}
		return false, "service not listed"
	}}
}

// alert expects an alert to be pending or firing.
func alert(name string) Check {
	return Check{Desc: fmt.Sprintf("alert %s is pending or firing  [get_alerts]", name), Run: func(ctx context.Context, b *Bench, _ time.Duration) (bool, string) {
		var out tools.GetAlertsOut
		if err := b.Session.Call(ctx, "get_alerts", struct{}{}, &out); err != nil {
			return false, err.Error()
		}
		var names []string
		for _, a := range out.Alerts {
			names = append(names, a.Name+"/"+a.State)
			if a.Name == name {
				return true, a.State
			}
		}
		return false, "active: " + strings.Join(names, " ")
	}}
}

func above(threshold float64) func(float64) bool {
	return func(v float64) bool { return v >= threshold }
}

// faults injects provider faults under a steady load and undoes both.
func faults(perSecond int, set map[string]Faults) func(context.Context, *Bench) (func(), error) {
	return func(ctx context.Context, b *Bench) (func(), error) {
		for channel, f := range set {
			if err := b.Relay.SetFaults(ctx, channel, f); err != nil {
				return nil, err
			}
		}
		load := b.Relay.StartLoad(ctx, b.Tokens, perSecond, func(int) string { return RandomPhone() })
		return func() {
			load.Stop()
			_ = b.Relay.Heal(context.WithoutCancel(ctx))
		}, nil
	}
}

// Scenarios are the failures replayed by the evaluation, in run order. The
// one that leaves a five minute trace in the alerts comes last.
func Scenarios() []Scenario {
	const load = 8 // requests per second, spread over five tenants
	return []Scenario{
		{
			Name: "sms-outage-make-chaos", Runbook: "sms-breaker-open", Settle: 8 * time.Second,
			What:   "Relay's own `make chaos`: 1000 OTPs at 25/s, SMS provider down in the middle of the run",
			Inject: makeChaos,
			Checks: []Check{
				metric("SMS breaker is open or probing", `max by (provider) (relay_breaker_state{provider="fake-sms"})`, above(1)),
				metric("SMS calls are short-circuited", `increase(relay_breaker_rejections_total{provider="fake-sms"}[30s])`, above(1)),
				logLine("worker", "circuit breaker state changed"),
				logLine("worker", "falling back to next channel"),
			},
		},
		{
			Name: "sms-outage", Runbook: "sms-breaker-open", Settle: 20 * time.Second,
			What:   "SMS provider down (fault endpoint) under 8 requests per second",
			Inject: faults(load, map[string]Faults{"sms": {Down: true}}),
			Checks: []Check{
				metric("SMS breaker is open or probing", `max by (provider) (relay_breaker_state{provider="fake-sms"})`, above(1)),
				metric("traffic falls back from sms to whatsapp", `sum by (from, to) (rate(relay_channel_fallbacks_total{from="sms",to="whatsapp"}[30s]))`, above(1)),
				logLine("worker", "circuit breaker state changed"),
			},
		},
		{
			Name: "sms-degraded", Runbook: "provider-high-failure-rate", Settle: 25 * time.Second,
			What:   "SMS provider failing 40% of its calls",
			Inject: faults(load, map[string]Faults{"sms": {ErrorRate: 0.4}}),
			Checks: []Check{
				metric("more than 20% of SMS calls fail", `sum by (provider) (rate(relay_send_attempts_total{provider="fake-sms",outcome="transient_error"}[30s])) / sum by (provider) (rate(relay_send_attempts_total{provider="fake-sms"}[30s]))`, above(0.2)),
				metric("retries against the SMS provider", `sum by (provider) (rate(relay_send_retries_total{provider="fake-sms"}[30s]))`, above(0.5)),
			},
		},
		{
			Name: "sms-slow", Runbook: "provider-timeouts", Settle: 25 * time.Second,
			What:   "SMS provider answering in 900 ms instead of a few milliseconds",
			Inject: faults(load, map[string]Faults{"sms": {Latency: 900 * time.Millisecond}}),
			Checks: []Check{
				metric("p95 of SMS calls above 500 ms", `histogram_quantile(0.95, sum by (le, provider) (rate(relay_send_duration_seconds_bucket{provider="fake-sms"}[30s])))`, above(0.5)),
			},
		},
		{
			Name: "rate-limit-phone", Runbook: "rate-limiter-rejecting", Settle: 20 * time.Second,
			What: "one client asking for a code for the same number 5 times per second",
			Inject: func(ctx context.Context, b *Bench) (func(), error) {
				phone := RandomPhone()
				l := b.Relay.StartLoad(ctx, b.Tokens[:1], 5, func(int) string { return phone })
				return func() { l.Stop() }, nil
			},
			Checks: []Check{
				metric("rejections on the phone scope", `sum by (scope) (rate(relay_rate_limited_total{scope="phone"}[30s]))`, above(1)),
				logLine("api", "rate limited"),
			},
		},
		{
			Name: "clients-rejected-401", Runbook: "oidc-token-expired", Settle: 15 * time.Second,
			What: "a client calling with a token that is not valid, 3 times per second",
			Inject: func(ctx context.Context, b *Bench) (func(), error) {
				// A structurally valid, unsigned token: rejected like an
				// expired or foreign one. Not a credential.
				bogus := []string{"eyJhbGciOiJub25lIn0.eyJzdWIiOiJ0ZW5hbnQtYWxwaGEifQ.c2ln"}
				l := b.Relay.StartLoad(ctx, bogus, 3, func(int) string { return RandomPhone() })
				return func() { l.Stop() }, nil
			},
			Checks: []Check{
				logLine("api", "unauthenticated request"),
			},
		},
		{
			Name: "sms-pumping", Runbook: "sms-pumping-fraud", Settle: 15 * time.Second,
			What: "one client walking through a range of +881 numbers, 3 requests per second",
			Inject: func(ctx context.Context, b *Bench) (func(), error) {
				l := b.Relay.StartLoad(ctx, b.Tokens[4:5], 3, func(i int) string { return fmt.Sprintf("+88112%06d", 300000+i) })
				return func() { l.Stop() }, nil
			},
			Checks: []Check{
				metric("fraud check blocks or challenges", `sum by (decision) (rate(relay_fraud_decisions_total{decision!="allow"}[30s]))`, above(0.5)),
				logLine("api", "fraud check"),
			},
		},
		{
			Name: "worker-paused", Runbook: "worker-stuck", Settle: 25 * time.Second,
			What: "worker container frozen (docker pause) while requests keep coming",
			Inject: func(ctx context.Context, b *Bench) (func(), error) {
				if err := Docker(ctx, "pause", "relay-worker-1"); err != nil {
					return nil, err
				}
				l := b.Relay.StartLoad(ctx, b.Tokens, load, func(int) string { return RandomPhone() })
				return func() {
					l.Stop()
					_ = Docker(context.WithoutCancel(ctx), "unpause", "relay-worker-1")
				}, nil
			},
			Checks: []Check{
				serviceState("worker", "paused"),
				metric("Prometheus cannot scrape the worker", `up{job="relay-worker"}`, func(v float64) bool { return v == 0 }),
			},
		},
		{
			Name: "all-providers-down", Runbook: "deliveries-failing-all-channels", Settle: 25 * time.Second,
			What:   "SMS, WhatsApp and e-mail providers all down",
			Inject: faults(load, map[string]Faults{"sms": {Down: true}, "whatsapp": {Down: true}, "email": {Down: true}}),
			Checks: []Check{
				metric("deliveries fail on every channel", `increase(relay_delivery_failures_total[30s])`, above(1)),
				logLine("worker", "message left for redelivery"),
				alert("DeliveriesFailingOnEveryChannel"),
			},
		},
	}
}

// makeChaos runs the stack's own chaos scenario and returns once its SMS
// outage has started. The undo waits for the run to finish.
func makeChaos(ctx context.Context, b *Bench) (func(), error) {
	cmd := exec.CommandContext(ctx, "make", "-C", b.RelayDir, "chaos") //nolint:gosec // fixed command, directory from the Makefile
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	down := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		signalled := false
		for scanner.Scan() {
			line := scanner.Text()
			if strings.Contains(line, "SMS provider is DOWN") && !signalled {
				signalled = true
				close(down)
			}
			if strings.Contains(line, "SMS provider is") || strings.Contains(line, "delivered  ") || strings.Contains(line, "lost (") {
				b.logf("      make chaos | %s", strings.TrimSpace(line))
			}
		}
		if !signalled {
			close(down)
		}
		finished <- cmd.Wait()
	}()
	select {
	case <-down:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return func() {
		if err := <-finished; err != nil {
			b.logf("      make chaos ended with: %v", err)
		}
	}, nil
}

// RunScenario provokes one failure, checks the signals through the MCP
// tools, runs the investigation and repairs the stack.
func (b *Bench) RunScenario(ctx context.Context, sc Scenario) IncidentResult {
	res := IncidentResult{Name: sc.Name, What: sc.What, Expected: sc.Runbook}
	start := time.Now()
	undo, err := sc.Inject(ctx, b)
	if err != nil {
		res.Error = "injection failed: " + err.Error()
		return res
	}
	defer undo()
	time.Sleep(sc.Settle)

	window := time.Since(start)
	res.SignalsOK = true
	for _, c := range sc.Checks {
		ok, detail := c.Run(ctx, b, window)
		res.Checks = append(res.Checks, CheckResult{Desc: c.Desc, OK: ok, Detail: detail})
		res.SignalsOK = res.SignalsOK && ok
	}
	inv, err := Investigate(ctx, b.Session, time.Since(start))
	if err != nil {
		res.Error = "investigation failed: " + err.Error()
		return res
	}
	res.Investigation = inv
	res.TopRunbooks = TopRunbooks(inv.Runbooks, 3)
	for i, id := range TopRunbooks(inv.Runbooks, len(inv.Runbooks)) {
		if id == sc.Runbook {
			res.RunbookRank = i + 1
		}
	}
	res.RunbookInTop3 = res.RunbookRank >= 1 && res.RunbookRank <= 3
	res.Passed = res.SignalsOK && res.RunbookInTop3
	return res
}

// Quiet brings the stack back to a clean state between scenarios: no fault,
// breakers closed (they only close on a successful call, so a little
// traffic is sent), worker scraped, no active alert. It reports how long it
// waited and whether the stack got quiet in time.
func (b *Bench) Quiet(ctx context.Context, limit time.Duration) (time.Duration, bool) {
	start := time.Now()
	_ = b.Relay.Heal(ctx)
	deadline := start.Add(limit)
	for time.Now().Before(deadline) {
		for i := range 3 {
			_, _ = b.Relay.Send(ctx, b.Tokens[i%len(b.Tokens)], RandomPhone())
		}
		time.Sleep(5 * time.Second)
		if b.quiet(ctx) {
			// One more scrape interval so 30 second rates are clean too.
			time.Sleep(30 * time.Second)
			return time.Since(start), true
		}
	}
	return time.Since(start), false
}

func (b *Bench) quiet(ctx context.Context) bool {
	var alerts tools.GetAlertsOut
	if err := b.Session.Call(ctx, "get_alerts", struct{}{}, &alerts); err != nil || len(alerts.Alerts) > 0 {
		return false
	}
	var breakers tools.QueryMetricsOut
	if err := b.Session.Call(ctx, "query_metrics", tools.QueryMetricsIn{Query: `max(relay_breaker_state)`}, &breakers); err != nil {
		return false
	}
	for _, s := range breakers.Series {
		if lastValue(s) != 0 {
			return false
		}
	}
	var up tools.QueryMetricsOut
	if err := b.Session.Call(ctx, "query_metrics", tools.QueryMetricsIn{Query: `min(up)`}, &up); err != nil {
		return false
	}
	for _, s := range up.Series {
		if lastValue(s) != 1 {
			return false
		}
	}
	return true
}
