package rag

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"opsight/runbooks"
)

const sample = `# Breaker open

intro, ignored

## Symptoms

The circuit breaker is open and traffic falls back.

## Metrics and queries

Query relay_breaker_state to see it.
`

func TestParseSplitsSectionsAndCites(t *testing.T) {
	chunks, err := Parse("breaker-open", sample)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want 2", len(chunks))
	}
	c := chunks[1]
	if c.Runbook != "breaker-open" || c.Title != "Breaker open" || c.Section != "Metrics and queries" ||
		c.Citation() != "runbooks/breaker-open.md#metrics-and-queries" || !strings.Contains(c.Text, "relay_breaker_state") {
		t.Errorf("unexpected chunk: %+v (%s)", c, c.Citation())
	}
	if _, err := Parse("x", "no heading"); err == nil {
		t.Error("a runbook without title must be rejected")
	}
}

func TestEveryRunbookHasTheFiveSections(t *testing.T) {
	chunks, err := Load(runbooks.FS)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Symptoms", "Metrics and queries", "Probable causes", "Actions", "Verification"}
	sections := map[string][]string{}
	for _, c := range chunks {
		sections[c.Runbook] = append(sections[c.Runbook], c.Section)
	}
	if len(sections) < 12 || len(sections) > 20 {
		t.Errorf("%d runbooks, want 12 to 20", len(sections))
	}
	for id, got := range sections {
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s has sections %v, want %v", id, got, want)
		}
	}
}

func TestTokenize(t *testing.T) {
	got := strings.Join(tokenize("The rate limiter is rejecting requests: relay_rate_limited_total"), " ")
	want := "rate limiter reject request relay_rate_limited_total relay rate limit total"
	if got != want {
		t.Errorf("tokenize = %q, want %q", got, want)
	}
}

func testIndex(t *testing.T) *Index {
	t.Helper()
	return NewIndex([]Chunk{
		{Runbook: "breaker", Title: "Circuit breaker open", Section: "Symptoms", Text: "The breaker is open and calls are short-circuited."},
		{Runbook: "queue", Title: "Queue backlog", Section: "Symptoms", Text: "Messages pile up in the queue and deliveries are late."},
		{Runbook: "auth", Title: "Expired tokens", Section: "Actions", Text: "Ask the client to refresh its access token before expiry."},
	})
}

func TestBM25RanksTheMatchingChunkFirst(t *testing.T) {
	hits, err := testIndex(t).Search(context.Background(), "messages piling up in the queue", 3, ModeBM25)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Runbook != "queue" || hits[0].Rank != 1 || hits[0].Citation != "runbooks/queue.md#symptoms" {
		t.Errorf("unexpected hits: %+v", hits)
	}
	for _, h := range hits {
		if h.Runbook == "auth" {
			t.Errorf("a chunk sharing no term with the query was returned: %+v", h)
		}
	}
}

// fakeEmbedder maps texts to 3 dimensions by keyword, so the semantic
// ranking is predictable without a model.
type fakeEmbedder struct{ calls int }

func (f *fakeEmbedder) Name() string { return "fake" }

func (f *fakeEmbedder) vector(text string) []float32 {
	text = strings.ToLower(text)
	v := []float32{0.01, 0.01, 0.01}
	for i, words := range [][]string{{"breaker", "short-circuit", "tripped"}, {"queue", "backlog", "pile", "lag"}, {"token", "401", "credential"}} {
		for _, w := range words {
			if strings.Contains(text, w) {
				v[i]++
			}
		}
	}
	return v
}

func (f *fakeEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	f.calls++
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = f.vector(t)
	}
	return out, nil
}

func (f *fakeEmbedder) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	return f.vector(text), nil
}

