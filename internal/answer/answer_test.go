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
	"time"

	"opsight/internal/rag"
)

var passages = []rag.Hit{
	{Runbook: "sms-breaker-open", Title: "SMS circuit breaker open", Section: "Actions", Citation: "runbooks/sms-breaker-open.md#actions", Text: "Do not restart the worker to reset the breaker."},
	{Runbook: "worker-stuck", Title: "Worker stuck", Section: "Symptoms", Citation: "runbooks/worker-stuck.md#symptoms", Text: "No code is delivered."},
}

const testKey = "test-key-never-real"

func env(k string) string { return map[string]string{"ANTHROPIC_API_KEY": testKey}[k] }

// local returns a generator talking to a local handler: no network is used.
func local(t *testing.T, h http.HandlerFunc) *Claude {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewClaude(env)
	c.baseURL = srv.URL
	return c
}

// fakeAPI is a local stand-in for the Messages API.
func fakeAPI(t *testing.T, status int, body string, seen *map[string]any) *Claude {
	t.Helper()
	return local(t, func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, seen)
			(*seen)["_path"], (*seen)["_key"], (*seen)["_version"] = r.Method+" "+r.URL.Path, r.Header.Get("X-Api-Key"), r.Header.Get("Anthropic-Version")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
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
	if seen["model"] != DefaultModel || seen["_path"] != "POST /v1/messages" || seen["_key"] != testKey || seen["_version"] != "2023-06-01" ||
		seen["max_tokens"] != float64(maxTokens) || seen["output_config"].(map[string]any)["effort"] != "low" {
		t.Errorf("unexpected request: %v", seen)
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
	outOfRange := strings.Replace(cited, `"search_result_index":0`, `"search_result_index":7`, 1)
	wrongPassage := strings.Replace(cited, `"search_result_index":0`, `"search_result_index":1`, 1)
	invented := strings.Replace(cited, `"cited_text":"Do not restart the worker"`, `"cited_text":"Restart the worker at once"`, 1)
	cases := map[string]*Claude{
		"no citation":                   fakeAPI(t, http.StatusOK, message("end_turn", uncited), nil),
		"citation of another doc":       fakeAPI(t, http.StatusOK, message("end_turn", foreign), nil),
		"citation index out of range":   fakeAPI(t, http.StatusOK, message("end_turn", outOfRange), nil),
		"citation pointing at another":  fakeAPI(t, http.StatusOK, message("end_turn", wrongPassage), nil),
		"quote that is not in the text": fakeAPI(t, http.StatusOK, message("end_turn", invented), nil),
		"refusal":                       fakeAPI(t, http.StatusOK, message("refusal", `[]`), nil),
		"truncated":                     fakeAPI(t, http.StatusOK, message("max_tokens", cited), nil),
		"not JSON":                      fakeAPI(t, http.StatusOK, `<html>proxy login</html>`, nil),
		"truncated JSON":                fakeAPI(t, http.StatusOK, message("end_turn", cited)[:80], nil),
		"JSON of another shape":         fakeAPI(t, http.StatusOK, `{"type":"error","content":"x"}`, nil),
		"content that is not a list":    fakeAPI(t, http.StatusOK, `{"type":"message","role":"assistant","stop_reason":"end_turn","content":"hello"}`, nil),
		"body over the size limit":      fakeAPI(t, http.StatusOK, message("end_turn", cited)+strings.Repeat(" ", maxBody), nil),
		"HTML served with a 200":        local(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(message("end_turn", cited))) }),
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

// The key is sent to the API and appears nowhere else: not in an error,
// whatever the failure, and not on a redirect to another host.
func TestTheKeyNeverLeaves(t *testing.T) {
	elsewhere := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere++ }))
	defer other.Close()
	failures := map[string]*Claude{
		"api error echoing the key":  fakeAPI(t, http.StatusUnauthorized, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key `+testKey+`"}}`, nil),
		"error type echoing the key": fakeAPI(t, http.StatusBadRequest, `{"type":"error","error":{"type":"`+testKey+`"}}`, nil),
		"redirect": local(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		}),
		"connection refused": func() *Claude { c := NewClaude(env); c.baseURL = "http://127.0.0.1:1"; return c }(),
	}
	for name, c := range failures {
		_, err := c.Generate(context.Background(), "q", passages)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "test-key") {
			t.Errorf("%s: the key is in the error: %v", name, err)
		}
	}
	if elsewhere != 0 {
		t.Errorf("the redirect was followed %d times: the key header went to another host", elsewhere)
	}
	if c := NewClaude(func(string) string { return "" }); c.baseURL != "https://api.anthropic.com" || c.key != "" {
		t.Errorf("unexpected defaults: %q", c.baseURL)
	}
}

func TestGenerateGivesUpAtTheTimeout(t *testing.T) {
	release := make(chan struct{})
	c := local(t, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	c.http.Timeout = 100 * time.Millisecond
	start := time.Now()
	if _, err := c.Generate(context.Background(), "q", passages); err == nil {
		t.Error("a hanging API must be an error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("waited %s", elapsed)
	}
	if Timeout > 30*time.Second {
		t.Errorf("the production timeout is %s, not short", Timeout)
	}
}

func TestModelComesFromTheEnvironment(t *testing.T) {
	c := NewClaude(func(k string) string { return map[string]string{"OPSIGHT_LLM_MODEL": "claude-haiku-5-5"}[k] })
	if c.model != "claude-haiku-5-5" {
		t.Errorf("model = %q", c.model)
	}
}
