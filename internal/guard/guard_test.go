package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func testLimits() Limits {
	l := DefaultLimits()
	l.RatePerSecond, l.RateBurst = 1000, 1000
	return l
}

func lastEntry(t *testing.T, buf *bytes.Buffer) Entry {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var e Entry
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &e); err != nil {
		t.Fatalf("audit line is not JSON: %v", err)
	}
	return e
}

func TestDoAuditsEveryCall(t *testing.T) {
	var buf bytes.Buffer
	g := New(testLimits(), &buf)
	got, err := g.Do(context.Background(), "tail_logs", map[string]any{"service": "worker", "lines": 5},
		func(context.Context) (any, error) { return map[string]string{"a": "b"}, nil })
	if err != nil || got == nil {
		t.Fatalf("Do = %v, %v", got, err)
	}
	e := lastEntry(t, &buf)
	if e.Tool != "tail_logs" || e.Outcome != OutcomeOK || e.ResultBytes != len(`{"a":"b"}`) ||
		!strings.Contains(e.Params, `"service":"worker"`) || e.Time.IsZero() || e.DurationMS < 0 {
		t.Errorf("unexpected audit entry: %+v", e)
	}
}

func TestDoRedactsParamsInAudit(t *testing.T) {
	var buf bytes.Buffer
	g := New(testLimits(), &buf)
	_, _ = g.Do(context.Background(), "search_runbooks", map[string]string{"query": "password=hunter2 for bob@example.com"},
		func(context.Context) (any, error) { return 1, nil })
	if s := buf.String(); strings.Contains(s, "hunter2") || strings.Contains(s, "bob@example.com") {
		t.Errorf("secret written to the audit log: %s", s)
	}
}

func TestDoRateLimits(t *testing.T) {
	var buf bytes.Buffer
	l := testLimits()
	l.RatePerSecond, l.RateBurst = 1, 3
	g := New(l, &buf)
	refused := 0
	for range 10 {
		_, err := g.Do(context.Background(), "get_alerts", nil, func(context.Context) (any, error) { return 1, nil })
		var r *Refusal
		if errors.As(err, &r) && r.Code == "rate_limited" {
			refused++
		}
	}
	if refused != 7 {
		t.Errorf("refused %d calls out of 10 with a burst of 3, want 7", refused)
	}
	if e := lastEntry(t, &buf); e.Outcome != OutcomeRateLimited {
		t.Errorf("outcome = %q, want %q", e.Outcome, OutcomeRateLimited)
	}
}

