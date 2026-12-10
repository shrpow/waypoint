package main

import (
	"strings"
	"testing"
)

// The tree is the one report whose shape carries meaning, so it keeps the branches. What it loses is
// the private alphabet: a check mark, a flag and a drift word on a line of their own force the reader
// to learn a legend, and the legend does not survive a paste into an issue.

func TestScenarioGraphWordsNotGlyphs(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "fix the parser so the header round-trips", "test -f auth/parse.go")
	left := addNode(t, c, "cover the expiry", "test -f auth/clock.go", root)
	right := addNode(t, c, "hold the retry policy for the submission path, which is a sentence long "+
		"enough that the old tree would have cut it", "true", root)
	args := append([]string{"add", "--json", "touch the public api", "--invariant", "true", "--review"},
		zipAfter(left, right)...)
	gated := c.json(args...)["node"].(map[string]any)["id"].(string)
	sandbox := strings.TrimSpace(c.ok("start", root))
	writeFile(t, sandbox+"/auth/parse.go", "package auth\n")
	c.ok("verify", root)
	sandbox = strings.TrimSpace(c.ok("start", left))
	writeFile(t, sandbox+"/auth/clock.go", "package auth\n")
	c.ok("verify", left)
	c.ok("start", right)
	c.ok("verify", right)
	c.ok("start", gated)
	c.run("verify", gated) // a passing check on a --review node stops at REVIEW, waiting for a human
	c.run("verify", gated)

	text := c.ok("graph")
	for _, glyph := range []string{"✓", "⚑", "✗", "↻", "…", "●", "○", "⚠"} {
		if strings.Contains(text, glyph) {
			t.Errorf("the tree draws %q, which no reader can decode without a legend:\n%s", glyph, text)
		}
	}

	lines := treeLines(t, text)
	// A row of the tree is a row of the canvas: handle, state word, intent whole, facts in words.
	row := mustLine(t, lines, handleOf(t, c, right))
	if !strings.Contains(row, "VERIFIED") ||
		!strings.Contains(row, "hold the retry policy for the submission path, which is a sentence long "+
			"enough that the old tree would have cut it") {
		t.Errorf("the tree row is not the canvas row:\n%q", row)
	}
	// The review gate is a word on the row, not a flag on the line below.
	gateRow := mustLine(t, lines, handleOf(t, c, gated))
	if !strings.Contains(gateRow, "REVIEW") || !strings.Contains(gateRow, "needs approve") {
		t.Errorf("a gated node must state the gate in words: %q", gateRow)
	}
	// Nothing hangs under a row: the tree contributes branches, the row contributes the sentence.
	for i, line := range lines {
		body := strings.TrimLeft(line, "│ ├└─")
		if body == "" || strings.HasPrefix(body, "(also) repeats as ") {
			continue
		}
		if !strings.Contains(body, " ") {
			t.Errorf("line %d draws a node with no state and no intent: %q", i+1, line)
		}
	}
	// The shape survived: the branch connectors are still there, and a join is drawn once.
	if !strings.Contains(text, "├── ") && !strings.Contains(text, "└── ") {
		t.Errorf("the tree lost its branches:\n%s", text)
	}
	if got := drawnAs(lines, handleOf(t, c, gated)); got != 1 {
		t.Errorf("the join is drawn %d times, want once", got)
	}
}
