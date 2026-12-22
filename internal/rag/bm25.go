package rag

import (
	"math"
	"strings"
	"unicode"
)

// Okapi BM25 parameters, the usual defaults.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

var stopwords = map[string]bool{}

func init() {
	for w := range strings.FieldsSeq("a an and are as at be been but by can do does for from has have how i if in into is it its my no not of on or our so than that the their then there these they this to was we what when where which while who why will with you your") {
		stopwords[w] = true
	}
}

// tokenize lower-cases text and splits it on anything that is not a letter
// or a digit. Identifiers such as relay_breaker_state yield their parts and
// the whole identifier, so a metric name can be matched exactly. Tokens are
// lightly stemmed.
func tokenize(text string) []string {
	var tokens []string
	for word := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	}) {
		parts := strings.FieldsFunc(word, func(r rune) bool { return r == '_' })
		if len(parts) > 1 {
			tokens = append(tokens, word)
		}
		for _, p := range parts {
			if !stopwords[p] {
				tokens = append(tokens, stem(p))
			}
		}
	}
	return tokens
}

// stem strips a few common English suffixes. It is deliberately crude: it
// only needs to map "rejecting", "rejected" and "rejects" to one term.
func stem(w string) string {
	for _, suffix := range []string{"ations", "ation", "ions", "ion", "ing", "ies", "ed", "es", "s"} {
		if strings.HasSuffix(w, suffix) && len(w)-len(suffix) >= 4 {
			return w[:len(w)-len(suffix)]
		}
	}
	return w
}

type bm25 struct {
	docs   []map[string]int // term frequencies per document
	length []int
	avgLen float64
	idf    map[string]float64
}

func newBM25(texts []string) *bm25 {
	b := &bm25{idf: map[string]float64{}}
	df := map[string]int{}
	total := 0
	for _, text := range texts {
		tf := map[string]int{}
		tokens := tokenize(text)
		for _, t := range tokens {
			tf[t]++
		}
		for t := range tf {
			df[t]++
		}
		b.docs = append(b.docs, tf)
		b.length = append(b.length, len(tokens))
		total += len(tokens)
	}
	n := float64(len(texts))
	b.avgLen = float64(total) / math.Max(n, 1)
	for t, d := range df {
		b.idf[t] = math.Log(1 + (n-float64(d)+0.5)/(float64(d)+0.5))
	}
	return b
}

// scores returns the BM25 score of every document for the query.
func (b *bm25) scores(query string) []float64 {
	scores := make([]float64, len(b.docs))
	seen := map[string]bool{}
	for _, t := range tokenize(query) {
		if seen[t] {
			continue
		}
		seen[t] = true
		idf, ok := b.idf[t]
		if !ok {
			continue
		}
		for i, tf := range b.docs {
			f := float64(tf[t])
			if f == 0 {
				continue
			}
			norm := 1 - bm25B + bm25B*float64(b.length[i])/b.avgLen
			scores[i] += idf * f * (bm25K1 + 1) / (f + bm25K1*norm)
		}
	}
	return scores
}