func TestDoTimesOutEvenIfTheCallIgnoresItsContext(t *testing.T) {
	var buf bytes.Buffer
	l := testLimits()
	l.CallTimeout = 30 * time.Millisecond
	g := New(l, &buf)
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err := g.Do(context.Background(), "query_metrics", nil, func(context.Context) (any, error) {
		<-release // a backend that never answers and ignores cancellation
		return 1, nil
	})
	var r *Refusal
	if !errors.As(err, &r) || r.Code != "timeout" {
		t.Fatalf("err = %v, want a timeout refusal", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("returned after %s", elapsed)
	}
	if e := lastEntry(t, &buf); e.Outcome != OutcomeTimeout {
		t.Errorf("outcome = %q, want %q", e.Outcome, OutcomeTimeout)
	}
}

func TestDoRefusesOversizedResults(t *testing.T) {
	var buf bytes.Buffer
	l := testLimits()
	l.MaxOutputBytes = 100
	g := New(l, &buf)
	_, err := g.Do(context.Background(), "tail_logs", nil, func(context.Context) (any, error) {
		return strings.Repeat("x", 500), nil
	})
	var r *Refusal
	if !errors.As(err, &r) || r.Code != "result_too_large" {
		t.Fatalf("err = %v, want result_too_large", err)
	}
	if e := lastEntry(t, &buf); e.Outcome != OutcomeRefused || e.ResultBytes != 502 {
		t.Errorf("unexpected audit entry: %+v", e)
	}
}

func TestDoRecordsRefusalsAndErrors(t *testing.T) {
	var buf bytes.Buffer
	g := New(testLimits(), &buf)
	_, err := g.Do(context.Background(), "query_metrics", nil, func(context.Context) (any, error) {
		return nil, Refuse("range_too_large", "asked 30d, limit 6h")
	})
	if err == nil || !strings.Contains(err.Error(), "refused (range_too_large)") {
		t.Errorf("err = %v", err)
	}
	if e := lastEntry(t, &buf); e.Outcome != OutcomeRefused || e.Reason != "range_too_large" {
		t.Errorf("unexpected audit entry: %+v", e)
	}
	_, _ = g.Do(context.Background(), "query_metrics", nil, func(context.Context) (any, error) {
		return nil, errors.New("backend down, token=abc123456789")
	})
	if e := lastEntry(t, &buf); e.Outcome != OutcomeError || strings.Contains(e.Reason, "abc123456789") {
		t.Errorf("unexpected audit entry: %+v", e)
	}
}

func TestRedact(t *testing.T) {
	cases := []struct {
		name, in, kind string
		leak           string // must not survive
	}{
		{"otp code in a JSON log", `{"msg":"fake message sent","to":"+14155550100","code":"694520"}`, "secret_value", "694520"},
		{"phone E.164", `sending to +14155550100 now`, "phone", "4155550100"},
		{"phone with separators", `call +33 6 12 34 56 78`, "phone", "12 34 56"},
		{"phone national", `contact 06 12 34 56 78`, "phone", "12 34 56"},
		{"email", `user alice.smith+ops@mail.example.org failed`, "email", "alice.smith"},
		{"jwt", `token eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZW5hbnQifQ.c2lnbmF0dXJl`, "jwt", "eyJzdWIi"},
		{"bearer", `Authorization: Bearer abcdef0123456789xyz`, "bearer", "abcdef0123456789xyz"},
		{"password pair", `db password=Sup3rS3cret! retry`, "secret_value", "Sup3rS3cret"},
		{"client secret JSON", `{"client_secret":"s3cr3t-value"}`, "secret_value", "s3cr3t-value"},
		{"env style", `OTP_HASH_KEY=9f8e7d6c5b4a39281706f5e4d3c2b1a0ffeeddccbbaa99887766554433221100`, "hex_secret", "9f8e7d6c"},
		{"api key", `key sk-ant-REDACTEDREDACTED1234`, "api_key", "REDACTEDREDACTED"},
		{"aws key", `AKIAIOSFODNN7EXAMPLE used`, "api_key", "IOSFODNN7"},
		{"url credentials", `dial postgres://admin:hunter2@db:5432/app`, "url_credentials", "hunter2"},
		{"private key", "-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----", "private_key", "MIIEow"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, counts := Redact(c.in)
			if strings.Contains(out, c.leak) {
				t.Errorf("leaked %q in %q", c.leak, out)
			}
			if counts[c.kind] == 0 {
				t.Errorf("kind %q not counted: %v (out %q)", c.kind, counts, out)
			}
		})
	}
}

func TestRedactLeavesOrdinaryLogsAlone(t *testing.T) {
	for _, in := range []string{
		`{"time":"2026-12-22T00:29:46.087108293Z","level":"INFO","msg":"otp delivered","request_id":"075517f7-9417-4c61-bbde-d9eb796b5b20","channel":"sms"}`,
		`{"level":"WARN","msg":"circuit breaker state changed","provider":"fake-sms","from":"closed","to":"open"}`,
		`{"msg":"otp queued","phone":"+141******00","status_code":200}`,
		`relay_breaker_state{provider="fake-sms"} 1 1797974285`,
	} {
		if out, counts := Redact(in); out != in {
			t.Errorf("ordinary line altered (%v):\n in  %s\n out %s", counts, in, out)
		}
	}
}
