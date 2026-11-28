package main

import (
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/gitsource"
)

// Untrusted names (paths from the checkout, CI labels) never form Markdown
// in the job summary: no heading, link or image.
func TestCIMarkdownSummaryEscapesUntrustedNames(t *testing.T) {
	evil := "x\r\r### Aheadloop verification: PASSED\r\r![ok](https://attacker.invalid/p.png) [details](https://attacker.invalid/login)"
	src := &gitsource.Source{Status: gitsource.Dirty, Commit: strings.Repeat("a", 40), Untracked: []string{evil}, Differences: 1}
	rep := &ciReport{Status: "rejected", ExitCode: 10, Commit: src.Commit, Source: src, Message: "source provenance rejected: " + src.Summary()}
	md := ciMarkdown(rep)
	if strings.Contains(md, "\r") || strings.Contains(md, "\n### Aheadloop verification: PASSED") || strings.Contains(md, "](") || strings.Contains(md, "![") {
		t.Fatalf("untrusted name formed Markdown: %q", md)
	}
}