func TestEmbeddingsFindWhatWordsMiss(t *testing.T) {
	ix := testIndex(t)
	if _, err := ix.Search(context.Background(), "x", 1, ModeEmbeddings); !errors.Is(err, ErrNoEmbeddings) {
		t.Fatalf("err = %v, want ErrNoEmbeddings", err)
	}
	if err := ix.AttachEmbeddings(context.Background(), &fakeEmbedder{}, ""); err != nil {
		t.Fatal(err)
	}
	// "lag" appears in no chunk: BM25 finds nothing, the embedding does.
	lexical, _ := ix.Search(context.Background(), "lag", 3, ModeBM25)
	if len(lexical) != 0 {
		t.Errorf("BM25 should find nothing, got %+v", lexical)
	}
	for _, mode := range []Mode{ModeEmbeddings, ModeHybrid} {
		hits, err := ix.Search(context.Background(), "lag", 3, mode)
		if err != nil || len(hits) == 0 || hits[0].Runbook != "queue" {
			t.Errorf("%s: hits = %+v, err = %v", mode, hits, err)
		}
	}
}

func TestHybridFusesBothRankings(t *testing.T) {
	ix := testIndex(t)
	if err := ix.AttachEmbeddings(context.Background(), &fakeEmbedder{}, ""); err != nil {
		t.Fatal(err)
	}
	// Lexically the query matches "auth" (token, refresh); semantically the
	// fake embedder also sees "tripped" (breaker). Both must be in the top 2.
	hits, err := ix.Search(context.Background(), "refresh the token, tripped", 2, ModeHybrid)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, h := range hits {
		got[h.Runbook] = true
	}
	if !got["auth"] || !got["breaker"] {
		t.Errorf("hybrid top 2 = %+v, want auth and breaker", hits)
	}
}

func TestEmbeddingCacheAvoidsRecomputing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "vectors.json")
	first := &fakeEmbedder{}
	if err := testIndex(t).AttachEmbeddings(context.Background(), first, path); err != nil {
		t.Fatal(err)
	}
	second := &fakeEmbedder{}
	ix := testIndex(t)
	if err := ix.AttachEmbeddings(context.Background(), second, path); err != nil {
		t.Fatal(err)
	}
	if first.calls != 1 || second.calls != 0 || !ix.HasEmbeddings() {
		t.Errorf("calls = %d then %d, want 1 then 0", first.calls, second.calls)
	}
}

func TestLoadRejectsAnEmptySet(t *testing.T) {
	if _, err := Load(fstest.MapFS{}); err == nil {
		t.Error("an empty runbook set must be rejected")
	}
}

func TestIntent(t *testing.T) {
	for query, want := range map[string]string{
		"Which query shows the breaker state?":         "Metrics and queries",
		"How do I know the incident is over and fixed": "Verification",
		"Should we restart the worker?":                "Actions",
		"Why does the breaker stay closed?":            "Probable causes",
		"Users get their code on WhatsApp":             "",
	} {
		if got := Intent(query); got != want {
			t.Errorf("Intent(%q) = %q, want %q", query, got, want)
		}
	}
}

func TestRerankOnlyReordersTheHead(t *testing.T) {
	var chunks []Chunk
	for _, section := range []string{"Symptoms", "Metrics and queries", "Probable causes", "Actions", "Verification"} {
		chunks = append(chunks, Chunk{Runbook: "queue", Title: "Queue backlog", Section: section, Text: "queue backlog " + section})
	}
	ix := NewIndex(chunks)
	if err := ix.AttachEmbeddings(context.Background(), &fakeEmbedder{}, ""); err != nil {
		t.Fatal(err)
	}
	plain, _ := ix.Search(context.Background(), "should we do something about the queue backlog", 5, ModeHybrid)
	reranked, _ := ix.Search(context.Background(), "should we do something about the queue backlog", 5, ModeRerank)
	if reranked[0].Section != "Actions" || reranked[0].Rank != 1 {
		t.Errorf("the Actions passage must come first, got %+v", reranked[0])
	}
	var rest []string
	for _, h := range plain {
		if h.Section != "Actions" {
			rest = append(rest, h.Section)
		}
	}
	for i, h := range reranked[1:] {
		if h.Section != rest[i] {
			t.Errorf("order of the other passages changed: %v vs %+v", rest, reranked)
		}
	}
}
