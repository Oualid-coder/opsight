// Package runbooks embeds the operations runbooks in the binary.
package runbooks

import "embed"

// FS holds one Markdown file per runbook.
//
//go:embed *.md
var FS embed.FS
