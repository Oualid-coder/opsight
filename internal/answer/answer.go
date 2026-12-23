// Package answer turns retrieved runbook passages into a written answer
// with a language model. It is optional: without an API key, or on any
// failure, the caller shows the passages themselves.
//
// The client is a single HTTPS POST written with net/http: one endpoint is
// used, so no SDK is pulled in.
package answer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"
	"time"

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

// Claude generates answers with the Anthropic Messages API.
type Claude struct {
	http    *http.Client
	baseURL string // fixed in production; tests point it at a local fake
	key     string // from the environment only; never logged, never in an error
	model   string
}

const (
	apiURL     = "https://api.anthropic.com"
	apiVersion = "2023-06-01"
	// Timeout is the whole budget of one answer, connection included. Past
	// it the caller shows the passages: an on-call reader does not wait.
	Timeout   = 20 * time.Second
	maxTokens = 2000
	maxBody   = 1 << 20 // bytes read from the API
)

// Enabled reports whether generation is configured: only when an API key
// is present in the environment.
func Enabled(getenv func(string) string) bool { return getenv("ANTHROPIC_API_KEY") != "" }

// NewClaude returns a generator. The key comes from ANTHROPIC_API_KEY and
// the model from OPSIGHT_LLM_MODEL, both read through getenv.
func NewClaude(getenv func(string) string) *Claude {
	model := getenv("OPSIGHT_LLM_MODEL")
	if model == "" {
		model = DefaultModel
	}
	return &Claude{
		http: &http.Client{
			Timeout: Timeout,
			// The key travels in a header Go does not strip on redirect:
			// never follow one.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		baseURL: apiURL, key: getenv("ANTHROPIC_API_KEY"), model: model,
	}
}

// ErrNoAnswer reports a response that cannot be used: refused, truncated,
// malformed or without a verifiable citation. The caller falls back to the
// passages.
var ErrNoAnswer = errors.New("answer: the model returned no usable answer")

// The request and response shapes of POST /v1/messages, limited to the
// fields used here.
type (
	textBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	searchResult struct {
		Type      string      `json:"type"`
		Source    string      `json:"source"`
		Title     string      `json:"title"`
		Content   []textBlock `json:"content"`
		Citations struct {
			Enabled bool `json:"enabled"`
		} `json:"citations"`
	}
	request struct {
		Model        string `json:"model"`
		MaxTokens    int    `json:"max_tokens"`
		System       string `json:"system"`
		OutputConfig struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
		Messages []requestMessage `json:"messages"`
	}
	requestMessage struct {
		Role    string `json:"role"`
		Content []any  `json:"content"`
	}
	response struct {
		Type       string `json:"type"`
		Role       string `json:"role"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Citations []struct {
				Type              string `json:"type"`
				Source            string `json:"source"`
				CitedText         string `json:"cited_text"`
				SearchResultIndex *int   `json:"search_result_index"`
			} `json:"citations"`
		} `json:"content"`
	}
)

// Generate implements Generator. The passages are sent as search results
// with citations enabled, so every claim of the answer points at the
// passage it comes from. The response is validated before it is used.
func (c *Claude) Generate(ctx context.Context, question string, passages []rag.Hit) (Answer, error) {
	if len(passages) == 0 {
		return Answer{}, ErrNoAnswer
	}
	req := request{Model: c.model, MaxTokens: maxTokens, System: system}
	req.OutputConfig.Effort = "low"
	content := make([]any, 0, len(passages)+1)
	for _, p := range passages {
		sr := searchResult{Type: "search_result", Source: p.Citation, Title: p.Title + " > " + p.Section,
			Content: []textBlock{{Type: "text", Text: p.Text}}}
		sr.Citations.Enabled = true
		content = append(content, sr)
	}
	content = append(content, textBlock{Type: "text", Text: question})
	req.Messages = []requestMessage{{Role: "user", Content: content}}
	payload, err := json.Marshal(req)
	if err != nil {
		return Answer{}, fmt.Errorf("answer: %w", err)
	}

	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/messages", bytes.NewReader(payload))
	if err != nil {
		return Answer{}, fmt.Errorf("answer: %w", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Anthropic-Version", apiVersion)
	hreq.Header.Set("X-Api-Key", c.key)
	res, err := c.http.Do(hreq)
	if err != nil {
		return Answer{}, fmt.Errorf("answer: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return Answer{}, fmt.Errorf("answer: reading the response: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		// Only the status and the error type are reported: the body of an
		// error is not ours to print.
		var apiErr struct {
			Error struct {
				Type string `json:"type"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &apiErr)
		return Answer{}, fmt.Errorf("answer: the API answered %d %s", res.StatusCode, clean(apiErr.Error.Type))
	}
	return c.validate(res.Header.Get("Content-Type"), raw, passages)
}

// validate checks that the response is the JSON message expected and that
// its citations are real: each one names a passage that was sent and
// quotes text that is in it. Anything else is ErrNoAnswer.
func (c *Claude) validate(contentType string, raw []byte, passages []rag.Hit) (Answer, error) {
	reject := func(why string) (Answer, error) { return Answer{}, fmt.Errorf("%w (%s)", ErrNoAnswer, why) }
	if mt, _, err := mime.ParseMediaType(contentType); err != nil || mt != "application/json" {
		return reject("not JSON")
	}
	if len(raw) > maxBody {
		return reject("response too large")
	}
	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return reject("malformed JSON")
	}
	if resp.Type != "message" || resp.Role != "assistant" {
		return reject("not an assistant message")
	}
	if resp.StopReason != "end_turn" {
		return reject("stop reason " + clean(resp.StopReason))
	}
	var text strings.Builder
	cited := map[string]bool{}
	for _, block := range resp.Content {
		if block.Type != "text" {
			continue // thinking and other blocks are not part of the answer
		}
		text.WriteString(block.Text)
		var marks []string
		for _, ct := range block.Citations {
			i := ct.SearchResultIndex
			if ct.Type != "search_result_location" || i == nil || *i < 0 || *i >= len(passages) {
				return reject("citation of something that was not sent")
			}
			p := passages[*i]
			if ct.Source != p.Citation || strings.TrimSpace(ct.CitedText) == "" || !strings.Contains(squash(p.Text), squash(ct.CitedText)) {
				return reject("citation that does not match the passage")
			}
			if !contains(marks, p.Citation) {
				marks = append(marks, p.Citation)
				cited[p.Citation] = true
			}
		}
		if len(marks) > 0 {
			text.WriteString(" [" + strings.Join(marks, ", ") + "]")
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return reject("empty answer")
	}
	if len(cited) == 0 {
		return reject("no citation")
	}
	out := Answer{Text: strings.TrimSpace(text.String()), Model: c.model}
	for src := range cited {
		out.Citations = append(out.Citations, src)
	}
	sort.Strings(out.Citations)
	return out, nil
}

// squash collapses whitespace, so a quote survives re-wrapping.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// clean keeps a short identifier-like value fit for an error message.
func clean(s string) string {
	if len(s) > 40 {
		s = s[:40]
	}
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			return r
		}
		return -1
	}, s)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
