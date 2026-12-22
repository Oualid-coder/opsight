// Command opsight is a read-only operations assistant served over the Model
// Context Protocol: metrics, container state, logs, alerts and runbooks.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"opsight/internal/answer"
	"opsight/internal/app"
	"opsight/internal/guard"
	"opsight/internal/mcpserver"
	"opsight/internal/rag"
)

const usage = `opsight - read-only operations assistant (MCP server)

usage:
  opsight serve [-transport stdio|http] [-addr 127.0.0.1:8765]   run the MCP server
  opsight search [-k 5] [-mode hybrid|bm25|embeddings] <query>   search the runbooks from the terminal
  opsight ask <question>                                         answer from the runbooks, with citations
  opsight index                                                  compute and cache the runbook embeddings
  opsight version

configuration (environment, all optional):
  OPSIGHT_PROMETHEUS_URL   default http://127.0.0.1:8791
  OPSIGHT_COMPOSE_PROJECT  default relay
  OPSIGHT_DOCKER_SOCKET    default: DOCKER_HOST, /var/run/docker.sock or ~/.docker/run/docker.sock
  OPSIGHT_OLLAMA_URL       default http://127.0.0.1:8795 ("off" for lexical search only)
  OPSIGHT_EMBED_MODEL      default nomic-embed-text:v1.5
  OPSIGHT_INDEX_CACHE      default <user cache dir>/opsight/embeddings.json
  OPSIGHT_AUDIT_LOG        audit log file (default: standard error)
  ANTHROPIC_API_KEY        optional: "ask" then writes an answer with a Claude model
                           (OPSIGHT_LLM_MODEL, default claude-opus-5-6); without it,
                           "ask" prints the relevant passages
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
	case "serve":
		err = serve(ctx, os.Args[2:])
	case "search":
		err = search(ctx, os.Args[2:])
	case "ask":
		err = ask(ctx, os.Args[2:])
	case "index":
		err = index(ctx)
	case "version":
		fmt.Println("opsight", app.Version)
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "opsight:", err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	transport := fs.String("transport", "stdio", "stdio or http")
	addr := fs.String("addr", "127.0.0.1:8765", "listen address of the http transport (loopback only)")
	_ = fs.Parse(args)

	cfg, err := app.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	audit, closeAudit, err := app.AuditWriter(cfg)
	if err != nil {
		return err
	}
	defer closeAudit()
	ix, warning, err := app.Index(ctx, cfg)
	if err != nil {
		return err
	}
	if warning != "" {
		fmt.Fprintln(os.Stderr, "opsight:", warning)
	}
	limits := guard.DefaultLimits()
	server := mcpserver.New(app.Tools(cfg, limits, ix), guard.New(limits, audit), app.Version)

	switch *transport {
	case "stdio":
		return server.Run(ctx, &mcp.StdioTransport{})
	case "http":
		fmt.Fprintf(os.Stderr, "opsight: MCP streamable HTTP on http://%s\n", *addr)
		return mcpserver.ServeHTTP(ctx, server, *addr)
	}
	return fmt.Errorf("unknown transport %q", *transport)
}

func search(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	k := fs.Int("k", 5, "number of passages")
	mode := fs.String("mode", "hybrid", "hybrid, bm25 or embeddings")
	_ = fs.Parse(args)
	query := strings.Join(fs.Args(), " ")
	if query == "" {
		return fmt.Errorf("search needs a query")
	}
	cfg, err := app.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	ix, warning, err := app.Index(ctx, cfg)
	if err != nil {
		return err
	}
	m := rag.Mode(*mode)
	if warning != "" && m != rag.ModeBM25 {
		fmt.Fprintln(os.Stderr, "opsight:", warning)
		m = rag.ModeBM25
	}
	hits, err := ix.Search(ctx, query, *k, m)
	if err != nil {
		return err
	}
	fmt.Printf("mode: %s\n", m)
	for _, h := range hits {
		fmt.Printf("\n%d. %s > %s  [%s]  score %.4f\n", h.Rank, h.Title, h.Section, h.Citation, h.Score)
		fmt.Println(indent(h.Text))
	}
	return nil
}

func indent(text string) string {
	return "   " + strings.ReplaceAll(text, "\n", "\n   ")
}

func index(ctx context.Context) error {
	cfg, err := app.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	ix, warning, err := app.Index(ctx, cfg)
	if err != nil {
		return err
	}
	if warning != "" {
		return fmt.Errorf("%s", warning)
	}
	fmt.Printf("%d passages embedded with %s, cached in %s\n", len(ix.Chunks()), cfg.EmbedModel, cfg.IndexCache)
	return nil
}

// ask answers a question from the runbooks. With an API key in the
// environment a model writes the answer from the retrieved passages and
// cites them; without one, or if the model fails, the passages are shown.
func ask(ctx context.Context, args []string) error {
	question := strings.Join(args, " ")
	if question == "" {
		return fmt.Errorf("ask needs a question")
	}
	cfg, err := app.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	ix, warning, err := app.Index(ctx, cfg)
	if err != nil {
		return err
	}
	mode := rag.ModeRerank
	if warning != "" {
		fmt.Fprintln(os.Stderr, "opsight:", warning)
		mode = rag.ModeBM25
	}
	hits, err := ix.Search(ctx, question, 5, mode)
	if err != nil {
		return err
	}
	var generator answer.Generator
	if answer.Enabled(os.Getenv) {
		generator = answer.NewClaude(os.Getenv("OPSIGHT_LLM_MODEL"))
	}
	fmt.Print(respond(ctx, generator, question, hits))
	return nil
}

// respond renders the answer, falling back to the passages.
func respond(ctx context.Context, generator answer.Generator, question string, hits []rag.Hit) string {
	var b strings.Builder
	if generator != nil {
		a, err := generator.Generate(ctx, question, hits)
		if err == nil {
			fmt.Fprintf(&b, "%s\n\nSources (answer written by %s from these passages):\n", a.Text, a.Model)
			for _, c := range a.Citations {
				fmt.Fprintf(&b, "  - %s\n", c)
			}
			return b.String()
		}
		fmt.Fprintf(&b, "(no generated answer: %v)\n\n", err)
	}
	b.WriteString("Here are the relevant passages:\n")
	for _, h := range hits {
		fmt.Fprintf(&b, "\n%d. %s > %s  [%s]\n%s\n", h.Rank, h.Title, h.Section, h.Citation, indent(h.Text))
	}
	return b.String()
}
