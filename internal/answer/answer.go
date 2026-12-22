// Package answer turns retrieved runbook passages into a written answer
// with a language model. It is optional: without an API key, or on any
// failure, the caller shows the passages themselves.
package answer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"opsight/internal/rag"
)

// DefaultModel is the model used unless OPSIGHT_LLM_MODEL says otherwise.
const DefaultModel = "claude-opus-5-6"

const system = `You are an operations assistant answering from runbooks.
Answer the question using only the runbook passages provided as search results. If they do not contain the answer, say so.
You have read-only access: describe the actions a human should take, never claim to have performed one.
Be concise: a short diagnosis, then the steps. Quote metric names, queries and log messages exactly as written in the passages.`

// Answer is a generated answer and the passages it cites.
type Answer struct {
	Text      string   // the answer
	Citations []string // citations of the passages actually used, e.g. runbooks/x.md#actions
	Model     string
}

// Generator writes an answer to a question from passages.
type Generator interface {
	Generate(ctx context.Context, question string, passages []rag.Hit) (Answer, error)
}

// Claude generates answers with the Anthropic API.
type Claude struct {
	client anthropic.Client
	model  string
}

// Enabled reports whether generation is configured: only when an API key
// is present in the environment.
func Enabled(getenv func(string) string) bool { return getenv("ANTHROPIC_API_KEY") != "" }

// NewClaude returns a generator reading its API key from the environment.
// Extra options are for tests (base URL of a local fake).
func NewClaude(model string, opts ...option.RequestOption) *Claude {
	if model == "" {
		model = DefaultModel
	}
	opts = append([]option.RequestOption{option.WithMaxRetries(1), option.WithRequestTimeout(60 * time.Second)}, opts...)
	return &Claude{client: anthropic.NewClient(opts...), model: model}
}

// ErrNoAnswer reports a response that cannot be used: refused, truncated
// or without any citation. The caller falls back to the passages.
var ErrNoAnswer = errors.New("answer: the model returned no usable answer")

// Generate implements Generator. The passages are sent as search results
// with citations enabled, so every claim of the answer points at the
// passage it comes from.
func (c *Claude) Generate(ctx context.Context, question string, passages []rag.Hit) (Answer, error) {
	if len(passages) == 0 {
		return Answer{}, ErrNoAnswer
	}
	blocks := make([]anthropic.ContentBlockParamUnion, 0, len(passages)+1)
	for _, p := range passages {
		blocks = append(blocks, anthropic.ContentBlockParamUnion{OfSearchResult: &anthropic.SearchResultBlockParam{
			Source:    p.Citation,
			Title:     p.Title + " > " + p.Section,
			Content:   []anthropic.TextBlockParam{{Text: p.Text}},
			Citations: anthropic.CitationsConfigParam{Enabled: anthropic.Bool(true)},
		}})
	}
	blocks = append(blocks, anthropic.NewTextBlock(question))

	resp, err := c.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:        c.model,
		MaxTokens:    16000,
		System:       []anthropic.TextBlockParam{{Text: system}},
		OutputConfig: anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffortLow},
		Messages:     []anthropic.MessageParam{anthropic.NewUserMessage(blocks...)},
	})
	if err != nil {
		return Answer{}, fmt.Errorf("answer: %w", err)
	}
	if resp.StopReason != anthropic.StopReasonEndTurn {
		return Answer{}, fmt.Errorf("%w (stop reason %q)", ErrNoAnswer, resp.StopReason)
	}
	known := map[string]bool{}
	for _, p := range passages {
		known[p.Citation] = true
	}
	var text strings.Builder
	cited := map[string]bool{}
	for _, block := range resp.Content {
		tb, ok := block.AsAny().(anthropic.TextBlock)
		if !ok {
			continue
		}
		text.WriteString(tb.Text)
		var marks []string
		for _, citation := range tb.Citations {
			// Only sources that were really sent count as citations.
			if src := citation.Source; known[src] && !contains(marks, src) {
				marks = append(marks, src)
				cited[src] = true
			}
		}
		if len(marks) > 0 {
			text.WriteString(" [" + strings.Join(marks, ", ") + "]")
		}
	}
	if strings.TrimSpace(text.String()) == "" || len(cited) == 0 {
		return Answer{}, ErrNoAnswer
	}
	out := Answer{Text: strings.TrimSpace(text.String()), Model: c.model}
	for src := range cited {
		out.Citations = append(out.Citations, src)
	}
	sort.Strings(out.Citations)
	return out, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
