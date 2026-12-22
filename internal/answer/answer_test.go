package answer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"opsight/internal/rag"
)

var passages = []rag.Hit{
	{Runbook: "sms-breaker-open", Title: "SMS circuit breaker open", Section: "Actions", Citation: "runbooks/sms-breaker-open.md#actions", Text: "Do not restart the worker to reset the breaker."},
	{Runbook: "worker-stuck", Title: "Worker stuck", Section: "Symptoms", Citation: "runbooks/worker-stuck.md#symptoms", Text: "No code is delivered."},
}

// fakeAPI is a local stand-in for the Messages API: no network is used.
func fakeAPI(t *testing.T, status int, body string, seen *map[string]any) *Claude {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, seen)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewClaude("", option.WithBaseURL(srv.URL), option.WithAPIKey("test-key"), option.WithMaxRetries(0))
}

func message(stop, content string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-6","content":` + content +
		`,"stop_reason":"` + stop + `","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":5}}`
}

const cited = `[{"type":"text","text":"Leave the worker running: a restart only sends more calls to a dead provider.","citations":[{"type":"search_result_location","source":"runbooks/sms-breaker-open.md#actions","title":"SMS circuit breaker open > Actions","cited_text":"Do not restart the worker","search_result_index":0,"start_block_index":0,"end_block_index":0}]}]`

func TestEnabledOnlyWithAKey(t *testing.T) {
	if Enabled(func(string) string { return "" }) {
		t.Error("generation must be off without ANTHROPIC_API_KEY")
	}
	if !Enabled(func(k string) string { return map[string]string{"ANTHROPIC_API_KEY": "x"}[k] }) {
		t.Error("generation must be on with ANTHROPIC_API_KEY")
	}
}

func TestGenerateSendsPassagesAsCitableSearchResults(t *testing.T) {
	seen := map[string]any{}
	c := fakeAPI(t, http.StatusOK, message("end_turn", cited), &seen)
	got, err := c.Generate(context.Background(), "Should I restart the worker?", passages)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Text, "Leave the worker running") || !strings.Contains(got.Text, "[runbooks/sms-breaker-open.md#actions]") ||
		len(got.Citations) != 1 || got.Citations[0] != "runbooks/sms-breaker-open.md#actions" || got.Model != DefaultModel {
		t.Errorf("unexpected answer: %+v", got)
	}
	if seen["model"] != DefaultModel {
		t.Errorf("model = %v", seen["model"])
	}
	content := seen["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(content) != 3 {
		t.Fatalf("%d content blocks sent, want 2 passages and the question", len(content))
	}
	first := content[0].(map[string]any)
	if first["type"] != "search_result" || first["source"] != "runbooks/sms-breaker-open.md#actions" ||
		first["citations"].(map[string]any)["enabled"] != true {
		t.Errorf("passage not sent as a citable search result: %v", first)
	}
	if last := content[2].(map[string]any); last["text"] != "Should I restart the worker?" {
		t.Errorf("question not sent last: %v", last)
	}
}

func TestGenerateRejectsUnusableAnswers(t *testing.T) {
	uncited := `[{"type":"text","text":"Just restart everything."}]`
	foreign := `[{"type":"text","text":"x","citations":[{"type":"search_result_location","source":"https://elsewhere.example/doc","title":"t","cited_text":"c","search_result_index":0,"start_block_index":0,"end_block_index":0}]}]`
	cases := map[string]*Claude{
		"no citation":             fakeAPI(t, http.StatusOK, message("end_turn", uncited), nil),
		"citation of another doc": fakeAPI(t, http.StatusOK, message("end_turn", foreign), nil),
		"refusal":                 fakeAPI(t, http.StatusOK, message("refusal", `[]`), nil),
		"truncated":               fakeAPI(t, http.StatusOK, message("max_tokens", cited), nil),
	}
	for name, c := range cases {
		if _, err := c.Generate(context.Background(), "q", passages); !errors.Is(err, ErrNoAnswer) {
			t.Errorf("%s: err = %v, want ErrNoAnswer", name, err)
		}
	}
	apiDown := fakeAPI(t, http.StatusInternalServerError, `{"type":"error","error":{"type":"api_error","message":"boom"}}`, nil)
	if _, err := apiDown.Generate(context.Background(), "q", passages); err == nil {
		t.Error("an API error must be returned")
	}
	if _, err := apiDown.Generate(context.Background(), "q", nil); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("no passage: err = %v, want ErrNoAnswer", err)
	}
}
