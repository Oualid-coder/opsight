package guard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Outcomes recorded in the audit log.
const (
	OutcomeOK          = "ok"
	OutcomeRefused     = "refused"
	OutcomeRateLimited = "rate_limited"
	OutcomeTimeout     = "timeout"
	OutcomeError       = "error"
)

// Entry is one line of the audit log: one tool call.
type Entry struct {
	Time        time.Time `json:"time"`
	Tool        string    `json:"tool"`
	Params      string    `json:"params"` // JSON of the arguments, redacted and truncated
	DurationMS  float64   `json:"duration_ms"`
	ResultBytes int       `json:"result_bytes"`
	Outcome     string    `json:"outcome"`
	Reason      string    `json:"reason,omitempty"`
}

// Guard applies the cross-cutting guardrails to tool calls.
type Guard struct {
	Limits  Limits
	limiter *rate.Limiter
	now     func() time.Time

	mu  sync.Mutex
	out io.Writer
}

// New returns a Guard writing its audit log, one JSON object per line, to
// audit. A nil writer discards the log.
func New(limits Limits, audit io.Writer) *Guard {
	if audit == nil {
		audit = io.Discard
	}
	return &Guard{
		Limits:  limits,
		limiter: rate.NewLimiter(rate.Limit(limits.RatePerSecond), limits.RateBurst),
		now:     time.Now,
		out:     audit,
	}
}

// maxAuditParams bounds the copy of the arguments kept in the audit log.
const maxAuditParams = 1000

// Do runs one tool call under the guardrails: rate limit, timeout, output
// size cap and audit. fn must honour its context; if it does not, Do still
// returns when the timeout expires.
func (g *Guard) Do(ctx context.Context, tool string, params any, fn func(context.Context) (any, error)) (any, error) {
	start := g.now()
	result, size, err := g.run(ctx, fn)

	entry := Entry{
		Time:        start.UTC(),
		Tool:        tool,
		Params:      auditParams(params),
		DurationMS:  float64(g.now().Sub(start).Microseconds()) / 1000,
		ResultBytes: size,
		Outcome:     OutcomeOK,
	}
	var refusal *Refusal
	switch {
	case err == nil:
	case errors.As(err, &refusal):
		entry.Outcome = OutcomeRefused
		if refusal.Code == "rate_limited" {
			entry.Outcome = OutcomeRateLimited
		}
		entry.Reason = refusal.Code
	case errors.Is(err, context.DeadlineExceeded):
		entry.Outcome, entry.Reason = OutcomeTimeout, "call exceeded "+g.Limits.CallTimeout.String()
		err = Refuse("timeout", "the call exceeded the %s time limit", g.Limits.CallTimeout)
	default:
		entry.Outcome = OutcomeError
		entry.Reason, _ = Redact(err.Error())
	}
	g.write(entry)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (g *Guard) run(ctx context.Context, fn func(context.Context) (any, error)) (any, int, error) {
	if !g.limiter.Allow() {
		return nil, 0, Refuse("rate_limited", "more than %g calls per second (burst %d); retry shortly",
			g.Limits.RatePerSecond, g.Limits.RateBurst)
	}
	ctx, cancel := context.WithTimeout(ctx, g.Limits.CallTimeout)
	defer cancel()

	type outcome struct {
		result any
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := fn(ctx)
		done <- outcome{result, err}
	}()
	var o outcome
	select {
	case o = <-done:
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
	if o.err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, o.err
	}
	encoded, err := json.Marshal(o.result)
	if err != nil {
		return nil, 0, err
	}
	if len(encoded) > g.Limits.MaxOutputBytes {
		return nil, len(encoded), Refuse("result_too_large",
			"the result is %d bytes, over the %d byte limit; narrow the request", len(encoded), g.Limits.MaxOutputBytes)
	}
	return o.result, len(encoded), nil
}

func auditParams(params any) string {
	raw, err := json.Marshal(params)
	if err != nil {
		return "unserialisable"
	}
	s, _ := Redact(string(raw))
	if len(s) > maxAuditParams {
		s = s[:maxAuditParams] + "...(truncated)"
	}
	return s
}

func (g *Guard) write(e Entry) {
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	_, _ = g.out.Write(append(line, '\n'))
}
