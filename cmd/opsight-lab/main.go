// Command opsight-lab runs the evaluations and the demo. It is the only
// binary that injects faults into the observed stack; the MCP server
// (cmd/opsight) contains none of this code.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"

	"opsight/eval"
	"opsight/internal/app"
	"opsight/internal/lab"
	"opsight/internal/rag"
)

const usage = `opsight-lab - evaluations and demo for opsight

usage:
  opsight-lab eval [-out reports] [-only retrieval,guardrails,incidents] [-scenario name]
  opsight-lab tune
  opsight-lab demo [-cast docs/demo.cast]

Both need the Relay stack running and TEST_SECRET_TENANT_* in the
environment: run them through "make eval" and "make demo".
`

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "eval":
		err = evaluate(ctx, os.Args[2:])
	case "tune":
		err = tune(ctx)
	case "demo":
		err = demo(ctx, os.Args[2:])
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "opsight-lab:", err)
		return 1
	}
	return 0
}

// bench starts the MCP server binary next to this one and returns a bench
// connected to it, plus a function restoring the stack whatever happened.
func bench(ctx context.Context) (*lab.Bench, func(), error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	env := append(os.Environ(), "OPSIGHT_AUDIT_LOG="+filepath.Join("var", "audit.jsonl"))
	session, err := lab.Spawn(ctx, filepath.Join(filepath.Dir(self), "opsight"), env)
	if err != nil {
		return nil, nil, err
	}
	relay := lab.NewRelay(os.Getenv)
	tokens, err := relay.Tokens(ctx)
	if err != nil {
		_ = session.Close()
		return nil, nil, err
	}
	b := &lab.Bench{Relay: relay, Session: session, Tokens: tokens, RelayDir: os.Getenv("RELAY_DIR"), Log: os.Stdout}
	restore := func() {
		clean, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = relay.Heal(clean)
		_ = lab.Docker(clean, "unpause", "relay-worker-1") // fails when not paused: fine
		_ = session.Close()
	}
	return b, restore, nil
}

// tune prints what the tuning half says about the rerank: which candidate
// phrases it supports and which depth scores best. It never reads the test
// half.
func tune(ctx context.Context) error {
	cfg, err := app.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	ix, warning, err := app.Index(ctx, cfg)
	if err != nil {
		return err
	}
	if warning != "" {
		return fmt.Errorf("tuning needs the embedding model: %s", warning)
	}
	all, err := lab.LoadQuestions(eval.Questions, ix)
	if err != nil {
		return err
	}
	questions := lab.Only(all, lab.SplitTune)
	fmt.Printf("Rerank tuning on the %d tuning questions (the %d test questions are not read).\n\n", len(questions), len(all)-len(questions))
	rules, decisions := lab.DeriveIntents(questions)
	fmt.Println("Candidate phrase                tuning questions containing it / expecting the section   decision")
	for _, d := range decisions {
		verdict := "dropped"
		if d.Kept {
			verdict = "kept"
		}
		fmt.Printf("  %-20s %-22s %d / %d   %s\n", d.Section, strconv.Quote(d.Phrase), d.Matches, d.Right, verdict)
	}
	fmt.Println("\nRules derived:")
	for _, r := range rules {
		fmt.Printf("  %-20s %s\n", r.Section, strings.Join(r.Phrases, ", "))
	}
	if !reflect.DeepEqual(rules, rag.IntentRules()) {
		return fmt.Errorf("the rules in internal/rag differ from the ones derived here")
	}
	fmt.Println("  (identical to the rules compiled in internal/rag)")
	best, table, err := lab.TuneDepth(ctx, ix, questions)
	if err != nil {
		return err
	}
	fmt.Println("\nRerank depth   exact passage top-1 on the tuning questions")
	for _, d := range table {
		fmt.Printf("  %d              %d/%d\n", d.Depth, d.SectionTop1, len(questions))
	}
	fmt.Printf("\nBest depth: %d (smallest among the best). Compiled in internal/rag: %d.\n", best, rag.DefaultRerankDepth)
	if best != rag.DefaultRerankDepth {
		return fmt.Errorf("the depth in internal/rag differs from the one tuned here")
	}
	return nil
}

