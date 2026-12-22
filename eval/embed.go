// Package eval embeds the evaluation data set.
package eval

import _ "embed"

// Questions is the retrieval data set: one JSON object per line with an
// operations question and the runbook section that answers it.
//
//go:embed questions.jsonl
var Questions []byte
