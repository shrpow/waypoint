package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScenarioStatusExplainsWhyNotWorkable pins the human half of the block model. The question the
// section answers is the one an agent cannot ask the graph directly: I see a PENDING node with an
// invariant and no error - why is it not offered to me? Before this list existed the answer was a
// walk through wp inspect, wp graph and the SPEC.

func TestScenarioStatusExplainsWhyNotWorkable(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// A workable graph says nothing: the section is not a "no problems" banner.
	ready := addNode(t, c, "one open step", "test -f a.txt")
	plain := c.ok("status")
	if strings.Contains(plain, "blocked:") {
		t.Errorf("a node that is offered as work must not appear as held up:\n%s", plain)
	}

	// deps_open is the shape of the plan, so it is reported once: the summary names how many nodes are
	// waiting and which one a reader reaches first. The per-node detail, with the parent that holds
	// each one, stays in the document.
	child := addNode(t, c, "the step after it", "test -f b.txt", ready)
	text := c.ok("status")
	summary := waitingSummary(text)
	if summary == "" {
		t.Fatalf("the child of an open parent must appear in a waiting summary:\n%s", text)
	}
	if !strings.Contains(summary, "1 node(s) waiting on parents") ||
		!strings.Contains(summary, "earliest: "+handleOf(t, c, child)) {
		t.Errorf("the summary must count the nodes and name the first: %q", summary)
	}
	row := blockedRowFor(t, c, handleOf(t, c, child))
	if row == nil || !strings.Contains(fmt.Sprint(row["reason"]), handleOf(t, c, ready)) {
		t.Errorf("the document must name the parent that holds each node: %v", row)
	}

	// review_gate: proved, waiting for a person, and the line ends in the keystroke. The gate can only be started once its parent is proved, so the parent is built first.
	buildNode(t, c, ready, "a.txt", "a\n")
	gated := c.json("add", "--json", "the release note", "--invariant", "test -f note.txt",
		"--after", ready, "--review")["node"].(map[string]any)["id"].(string)
	sandbox := strings.TrimSpace(c.ok("start", gated))
	if err := os.WriteFile(filepath.Join(sandbox, "note.txt"), []byte("written\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", gated)
	line := blockedLine(c.ok("status"), handleOf(t, c, gated))
	if line == "" || !strings.Contains(line, "waiting for a human approval") ||
		!strings.Contains(line, "wp approve "+handleOf(t, c, gated)) {
		t.Errorf("a gate must be reported with the command that closes it: %q", line)
	}

	// A node whose parent is green but drifted is not told "not verified": the distinction is the
	// whole reason the two codes exist.
	driftRoot := addNode(t, c, "the config", "test -f cfg.txt")
	buildNode(t, c, driftRoot, "cfg.txt", "v1\n")
	kid := addNode(t, c, "uses the config", "test -f use.txt", driftRoot)
	buildNode(t, c, kid, "use.txt", "u\n")
	rival := addNode(t, c, "the other config", "test -f z.txt")
	buildNode(t, c, rival, "z.txt", "z\n")
	c.ok("link", driftRoot, "--after", rival)
	kidLine := blockedLine(c.ok("status"), handleOf(t, c, kid))
	line = kidLine
	if line == "" || !strings.Contains(line, "a parent stands on snapshots that moved") {
		t.Errorf("a drifted green parent must be named as drift, not as an open parent: %q", line)
	}
	if !strings.Contains(line, "wp replay "+handleOf(t, c, driftRoot)) {
		t.Errorf("the command must name the parent to replay: %q", line)
	}
}

// TestScenarioBlockedLinesStayPlain keeps the new section inside the output rules: one flat line per
// node, no indentation that markdown would turn into a code block, no column padding, no ellipsis.
func TestScenarioBlockedLinesStayPlain(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "parse the header", "test -f a.txt")
	child := addNode(t, c, "sign the token", "test -f b.txt", root)
	addNode(t, c, "wire them", "test -f c.txt", child)

	text := c.ok("status")
	lines := 0
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "blocked: ") {
			continue
		}
		lines++
		if strings.HasPrefix(strings.TrimPrefix(line, "blocked: "), " ") {
			t.Errorf("the row is indented after its label:\n%q", line)
		}
		if strings.Contains(line, "...") || strings.Contains(line, "⚑") {
			t.Errorf("the row carries decoration instead of words:\n%q", line)
		}
		if strings.Count(line, "  ") > 1 {
			t.Errorf("the row pads columns instead of separating two clauses:\n%q", line)
		}
	}
	// The two nodes under the open parent are one sentence about the plan rather than two rows saying
	// the same thing; the root itself is offered as work and must not be counted.
	if lines != 1 {
		t.Errorf("blocked rows = %d, want one aggregated summary for the chain:\n%s", lines, text)
	}
	if !strings.Contains(lines0(text), "2 node(s) waiting on parents") {
		t.Errorf("the summary must count the whole chain:\n%s", text)
	}
}

// waitingSummary returns the aggregated parent-waiting line, or "".
func waitingSummary(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "blocked:") && strings.Contains(line, "waiting on parents") {
			return line
		}
	}
	return ""
}

// lines0 returns the first blocked line for substring checks.
func lines0(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "blocked:") {
			return line
		}
	}
	return text
}

// blockedRowFor reads one node's entry from --json status.
func blockedRowFor(t *testing.T, c *harness, handle string) map[string]any {
	t.Helper()
	list, _ := c.json("--json", "status")["blocked"].([]any)
	for _, item := range list {
		row, _ := item.(map[string]any)
		if row != nil && row["handle"] == handle {
			return row
		}
	}
	return nil
}

// blockedLine returns the blocked row of one handle, or "" when the node is not reported.
func blockedLine(text, handle string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "blocked: "+handle+" ") {
			return line
		}
	}
	return ""
}
