// Package rag indexes the runbooks and searches them with BM25, embeddings
// and a fusion of both. Every result carries its source: runbook and section.
package rag

import (
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// Chunk is one section of one runbook: the unit that is indexed and cited.
type Chunk struct {
	Runbook string // file name without extension, e.g. "sms-breaker-open"
	Title   string // first-level heading of the runbook
	Section string // second-level heading, e.g. "Symptoms"
	Text    string // body of the section
}

// Citation is the stable reference of a chunk: file and section anchor.
func (c Chunk) Citation() string {
	return "runbooks/" + c.Runbook + ".md#" + Anchor(c.Section)
}

// Anchor turns a heading into its Markdown anchor.
func Anchor(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

// indexed is the text a chunk is searched by: the runbook title gives every
// section the context of the incident it belongs to.
func (c Chunk) indexed() string {
	return c.Title + "\n" + c.Section + "\n" + c.Text
}

// Parse splits one runbook into its sections. Text before the first "## "
// heading is ignored, apart from the "# " title.
func Parse(id string, markdown string) ([]Chunk, error) {
	var chunks []Chunk
	var title string
	var current *Chunk
	var body []string
	flush := func() {
		if current != nil {
			current.Text = strings.TrimSpace(strings.Join(body, "\n"))
			if current.Text != "" {
				chunks = append(chunks, *current)
			}
		}
		body = nil
	}
	for line := range strings.SplitSeq(markdown, "\n") {
		switch {
		case strings.HasPrefix(line, "# ") && title == "":
			title = strings.TrimSpace(line[2:])
		case strings.HasPrefix(line, "## "):
			flush()
			current = &Chunk{Runbook: id, Title: title, Section: strings.TrimSpace(line[3:])}
		default:
			body = append(body, line)
		}
	}
	flush()
	if title == "" || len(chunks) == 0 {
		return nil, fmt.Errorf("rag: runbook %q needs a '# ' title and at least one '## ' section", id)
	}
	return chunks, nil
}

// Load parses every *.md file at the root of fsys, in name order.
func Load(fsys fs.FS) ([]Chunk, error) {
	names, err := fs.Glob(fsys, "*.md")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var chunks []Chunk
	for _, name := range names {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		parsed, err := Parse(strings.TrimSuffix(path.Base(name), ".md"), string(data))
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, parsed...)
	}
	if len(chunks) == 0 {
		return nil, fmt.Errorf("rag: no runbook found")
	}
	return chunks, nil
}
