package main

import (
	"strings"
	"testing"
)

// The status canvas is the one report a human opens to read the state of a stream. It has to survive
// being pasted into an issue, a commit message or a markdown note: one line per node, no indentation
// that turns into a code block, no columns that only align on a monospace font, and no clipped intent.

func TestScenarioStatusFlatLines(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "fix the parser so the header round-trips", "test -f auth/parse.go")
	mid := addNode(t, c, "cover the expiry", "test -f auth/clock.go", root)
	addNode(t, c, "wire the router and keep the gate", "test -f auth/parse.go", root, mid)

	// A long intent must survive intact: clipping is what made the old report unreadable.
	long := addNode(t, c, "hold the retry policy for the linkis job submission path, including the "+
		"backoff window, the per-attempt deadline and the audit line that states which of them fired",
		"test -f auth/parse.go", mid)

	s1 := strings.TrimSpace(c.ok("start", root))
	writeFile(t, s1+"/auth/parse.go", "package auth\n")
	c.ok("verify", root)
	s2 := strings.TrimSpace(c.ok("start", mid))
	// It fails honestly: the file its invariant asks for is not there yet.
	writeFile(t, s2+"/auth/other.txt", "mid\n")
	c.run("verify", mid)

	out := c.ok("status")
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			t.Errorf("status indents a line, which reads as a code block:\n%q", line)
		}
		if strings.Contains(line, "…") {
			t.Errorf("status clipped a value: %q", line)
		}
	}

	// One line per node, in graph order, starting with the handle a caller types next.
	rows := map[string]string{}
	for _, line := range lines {
		for _, handle := range []string{root, mid, long} {
			if h := handleOf(t, c, handle); strings.HasPrefix(line, h+" ") {
				rows[h] = line
			}
		}
	}
	if len(rows) != 3 {
		t.Fatalf("the canvas has %d node rows, want one per node:\n%s", len(rows), out)
	}
	for handle, want := range map[string]string{
		root: "VERIFIED",
		mid:  "HEALING",
	} {
		if !strings.Contains(rows[handleOf(t, c, handle)], want) {
			t.Errorf("row %q must state %s:\n%s", rows[handleOf(t, c, handle)], want, rows[handleOf(t, c, handle)])
		}
	}
	// Status second, intent whole: the sentence is the payload.
	if !strings.Contains(rows[handleOf(t, c, long)], "backoff window, the per-attempt deadline") {
		t.Errorf("the long intent must be printed in full:\n%s", rows[handleOf(t, c, long)])
	}
	if strings.Contains(rows[handleOf(t, c, mid)], "  go test") ||
		strings.Contains(rows[handleOf(t, c, mid)], " .waypoint/worktrees") {
		t.Errorf("the row must not repeat the invariant and the sandbox path:\n%s", rows[handleOf(t, c, mid)])
	}
	// Facts that change what you do next stay, in one parenthetical.
	if !strings.Contains(rows[handleOf(t, c, mid)], "(tries 1/") {
		t.Errorf("a healing node must state its budget:\n%s", rows[handleOf(t, c, mid)])
	}
	// No padded columns: two or more spaces appear only before the parenthetical.
	for _, row := range rows {
		body := strings.SplitN(row, "  (", 2)[0]
		if strings.Contains(body, "  ") {
			t.Errorf("the row is aligned to columns rather than separated by words:\n%q", body)
		}
	}
	// The document keeps every fact the canvas dropped.
	view := nodeFor(t, c, root)
	if view["commit"] == "" || view["worktree"] == "" || view["invariant"] == "" {
		t.Errorf("--json lost snapshot, sandbox or invariant: %v", view)
	}
}
