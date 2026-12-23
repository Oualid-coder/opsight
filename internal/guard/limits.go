// Package guard holds the guardrails applied to every tool call: limits,
// explicit refusals, rate limiting, timeouts, redaction and the audit log.
// It has no dependency on the MCP SDK.
package guard

import (
	"fmt"
	"time"
)

// Limits bounds what a single tool call may ask for and return.
type Limits struct {
	CallTimeout    time.Duration // wall-clock budget of one tool call
	MaxOutputBytes int           // size cap of one tool result (JSON)
	RatePerSecond  float64       // sustained tool calls per second
	RateBurst      int           // burst of tool calls

	MaxQueryLen      int           // PromQL length
	MaxRange         time.Duration // lookback of a range query
	MinStep          time.Duration // resolution of a range query
	MaxPoints        int           // points per series
	MaxSeries        int           // series per result
	MaxSelectorRange time.Duration // range selectors inside the query, e.g. [5m]
	MaxPromBody      int64         // bytes read from Prometheus

	MaxLogLines      int           // lines returned by tail_logs
	MaxLogScanLines  int           // lines read from Docker when a filter is set, so the filter has something to keep
	MaxLogPatternLen int           // length of the tail_logs pattern
	MaxLogSince      time.Duration // how far back tail_logs may read
	MaxLogLineBytes  int           // one log line
	MaxLogBody       int64         // bytes read from the Docker log stream

	MaxSearchQueryLen int           // search_runbooks query length
	MaxSearchResults  int           // search_runbooks results
	EmbedTimeout      time.Duration // time given to the embedding model before falling back to lexical search
}

// DefaultLimits are the limits the server runs with.
func DefaultLimits() Limits {
	return Limits{
		CallTimeout:    5 * time.Second,
		MaxOutputBytes: 256 << 10,
		RatePerSecond:  5,
		RateBurst:      10,

		MaxQueryLen:      500,
		MaxRange:         6 * time.Hour,
		MinStep:          5 * time.Second,
		MaxPoints:        300,
		MaxSeries:        50,
		MaxSelectorRange: time.Hour,
		MaxPromBody:      1 << 20,

		MaxLogLines:      200,
		MaxLogScanLines:  5000,
		MaxLogPatternLen: 200,
		MaxLogSince:      time.Hour,
		MaxLogLineBytes:  2000,
		MaxLogBody:       2 << 20,

		MaxSearchQueryLen: 500,
		MaxSearchResults:  10,
		EmbedTimeout:      2 * time.Second,
	}
}

// Refusal is a request rejected by a guardrail before, or instead of, being
// served. It is an expected outcome, reported to the caller in clear terms.
type Refusal struct {
	Code   string // stable identifier, e.g. "range_too_large"
	Reason string // what was asked and what the limit is
}

func (r *Refusal) Error() string { return "refused (" + r.Code + "): " + r.Reason }

// Refuse builds a Refusal.
func Refuse(code, format string, args ...any) *Refusal {
	return &Refusal{Code: code, Reason: fmt.Sprintf(format, args...)}
}
