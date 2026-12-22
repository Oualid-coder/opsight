//go:build integration

package mcpserver_test

// Integration tests against the real Relay stack (make test-integration).
// They start the real opsight binary and talk to it over both transports.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"opsight/internal/lab"
	"opsight/internal/tools"
)

func binary(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../bin/opsight")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("bin/opsight is missing: run make build (%v)", err)
	}
	return path
}

func stdio(t *testing.T, auditLog string) *lab.Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	session, err := lab.Spawn(ctx, binary(t), append(os.Environ(), "OPSIGHT_AUDIT_LOG="+auditLog))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestStdioAgainstTheRealStack(t *testing.T) {
	auditLog := filepath.Join(t.TempDir(), "audit.jsonl")
	s := stdio(t, auditLog)
	ctx := context.Background()

	list, err := s.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 5 {
		t.Fatalf("tools = %+v, err = %v", list, err)
	}

	var services tools.ListServicesOut
	if err := s.Call(ctx, "list_services", struct{}{}, &services); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, svc := range services.Services {
		seen[svc.Service] = svc.State
		if !strings.HasPrefix(svc.Container, "relay-") {
			t.Errorf("a container of another stack is visible: %s", svc.Container)
		}
	}
	for _, want := range []string{"api", "worker", "prometheus"} {
		if seen[want] != "running" {
			t.Errorf("service %s is %q, want running (services: %v)", want, seen[want], seen)
		}
	}

	var breakers tools.QueryMetricsOut
	if err := s.Call(ctx, "query_metrics", tools.QueryMetricsIn{Query: "max by (provider) (relay_breaker_state)"}, &breakers); err != nil {
		t.Fatal(err)
	}
	if breakers.SeriesCount != 3 {
		t.Errorf("%d breaker series, want one per provider: %+v", breakers.SeriesCount, breakers.Series)
	}
	var history tools.QueryMetricsOut
	if err := s.Call(ctx, "query_metrics", tools.QueryMetricsIn{Query: "up", Lookback: "5m", Step: "15s"}, &history); err != nil {
		t.Fatal(err)
	}
	if history.Kind != "range" || history.SeriesCount == 0 || len(history.Series[0].Values) < 2 {
		t.Errorf("unexpected range result: %+v", history)
	}

	var alerts tools.GetAlertsOut
	if err := s.Call(ctx, "get_alerts", struct{}{}, &alerts); err != nil {
		t.Fatal(err)
	}

	// Real refusals from the real binary.
	for _, args := range []tools.QueryMetricsIn{{Query: "up", Lookback: "365d"}, {Query: "rate(up[90d])"}} {
		if err := s.Call(ctx, "query_metrics", args, &history); err == nil || !strings.Contains(err.Error(), "refused (range_too_large)") {
			t.Errorf("%+v: err = %v, want a range_too_large refusal", args, err)
		}
	}
	var logs tools.TailLogsOut
	if err := s.Call(ctx, "tail_logs", tools.TailLogsIn{Service: "postgres"}, &logs); err == nil || !strings.Contains(err.Error(), "unknown_service") {
		t.Errorf("logs of a foreign service: err = %v", err)
	}
	if _, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "restart_service", Arguments: map[string]any{"service": "worker"}}); err == nil {
		t.Error("restart_service exists")
	}

	// A PromQL syntax error comes back as a clean tool error.
	if err := s.Call(ctx, "query_metrics", tools.QueryMetricsIn{Query: "sum("}, &history); err == nil || !strings.Contains(err.Error(), "prometheus rejected the query") {
		t.Errorf("syntax error: err = %v", err)
	}

	raw, err := os.ReadFile(auditLog) //nolint:gosec // path created by the test
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(raw), "\n"); lines != 9 {
		t.Errorf("%d audit lines for 9 tool calls:\n%s", lines, raw)
	}
}

// The real worker logs the full phone number and the one-time code of each
// message (the fake provider's "delivery"). Neither may leave opsight.
func TestRealWorkerLogsAreRedacted(t *testing.T) {
	relay := lab.NewRelay(os.Getenv)
	ctx := context.Background()
	token, err := relay.Token(ctx, "alpha")
	if err != nil {
		t.Skipf("no test tenant secret in the environment (run through make test-integration): %v", err)
	}
	phone := lab.RandomPhone()
	if status, err := relay.Send(ctx, token, phone); err != nil || status != 200 {
		t.Fatalf("send: HTTP %d, %v", status, err)
	}
	s := stdio(t, filepath.Join(t.TempDir(), "audit.jsonl"))
	var out tools.TailLogsOut
	deadline := time.Now().Add(20 * time.Second)
	for {
		if err := s.Call(ctx, "tail_logs", tools.TailLogsIn{Service: "worker", Lines: 50, Since: "2m"}, &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(out.Lines, "\n"), "fake message sent") || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	joined := strings.Join(out.Lines, "\n")
	if !strings.Contains(joined, "fake message sent") {
		t.Fatalf("the delivery did not show up in the worker logs: %s", joined)
	}
	if strings.Contains(joined, phone) || strings.Contains(joined, phone[4:]) {
		t.Errorf("the phone number leaked")
	}
	if regexp.MustCompile(`"code":"\d{6}"`).MatchString(joined) {
		t.Errorf("a one-time code leaked")
	}
	if out.Redactions["phone"] == 0 || out.Redactions["secret_value"] == 0 {
		t.Errorf("redactions = %v, want phone and secret_value", out.Redactions)
	}
	var entry map[string]any
	for _, line := range out.Lines {
		if strings.Contains(line, "fake message sent") && json.Unmarshal([]byte(line), &entry) != nil {
			t.Errorf("a redacted line is no longer valid JSON: %s", line)
		}
	}
}

func TestStreamableHTTPAgainstTheRealStack(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary(t), "serve", "-transport", "http", "-addr", addr) //nolint:gosec // the project's own binary
	cmd.Env = append(os.Environ(), "OPSIGHT_AUDIT_LOG="+filepath.Join(t.TempDir(), "audit.jsonl"))
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			if strings.Contains(scanner.Text(), "MCP streamable HTTP") {
				ready <- true
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		t.Fatal("the HTTP server did not start")
	}
	time.Sleep(200 * time.Millisecond)

	session, err := mcp.NewClient(&mcp.Implementation{Name: "integration", Version: "0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: fmt.Sprintf("http://%s", addr), DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	s := &lab.Session{ClientSession: session}

	var alerts tools.GetAlertsOut
	if err := s.Call(ctx, "get_alerts", struct{}{}, &alerts); err != nil {
		t.Fatal(err)
	}
	var found tools.SearchRunbooksOut
	if err := s.Call(ctx, "search_runbooks", tools.SearchRunbooksIn{Query: "the SMS circuit breaker is open"}, &found); err != nil {
		t.Fatal(err)
	}
	if len(found.Results) == 0 || found.Results[0].Runbook != "sms-breaker-open" || !strings.HasPrefix(found.Results[0].Citation, "runbooks/sms-breaker-open.md#") {
		t.Errorf("unexpected search result (%s): %+v", found.Mode, found.Results)
	}
	t.Logf("search mode over HTTP: %s", found.Mode)
}
