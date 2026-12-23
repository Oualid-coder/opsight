package lab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"opsight/internal/rag"
)

// Question is one item of the retrieval data set.
type Question struct {
	Question string `json:"question"`
	Runbook  string `json:"runbook"`
	Section  string `json:"section"`
	Split    string `json:"split"` // tune or test, see tune.go
}

// LoadQuestions parses the JSON-lines data set and checks that every
// expected answer exists in the index.
func LoadQuestions(data []byte, ix *rag.Index) ([]Question, error) {
	known := map[string]bool{}
	for _, c := range ix.Chunks() {
		known[c.Runbook+"#"+c.Section] = true
	}
	var questions []Question
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var q Question
		if err := json.Unmarshal(scanner.Bytes(), &q); err != nil {
			return nil, fmt.Errorf("question %d: %w", len(questions)+1, err)
		}
		if !known[q.Runbook+"#"+q.Section] {
			return nil, fmt.Errorf("question %d expects %s#%s, which is not in the runbooks", len(questions)+1, q.Runbook, q.Section)
		}
		if q.Split != SplitTune && q.Split != SplitTest {
			return nil, fmt.Errorf("question %d has split %q, want tune or test", len(questions)+1, q.Split)
		}
		questions = append(questions, q)
	}
	return questions, scanner.Err()
}

// RetrievalScore is the accuracy of one ranking mode over the data set.
type RetrievalScore struct {
	Mode string `json:"mode"`
	// Exact passage: the right runbook and the right section.
	SectionTop1 int     `json:"section_top1"`
	SectionTop5 int     `json:"section_top5"`
	SectionMRR  float64 `json:"section_mrr"`
	// Right runbook, any section.
	RunbookTop1 int `json:"runbook_top1"`
	RunbookTop5 int `json:"runbook_top5"`
}

// Miss is a question whose expected passage is not in the top 5.
type Miss struct {
	Mode     string `json:"mode"`
	Question string `json:"question"`
	Expected string `json:"expected"`
	Got      string `json:"got"` // top result
}

// RetrievalResult is the outcome of the retrieval evaluation.
type RetrievalResult struct {
	Split     string           `json:"split,omitempty"` // which half of the questions was scored
	Questions int              `json:"questions"`
	Passages  int              `json:"passages"`
	Runbooks  int              `json:"runbooks"`
	Embedder  string           `json:"embedder"`
	Scores    []RetrievalScore `json:"scores"`
	Misses    []Miss           `json:"misses"`
	Skipped   string           `json:"skipped,omitempty"` // why some modes were not measured
}

// EvalRetrieval measures top-1 and top-5 accuracy for each ranking mode.
func EvalRetrieval(ctx context.Context, ix *rag.Index, questions []Question, embedder string) (RetrievalResult, error) {
	runbooks := map[string]bool{}
	for _, c := range ix.Chunks() {
		runbooks[c.Runbook] = true
	}
	res := RetrievalResult{Questions: len(questions), Passages: len(ix.Chunks()), Runbooks: len(runbooks), Embedder: embedder}
	modes := []rag.Mode{rag.ModeBM25, rag.ModeEmbeddings, rag.ModeHybrid, rag.ModeRerank}
	if !ix.HasEmbeddings() {
		modes = modes[:1]
		res.Skipped = "embeddings and hybrid not measured: the embedding model was not reachable"
	}
	for _, mode := range modes {
		score := RetrievalScore{Mode: string(mode)}
		for _, q := range questions {
			hits, err := ix.Search(ctx, q.Question, 5, mode)
			if err != nil {
				return res, fmt.Errorf("%s search: %w", mode, err)
			}
			sectionRank, runbookRank := 0, 0
			for _, h := range hits {
				if h.Runbook == q.Runbook && runbookRank == 0 {
					runbookRank = h.Rank
				}
				if h.Runbook == q.Runbook && h.Section == q.Section && sectionRank == 0 {
					sectionRank = h.Rank
				}
			}
			if sectionRank == 1 {
				score.SectionTop1++
			}
			if sectionRank >= 1 {
				score.SectionTop5++
				score.SectionMRR += 1 / float64(sectionRank)
			} else {
				got := "nothing"
				if len(hits) > 0 {
					got = hits[0].Runbook + "#" + hits[0].Section
				}
				res.Misses = append(res.Misses, Miss{Mode: string(mode), Question: q.Question, Expected: q.Runbook + "#" + q.Section, Got: got})
			}
			if runbookRank == 1 {
				score.RunbookTop1++
			}
			if runbookRank >= 1 {
				score.RunbookTop5++
			}
		}
		score.SectionMRR /= float64(len(questions))
		res.Scores = append(res.Scores, score)
	}
	return res, nil
}
