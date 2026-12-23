package lab

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"opsight/internal/rag"
)

// The 60 questions are split once into a tuning half and a test half:
// sorted by the SHA-256 of their text, the first 30 are "tune", the other
// 30 "test". The rule depends on nothing but the text, so the split cannot
// be arranged, and a test checks the data file against it.
//
// Everything that is chosen by looking at results (the rerank phrases and
// the rerank depth) is chosen on the tuning half. The test half is only
// ever scored.
const (
	SplitTune = "tune"
	SplitTest = "test"
)

// SplitOf returns the split of every question text under the rule.
func SplitOf(questions []Question) map[string]string {
	texts := make([]string, len(questions))
	for i, q := range questions {
		texts[i] = q.Question
	}
	sort.Slice(texts, func(a, b int) bool { return digest(texts[a]) < digest(texts[b]) })
	out := map[string]string{}
	for i, t := range texts {
		out[t] = SplitTest
		if i < len(texts)/2 {
			out[t] = SplitTune
		}
	}
	return out
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Only returns the questions of one split.
func Only(questions []Question, split string) []Question {
	var out []Question
	for _, q := range questions {
		if q.Split == split {
			out = append(out, q)
		}
	}
	return out
}

// CandidateIntents is the phrase list as it stood before the split, when
// it had been written with all 60 questions in view. It is only the pool
// the tuning draws from: a phrase ships if the tuning half supports it.
var CandidateIntents = []rag.IntentRule{
	{Section: "Metrics and queries", Phrases: []string{"promql", "query", "queries", "metric", "metrics", "ratio", "percentile"}},
	{Section: "Verification", Phrases: []string{"confirm", "verify", "check that", "how do i know", "back to normal", "resumed", "recovered", "fixed", "solved"}},
	{Section: "Actions", Phrases: []string{"should", "can i", "can we", "what do i", "what do we", "what should", "is it safe", "is it a good idea", "do i have to", "who do i"}},
	{Section: "Probable causes", Phrases: []string{"why", "cause", "causes", "how is that possible", "what happens", "what could", "what can make"}},
}

// PhraseDecision is why a candidate phrase is kept or dropped.
type PhraseDecision struct {
	Section string
	Phrase  string
	Matches int // tuning questions containing the phrase
	Right   int // of which the expected section is the rule's
	Kept    bool
}

// DeriveIntents keeps a candidate phrase when at least one tuning question
// contains it and at least half of the tuning questions containing it
// expect the rule's section. A phrase no tuning question contains has no
// evidence for it and is dropped, however useful it may be on the test half.
func DeriveIntents(tune []Question) ([]rag.IntentRule, []PhraseDecision) {
	var rules []rag.IntentRule
	var decisions []PhraseDecision
	for _, cand := range CandidateIntents {
		rule := rag.IntentRule{Section: cand.Section}
		for _, phrase := range cand.Phrases {
			d := PhraseDecision{Section: cand.Section, Phrase: phrase}
			re := rag.PhraseRegexp([]string{phrase})
			for _, q := range tune {
				if re.MatchString(strings.ToLower(q.Question)) {
					d.Matches++
					if q.Section == cand.Section {
						d.Right++
					}
				}
			}
			d.Kept = d.Right >= 1 && 2*d.Right >= d.Matches
			if d.Kept {
				rule.Phrases = append(rule.Phrases, phrase)
			}
			decisions = append(decisions, d)
		}
		if len(rule.Phrases) > 0 {
			rules = append(rules, rule)
		}
	}
	return rules, decisions
}

// DepthScore is the tuning score of one rerank depth.
type DepthScore struct {
	Depth       int
	SectionTop1 int
}

// TuneDepth scores the rerank depths on the tuning questions and returns
// the best one (exact passage top-1; the smallest depth wins a tie). Depths
// above 5 are not candidates: they would let the rerank change what the
// top 5 contains.
func TuneDepth(ctx context.Context, ix *rag.Index, tune []Question) (int, []DepthScore, error) {
	defer ix.SetRerankDepth(rag.DefaultRerankDepth)
	best, bestScore := 0, -1
	var table []DepthScore
	for _, depth := range []int{1, 2, 3, 4, 5} {
		ix.SetRerankDepth(depth)
		res, err := EvalRetrieval(ctx, ix, tune, "")
		if err != nil {
			return 0, nil, err
		}
		for _, s := range res.Scores {
			if s.Mode != string(rag.ModeRerank) {
				continue
			}
			table = append(table, DepthScore{Depth: depth, SectionTop1: s.SectionTop1})
			if s.SectionTop1 > bestScore {
				best, bestScore = depth, s.SectionTop1
			}
		}
	}
	if best == 0 {
		return 0, nil, fmt.Errorf("the rerank needs the embedding model, which is not reachable")
	}
	return best, table, nil
}
