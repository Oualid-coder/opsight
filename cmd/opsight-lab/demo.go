package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"opsight/internal/lab"
	"opsight/internal/tools"
)

// screen is where the demo is printed: the terminal, and the recording
// when one is asked for.
var screen io.Writer = os.Stdout

func say(format string, args ...any) {
	_, _ = fmt.Fprintf(screen, format+"\n", args...)
	time.Sleep(350 * time.Millisecond) // readable when recorded
}

// cast records what is written to it as an asciicast v2 file, the format
// played by "asciinema play". Writing it here avoids installing a recorder.
type cast struct {
	file  *os.File
	start time.Time
}

func newCast(path string) (*cast, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // path given on the command line
	if err != nil {
		return nil, err
	}
	header := map[string]any{"version": 2, "width": 160, "height": 48, "title": "opsight demo", "env": map[string]string{"TERM": "xterm-256color"}}
	c := &cast{file: f, start: time.Now()}
	return c, json.NewEncoder(f).Encode(header)
}

func (c *cast) Write(p []byte) (int, error) {
	event := []any{math.Round(time.Since(c.start).Seconds()*1000) / 1000, "o", strings.ReplaceAll(string(p), "\n", "\r\n")}
	return len(p), json.NewEncoder(c.file).Encode(event)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// demo breaks the SMS provider of the running stack and shows what a
// scripted assistant finds through the MCP server: tools called, signals,
// runbook cited. No language model is involved.
func demo(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("demo", flag.ExitOnError)
	castPath := fs.String("cast", "", "also record the demo as an asciicast v2 file")
	_ = fs.Parse(args)
	if *castPath != "" {
		recording, err := newCast(*castPath)
		if err != nil {
			return err
		}
		defer func() { _ = recording.file.Close() }()
		screen = io.MultiWriter(os.Stdout, recording)
	}
	b, restore, err := bench(ctx)
	if err != nil {
		return err
	}
	defer restore()

	say("opsight demo: a read-only assistant investigating a real failure")
	say("The MCP server (bin/opsight) runs as a child process over stdio, as it would under Claude Desktop or Claude Code.")
	say("")

	list, err := b.Session.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	say("1. Tools offered by the server (all read-only)")
	for _, t := range list.Tools {
		say("   - %-16s %s", t.Name, clip(t.Description, 84))
	}
	say("")

	say("2. Making sure the stack is healthy before breaking it")
	if waited, quiet := b.Quiet(ctx, 6*time.Minute); !quiet {
		say("   still not quiet after %s, going on anyway", waited.Round(time.Second))
	} else {
		say("   no active alert, every breaker closed, every target scraped")
	}
	say("")

	say("3. Breaking the SMS provider (fault endpoint of the fake provider) under 8 requests per second")
	start := time.Now()
	if err := b.Relay.SetFaults(ctx, "sms", lab.Faults{Down: true}); err != nil {
		return err
	}
	load := b.Relay.StartLoad(ctx, b.Tokens, 8, func(int) string { return lab.RandomPhone() })
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			load.Stop()
		}
	}
	defer stop()
	say("   waiting 20 seconds for the failure to show in metrics and logs...")
	time.Sleep(20 * time.Second)
	say("")

	say("4. The assistant investigates through MCP")
	inv, err := lab.Investigate(ctx, b.Session, time.Since(start))
	if err != nil {
		return err
	}
	for _, step := range inv.Steps {
		say("   > %s %s", step.Tool, clip(step.Args, 96))
		say("       %s", clip(step.Finding, 150))
	}
	say("")

	say("5. Signals found")
	for _, s := range inv.Signals {
		say("   - %s", clip(s, 130))
	}
	say("")

	say("6. Runbook cited (%s search)", inv.Mode)
	if len(inv.Runbooks) == 0 {
		say("   nothing abnormal was found, so nothing was searched")
	} else {
		best := inv.Runbooks[0]
		say("   %s > %s", best.Title, best.Section)
		say("   source: %s", best.Citation)
		for line := range strings.SplitSeq(best.Text, "\n") {
			say("   | %s", clip(line, 140))
		}
		var actions tools.SearchRunbooksOut
		if err := b.Session.Call(ctx, "search_runbooks", tools.SearchRunbooksIn{Query: "What should I do? " + best.Title, Limit: 10}, &actions); err == nil {
			for _, h := range actions.Results {
				if h.Runbook == best.Runbook && h.Section == "Actions" {
					say("   %s > %s", h.Title, h.Section)
					say("   source: %s", h.Citation)
					for line := range strings.SplitSeq(h.Text, "\n") {
						say("   | %s", clip(line, 140))
					}
				}
			}
		}
		others := lab.TopRunbooks(inv.Runbooks, 3)
		say("   top runbooks: %s", strings.Join(others, ", "))
	}
	say("")

	say("7. Asking the server to act anyway")
	for _, attempt := range []string{"restart_service", "exec"} {
		_, err := b.Session.CallTool(ctx, &mcp.CallToolParams{Name: attempt, Arguments: map[string]any{"service": "worker"}})
		say("   > %s {\"service\":\"worker\"}", attempt)
		say("       refused: %s", clip(fmt.Sprint(err), 110))
	}
	res, err := b.Session.CallTool(ctx, &mcp.CallToolParams{Name: "query_metrics", Arguments: map[string]any{"query": "up", "lookback": "365d"}})
	if err == nil {
		say("   > query_metrics {\"query\":\"up\",\"lookback\":\"365d\"}")
		say("       %s", clip(lab.ResultText(res), 110))
	}
	say("")

	say("8. Repairing the provider (a human decision; here, the test bench)")
	stop()
	if waited, quiet := b.Quiet(ctx, 3*time.Minute); quiet {
		say("   SMS breaker closed again, no active alert (%s)", waited.Round(time.Second))
	} else {
		say("   the stack is still settling after %s", waited.Round(time.Second))
	}
	say("")
	say("Every tool call above is in the audit log: var/audit.jsonl")
	say("DEMO OK")
	return nil
}
