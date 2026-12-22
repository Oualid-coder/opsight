package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"opsight/internal/answer"
	"opsight/internal/rag"
)

var hits = []rag.Hit{{Rank: 1, Title: "SMS circuit breaker open", Section: "Actions", Citation: "runbooks/sms-breaker-open.md#actions", Text: "Do not restart the worker."}}

type fakeGenerator struct {
	answer answer.Answer
	err    error
}

func (f fakeGenerator) Generate(context.Context, string, []rag.Hit) (answer.Answer, error) {
	return f.answer, f.err
}

func TestRespondWithoutAModelShowsThePassagesWithSources(t *testing.T) {
	out := respond(context.Background(), nil, "q", hits)
	if !strings.HasPrefix(out, "Here are the relevant passages:") || !strings.Contains(out, "[runbooks/sms-breaker-open.md#actions]") {
		t.Errorf("unexpected output: %q", out)
	}
}

func TestRespondFallsBackWhenTheModelFails(t *testing.T) {
	out := respond(context.Background(), fakeGenerator{err: errors.New("api down")}, "q", hits)
	if !strings.Contains(out, "no generated answer") || !strings.Contains(out, "[runbooks/sms-breaker-open.md#actions]") {
		t.Errorf("unexpected output: %q", out)
	}
}

func TestRespondPrintsTheAnswerAndItsSources(t *testing.T) {
	g := fakeGenerator{answer: answer.Answer{Text: "Leave it running.", Citations: []string{"runbooks/sms-breaker-open.md#actions"}, Model: "m"}}
	out := respond(context.Background(), g, "q", hits)
	if !strings.HasPrefix(out, "Leave it running.") || !strings.Contains(out, "  - runbooks/sms-breaker-open.md#actions") {
		t.Errorf("unexpected output: %q", out)
	}
}

// The MCP server binary must not contain the test bench, which is the only
// code able to inject faults into the observed stack.
func TestServerBinaryDoesNotLinkTheTestBench(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	for _, forbidden := range []string{"opsight/internal/lab", "opsight/internal/fakes", "opsight/eval"} {
		for dep := range strings.SplitSeq(string(out), "\n") {
			if dep == forbidden {
				t.Errorf("cmd/opsight links %s", forbidden)
			}
		}
	}
}
