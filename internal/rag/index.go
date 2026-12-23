package rag

import (
	"context"
	"errors"
	"math"
	"regexp"
	"sort"
	"strings"
)

// Mode selects how the index ranks.
type Mode string

// Ranking modes.
const (
	ModeBM25       Mode = "bm25"
	ModeEmbeddings Mode = "embeddings"
	ModeHybrid     Mode = "hybrid"
	// ModeRerank is ModeHybrid followed by the section-intent rerank.
	ModeRerank Mode = "hybrid+rerank"
)

// DefaultRerankDepth is how many fused results the rerank may reorder.
// Results beyond it never enter the top: at 5 or less the rerank cannot
// change what a top-5 contains, only its order. The value was chosen on the
// tuning questions only (see `opsight-lab tune`).
const DefaultRerankDepth = 3

// rrfK is the constant of reciprocal rank fusion (Cormack et al., 2009).
const rrfK = 60

// Embedder turns texts into vectors. Documents and queries may be embedded
// differently (some models expect a task prefix).
type Embedder interface {
	Name() string
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
}

// Hit is one search result with its source.
type Hit struct {
	Rank     int     `json:"rank"`
	Runbook  string  `json:"runbook"`
	Title    string  `json:"title"`
	Section  string  `json:"section"`
	Citation string  `json:"citation"`
	Score    float64 `json:"score"`
	Text     string  `json:"text"`
}

// Index searches a fixed set of chunks.
type Index struct {
	chunks   []Chunk
	bm25     *bm25
	embedder Embedder
	vectors  [][]float32 // one per chunk, nil without embeddings
	depth    int         // rerank depth
}

// SetRerankDepth changes the rerank depth. It exists for tuning.
func (ix *Index) SetRerankDepth(n int) { ix.depth = n }

// NewIndex builds the lexical index. Embeddings are attached separately.
func NewIndex(chunks []Chunk) *Index {
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		texts[i] = c.indexed()
	}
	return &Index{chunks: chunks, bm25: newBM25(texts), depth: DefaultRerankDepth}
}

// Chunks returns the indexed chunks.
func (ix *Index) Chunks() []Chunk { return ix.chunks }

// HasEmbeddings reports whether semantic and hybrid search are available.
func (ix *Index) HasEmbeddings() bool { return ix.vectors != nil }

// ErrNoEmbeddings reports a semantic search on an index without vectors.
var ErrNoEmbeddings = errors.New("rag: no embeddings attached to the index")

// Search ranks the chunks for the query and returns the k best with their
// citation.
func (ix *Index) Search(ctx context.Context, query string, k int, mode Mode) ([]Hit, error) {
	var order []int
	var scores []float64
	switch mode {
	case ModeBM25:
		scores = ix.bm25.scores(query)
		order = ranked(scores, true)
	case ModeEmbeddings:
		sims, err := ix.similarities(ctx, query)
		if err != nil {
			return nil, err
		}
		scores = sims
		order = ranked(scores, false)
	case ModeHybrid, ModeRerank:
		sims, err := ix.similarities(ctx, query)
		if err != nil {
			return nil, err
		}
		lexical := ranked(ix.bm25.scores(query), true)
		semantic := ranked(sims, false)
		scores = make([]float64, len(ix.chunks))
		for _, list := range [][]int{lexical, semantic} {
			for rank, doc := range list {
				scores[doc] += 1 / float64(rrfK+rank+1)
			}
		}
		order = ranked(scores, true)
		if mode == ModeRerank {
			order = ix.rerank(query, order)
		}
	default:
		return nil, errors.New("rag: unknown mode " + string(mode))
	}
	if k > len(order) {
		k = len(order)
	}
	hits := make([]Hit, k)
	for i, doc := range order[:k] {
		c := ix.chunks[doc]
		hits[i] = Hit{
			Rank: i + 1, Runbook: c.Runbook, Title: c.Title, Section: c.Section,
			Citation: c.Citation(), Score: math.Round(scores[doc]*1e4) / 1e4, Text: c.Text,
		}
	}
	return hits, nil
}

// ranked returns the document indexes sorted by decreasing score, ties
// broken by position. With positiveOnly, documents scoring zero are left
// out: a lexical ranking must not vote for documents sharing no term.
func ranked(scores []float64, positiveOnly bool) []int {
	order := make([]int, 0, len(scores))
	for i, s := range scores {
		if !positiveOnly || s > 0 {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(a, b int) bool { return scores[order[a]] > scores[order[b]] })
	return order
}

func (ix *Index) similarities(ctx context.Context, query string) ([]float64, error) {
	if ix.vectors == nil {
		return nil, ErrNoEmbeddings
	}
	q, err := ix.embedder.EmbedQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	sims := make([]float64, len(ix.vectors))
	for i, v := range ix.vectors {
		sims[i] = cosine(q, v)
	}
	return sims, nil
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// IntentRule maps wordings of a question to the runbook section that
// usually answers it.
type IntentRule struct {
	Section string
	Phrases []string // matched as whole words, lower case
}

// intentRules are checked in order; the first match wins. The phrases are
// the ones kept by the tuning procedure, which sees the tuning questions
// only (internal/lab/tune.go; a test checks this list against it).
var intentRules = []IntentRule{
	{"Metrics and queries", []string{"promql", "query", "metric"}},
	{"Verification", []string{"verify", "check that", "fixed"}},
	{"Actions", []string{"should", "what do we", "what should", "is it safe", "is it a good idea"}},
	{"Probable causes", []string{"why", "what happens", "what can make"}},
}

// IntentRules returns the rules in use.
func IntentRules() []IntentRule { return intentRules }

// PhraseRegexp compiles phrases into one whole-word alternation.
func PhraseRegexp(phrases []string) *regexp.Regexp {
	quoted := make([]string, len(phrases))
	for i, p := range phrases {
		quoted[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile(`\b(` + strings.Join(quoted, "|") + `)\b`)
}

var intents = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(intentRules))
	for i, r := range intentRules {
		out[i] = PhraseRegexp(r.Phrases)
	}
	return out
}()

// Intent returns the section a question is most likely about, or "".
func Intent(query string) string {
	q := strings.ToLower(query)
	for i, re := range intents {
		if re.MatchString(q) {
			return intentRules[i].Section
		}
	}
	return ""
}

// rerank keeps the runbook the fusion ranked first and, when the question
// shows an intent, moves that runbook's matching section to the front if it
// is among the first results, down to the rerank depth. The relative order is otherwise
// kept, and the best runbook never changes.
func (ix *Index) rerank(query string, order []int) []int {
	section := Intent(query)
	if section == "" || len(order) == 0 {
		return order
	}
	best := ix.chunks[order[0]].Runbook
	for i, doc := range order[:min(ix.depth, len(order))] {
		if c := ix.chunks[doc]; c.Runbook == best && c.Section == section {
			reordered := make([]int, 0, len(order))
			reordered = append(reordered, doc)
			reordered = append(reordered, order[:i]...)
			return append(reordered, order[i+1:]...)
		}
	}
	return order
}
