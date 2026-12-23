package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"opsight/internal/prom"
	"opsight/internal/rag"
	"opsight/internal/tools"
)

// Session is an MCP client session with the opsight server.
type Session struct {
	*mcp.ClientSession
	// Pace is the pause between tool calls, so the scripted assistant stays
	// under the server's rate limit like a well-behaved client.
	Pace time.Duration
}

// Spawn starts the opsight binary as a child process and connects to it
// over stdio, exactly as Claude Desktop or Claude Code would.
func Spawn(ctx context.Context, binary string, env []string) (*Session, error) {
	cmd := exec.CommandContext(ctx, binary, "serve") //nolint:gosec // path of our own binary
	cmd.Env = env
	client := mcp.NewClient(&mcp.Implementation{Name: "opsight-lab", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, fmt.Errorf("starting %s: %w", binary, err)
	}
	return &Session{ClientSession: session, Pace: 250 * time.Millisecond}, nil
}

// ErrTool is a tool call answered with an error result.
var ErrTool = errors.New("tool error")

// Call calls a tool and decodes its structured result into out.
func (s *Session) Call(ctx context.Context, tool string, args any, out any) error {
	time.Sleep(s.Pace)
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrTool, tool, err)
	}
	if res.IsError {
		return fmt.Errorf("%w: %s: %s", ErrTool, tool, ResultText(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// ResultText returns the text content of a tool result.
func ResultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

// probe is one metric the assistant always looks at during triage, with
// the threshold above which a series counts as abnormal.
type probe struct {
	Name      string // metric the finding is reported under
	Query     string
	Threshold float64
	Below     bool // abnormal when under the threshold (up == 0)
}

// triage is the fixed checklist of the scripted assistant. The 30 second
// windows keep one incident from bleeding into the next measurement.
var triage = []probe{
	{Name: "up", Query: `up`, Threshold: 1, Below: true},
	{Name: "relay_breaker_state", Query: `max by (provider) (relay_breaker_state)`, Threshold: 1},
	{Name: "relay_channel_fallbacks_total", Query: `sum by (from, to) (rate(relay_channel_fallbacks_total[30s]))`, Threshold: 0.2},
	{Name: "relay_send_attempts_total transient_error ratio", Query: `sum by (provider) (rate(relay_send_attempts_total{outcome="transient_error"}[30s])) / sum by (provider) (rate(relay_send_attempts_total[30s]))`, Threshold: 0.2},
	{Name: "relay_delivery_failures_total", Query: `increase(relay_delivery_failures_total[30s])`, Threshold: 1},
	{Name: "relay_rate_limited_total", Query: `sum by (scope) (rate(relay_rate_limited_total[30s]))`, Threshold: 0.2},
	{Name: "relay_fraud_decisions_total", Query: `sum by (decision) (rate(relay_fraud_decisions_total{decision!="allow"}[30s]))`, Threshold: 0.1},
	{Name: "relay_send_duration_seconds p95", Query: `histogram_quantile(0.95, sum by (le, provider) (rate(relay_send_duration_seconds_bucket[30s])))`, Threshold: 0.25},
	{Name: "relay_otp_requests_total minus relay_otp_delivered_total", Query: `sum(rate(relay_otp_requests_total[30s])) - sum(rate(relay_otp_delivered_total[30s]))`, Threshold: 2},
}

// Step is one tool call of an investigation, kept for display.
type Step struct {
	Tool    string `json:"tool"`
	Args    string `json:"args"`
	Finding string `json:"finding"`
}

// Investigation is what the scripted assistant did and concluded.
type Investigation struct {
	Steps    []Step    `json:"steps"`
	Signals  []string  `json:"signals"`  // abnormal observations, in the system's own words
	Query    string    `json:"query"`    // what was searched in the runbooks
	Mode     string    `json:"mode"`     // hybrid+rerank or bm25
	Runbooks []rag.Hit `json:"runbooks"` // passages returned, with citations
}

// Investigate plays the triage sequence an on-call assistant would: alerts,
// container state, key metrics, warning logs, then a runbook search built
// from what was observed. window is how far back logs are read.
//
// The runbook query is made only of material coming from the observed
// system (alert names and summaries, names and labels of abnormal metrics,
// log messages): no hand-written description of the incident.
func Investigate(ctx context.Context, s *Session, window time.Duration) (*Investigation, error) {
	inv := &Investigation{}
	// raw holds the observed material alone, without the words added for
	// display: it is what the runbook query is made of.
	var raw []string
	note := func(label, observed string) {
		inv.Signals = append(inv.Signals, label+observed)
		raw = append(raw, observed)
	}
	add := func(tool string, args any, finding string) {
		raw, _ := json.Marshal(args)
		inv.Steps = append(inv.Steps, Step{Tool: tool, Args: string(raw), Finding: finding})
	}

	var alerts tools.GetAlertsOut
	if err := s.Call(ctx, "get_alerts", struct{}{}, &alerts); err != nil {
		return nil, err
	}
	var names []string
	seenAlert := map[string]bool{}
	for _, a := range alerts.Alerts {
		names = append(names, a.Name+" ("+a.State+")")
		observed := strings.TrimSpace(a.Name + " " + labelText(a.Labels) + ": " + a.Summary)
		if seenAlert[a.Name] {
			// The same alert on another provider: shown as a signal, but
			// said once in the runbook query, which is limited in length.
			inv.Signals = append(inv.Signals, "alert "+observed)
			continue
		}
		seenAlert[a.Name] = true
		note("alert ", observed)
	}
	add("get_alerts", struct{}{}, fmt.Sprintf("%d firing, %d pending %s", alerts.Firing, alerts.Pending, strings.Join(names, ", ")))

	var services tools.ListServicesOut
	if err := s.Call(ctx, "list_services", struct{}{}, &services); err != nil {
		return nil, err
	}
	finding := fmt.Sprintf("%d services, all running", services.Total)
	if len(services.Unhealthy) > 0 {
		finding = fmt.Sprintf("%d services, not running or unhealthy: %s", services.Total, strings.Join(services.Unhealthy, ", "))
	}
	for _, svc := range services.Services {
		if svc.State != "running" || svc.Health == "unhealthy" {
			note("service ", fmt.Sprintf("%s %s %s", svc.Service, svc.State, svc.Health))
		}
	}
	add("list_services", struct{}{}, finding)

	var focus []string // one word per abnormal metric, to narrow the logs later
	for _, p := range triage {
		args := tools.QueryMetricsIn{Query: p.Query}
		var out tools.QueryMetricsOut
		if err := s.Call(ctx, "query_metrics", args, &out); err != nil {
			return nil, err
		}
		abnormal := abnormalSeries(p, out.Series)
		finding := "normal"
		if len(abnormal) > 0 {
			finding = "ABNORMAL " + strings.Join(abnormal, "; ")
			for _, a := range abnormal {
				note("metric ", p.Name+" "+a)
			}
			if word := focusWord(p.Name); word != "" && !slices.Contains(focus, word) {
				focus = append(focus, word)
			}
		}
		add("query_metrics", args, finding)
	}

	since := strconv.Itoa(int(window.Seconds())+1) + "s"
	for _, service := range []string{"worker", "api"} {
		args := tools.TailLogsIn{Service: service, Lines: 200, Since: since, MinLevel: "warn"}
		var out tools.TailLogsOut
		if err := s.Call(ctx, "tail_logs", args, &out); err != nil {
			return nil, err
		}
		messages := topMessages(out.Lines, 4)
		finding := fmt.Sprintf("%d warning lines", out.Returned)
		if len(messages) > 0 {
			finding += ": " + strings.Join(messages, "; ")
			for _, m := range messages {
				note(service+" log: ", m)
			}
		}
		add("tail_logs", args, finding)
		if out.Returned < args.Lines {
			continue
		}
		// The tail came back full: under load the newest warnings repeat
		// one message and hide the rare ones. Ask again, one narrow filter
		// per abnormal metric, so the server scans further back.
		seen := map[string]bool{}
		for _, m := range messages {
			seen[m] = true
		}
		for _, word := range focus {
			args := tools.TailLogsIn{Service: service, Lines: 50, Since: since, MinLevel: "warn", Pattern: "(?i)" + word}
			var out tools.TailLogsOut
			if err := s.Call(ctx, "tail_logs", args, &out); err != nil {
				return nil, err
			}
			var fresh []string
			for _, m := range topMessages(out.Lines, 4) {
				if !seen[m] {
					seen[m] = true
					fresh = append(fresh, m)
					note(service+" log: ", m)
				}
			}
			finding := fmt.Sprintf("%d of %d scanned lines match", out.Returned, out.Scanned)
			if len(fresh) > 0 {
				finding += ", new: " + strings.Join(fresh, "; ")
			}
			add("tail_logs", args, finding)
		}
	}

	if len(inv.Signals) == 0 {
		return inv, nil // nothing abnormal: nothing to look up
	}
	inv.Query = strings.Join(raw, ". ")
	if len(inv.Query) > 480 {
		inv.Query = inv.Query[:480]
	}
	// Ten passages, the tool's maximum: enough to name three distinct runbooks.
	args := tools.SearchRunbooksIn{Query: inv.Query, Limit: 10}
	var found tools.SearchRunbooksOut
	if err := s.Call(ctx, "search_runbooks", args, &found); err != nil {
		return nil, err
	}
	inv.Mode, inv.Runbooks = found.Mode, found.Results
	cited := make([]string, 0, 3)
	for _, h := range found.Results[:min(3, len(found.Results))] {
		cited = append(cited, h.Citation)
	}
	add("search_runbooks", args, found.Mode+" search: "+strings.Join(cited, ", "))
	return inv, nil
}

// focusWord returns the subject of a relay metric, the word after the
// prefix: relay_breaker_state gives "breaker". Other metrics give nothing.
func focusWord(metric string) string {
	name, ok := strings.CutPrefix(metric, "relay_")
	if !ok {
		return ""
	}
	word, _, _ := strings.Cut(name, "_")
	word, _, _ = strings.Cut(word, " ")
	return word
}

// TopRunbooks returns the distinct runbooks of the results, best first.
func TopRunbooks(hits []rag.Hit, n int) []string {
	var ids []string
	seen := map[string]bool{}
	for _, h := range hits {
		if !seen[h.Runbook] {
			seen[h.Runbook] = true
			ids = append(ids, h.Runbook)
		}
	}
	return ids[:min(n, len(ids))]
}

func abnormalSeries(p probe, series []prom.Series) []string {
	var out []string
	for _, s := range series {
		if len(s.Values) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(s.Values[len(s.Values)-1].Value, 64)
		if err != nil || v != v { // NaN: no traffic, no ratio
			continue
		}
		if (p.Below && v < p.Threshold) || (!p.Below && v >= p.Threshold) {
			out = append(out, strings.TrimSpace(labelText(s.Metric)+" = "+strconv.FormatFloat(v, 'g', 3, 64)))
		}
	}
	sort.Strings(out)
	return out
}

func labelText(labels map[string]string) string {
	parts := make([]string, 0, len(labels))
	for k, v := range labels {
		if k != "instance" && k != "__name__" {
			parts = append(parts, k+"="+v)
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

// topMessages returns the most frequent "msg" values of JSON log lines,
// with the few fields that qualify them.
func topMessages(lines []string, n int) []string {
	counts := map[string]int{}
	for _, line := range lines {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		msg, _ := entry["msg"].(string)
		if msg == "" {
			continue
		}
		for _, key := range []string{"provider", "from", "to", "scope", "reason", "decision"} {
			if v, ok := entry[key].(string); ok && v != "" && len(v) < 60 {
				msg += " " + key + "=" + v
			}
		}
		counts[msg]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys[:min(n, len(keys))]
}
