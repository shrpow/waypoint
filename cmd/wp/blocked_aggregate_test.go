package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// In a linear plan every unstarted node waits on a parent, so a report that says it once per node
// prints the shape of the graph as a list of rows and gets skipped. The summary names the count and
// the node to work on; the per-node detail stays where it is useful - in the document.

func TestScenarioBlockedAggregates(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	first := addNode(t, c, "the first step", "test -f a.txt")
	second := addNode(t, c, "the second step", "test -f b.txt", first)
	addNode(t, c, "the third step", "test -f c.txt", second)

	text := c.ok("status")
	lines := blockedLines(text)
	// One summary line, not one row per waiting node.
	if len(lines) != 1 {
		t.Fatalf("blocked rows = %d, want one summary line:\n%s", len(lines), text)
	}
	if !strings.Contains(lines[0], "2 node(s) waiting on parents") {
		t.Errorf("the summary must count the waiting nodes: %q", lines[0])
	}
	if !strings.Contains(lines[0], "earliest: "+handleOf(t, c, second)) {
		t.Errorf("the summary must name the node a reader reaches first: %q", lines[0])
	}
	if strings.HasPrefix(lines[0], " ") || strings.HasPrefix(lines[0], "\t") {
		t.Errorf("the summary is indented: %q", lines[0])
	}
	// The document still carries every node, so nothing was lost for a machine reader.
	blocked, _ := c.json("--json", "status")["blocked"].([]any)
	if len(blocked) < 2 {
		t.Errorf("--json blocked = %d entries, want the full list", len(blocked))
	}

	// A reason that is different per node keeps its own row: a gate is not a shape of the plan.
	gated := c.json("add", "--json", "a gated step", "--invariant", "test -f gate.txt",
		"--after", first, "--review")["node"].(map[string]any)["id"].(string)
	c.ok("edit", first, "--invariant", "test -f a.txt")
	buildNode(t, c, first, "a.txt", "a\n")
	sb := strings.TrimSpace(c.ok("start", gated))
	if err := os.WriteFile(filepath.Join(sb, "gate.txt"), []byte("g\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", gated)

	text = c.ok("status")
	lines = blockedLines(text)
	found := false
	for _, line := range lines {
		if strings.Contains(line, "waiting for a human approval") &&
			strings.Contains(line, "wp approve "+handleOf(t, c, gated)) {
			found = true
		}
	}
	if !found {
		t.Errorf("a review gate keeps its own actionable row:\n%s", strings.Join(lines, "\n"))
	}
	// The parent-waiting nodes are still collapsed into the single summary line.
	summaries := 0
	for _, line := range lines {
		if strings.Contains(line, "waiting on parents") {
			summaries++
		}
	}
	if summaries != 1 {
		t.Errorf("waiting-on-parents rows = %d, want exactly one summary:\n%s", summaries,
			strings.Join(lines, "\n"))
	}
}

func blockedLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "blocked:") {
			out = append(out, line)
		}
	}
	return out
}