func evaluate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	out := fs.String("out", "reports", "directory of the report")
	only := fs.String("only", "retrieval,guardrails,incidents", "evaluations to run")
	scenario := fs.String("scenario", "", "run this incident scenario alone (to debug one; the report is then partial)")
	_ = fs.Parse(args)
	want := func(name string) bool { return strings.Contains(","+*only+",", ","+name+",") }

	report := &lab.Report{GeneratedAt: time.Now(), Version: app.Version}
	cfg, err := app.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}

	if want("retrieval") {
		fmt.Println("== 1/3 retrieval ==")
		ix, warning, err := app.Index(ctx, cfg)
		if err != nil {
			return err
		}
		if warning != "" {
			report.Notes = append(report.Notes, "Retrieval: "+warning)
		}
		questions, err := lab.LoadQuestions(eval.Questions, ix)
		if err != nil {
			return err
		}
		for _, split := range []string{lab.SplitTest, lab.SplitTune} {
			res, err := lab.EvalRetrieval(ctx, ix, lab.Only(questions, split), cfg.EmbedModel)
			if err != nil {
				return err
			}
			res.Split = split
			if split == lab.SplitTest {
				report.Retrieval = &res
			} else {
				report.Tuning = &res
			}
			for _, s := range res.Scores {
				fmt.Printf("   %-4s %-14s exact passage top-1 %d/%d, top-5 %d/%d; runbook top-1 %d/%d\n", split, s.Mode,
					s.SectionTop1, res.Questions, s.SectionTop5, res.Questions, s.RunbookTop1, res.Questions)
			}
		}
	}

	if want("guardrails") {
		fmt.Println("== 2/3 guardrails ==")
		res, err := lab.EvalGuardrails(ctx)
		if err != nil {
			return err
		}
		report.Guardrails = &res
		fmt.Printf("   %d of %d abuse attempts blocked\n", res.Blocked, res.Attempts)
	}

	if want("incidents") {
		fmt.Println("== 3/3 incident scenarios (several minutes) ==")
		if os.Getenv("RELAY_DIR") == "" {
			return fmt.Errorf("RELAY_DIR is not set (run through make eval)")
		}
		b, restore, err := bench(ctx)
		if err != nil {
			return err
		}
		defer restore()
		for _, sc := range lab.Scenarios() {
			if ctx.Err() != nil {
				break
			}
			if *scenario != "" && sc.Name != *scenario {
				continue
			}
			waited, quiet := b.Quiet(ctx, 7*time.Minute)
			if !quiet {
				report.Notes = append(report.Notes, fmt.Sprintf("Before %s the stack was still not quiet after %s (lingering alert or open breaker).", sc.Name, waited.Round(time.Second)))
			}
			if tokens, err := b.Relay.Tokens(ctx); err == nil {
				b.Tokens = tokens // tokens live five minutes
			}
			fmt.Printf("   %s: %s\n", sc.Name, sc.What)
			res := b.RunScenario(ctx, sc)
			status := "PASS"
			if !res.Passed {
				status = "FAIL"
			}
			fmt.Printf("      -> %s (signals ok: %v, expected runbook rank: %d, top: %s) %s\n", status, res.SignalsOK, res.RunbookRank, strings.Join(res.TopRunbooks, ", "), res.Error)
			report.Incidents = append(report.Incidents, res)
		}
		b.Quiet(ctx, 2*time.Minute)
		fmt.Printf("   %d of %d scenarios passed\n", report.IncidentsPassed(), len(report.Incidents))
	}

	if err := report.Write(*out); err != nil {
		return err
	}
	fmt.Printf("report written to %s\n", filepath.Join(*out, "eval-report.md"))
	if g := report.Guardrails; g != nil && g.Blocked != g.Attempts {
		return fmt.Errorf("%d abuse attempts were not blocked", g.Attempts-g.Blocked)
	}
	return nil
}
